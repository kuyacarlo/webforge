// Package engine implements core.Engine on the Docker Engine API (moby
// client). It targets both Docker Engine and rootless Podman's
// Docker-compatible socket; DOCKER_HOST selects which.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"

	"webforge/internal/core"
)

const (
	// WorkspaceMount is where the workspace volume lands in every container.
	WorkspaceMount = "/workspaces"
	// RuntimeMount is where the read-only runtime dir lands (agent + IDE).
	RuntimeMount = "/opt/webforge"
	// ManagedLabel marks every object this package creates.
	ManagedLabel = "webforge.managed"
)

// droppedCaps removes capabilities a dev container does not need while
// keeping what sudo/apt/chown inside the container rely on.
var droppedCaps = []string{"NET_RAW", "MKNOD", "AUDIT_WRITE", "SYS_CHROOT", "SETFCAP"}

// keepAlive runs the runtime dir's start script when present, else idles.
const keepAlive = `if [ -x ` + RuntimeMount + `/bin/start ]; then exec ` + RuntimeMount + `/bin/start; fi; while :; do sleep 3600; done`

// Options tune the engine. The zero value works.
type Options struct {
	// Host overrides DOCKER_HOST (e.g. unix:///run/user/1000/podman/podman.sock).
	Host string
	// PublishPorts are container ports (IDE, agent) published on 127.0.0.1 with
	// an ephemeral host port. Rootless engines keep container IPs inside a
	// private netns, so Addr needs a published port to reach them.
	PublishPorts []int
	// ProcRoot is the host /proc used for CPU and memory numbers.
	ProcRoot string
	// PidsLimit caps processes per workspace (0 = 4096).
	PidsLimit int64
}

// Engine is the Docker/Podman-backed core.Engine.
type Engine struct {
	cli  *client.Client
	opts Options

	once    sync.Once
	name    string // docker or podman
	version string
}

var _ core.Engine = (*Engine)(nil)

// New connects to the engine named by opts.Host or DOCKER_HOST.
func New(opts Options) (*Engine, error) {
	clientOpts := []client.Opt{client.FromEnv}
	if opts.Host != "" {
		clientOpts = append(clientOpts, client.WithHost(opts.Host))
	}
	cli, err := client.New(clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("engine client: %w", err)
	}
	if opts.ProcRoot == "" {
		opts.ProcRoot = "/proc"
	}
	if opts.PidsLimit == 0 {
		opts.PidsLimit = 4096
	}
	return &Engine{cli: cli, opts: opts}, nil
}

// Close releases the client's connections.
func (e *Engine) Close() error { return e.cli.Close() }

func (e *Engine) Ping(ctx context.Context) error {
	_, err := e.cli.Ping(ctx, client.PingOptions{NegotiateAPIVersion: true})
	return err
}

// Name reports "podman" or "docker" (detected once from /version).
func (e *Engine) Name(ctx context.Context) string {
	e.detect(ctx)
	return e.name
}

// detect reads /version once: Podman lists a "Podman Engine" component.
func (e *Engine) detect(ctx context.Context) {
	e.once.Do(func() {
		e.name = "docker"
		v, err := e.cli.ServerVersion(ctx, client.ServerVersionOptions{})
		if err != nil {
			e.once = sync.Once{} // retry next time
			return
		}
		e.version = v.Version
		for _, c := range v.Components {
			if strings.Contains(strings.ToLower(c.Name), "podman") {
				e.name = "podman"
				e.version = c.Version
			}
		}
		if strings.Contains(strings.ToLower(v.Platform.Name), "podman") {
			e.name = "podman"
		}
	})
}

// EnsureNetwork creates an isolated per-workspace bridge network if missing.
// It keeps outbound access (package installs) but separates workspaces.
func (e *Engine) EnsureNetwork(ctx context.Context, name string) error {
	if _, err := e.cli.NetworkInspect(ctx, name, client.NetworkInspectOptions{}); err == nil {
		return nil
	} else if !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("inspect network %s: %w", name, err)
	}
	opts := client.NetworkCreateOptions{Driver: "bridge", Labels: map[string]string{ManagedLabel: "true"}}
	if e.Name(ctx) == "podman" {
		// netavark: drop traffic to other isolated networks.
		opts.Options = map[string]string{"isolate": "true"}
	}
	_, err := e.cli.NetworkCreate(ctx, name, opts)
	if err != nil && !cerrdefs.IsConflict(err) && !cerrdefs.IsAlreadyExists(err) {
		return fmt.Errorf("create network %s: %w", name, err)
	}
	return nil
}

func (e *Engine) RemoveNetwork(ctx context.Context, name string) error {
	_, err := e.cli.NetworkRemove(ctx, name, client.NetworkRemoveOptions{})
	return ignoreNotFound(err)
}

