// Package workspace implements core.Lifecycle: create, build, start, stop,
// rebuild, cancel and delete workspaces on a core.Engine, with every state
// change going through Store.SetState and the legal transition table.
package workspace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"webforge/internal/core"

	"golang.org/x/sync/singleflight"
)

var (
	// ErrInvalid marks a malformed request (unknown size, missing repo).
	ErrInvalid = errors.New("invalid request")
	// ErrUnavailable marks a request the host cannot serve right now.
	ErrUnavailable = errors.New("unavailable")
)

// Beginner is implemented by build logs that persist one file per build
// (internal/buildlog). Begin returns the build's log_ref.
type Beginner interface {
	Begin(workspaceID, buildID int64) (logRef string, err error)
}

// Config wires a Service. Store, Engine, Log, Hosts, Resolver and Runner are
// required; the rest have defaults.
type Config struct {
	Store    core.Store
	Engine   core.Engine
	Log      core.BuildLog
	Hosts    func(ctx context.Context, providerID int64) (core.GitHost, error)
	Resolver Resolver
	Runner   DevcontainerRunner

	RuntimeDir string // WEBFORGE_RUNTIME_DIR, mounted read-only at /opt/webforge
	Prefix     string // engine object prefix, default "webforge-"
	CloneImage string // image with git for the clone step
	User       string // in-container user, default "dev"
	RepoOwner  string // uid:gid owning the cloned tree, default "1000:1000"
	// CloneURL builds the HTTPS clone URL; default BaseURL/owner/name.git.
	CloneURL func(p core.GitProvider, fullName string) string
}

// Service implements core.Lifecycle.
type Service struct {
	cfg Config

	mu        sync.Mutex
	builds    map[int64]*runningBuild
	wg        sync.WaitGroup
	prebuilds singleflight.Group
}

type runningBuild struct {
	cancel context.CancelFunc
	done   chan struct{}
}

var _ core.Lifecycle = (*Service)(nil)

// New fills defaults and returns a Service.
func New(cfg Config) *Service {
	if cfg.Prefix == "" {
		cfg.Prefix = "webforge-"
	}
	if cfg.CloneImage == "" {
		cfg.CloneImage = "docker.io/alpine/git:latest"
	}
	if cfg.User == "" {
		cfg.User = "dev"
	}
	if cfg.RepoOwner == "" {
		cfg.RepoOwner = "1000:1000"
	}
	if cfg.CloneURL == nil {
		cfg.CloneURL = func(p core.GitProvider, fullName string) string {
			return strings.TrimSuffix(p.BaseURL, "/") + "/" + fullName + ".git"
		}
	}
	return &Service{cfg: cfg, builds: map[int64]*runningBuild{}}
}

// Wait blocks until every async build has finished (tests, shutdown).
func (s *Service) Wait() { s.wg.Wait() }

// Machines lists the locked sizes, disabling those that exceed free memory.
func (s *Service) Machines(ctx context.Context) ([]core.MachineOption, error) {
	pol, err := s.cfg.Resolver.Policy(ctx)
	if err != nil {
		return nil, err
	}
	st, err := s.cfg.Engine.HostStats(ctx)
	if err != nil {
		return nil, fmt.Errorf("host stats: %w", err)
	}
	free := st.MemTotalMB - st.MemUsedMB
	out := make([]core.MachineOption, len(pol.Sizes))
	for i, m := range pol.Sizes {
		m.Disabled = ""
		if m.MemoryMB > free {
			m.Disabled = "Not enough free memory"
		}
		out[i] = m
	}
	return out, nil
}

// Resolve previews the merged config for the New workspace panel.
func (s *Service) Resolve(ctx context.Context, user core.User, req core.CreateRequest) ([]core.ResolvedField, error) {
	if err := validate(req); err != nil {
		return nil, err
	}
	res, _, err := s.resolve(ctx, user.ID, req.ProviderID, req.RepoFullName, req.Branch, req.MachineSize)
	if err != nil {
		return nil, err
	}
	return res.Fields, nil
}

