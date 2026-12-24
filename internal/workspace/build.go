package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"webforge/internal/core"
)

// startBuild moves the workspace to building, records a builds row and
// runs the step list in the background.
func (s *Service) startBuild(ctx context.Context, ws core.Workspace, from core.State, forceImage bool) error {
	s.mu.Lock()
	busy := s.builds[ws.ID] != nil
	s.mu.Unlock()
	if busy {
		return fmt.Errorf("%w: a build is already running", core.ErrIllegalTransition)
	}
	if err := s.cfg.Store.SetState(ctx, ws.ID, from, core.StateBuilding); err != nil {
		return err
	}
	b, err := s.cfg.Store.CreateBuild(ctx, core.Build{
		WorkspaceID: ws.ID, Status: "running", Step: core.BuildSteps[0], StartedAt: time.Now(),
	})
	if err != nil {
		s.fail(ctx, ws.ID, core.StateBuilding, "build", err)
		return err
	}
	if bg, ok := s.cfg.Log.(Beginner); ok {
		if ref, err := bg.Begin(ws.ID, b.ID); err == nil && ref != "" {
			b.LogRef = ref
			_ = s.cfg.Store.UpdateBuild(ctx, b)
		}
	}

	bctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	rb := &runningBuild{cancel: cancel, done: make(chan struct{})}
	s.mu.Lock()
	s.builds[ws.ID] = rb
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(rb.done)
		err := s.build(bctx, ws, &b, forceImage)
		canceled := err != nil && bctx.Err() != nil
		cancel()
		s.mu.Lock()
		delete(s.builds, ws.ID)
		s.mu.Unlock()
		s.finishBuild(context.WithoutCancel(ctx), ws.ID, b, err, canceled)
	}()
	return nil
}

// finishBuild records the outcome on the builds row, the state and the log.
func (s *Service) finishBuild(ctx context.Context, id int64, b core.Build, err error, canceled bool) {
	now := time.Now()
	b.FinishedAt = &now
	switch {
	case err == nil:
		b.Status = "succeeded"
	case canceled:
		b.Status = "canceled"
		err = errors.New("build canceled")
	default:
		b.Status = "failed"
	}
	_ = s.cfg.Store.UpdateBuild(ctx, b)

	if err == nil {
		err = s.cfg.Store.SetState(ctx, id, core.StateBuilding, core.StateRunning)
		if err == nil {
			s.event(ctx, id, nil, "running", "")
		}
	}
	if err != nil {
		// A delete may already own the state; then SetState fails and that's fine.
		s.fail(ctx, id, core.StateBuilding, "build", err)
	}
	s.cfg.Log.Done(id, err)
}