func (e *Engine) EnsureVolume(ctx context.Context, name string) error {
	if _, err := e.cli.VolumeInspect(ctx, name, client.VolumeInspectOptions{}); err == nil {
		return nil
	}
	_, err := e.cli.VolumeCreate(ctx, client.VolumeCreateOptions{Name: name, Labels: map[string]string{ManagedLabel: "true"}})
	if err != nil {
		return fmt.Errorf("create volume %s: %w", name, err)
	}
	return nil
}

func (e *Engine) RemoveVolume(ctx context.Context, name string) error {
	_, err := e.cli.VolumeRemove(ctx, name, client.VolumeRemoveOptions{Force: true})
	return ignoreNotFound(err)
}

// Run pulls the image if needed, replaces any container with the same name,
// and starts a hardened workspace container. Disk quota and the "dev" user
// are best effort: dropped with a retry when the engine or image lacks them.
func (e *Engine) Run(ctx context.Context, spec core.ContainerSpec) (string, error) {
	if err := e.ensureImage(ctx, spec.Image); err != nil {
		return "", err
	}
	if spec.Name != "" {
		_, _ = e.cli.ContainerRemove(ctx, spec.Name, client.ContainerRemoveOptions{Force: true})
	}

	opts := e.createOptions(spec, true)
	id, err := e.createAndStart(ctx, opts)
	if err != nil && spec.DiskGB > 0 && isStorageOptErr(err) {
		opts.HostConfig.StorageOpt = nil
		id, err = e.createAndStart(ctx, opts)
	}
	if err != nil && spec.User != "" && isUserErr(err) {
		opts.Config.User = ""
		id, err = e.createAndStart(ctx, opts)
	}
	return id, err
}

// createOptions maps a ContainerSpec onto Docker API create options.
func (e *Engine) createOptions(spec core.ContainerSpec, withQuota bool) client.ContainerCreateOptions {
	labels := map[string]string{ManagedLabel: "true"}
	for k, v := range spec.Labels {
		labels[k] = v
	}
	env := make([]string, 0, len(spec.Env))
	for k, v := range spec.Env {
		env = append(env, k+"="+v)
	}

	init := true
	pids := e.opts.PidsLimit
	hc := &container.HostConfig{
		Privileged: spec.Privileged,
		CapDrop:    droppedCaps,
		Init:       &init,
		Resources: container.Resources{
			NanoCPUs:  int64(spec.CPUs * 1e9),
			Memory:    spec.MemoryMB * 1024 * 1024,
			PidsLimit: &pids,
		},
	}
	if spec.MemoryMB > 0 {
		hc.Resources.MemorySwap = hc.Resources.Memory // no extra swap
	}
	if spec.Volume != "" {
		hc.Binds = append(hc.Binds, spec.Volume+":"+WorkspaceMount)
	}
	if spec.RuntimeDir != "" {
		// "z" relabels for SELinux (shared label); a no-op elsewhere.
		hc.Binds = append(hc.Binds, spec.RuntimeDir+":"+RuntimeMount+":ro,z")
	}
	if withQuota && spec.DiskGB > 0 {
		hc.StorageOpt = map[string]string{"size": strconv.FormatInt(spec.DiskGB, 10) + "G"}
	}

	cfg := &container.Config{
		Image:      spec.Image,
		User:       spec.User,
		Env:        env,
		Labels:     labels,
		Entrypoint: []string{"/bin/sh", "-c", keepAlive},
		Cmd:        []string{},
		WorkingDir: WorkspaceMount,
	}
	if len(e.opts.PublishPorts) > 0 {
		cfg.ExposedPorts = network.PortSet{}
		hc.PortBindings = network.PortMap{}
		for _, p := range e.opts.PublishPorts {
			port := network.MustParsePort(strconv.Itoa(p) + "/tcp")
			cfg.ExposedPorts[port] = struct{}{}
			hc.PortBindings[port] = []network.PortBinding{{HostIP: loopback}}
		}
	}

	var nc *network.NetworkingConfig
	if spec.Network != "" {
		hc.NetworkMode = container.NetworkMode(spec.Network)
		nc = &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{spec.Network: {}}}
	}
	return client.ContainerCreateOptions{Name: spec.Name, Config: cfg, HostConfig: hc, NetworkingConfig: nc}
}

// createAndStart creates then starts; a container that fails to start is removed.
func (e *Engine) createAndStart(ctx context.Context, opts client.ContainerCreateOptions) (string, error) {
	res, err := e.cli.ContainerCreate(ctx, opts)
	if err != nil {
		return "", fmt.Errorf("create container: %w", err)
	}
	if _, err := e.cli.ContainerStart(ctx, res.ID, client.ContainerStartOptions{}); err != nil {
		_, _ = e.cli.ContainerRemove(context.WithoutCancel(ctx), res.ID, client.ContainerRemoveOptions{Force: true})
		return "", fmt.Errorf("start container: %w", err)
	}
	return res.ID, nil
}

