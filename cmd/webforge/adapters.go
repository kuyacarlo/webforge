package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"webforge/internal/agentapi"
	"webforge/internal/config"
	"webforge/internal/config/devcontainercli"
	"webforge/internal/core"
	"webforge/internal/engine"
	"webforge/internal/imagegc"
	"webforge/internal/proxy"
	"webforge/internal/workspace"
)

// baseSource returns the current, validated webforge.yml.
type baseSource func(ctx context.Context) (*config.Base, error)

// storeBase reads webforge.yml from admin_config on every call, so an admin
// edit applies to the next build without a restart.
func storeBase(st interface {
	AdminConfig(ctx context.Context) (string, error)
}) baseSource {
	return func(ctx context.Context) (*config.Base, error) {
		yml, err := st.AdminConfig(ctx)
		if err != nil {
			return nil, fmt.Errorf("webforge.yml: %w", err)
		}
		return config.ParseBase([]byte(yml))
	}
}

// resolverAdapter implements workspace.Resolver with config.Resolve.
type resolverAdapter struct{ base baseSource }

func (a resolverAdapter) Policy(ctx context.Context) (workspace.Policy, error) {
	b, err := a.base(ctx)
	if err != nil {
		return workspace.Policy{}, err
	}
	return workspace.Policy{Sizes: b.Machines(), MaxPerUser: b.Locked.MaxPerUser}, nil
}

func (a resolverAdapter) Resolve(ctx context.Context, in workspace.ResolveInput) (workspace.Resolved, error) {
	b, err := a.base(ctx)
	if err != nil {
		return workspace.Resolved{}, err
	}
	// Secret values never reach the resolver: names only, so the user layer
	// shows them; the lifecycle service injects the values at container start.
	secrets := map[string]string{}
	for _, n := range in.SecretNames {
		secrets[n] = ""
	}
	res, err := config.Resolve(config.Input{
		Base:             b,
		Devcontainer:     in.DevcontainerJSON,
		DevcontainerPath: in.DevcontainerPath,
		MachineSize:      in.Size,
		User: config.UserLayer{
			DotfilesRepo:    in.Settings.DotfilesRepo,
			DotfilesInstall: in.Settings.DotfilesInstall,
			Secrets:         secrets,
		},
	})
	if err != nil {
		return workspace.Resolved{}, err
	}
	gen, err := res.GeneratedDevcontainer()
	if err != nil {
		return workspace.Resolved{}, err
	}
	return toResolved(res, gen), nil
}

// toResolved maps config.Result onto the lifecycle's Resolved shape.
func toResolved(res config.Result, generated []byte) workspace.Resolved {
	m := res.Config
	env := map[string]string{}
	maps.Copy(env, m.ContainerEnv)
	maps.Copy(env, m.RemoteEnv)
	if len(env) == 0 {
		env = nil
	}
	var ports []int
	for _, p := range m.ForwardPorts {
		ports = append(ports, p.Port)
	}
	lc := m.Lifecycle
	return workspace.Resolved{
		Fields:   res.Fields,
		Image:    m.Image,
		CPUs:     res.Resources.CPUs,
		MemoryMB: res.Resources.MemoryMB,
		DiskGB:   res.Resources.DiskGB,
		Env:      env,
		// updateContentCommand runs right after onCreateCommand, as upstream.
		OnCreateCommand:   joinShell(shellString(lc.OnCreate), shellString(lc.UpdateContent)),
		PostCreateCommand: shellString(lc.PostCreate),
		PostStartCommand:  shellString(lc.PostStart),
		ForwardPorts:      ports,
		Privileged:        m.Privileged,
		DevcontainerJSON:  generated,
		Notes:             res.Notes,
	}
}

// shellString turns a lifecycle command into one `sh -c` string: a string
// runs as is, an argv is quoted word by word, and named commands run in
// parallel with any failure failing the whole hook.
func shellString(c config.Command) string {
	switch {
	case c.Shell != "":
		return c.Shell
	case len(c.Args) > 0:
		return quoteArgv(c.Args)
	case len(c.Named) == 0:
		return ""
	}
	var b strings.Builder
	b.WriteString("wf_pids=''\n")
	for _, n := range c.Named {
		cmd := n.Shell
		if cmd == "" {
			cmd = quoteArgv(n.Args)
		}
		fmt.Fprintf(&b, "(\n%s\n) &\nwf_pids=\"$wf_pids $!\"\n", cmd)
	}
	b.WriteString("wf_rc=0\nfor wf_p in $wf_pids; do wait \"$wf_p\" || wf_rc=1; done\n[ \"$wf_rc\" -eq 0 ]")
	return b.String()
}

// joinShell runs b after a, only when a succeeds.
func joinShell(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return "{\n" + a + "\n} && {\n" + b + "\n}"
}

// quoteArgv single-quotes every word that is not plainly safe.
func quoteArgv(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsFunc(a, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:,+@%", r))
		}) {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		out[i] = a
	}
	return strings.Join(out, " ")
}

// defaultPrefix names every engine object (containers, volumes, networks,
// built images) unless WEBFORGE_ENGINE_PREFIX says otherwise.
const defaultPrefix = "webforge-"

var prefixRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*-$`)

// enginePrefix validates WEBFORGE_ENGINE_PREFIX: lowercase, ends with "-".
func enginePrefix(v string) (string, error) {
	if v == "" {
		return defaultPrefix, nil
	}
	if !prefixRE.MatchString(v) {
		return "", fmt.Errorf("WEBFORGE_ENGINE_PREFIX must be lowercase letters, digits, '.', '_' or '-' and end with '-'")
	}
	return v, nil
}

// imageGC adapts *engine.Engine to imagegc.Engine.
type imageGC struct{ eng *engine.Engine }

func (a imageGC) ListImages(ctx context.Context) ([]imagegc.Image, error) {
	infos, err := a.eng.Images(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]imagegc.Image, len(infos))
	for i, in := range infos {
		out[i] = imagegc.Image{ID: in.ID, Tags: in.Tags, Created: in.Created}
	}
	return out, nil
}

func (a imageGC) RemoveImage(ctx context.Context, ref string) error {
	return a.eng.RemoveImage(ctx, ref)
}

// cliBuilder is the slice of devcontainercli.Runner the build needs.
type cliBuilder interface {
	Build(ctx context.Context, o devcontainercli.BuildOpts, out io.Writer) error
}

// runnerAdapter implements workspace.DevcontainerRunner: the image (with
// features) is built by @devcontainers/cli from the generated config, and the
// workspace container is started by the engine with the agent and IDE tokens.
type runnerAdapter struct {
	cli cliBuilder
	// run starts the container with these container ports published on
	// loopback (rootless engines keep container IPs unreachable).
	run   func(ctx context.Context, spec core.ContainerSpec, publish []int) (string, error)
	ports func(ctx context.Context, workspaceID int64) ([]core.Port, error)
	// imageExists reports whether the engine has an image ref (nil = unknown,
	// every prebuild is treated as missing and rebuilt).
	imageExists func(ctx context.Context, ref string) (bool, error)
	tmpDir      string // parent of the per-build temp folders ("" = os.TempDir)
	prefix      string // engine object prefix ("" = webforge-)
	key         []byte // WEBFORGE_SECRET_KEY
	apiURL      string // agent heartbeat base URL, reachable from the container
}

// prebuildTag is the shared, content-addressed image ref for a prebuild key.
func (r runnerAdapter) prebuildTag(key string) string {
	prefix := r.prefix
	if prefix == "" {
		prefix = defaultPrefix
	}
	if len(key) > 24 {
		key = key[:24]
	}
	return fmt.Sprintf("localhost/%sprebuild-%s:latest", prefix, key)
}

// PrebuildTag implements workspace.DevcontainerRunner.
func (r runnerAdapter) PrebuildTag(ctx context.Context, key string) (string, bool, error) {
	tag := r.prebuildTag(key)
	if r.imageExists == nil {
		return tag, false, nil
	}
	exists, err := r.imageExists(ctx, tag)
	return tag, exists, err
}

func (r runnerAdapter) Build(ctx context.Context, req workspace.BuildRequest, log func(string)) (string, error) {
	if len(req.DevcontainerJSON) == 0 {
		return "", errors.New("no generated devcontainer.json")
	}
	if r.cli == nil {
		return "", errors.New("@devcontainers/cli not available (install it or pnpm)")
	}
	// The CLI only needs a folder holding the generated config; the repo
	// stays on the workspace volume.
	dir, err := os.MkdirTemp(r.tmpDir, "build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	cfgDir := filepath.Join(dir, ".devcontainer")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		return "", err
	}
	cfgPath := filepath.Join(cfgDir, "devcontainer.json")
	if err := os.WriteFile(cfgPath, req.DevcontainerJSON, 0o600); err != nil {
		return "", err
	}
	image := ""
	if req.PrebuildKey != "" {
		image = r.prebuildTag(req.PrebuildKey)
	} else {
		prefix := r.prefix
		if prefix == "" {
			prefix = defaultPrefix
		}
		image = fmt.Sprintf("localhost/%sws-%d:latest", prefix, req.WorkspaceID)
	}
	w := &lineWriter{log: log}
	err = r.cli.Build(ctx, devcontainercli.BuildOpts{WorkspaceFolder: dir, ConfigPath: cfgPath, ImageName: image}, w)
	w.flush()
	if err != nil {
		return "", err
	}
	return image, nil
}

func (r runnerAdapter) Up(ctx context.Context, spec core.ContainerSpec, log func(string)) (string, error) {
	id, err := strconv.ParseInt(spec.Env["WEBFORGE_WORKSPACE_ID"], 10, 64)
	if err != nil || id <= 0 {
		return "", errors.New("container spec has no WEBFORGE_WORKSPACE_ID")
	}
	env := maps.Clone(spec.Env)
	env["WEBFORGE_AGENT_TOKEN"] = agentapi.NewTokens(r.key).TokenFor(id)
	env["WEBFORGE_IDE_TOKEN"] = proxy.IDEToken(r.key, id)
	if r.apiURL != "" {
		env["WEBFORGE_API_URL"] = r.apiURL
	}
	spec.Env = env
	// Publish the IDE and every recorded port (forwardPorts, and ports the
	// agent found before a restart).
	publish := []int{proxy.IDEPort}
	if r.ports != nil {
		ports, err := r.ports(ctx, id)
		if err != nil && !errors.Is(err, core.ErrNotFound) {
			return "", err
		}
		for _, p := range ports {
			if !slices.Contains(publish, p.Port) {
				publish = append(publish, p.Port)
			}
		}
	}
	log("starting container " + spec.Name)
	return r.run(ctx, spec, publish)
}

// lineWriter turns CLI output into one log call per line.
type lineWriter struct {
	log func(string)
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			return len(p), nil
		}
		if line := strings.TrimRight(string(w.buf[:i]), "\r"); line != "" {
			w.log(line)
		}
		w.buf = w.buf[i+1:]
	}
}

func (w *lineWriter) flush() {
	if len(w.buf) > 0 {
		w.log(string(w.buf))
		w.buf = nil
	}
}