// Create validates quota and size, stores the row and starts the build.
func (s *Service) Create(ctx context.Context, user core.User, req core.CreateRequest) (core.Workspace, error) {
	if err := validate(req); err != nil {
		return core.Workspace{}, err
	}
	pol, err := s.cfg.Resolver.Policy(ctx)
	if err != nil {
		return core.Workspace{}, err
	}
	if pol.MaxPerUser > 0 {
		mine, err := s.cfg.Store.Workspaces(ctx, user.ID)
		if err != nil {
			return core.Workspace{}, err
		}
		n := 0
		for _, w := range mine {
			if w.State != core.StateDeleted {
				n++
			}
		}
		if n >= pol.MaxPerUser {
			return core.Workspace{}, fmt.Errorf("%w: %d of %d workspaces in use", core.ErrQuota, n, pol.MaxPerUser)
		}
	}
	machines, err := s.Machines(ctx)
	if err != nil {
		return core.Workspace{}, err
	}
	var size *core.MachineOption
	for i := range machines {
		if machines[i].Key == req.MachineSize {
			size = &machines[i]
		}
	}
	if size == nil {
		return core.Workspace{}, fmt.Errorf("%w: unknown machine size %q", ErrInvalid, req.MachineSize)
	}
	if size.Disabled != "" {
		return core.Workspace{}, fmt.Errorf("%w: %s", ErrUnavailable, size.Disabled)
	}

	name := newName(req.RepoFullName)
	ws, err := s.cfg.Store.CreateWorkspace(ctx, core.Workspace{
		Name: name, OwnerID: user.ID, ProviderID: req.ProviderID,
		RepoFullName: req.RepoFullName, Branch: req.Branch, MachineSize: req.MachineSize,
		State: core.StatePending, VolumeName: s.cfg.Prefix + name,
	})
	if err != nil {
		return core.Workspace{}, err
	}
	s.event(ctx, ws.ID, &user.ID, "created", req.RepoFullName+"@"+req.Branch)
	if err := s.startBuild(ctx, ws, core.StatePending, false); err != nil {
		return core.Workspace{}, err
	}
	ws.State = core.StateBuilding
	return ws, nil
}

// Start reruns the container from the last build; the volume is reused.
func (s *Service) Start(ctx context.Context, user core.User, id int64) error {
	ws, err := s.owned(ctx, user, id)
	if err != nil {
		return err
	}
	if !core.CanTransition(ws.State, core.StateStarting) {
		return fmt.Errorf("%w: %s -> %s", core.ErrIllegalTransition, ws.State, core.StateStarting)
	}
	cfg, err := s.savedConfig(ctx, ws.ID)
	if err != nil || cfg.BuiltImage == "" {
		return fmt.Errorf("%w: no finished build to start from, rebuild instead", core.ErrIllegalTransition)
	}
	if err := s.cfg.Store.SetState(ctx, ws.ID, ws.State, core.StateStarting); err != nil {
		return err
	}
	s.event(ctx, ws.ID, &user.ID, "starting", "")

	cid, err := s.up(ctx, ws, cfg, func(string) {})
	if err == nil {
		s.postStart(ctx, ws, cfg, cid, nil)
		err = s.cfg.Store.SetState(ctx, ws.ID, core.StateStarting, core.StateRunning)
	}
	if err != nil {
		s.fail(ctx, ws.ID, core.StateStarting, "start", err)
		return err
	}
	s.event(ctx, ws.ID, &user.ID, "running", "")
	return nil
}

// Stop removes the container and keeps the volume.
func (s *Service) Stop(ctx context.Context, user core.User, id int64) error {
	ws, err := s.owned(ctx, user, id)
	if err != nil {
		return err
	}
	return s.stop(ctx, ws, &user.ID, "stopped", "")
}