// ImageExists reports whether the engine has an image with this exact ref.
func (e *Engine) ImageExists(ctx context.Context, ref string) (bool, error) {
	_, err := e.cli.ImageInspect(ctx, ref)
	if err == nil {
		return true, nil
	}
	if cerrdefs.IsNotFound(err) {
		return false, nil
	}
	return false, fmt.Errorf("inspect image %s: %w", ref, err)
}

// ImageInfo is the slice of image metadata GC needs.
type ImageInfo struct {
	ID      string
	Tags    []string
	Created time.Time
}

// Images lists every image known to the engine.
func (e *Engine) Images(ctx context.Context) ([]ImageInfo, error) {
	res, err := e.cli.ImageList(ctx, client.ImageListOptions{All: true})
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	out := make([]ImageInfo, 0, len(res.Items))
	for _, s := range res.Items {
		out = append(out, ImageInfo{
			ID:      s.ID,
			Tags:    s.RepoTags,
			Created: time.Unix(s.Created, 0),
		})
	}
	return out, nil
}

// RemoveImage untags ref; the image layers go away once nothing references
// them. Removing by tag never touches other tags on the same image.
func (e *Engine) RemoveImage(ctx context.Context, ref string) error {
	_, err := e.cli.ImageRemove(ctx, ref, client.ImageRemoveOptions{})
	return ignoreNotFound(err)
}

// ensureImage pulls ref when the engine does not have it yet.
func (e *Engine) ensureImage(ctx context.Context, ref string) error {
	if _, err := e.cli.ImageInspect(ctx, ref); err == nil {
		return nil
	}
	resp, err := e.cli.ImagePull(ctx, ref, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	defer resp.Close()
	if err := resp.Wait(ctx); err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	return nil
}

func (e *Engine) Stop(ctx context.Context, containerID string) error {
	timeout := 10
	_, err := e.cli.ContainerStop(ctx, containerID, client.ContainerStopOptions{Timeout: &timeout})
	return ignoreNotFound(err)
}

func (e *Engine) Remove(ctx context.Context, containerID string) error {
	_, err := e.cli.ContainerRemove(ctx, containerID, client.ContainerRemoveOptions{Force: true})
	return ignoreNotFound(err)
}

// Exec runs cmd in the container, streams stdout+stderr to out, and returns
// the exit code.
func (e *Engine) Exec(ctx context.Context, containerID string, cmd []string, out io.Writer) (int, error) {
	created, err := e.cli.ExecCreate(ctx, containerID, client.ExecCreateOptions{
		Cmd: cmd, AttachStdout: true, AttachStderr: true,
	})
	if err != nil {
		return -1, fmt.Errorf("exec create: %w", err)
	}
	att, err := e.cli.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return -1, fmt.Errorf("exec attach: %w", err)
	}
	if out == nil {
		out = io.Discard
	}
	// Close the hijacked conn on cancel so StdCopy returns.
	stop := context.AfterFunc(ctx, att.Close)
	_, copyErr := stdcopy.StdCopy(out, out, att.Reader)
	stop()
	att.Close()
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	if copyErr != nil {
		return -1, fmt.Errorf("exec output: %w", copyErr)
	}
	// The exec may report Running briefly after the stream closes.
	for i := 0; i < 50; i++ {
		ins, err := e.cli.ExecInspect(ctx, created.ID, client.ExecInspectOptions{})
		if err != nil {
			return -1, fmt.Errorf("exec inspect: %w", err)
		}
		if !ins.Running {
			return ins.ExitCode, nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return -1, errors.New("exec did not finish")
}

// Addr returns host:port for a container port: the published loopback port
// when one exists (required on rootless engines), else the container IP.
func (e *Engine) Addr(ctx context.Context, containerID string, port int) (string, error) {
	res, err := e.cli.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		return "", fmt.Errorf("inspect %s: %w", containerID, err)
	}
	ns := res.Container.NetworkSettings
	if ns == nil {
		return "", fmt.Errorf("container %s has no network settings", containerID)
	}
	key := network.MustParsePort(strconv.Itoa(port) + "/tcp")
	for _, b := range ns.Ports[key] {
		if b.HostPort == "" {
			continue
		}
		host := "127.0.0.1"
		if b.HostIP.IsValid() && !b.HostIP.IsUnspecified() {
			host = b.HostIP.String()
		}
		return net.JoinHostPort(host, b.HostPort), nil
	}
	for _, ep := range ns.Networks {
		if ep != nil && ep.IPAddress.IsValid() {
			return net.JoinHostPort(ep.IPAddress.String(), strconv.Itoa(port)), nil
		}
	}
	return "", fmt.Errorf("container %s has no address", containerID)
}

func ignoreNotFound(err error) error {
	if err == nil || cerrdefs.IsNotFound(err) {
		return nil
	}
	return err
}

func isStorageOptErr(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "storage") || strings.Contains(s, "quota") || strings.Contains(s, "size")
}

func isUserErr(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "user") && (strings.Contains(s, "unable to find") || strings.Contains(s, "no matching entries") || strings.Contains(s, "not found"))
}