// build runs core.BuildSteps in order. Each step is reported to the build
// log and the builds row before it runs.
func (s *Service) build(ctx context.Context, ws core.Workspace, b *core.Build, forceImage bool) error {
	log, scrub := s.logger(ws.ID)
	step := func(name string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		s.cfg.Log.Step(ws.ID, name)
		b.Step = name
		_ = s.cfg.Store.UpdateBuild(ctx, *b)
		return nil
	}

	// A rebuild replaces the old container.
	if ws.ContainerID != "" {
		if err := s.removeContainer(ctx, ws); err != nil {
			return err
		}
	}

	// clone
	if err := step("clone"); err != nil {
		return err
	}
	conn, host, err := s.connection(ctx, ws.OwnerID, ws.ProviderID)
	if err != nil {
		return err
	}
	token, err := host.CloneToken(ctx, conn, ws.RepoFullName)
	if err != nil {
		return fmt.Errorf("clone token: %w", err)
	}
	scrub(token)
	sha, err := s.clone(ctx, ws, host.Kind(), token, log)
	if err != nil {
		return err
	}
	if err := s.setContainer(ctx, ws.ID, "", sha); err != nil {
		return err
	}

	// resolve config
	if err := step("resolve config"); err != nil {
		return err
	}
	res, dcPath, err := s.resolve(ctx, ws.OwnerID, ws.ProviderID, ws.RepoFullName, ws.Branch, ws.MachineSize)
	if err != nil {
		return err
	}
	if dcPath == "" {
		log("no devcontainer.json, using the platform defaults")
	} else {
		log("using " + dcPath)
	}
	for _, n := range res.Notes {
		log("note: " + n)
	}
	cfg := storedConfig{Resolved: res}
	if err := s.saveConfig(ctx, ws.ID, cfg, dcPath); err != nil {
		return err
	}
	if err := s.forwardPorts(ctx, ws.ID, res.ForwardPorts); err != nil {
		return err
	}

	// build image + install features (one runner call; features install during the build)
	if err := step("build image"); err != nil {
		return err
	}
	image, err := s.builtImage(ctx, ws, res, forceImage, log)
	if err != nil {
		return fmt.Errorf("build image: %w", err)
	}
	cfg.BuiltImage = image
	if err := s.saveConfig(ctx, ws.ID, cfg, dcPath); err != nil {
		return err
	}
	if err := step("install features"); err != nil {
		return err
	}
	for _, f := range res.Fields {
		if strings.HasPrefix(f.Path, "features") {
			log("feature: " + f.Value)
		}
	}

	// inject IDE + agent: the runtime dir is mounted when the container starts
	if err := step("inject IDE + agent"); err != nil {
		return err
	}
	cid, err := s.up(ctx, ws, cfg, log)
	if err != nil {
		return err
	}

	// lifecycle commands
	for _, hook := range []struct{ name, cmd string }{
		{"onCreateCommand", res.OnCreateCommand},
		{"postCreateCommand", res.PostCreateCommand},
	} {
		if err := step(hook.name); err != nil {
			return err
		}
		if err := s.runHook(ctx, ws, cid, hook.name, hook.cmd, log); err != nil {
			return err
		}
	}

	if err := step("apply dotfiles"); err != nil {
		return err
	}
	s.dotfiles(ctx, ws, cid, log)

	if err := step("ready"); err != nil {
		return err
	}
	s.postStart(ctx, ws, cfg, cid, log)
	log("workspace is ready")
	return nil
}

// builtImage returns the image to run the workspace from. The image is a pure
// function of the resolved config (the repo lives on the volume, not in the
// image), so identical configs share one content-addressed prebuild tag:
// first build wins, every later workspace reuses it. singleflight collapses
// concurrent misses on the same key into one CLI build.
func (s *Service) builtImage(ctx context.Context, ws core.Workspace, res Resolved, force bool, log func(string)) (string, error) {
	key := prebuildKey(res)
	// builtByThisCall reports whether this caller ran the CLI build; the
	// singleflight waiters reuse the image without running it.
	builtByThisCall := false
	v, err, _ := s.prebuilds.Do(key, func() (any, error) {
		tag, exists, err := s.cfg.Runner.PrebuildTag(ctx, key)
		if err != nil {
			return "", err
		}
		// force (user rebuild) always rebuilds: it refreshes a prebuild whose
		// base image tag moved upstream.
		if exists && !force {
			return tag, nil
		}
		builtByThisCall = true
		image, err := s.cfg.Runner.Build(ctx, BuildRequest{
			WorkspaceID: ws.ID, WorkspaceName: ws.Name, Volume: ws.VolumeName,
			RepoDir: repoDir(ws), BaseImage: res.Image, DevcontainerJSON: res.DevcontainerJSON,
			PrebuildKey: key,
		}, log)
		if err != nil {
			return "", err
		}
		return image, nil
	})
	if err != nil {
		return "", err
	}
	// Every build that did not run the CLI says why the step was instant,
	// including waiters on another workspace's in-flight build.
	if !builtByThisCall {
		log("using prebuild " + key[:12])
	}
	return v.(string), nil
}

