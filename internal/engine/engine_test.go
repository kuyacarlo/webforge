package engine

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"webforge/internal/core"
)

const testImage = "docker.io/library/alpine:latest"

// newTestEngine connects to DOCKER_HOST or the rootless Podman socket and
// skips when neither is reachable.
func newTestEngine(t *testing.T, opts Options) *Engine {
	t.Helper()
	if os.Getenv("DOCKER_HOST") == "" {
		sock := "/run/user/" + strconv.Itoa(os.Getuid()) + "/podman/podman.sock"
		if _, err := os.Stat(sock); err != nil {
			t.Skip("no DOCKER_HOST and no rootless Podman socket")
		}
		opts.Host = "unix://" + sock
	}
	e, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.Ping(ctx); err != nil {
		t.Skipf("engine unreachable: %v", err)
	}
	t.Cleanup(func() { e.Close() })
	return e
}

func TestHostStatsAndName(t *testing.T) {
	e := newTestEngine(t, Options{})
	ctx := context.Background()
	st, err := e.HostStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.CPUs <= 0 || st.MemTotalMB <= 0 || st.MemUsedMB <= 0 || st.DiskTotalGB <= 0 {
		t.Fatalf("implausible stats: %+v", st)
	}
	if st.EngineName != "podman" && st.EngineName != "docker" {
		t.Fatalf("engine name %q", st.EngineName)
	}
	if st.EngineVersion == "" {
		t.Fatal("no engine version")
	}
	t.Logf("stats: %+v", st)
}

func TestRunExecAndCleanup(t *testing.T) {
	e := newTestEngine(t, Options{PublishPorts: []int{8080}})
	ctx := context.Background()
	const prefix = "wftest-engine-run"
	netName, volName := prefix+"-net", prefix+"-vol"

	runtimeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(runtimeDir, "marker"), []byte("hello-runtime"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		ctx := context.Background()
		_ = e.Remove(ctx, prefix)
		_ = e.RemoveVolume(ctx, volName)
		_ = e.RemoveNetwork(ctx, netName)
	})

	// Ensure* must be idempotent.
	for i := 0; i < 2; i++ {
		if err := e.EnsureNetwork(ctx, netName); err != nil {
			t.Fatal(err)
		}
		if err := e.EnsureVolume(ctx, volName); err != nil {
			t.Fatal(err)
		}
	}

	spec := core.ContainerSpec{
		Name: prefix, Image: testImage,
		Env:  map[string]string{"WF_TEST": "yes"},
		CPUs: 1, MemoryMB: 256, DiskGB: 1,
		Volume: volName, RuntimeDir: runtimeDir, Network: netName,
		User:   "dev", // alpine has no dev user: engine falls back
		Labels: map[string]string{"webforge.workspace": "42"},
	}
	id, err := e.Run(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}

	// Hardening and limits as seen by the engine.
	ins, err := e.cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	c := ins.Container
	if c.Config.Labels["webforge.workspace"] != "42" || c.Config.Labels[ManagedLabel] != "true" {
		t.Errorf("labels = %v", c.Config.Labels)
	}
	t.Logf("user=%q storageOpt=%v capDrop=%v", c.Config.User, c.HostConfig.StorageOpt, c.HostConfig.CapDrop)
	if c.HostConfig.Privileged {
		t.Error("container is privileged")
	}
	if c.HostConfig.Memory != 256<<20 {
		t.Errorf("memory = %d", c.HostConfig.Memory)
	}
	if c.HostConfig.NanoCPUs != 1e9 {
		t.Errorf("nanocpus = %d", c.HostConfig.NanoCPUs)
	}

	exec := func(cmd ...string) (string, int) {
		t.Helper()
		var out bytes.Buffer
		code, err := e.Exec(ctx, id, cmd, &out)
		if err != nil {
			t.Fatalf("exec %v: %v", cmd, err)
		}
		return out.String(), code
	}

	if out, code := exec("cat", RuntimeMount+"/marker"); code != 0 || out != "hello-runtime" {
		t.Errorf("runtime dir: %q code %d", out, code)
	}
	if _, code := exec("touch", RuntimeMount+"/nope"); code == 0 {
		t.Error("runtime dir is writable")
	}
	if out, _ := exec("sh", "-c", "echo $WF_TEST; echo err >&2"); out != "yes\nerr\n" {
		t.Errorf("env/stderr = %q", out)
	}
	if _, code := exec("sh", "-c", "exit 3"); code != 3 {
		t.Errorf("exit code = %d", code)
	}
	if _, code := exec("sh", "-c", "echo keep > "+WorkspaceMount+"/file"); code != 0 {
		t.Fatal("cannot write workspace volume")
	}

	// Published port gives a loopback address on rootless engines.
	addr, err := e.Addr(ctx, id, 8080)
	if err != nil {
		t.Fatal(err)
	}
	if host, _, _ := net.SplitHostPort(addr); host == "" {
		t.Errorf("addr = %q", addr)
	}

	// Volume survives container removal.
	if err := e.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := e.Remove(ctx, id); err != nil {
		t.Fatal(err)
	}
	id2, err := e.Run(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code, err := e.Exec(ctx, id2, []string{"cat", WorkspaceMount + "/file"}, &out); err != nil || code != 0 || out.String() != "keep\n" {
		t.Errorf("volume lost: %q %d %v", out.String(), code, err)
	}

	// Removal is idempotent for every object.
	for i := 0; i < 2; i++ {
		if err := e.Remove(ctx, id2); err != nil {
			t.Fatal(err)
		}
		if err := e.RemoveVolume(ctx, volName); err != nil {
			t.Fatal(err)
		}
		if err := e.RemoveNetwork(ctx, netName); err != nil {
			t.Fatal(err)
		}
	}
}

func TestImagesAndRemoveImage(t *testing.T) {
	e := newTestEngine(t, Options{})
	ctx := context.Background()
	const tag = "localhost/wftest-gc-image:latest"

	// Tag the test image, then find it in the list.
	if _, err := e.cli.ImageTag(ctx, client.ImageTagOptions{Source: testImage, Target: tag}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.RemoveImage(context.Background(), tag) })

	images, err := e.Images(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, img := range images {
		for _, tg := range img.Tags {
			if tg == tag {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("tagged image %s not in Images()", tag)
	}

	// Untag it: the image may still exist under alpine:latest, but the tag
	// must be gone from the listing.
	if err := e.RemoveImage(ctx, tag); err != nil {
		t.Fatal(err)
	}
	images, err = e.Images(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, img := range images {
		for _, tg := range img.Tags {
			if tg == tag {
				t.Fatalf("tag %s survived RemoveImage", tag)
			}
		}
	}
}

func TestReadMeminfoAndCPU(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "meminfo"), []byte("MemTotal:       2048 kB\nMemFree: 1 kB\nMemAvailable:   1024 kB\n"), 0o644)
	total, avail, err := readMeminfo(filepath.Join(dir, "meminfo"))
	if err != nil || total != 2048 || avail != 1024 {
		t.Fatalf("meminfo = %d %d %v", total, avail, err)
	}
	os.WriteFile(filepath.Join(dir, "stat"), []byte("cpu  10 0 10 70 10 0 0 0 0 0\ncpu0 1 1 1 1\n"), 0o644)
	idle, all, err := readCPU(filepath.Join(dir, "stat"))
	if err != nil || idle != 80 || all != 100 {
		t.Fatalf("cpu = %d %d %v", idle, all, err)
	}
}
