package web

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"webforge/internal/core"
)

// Deps is everything the UI needs from the rest of the system. Store,
// Lifecycle and CSRFToken are required; the rest fall back to safe defaults
// (hidden panel, "not available" copy) when nil.
type Deps struct {
	Store     core.Store
	Lifecycle core.Lifecycle

	// CSRFToken returns the token bound to the request's session. Writes must
	// echo it as the "csrf_token" form field or the X-CSRF-Token header.
	CSRFToken func(r *http.Request) string
	// CurrentUser defaults to core.UserFrom(r.Context()).
	CurrentUser func(r *http.Request) (core.User, bool)
	// LoginURL is where a provider button points; defaults to /auth/{id}/login.
	// Sign-out posts to /auth/logout and the Building page reads
	// /api/workspaces/{id}/build/stream; both are served by other packages.
	LoginURL func(p core.GitProvider) string

	HostStats      func(ctx context.Context) (core.HostStats, error)
	IdleWarning    func(ctx context.Context, workspaceID int64) (Idle, error)
	ValidateConfig func(yml string) []string // nil or empty = valid
	Policies       Policies
	Repos          Repos
	Admin          Admin
	Runtime        Runtime

	// IDEURL and PortURL build the workspace subdomain links; PortURL returns
	// "" for a port that is not exposed through the proxy.
	IDEURL  func(w core.Workspace) string
	PortURL func(w core.Workspace, p core.Port) string

	SiteURL      string // marketing site for the footer links; empty hides them
	SupportEmail string
	Logger       *slog.Logger
}

// Idle is the IDE idle warning state for one workspace.
type Idle struct {
	Warn          bool
	IdleMinutes   int
	StopInMinutes int
}

// Policy is the admin policy set shown on /admin and enforced by the UI
// (Public port visibility, idle choices, running meter).
type Policy struct {
	DockerInDocker bool
	PublicPorts    bool
	OpenSignup     bool
	GVisor         bool
	IdleMaxMinutes int
	MaxRunning     int
}

// Policy keys accepted by Policies.Set.
const (
	PolicyDockerInDocker = "dind"
	PolicyPublicPorts    = "public-ports"
	PolicyOpenSignup     = "open-signup"
	PolicyGVisor         = "gvisor"
)

type Policies interface {
	Get(ctx context.Context) (Policy, error)
	Set(ctx context.Context, key string, on bool) error
}

// RepoInfo is one repository row on /welcome and /new.
type RepoInfo struct {
	ProviderID    int64
	FullName      string
	Description   string
	Language      string
	DefaultBranch string
	Private       bool
	Devcontainer  bool
	UpdatedAt     time.Time
}

// Repos lists the signed-in user's repositories across their Git connections.
type Repos interface {
	List(ctx context.Context, u core.User, query string) ([]RepoInfo, error)
	Branches(ctx context.Context, u core.User, providerID int64, fullName string) ([]string, error)
}

// AdminUser is a row in the admin Users list.
type AdminUser struct {
	User     core.User
	Login    string
	Disabled bool
}

// Admin covers the instance-admin writes that core.Store does not have.
type Admin interface {
	Users(ctx context.Context) ([]AdminUser, error)
	SetUserDisabled(ctx context.Context, id int64, disabled bool) error
	AddProvider(ctx context.Context, p core.GitProvider) error
}

// HookRun is one row of the Workspace Lifecycle tab.
type HookRun struct {
	Name     string
	Command  string // "" = not set
	Status   string // pending, running, ok, failed, skipped
	Duration time.Duration
}

// Usage is live resource use for one workspace.
type Usage struct {
	MemoryMB   int64 // 0 when not running
	DiskUsedGB float64
}

// Runtime reports what the in-workspace agent and engine know.
type Runtime interface {
	Hooks(ctx context.Context, workspaceID int64) ([]HookRun, error)
	Usage(ctx context.Context, workspaceID int64) (Usage, error)
}