// prebuildKey hashes everything that changes the built image: the generated
// devcontainer.json (which already carries merged features and settings) and
// the base image ref. Repo content, secrets and workspace identity are not in
// the image, so they stay out of the key.
func prebuildKey(res Resolved) string {
	h := sha256.New()
	h.Write(res.DevcontainerJSON)
	h.Write([]byte{0})
	h.Write([]byte(res.Image))
	return hex.EncodeToString(h.Sum(nil))
}

// connection loads the owner's Git connection and the provider's host.
func (s *Service) connection(ctx context.Context, userID, providerID int64) (core.GitConnection, core.GitHost, error) {
	conn, err := s.cfg.Store.Connection(ctx, userID, providerID)
	if err != nil {
		return core.GitConnection{}, nil, fmt.Errorf("git connection: %w", err)
	}
	host, err := s.cfg.Hosts(ctx, providerID)
	if err != nil {
		return core.GitConnection{}, nil, fmt.Errorf("git host: %w", err)
	}
	return conn, host, nil
}

// resolve reads the repo's devcontainer.json from the Git host and merges.
func (s *Service) resolve(ctx context.Context, userID, providerID int64, repo, branch, size string) (Resolved, string, error) {
	conn, host, err := s.connection(ctx, userID, providerID)
	if err != nil {
		return Resolved{}, "", err
	}
	var dcPath string
	var dc []byte
	for _, p := range []string{".devcontainer/devcontainer.json", ".devcontainer.json"} {
		b, err := host.FileAt(ctx, conn, repo, branch, p)
		if err == nil {
			dcPath, dc = p, b
			break
		}
		if !errors.Is(err, core.ErrNotFound) {
			return Resolved{}, "", fmt.Errorf("read %s: %w", p, err)
		}
	}
	settings, err := s.cfg.Store.Settings(ctx, userID)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return Resolved{}, "", err
	}
	secrets, err := s.secrets(ctx, userID, repo)
	if err != nil {
		return Resolved{}, "", err
	}
	names := make([]string, 0, len(secrets))
	for _, sec := range secrets {
		names = append(names, sec.Name)
	}
	res, err := s.cfg.Resolver.Resolve(ctx, ResolveInput{
		RepoFullName: repo, Branch: branch, Size: size,
		DevcontainerPath: dcPath, DevcontainerJSON: dc,
		Settings: settings, SecretNames: names,
	})
	if err != nil {
		return Resolved{}, "", fmt.Errorf("resolve config: %w", err)
	}
	return res, dcPath, nil
}

// forwardPorts records devcontainer forwardPorts as private ports. Ports
// that already have a row keep the visibility the user chose.
func (s *Service) forwardPorts(ctx context.Context, id int64, ports []int) error {
	have, err := s.cfg.Store.Ports(ctx, id)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return err
	}
	for _, p := range ports {
		if slices.ContainsFunc(have, func(h core.Port) bool { return h.Port == p }) {
			continue
		}
		if err := s.cfg.Store.UpsertPort(ctx, core.Port{
			WorkspaceID: id, Port: p, Visibility: core.VisPrivate, Source: "forwardPorts",
		}); err != nil {
			return fmt.Errorf("port %d: %w", p, err)
		}
	}
	return nil
}

// secrets returns the user's secrets that apply to repo.
func (s *Service) secrets(ctx context.Context, userID int64, repo string) ([]core.Secret, error) {
	all, err := s.cfg.Store.Secrets(ctx, userID)
	if err != nil && !errors.Is(err, core.ErrNotFound) {
		return nil, err
	}
	var out []core.Secret
	for _, sec := range all {
		if sec.ScopeRepo == nil || *sec.ScopeRepo == repo {
			out = append(out, sec)
		}
	}
	return out, nil
}