// StopIdle is the idle reaper hook used by the agent lane: it stops a
// running workspace without an ownership check and records why.
func (s *Service) StopIdle(ctx context.Context, id int64, reason string) error {
	ws, err := s.cfg.Store.Workspace(ctx, id)
	if err != nil {
		return err
	}
	return s.stop(ctx, ws, nil, "idle_stop", reason)
}

func (s *Service) stop(ctx context.Context, ws core.Workspace, actor *int64, kind, msg string) error {
	if err := s.cfg.Store.SetState(ctx, ws.ID, ws.State, core.StateStopping); err != nil {
		return err
	}
	err := s.removeContainer(ctx, ws)
	if err == nil {
		err = s.cfg.Store.SetState(ctx, ws.ID, core.StateStopping, core.StateStopped)
	}
	if err != nil {
		s.fail(ctx, ws.ID, core.StateStopping, "stop", err)
		return err
	}
	s.event(ctx, ws.ID, actor, kind, msg)
	return nil
}

// Rebuild runs the full step list again; the working tree on the volume is kept.
func (s *Service) Rebuild(ctx context.Context, user core.User, id int64) error {
	ws, err := s.owned(ctx, user, id)
	if err != nil {
		return err
	}
	s.event(ctx, ws.ID, &user.ID, "rebuild", "")
	return s.startBuild(ctx, ws, ws.State, true)
}

