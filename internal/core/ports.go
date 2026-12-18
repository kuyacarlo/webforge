package core

import (
	"context"
	"io"
)

// Store is the persistence contract. internal/store implements it on Postgres;
// internal/store/memstore implements it in memory for UI dev and unit tests.
type Store interface {
	// Users and auth
	UserByID(ctx context.Context, id int64) (User, error)
	UpsertUserFromProvider(ctx context.Context, providerID int64, login, displayName, email, avatar string) (User, error) // first user ever becomes admin
	Providers(ctx context.Context) ([]GitProvider, error)
	ProviderByID(ctx context.Context, id int64) (GitProvider, error)
	SaveConnection(ctx context.Context, c GitConnection) error
	Connection(ctx context.Context, userID, providerID int64) (GitConnection, error)
	Connections(ctx context.Context, userID int64) ([]GitConnection, error)

	// Workspaces
	CreateWorkspace(ctx context.Context, w Workspace) (Workspace, error)
	Workspace(ctx context.Context, id int64) (Workspace, error)
	WorkspaceByName(ctx context.Context, name string) (Workspace, error)
	Workspaces(ctx context.Context, ownerID int64) ([]Workspace, error) // ownerID 0 = all (admin)
	// SetState must reject illegal transitions with ErrIllegalTransition.
	SetState(ctx context.Context, id int64, from, to State) error
	UpdateWorkspace(ctx context.Context, w Workspace) error
	TouchActivity(ctx context.Context, id int64) error
	DeleteWorkspace(ctx context.Context, id int64) error

	SaveConfig(ctx context.Context, workspaceID int64, resolvedJSON, sourcesJSON []byte, devcontainerPath string) error
	Config(ctx context.Context, workspaceID int64) (resolvedJSON, sourcesJSON []byte, devcontainerPath string, err error)

	CreateBuild(ctx context.Context, b Build) (Build, error)
	UpdateBuild(ctx context.Context, b Build) error
	LatestBuild(ctx context.Context, workspaceID int64) (Build, error)

	Ports(ctx context.Context, workspaceID int64) ([]Port, error)
	UpsertPort(ctx context.Context, p Port) error
	SetPortVisibility(ctx context.Context, workspaceID int64, port int, v Visibility) error

	AddEvent(ctx context.Context, e Event) error
	Events(ctx context.Context, workspaceID int64, limit int) ([]Event, error)

	Settings(ctx context.Context, userID int64) (UserSettings, error)
	SaveSettings(ctx context.Context, s UserSettings) error
	Secrets(ctx context.Context, userID int64) ([]Secret, error)
	PutSecret(ctx context.Context, s Secret) error
	DeleteSecret(ctx context.Context, userID, id int64) error

	// Admin config: the webforge.yml text, already validated by the caller.
	AdminConfig(ctx context.Context) (string, error)
	SaveAdminConfig(ctx context.Context, yml string) error
}

// Sessions resolves the dashboard session cookie. Implemented by internal/auth.
type Sessions interface {
	// UserFromRequest returns the signed-in user or ErrUnauthenticated.
	UserFromRequestCookie(ctx context.Context, cookieValue string) (User, error)
}

// GitHost talks to one configured Git provider with a user's connection.
// Implemented per kind by internal/provider.
type GitHost interface {
	Kind() ProviderKind
	ListRepos(ctx context.Context, conn GitConnection, query string) ([]Repo, error)
	Branches(ctx context.Context, conn GitConnection, fullName string) ([]string, error)
	// FileAt returns a file's bytes at ref, or ErrNotFound. Used for devcontainer.json.
	FileAt(ctx context.Context, conn GitConnection, fullName, ref, path string) ([]byte, error)
	// CloneToken returns a short-lived token scoped to one repo where the host
	// supports it, else the user's token.
	CloneToken(ctx context.Context, conn GitConnection, fullName string) (string, error)
	// IsOrgMember answers port visibility "org" checks.
	IsOrgMember(ctx context.Context, conn GitConnection, org string) (bool, error)
}

// ContainerSpec is everything the engine needs to run a workspace container.
type ContainerSpec struct {
	Name       string
	Image      string
	Env        map[string]string
	CPUs       float64
	MemoryMB   int64
	DiskGB     int64
	Volume     string // mounted at /workspaces
	RuntimeDir string // host dir mounted read-only at /opt/webforge
	Network    string
	User       string // "dev"
	Labels     map[string]string
	Privileged bool // always false unless admin policy allows
}

// Engine is the container runtime contract (Docker Engine API, must also work
// on Podman's Docker-compatible socket). Implemented by internal/engine.
type Engine interface {
	Ping(ctx context.Context) error
	EnsureNetwork(ctx context.Context, name string) error
	RemoveNetwork(ctx context.Context, name string) error
	EnsureVolume(ctx context.Context, name string) error
	RemoveVolume(ctx context.Context, name string) error
	Run(ctx context.Context, spec ContainerSpec) (containerID string, err error)
	Stop(ctx context.Context, containerID string) error
	Remove(ctx context.Context, containerID string) error
	Exec(ctx context.Context, containerID string, cmd []string, out io.Writer) (exitCode int, err error)
	// IP returns the container address reachable from the API process.
	Addr(ctx context.Context, containerID string, port int) (string, error)
	HostStats(ctx context.Context) (HostStats, error)
}

type HostStats struct {
	CPUs          int
	CPUPercent    float64
	MemTotalMB    int64
	MemUsedMB     int64
	DiskTotalGB   int64
	DiskUsedGB    int64
	RunningCount  int
	EngineName    string // "docker" or "podman"
	EngineVersion string
}

// BuildLog receives step changes and log lines; the SSE handler subscribes.
type BuildLog interface {
	Step(workspaceID int64, step string)
	Line(workspaceID int64, line string)
	Done(workspaceID int64, err error)
	Subscribe(workspaceID int64) (events <-chan BuildEvent, cancel func())
}

type BuildEvent struct {
	Kind string // "step", "line", "done"
	Step string
	Line string
	Err  string
}