// up starts the workspace container from the built image and records its ID.
func (s *Service) up(ctx context.Context, ws core.Workspace, cfg storedConfig, log func(string)) (string, error) {
	if err := s.cfg.Engine.EnsureNetwork(ctx, s.networkName(ws)); err != nil {
		return "", err
	}
	if err := s.cfg.Engine.EnsureVolume(ctx, ws.VolumeName); err != nil {
		return "", err
	}
	env := map[string]string{}
	for k, v := range cfg.Env {
		env[k] = v
	}
	secrets, err := s.secrets(ctx, ws.OwnerID, ws.RepoFullName)
	if err != nil {
		return "", err
	}
	for _, sec := range secrets {
		env[sec.Name] = sec.Value
	}
	env["WEBFORGE_WORKSPACE_ID"] = itoa(ws.ID)
	env["WEBFORGE_WORKSPACE_NAME"] = ws.Name
	env["WEBFORGE_REPO_DIR"] = repoDir(ws)

	spec := core.ContainerSpec{
		Name: s.containerName(ws), Image: cfg.BuiltImage, Env: env,
		CPUs: cfg.CPUs, MemoryMB: cfg.MemoryMB, DiskGB: cfg.DiskGB,
		Volume: ws.VolumeName, RuntimeDir: s.cfg.RuntimeDir, Network: s.networkName(ws),
		User:       s.cfg.User,
		Labels:     map[string]string{"webforge.workspace": itoa(ws.ID)},
		Privileged: cfg.Privileged,
	}
	cid, err := s.cfg.Runner.Up(ctx, spec, log)
	if err != nil {
		return "", fmt.Errorf("start container: %w", err)
	}
	if err := s.setContainer(ctx, ws.ID, cid, ""); err != nil {
		return "", err
	}
	return cid, nil
}

// clone fetches the repo (depth 1) into the volume from a throwaway git
// container. The token reaches git only through a credential helper reading
// the helper container's env; it is never written to .git/config, the image
// or the volume, and it is scrubbed from log output.
func (s *Service) clone(ctx context.Context, ws core.Workspace, kind core.ProviderKind, token string, log func(string)) (string, error) {
	if err := s.cfg.Engine.EnsureNetwork(ctx, s.networkName(ws)); err != nil {
		return "", err
	}
	if err := s.cfg.Engine.EnsureVolume(ctx, ws.VolumeName); err != nil {
		return "", err
	}
	p, err := s.cfg.Store.ProviderByID(ctx, ws.ProviderID)
	if err != nil {
		return "", fmt.Errorf("provider: %w", err)
	}
	user := "x-access-token"
	if kind == core.ProviderGitLab {
		user = "oauth2"
	}
	cid, err := s.cfg.Engine.Run(ctx, core.ContainerSpec{
		Name: s.containerName(ws) + "-clone", Image: s.cfg.CloneImage,
		Env:  map[string]string{"WF_GIT_USER": user, "WF_GIT_TOKEN": token},
		CPUs: 1, MemoryMB: 512,
		Volume: ws.VolumeName, Network: s.networkName(ws),
		Labels: map[string]string{"webforge.workspace": itoa(ws.ID), "webforge.role": "clone"},
	})
	if err != nil {
		return "", fmt.Errorf("clone container: %w", err)
	}
	defer s.cfg.Engine.Remove(context.WithoutCancel(ctx), cid)

	const script = `set -e
dir="$1"
if [ -d "$dir/.git" ]; then
  echo "repository already present, keeping the working tree"
else
  git -c credential.helper='!f() { echo "username=$WF_GIT_USER"; echo "password=$WF_GIT_TOKEN"; }; f' \
    clone --depth 1 --branch "$3" -- "$2" "$dir"
  chown -R "$4" "$dir"
fi`
	w := newLineWriter(log)
	code, err := s.cfg.Engine.Exec(ctx, cid, []string{"sh", "-c", script, "clone",
		repoDir(ws), s.cfg.CloneURL(p, ws.RepoFullName), ws.Branch, s.cfg.RepoOwner}, w)
	w.Flush()
	if err != nil {
		return "", fmt.Errorf("clone: %w", err)
	}
	if code != 0 {
		return "", fmt.Errorf("clone failed with exit code %d", code)
	}
	var out bytes.Buffer
	if code, err := s.cfg.Engine.Exec(ctx, cid, []string{"git", "-c", "safe.directory=*", "-C", repoDir(ws), "rev-parse", "HEAD"}, &out); err == nil && code == 0 {
		sha := strings.TrimSpace(out.String())
		log("checked out " + sha)
		return sha, nil
	}
	return "", nil
}