// CancelBuild stops a running build; the workspace ends up failed.
func (s *Service) CancelBuild(ctx context.Context, user core.User, id int64) error {
	ws, err := s.owned(ctx, user, id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	rb := s.builds[ws.ID]
	s.mu.Unlock()
	if rb == nil {
		return fmt.Errorf("%w: no build running", core.ErrIllegalTransition)
	}
	s.event(ctx, ws.ID, &user.ID, "build_canceled", "")
	rb.cancel()
	return nil
}

// Delete removes container, volume, network and the workspace rows.
func (s *Service) Delete(ctx context.Context, user core.User, id int64) error {
	ws, err := s.owned(ctx, user, id)
	if err != nil {
		return err
	}
	if err := s.cfg.Store.SetState(ctx, ws.ID, ws.State, core.StateDeleting); err != nil {
		return err
	}
	// A running build must exit before we tear down what it creates.
	s.mu.Lock()
	rb := s.builds[ws.ID]
	s.mu.Unlock()
	if rb != nil {
		rb.cancel()
		<-rb.done
	}

	err = s.removeContainer(ctx, ws)
	if err == nil {
		err = s.cfg.Engine.RemoveVolume(ctx, ws.VolumeName)
	}
	if err == nil {
		err = s.cfg.Engine.RemoveNetwork(ctx, s.networkName(ws))
	}
	if err == nil {
		err = s.cfg.Store.SetState(ctx, ws.ID, core.StateDeleting, core.StateDeleted)
	}
	if err == nil {
		err = s.cfg.Store.DeleteWorkspace(ctx, ws.ID)
	}
	if err != nil {
		s.fail(ctx, ws.ID, core.StateDeleting, "delete", err)
		return err
	}
	return nil
}

// owned loads a workspace and enforces owner-or-admin.
func (s *Service) owned(ctx context.Context, user core.User, id int64) (core.Workspace, error) {
	ws, err := s.cfg.Store.Workspace(ctx, id)
	if err != nil {
		return core.Workspace{}, err
	}
	if ws.OwnerID != user.ID && !user.IsAdmin {
		return core.Workspace{}, core.ErrForbidden
	}
	return ws, nil
}

// removeContainer removes the workspace container by ID and by name.
func (s *Service) removeContainer(ctx context.Context, ws core.Workspace) error {
	if ws.ContainerID != "" {
		_ = s.cfg.Engine.Stop(ctx, ws.ContainerID)
		if err := s.cfg.Engine.Remove(ctx, ws.ContainerID); err != nil {
			return err
		}
	}
	if err := s.cfg.Engine.Remove(ctx, s.containerName(ws)); err != nil {
		return err
	}
	return s.setContainer(ctx, ws.ID, "", "")
}

// setContainer records the container ID (and commit SHA when non-empty)
// without touching the state column's value.
func (s *Service) setContainer(ctx context.Context, id int64, containerID, sha string) error {
	cur, err := s.cfg.Store.Workspace(ctx, id)
	if err != nil {
		return err
	}
	cur.ContainerID = containerID
	if sha != "" {
		cur.CommitSHA = sha
	}
	return s.cfg.Store.UpdateWorkspace(ctx, cur)
}

// fail moves the workspace to failed and records the error as an event.
func (s *Service) fail(ctx context.Context, id int64, from core.State, op string, cause error) {
	ctx = context.WithoutCancel(ctx)
	_ = s.cfg.Store.SetState(ctx, id, from, core.StateFailed)
	s.event(ctx, id, nil, "error", op+": "+cause.Error())
}

func (s *Service) event(ctx context.Context, id int64, actor *int64, kind, msg string) {
	_ = s.cfg.Store.AddEvent(context.WithoutCancel(ctx), core.Event{
		WorkspaceID: id, ActorID: actor, Kind: kind, Message: msg, CreatedAt: time.Now(),
	})
}

func (s *Service) containerName(ws core.Workspace) string { return s.cfg.Prefix + ws.Name }
func (s *Service) networkName(ws core.Workspace) string   { return s.cfg.Prefix + ws.Name }

// repoDir is the clone target inside the volume, devcontainer style.
func repoDir(ws core.Workspace) string { return "/workspaces/" + path.Base(ws.RepoFullName) }

// storedConfig is workspace_configs.resolved_json: the resolver output plus
// the image the runner built, so Start skips the build.
type storedConfig struct {
	Resolved
	BuiltImage string `json:"built_image,omitempty"`
}

func (s *Service) savedConfig(ctx context.Context, id int64) (storedConfig, error) {
	raw, _, _, err := s.cfg.Store.Config(ctx, id)
	if err != nil {
		return storedConfig{}, err
	}
	var c storedConfig
	err = json.Unmarshal(raw, &c)
	return c, err
}

func (s *Service) saveConfig(ctx context.Context, id int64, c storedConfig, dcPath string) error {
	resolved, err := json.Marshal(c)
	if err != nil {
		return err
	}
	sources, err := json.Marshal(c.Fields)
	if err != nil {
		return err
	}
	return s.cfg.Store.SaveConfig(ctx, id, resolved, sources, dcPath)
}

func validate(req core.CreateRequest) error {
	switch {
	case req.ProviderID <= 0:
		return fmt.Errorf("%w: provider is required", ErrInvalid)
	case !repoRe.MatchString(req.RepoFullName) || slices.Contains(strings.Split(req.RepoFullName, "/"), ".."):
		return fmt.Errorf("%w: repo must be owner/name", ErrInvalid)
	case req.Branch == "" || strings.HasPrefix(req.Branch, "-") || strings.ContainsAny(req.Branch, " \t\n\\"):
		return fmt.Errorf("%w: invalid branch", ErrInvalid)
	case req.MachineSize == "":
		return fmt.Errorf("%w: machine size is required", ErrInvalid)
	}
	return nil
}

// repoRe allows nested groups (GitLab) but no traversal or option-like parts.
var repoRe = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_.-]*(/[A-Za-z0-9_.][A-Za-z0-9_.-]*)+$`)

var nonLabel = regexp.MustCompile(`[^a-z0-9-]+`)

// newName builds a DNS label from the repo name plus a random suffix.
func newName(fullName string) string {
	base := nonLabel.ReplaceAllString(strings.ToLower(path.Base(fullName)), "-")
	base = strings.Trim(base, "-")
	if len(base) > 40 {
		base = strings.Trim(base[:40], "-")
	}
	if base == "" {
		base = "ws"
	}
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return base + "-" + hex.EncodeToString(b)
}

func itoa(i int64) string { return strconv.FormatInt(i, 10) }