// runHook runs one devcontainer lifecycle command in the repo dir; a
// non-zero exit fails the build like the devcontainer CLI does.
func (s *Service) runHook(ctx context.Context, ws core.Workspace, cid, name, cmd string, log func(string)) error {
	if strings.TrimSpace(cmd) == "" {
		log(name + " not set")
		return nil
	}
	log("$ " + cmd)
	w := newLineWriter(log)
	code, err := s.cfg.Engine.Exec(ctx, cid, []string{"sh", "-c", `cd "$1" 2>/dev/null; eval "$2"`, name, repoDir(ws), cmd}, w)
	w.Flush()
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if code != 0 {
		return fmt.Errorf("%s exited with code %d", name, code)
	}
	return nil
}

// postStart runs postStartCommand; a failure is logged, never fatal.
func (s *Service) postStart(ctx context.Context, ws core.Workspace, cfg storedConfig, cid string, log func(string)) {
	if cfg.PostStartCommand == "" {
		return
	}
	if log == nil {
		log = func(string) {}
	}
	if err := s.runHook(ctx, ws, cid, "postStartCommand", cfg.PostStartCommand, log); err != nil {
		s.event(ctx, ws.ID, nil, "hook_failed", err.Error())
	}
}

// dotfiles clones the user's dotfiles repo and runs its install command.
// Like the devcontainer CLI, a failure is logged and the build continues.
func (s *Service) dotfiles(ctx context.Context, ws core.Workspace, cid string, log func(string)) {
	settings, err := s.cfg.Store.Settings(ctx, ws.OwnerID)
	if err != nil || settings.DotfilesRepo == "" {
		log("no dotfiles repo configured")
		return
	}
	const script = `command -v git >/dev/null 2>&1 || { echo "git not found, skipping dotfiles"; exit 0; }
[ -d "$HOME/dotfiles" ] || git clone --depth 1 -- "$1" "$HOME/dotfiles" || exit 1
cd "$HOME/dotfiles"
if [ -n "$2" ]; then eval "$2"; exit; fi
for f in install.sh install bootstrap.sh bootstrap setup.sh setup; do
  if [ -x "$f" ]; then ./"$f"; exit; fi
done
echo "no install script found"`
	log("dotfiles: " + settings.DotfilesRepo)
	w := newLineWriter(log)
	code, err := s.cfg.Engine.Exec(ctx, cid, []string{"sh", "-c", script, "dotfiles", settings.DotfilesRepo, settings.DotfilesInstall}, w)
	w.Flush()
	if err != nil || code != 0 {
		log(fmt.Sprintf("dotfiles failed (exit %d, %v); continuing", code, err))
	}
}

// logger returns a build-log line func that scrubs registered secrets.
func (s *Service) logger(id int64) (log func(string), scrub func(string)) {
	var mu sync.Mutex
	var secrets []string
	log = func(line string) {
		mu.Lock()
		for _, sec := range secrets {
			line = strings.ReplaceAll(line, sec, "***")
		}
		mu.Unlock()
		s.cfg.Log.Line(id, line)
	}
	scrub = func(secret string) {
		if secret == "" {
			return
		}
		mu.Lock()
		secrets = append(secrets, secret)
		mu.Unlock()
	}
	return log, scrub
}

// lineWriter turns exec output into one log call per line.
type lineWriter struct {
	log func(string)
	buf []byte
}

func newLineWriter(log func(string)) *lineWriter { return &lineWriter{log: log} }

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexAny(w.buf, "\r\n")
		if i < 0 {
			break
		}
		if line := string(w.buf[:i]); line != "" {
			w.log(line)
		}
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

func (w *lineWriter) Flush() {
	if len(w.buf) > 0 {
		w.log(string(w.buf))
		w.buf = nil
	}
}
