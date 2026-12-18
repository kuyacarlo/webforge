// Package core holds the domain types and cross-package interfaces that every
// lane builds against. Change it only in a dedicated commit; other packages
// implement these interfaces, they do not redefine them.
package core

import "time"

// State is the workspace lifecycle state. Every workspace is in exactly one.
type State string

const (
	StatePending  State = "pending"  // row created, build not started
	StateBuilding State = "building" // build steps running (create or rebuild)
	StateRunning  State = "running"
	StateStopping State = "stopping"
	StateStopped  State = "stopped" // container removed, volume kept
	StateStarting State = "starting"
	StateFailed   State = "failed"
	StateDeleting State = "deleting"
	StateDeleted  State = "deleted"
)

// transitions lists the only legal state changes. Stop keeps the volume so
// start skips the build; rebuild always runs the full step list.
var transitions = map[State][]State{
	StatePending:  {StateBuilding, StateDeleting},
	StateBuilding: {StateRunning, StateFailed, StateDeleting},
	StateRunning:  {StateStopping, StateBuilding, StateDeleting},
	StateStopping: {StateStopped, StateFailed},
	StateStopped:  {StateStarting, StateBuilding, StateDeleting},
	StateStarting: {StateRunning, StateFailed},
	StateFailed:   {StateBuilding, StateStarting, StateDeleting},
	StateDeleting: {StateDeleted, StateFailed},
}

// CanTransition reports whether from -> to is a legal lifecycle change.
func CanTransition(from, to State) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// ProviderKind is a supported Git host type.
type ProviderKind string

const (
	ProviderGitHub  ProviderKind = "github"
	ProviderGitLab  ProviderKind = "gitlab"
	ProviderForgejo ProviderKind = "forgejo"
	ProviderGitea   ProviderKind = "gitea"
)

// Layer records which config layer set a resolved field.
type Layer string

const (
	LayerPlatform Layer = "platform" // webforge.yml defaults or locked (grey chip)
	LayerRepo     Layer = "repo"     // devcontainer.json (orange chip)
	LayerUser     Layer = "user"     // dotfiles, secrets (blue chip)
)

// Visibility is who may reach a forwarded port. Enforced in the proxy only.
type Visibility string

const (
	VisPrivate Visibility = "private" // owner only
	VisOrg     Visibility = "org"     // signed-in members of the repo's org
	VisPublic  Visibility = "public"  // anyone, only if admin policy allows
)

// BuildStep names match the Building screen exactly, in order.
var BuildSteps = []string{
	"clone", "resolve config", "build image", "install features",
	"inject IDE + agent", "onCreateCommand", "postCreateCommand",
	"apply dotfiles", "ready",
}

type User struct {
	ID          int64
	DisplayName string
	Email       string
	AvatarURL   string
	IsAdmin     bool
	CreatedAt   time.Time
}

type GitProvider struct {
	ID                int64
	Kind              ProviderKind
	BaseURL           string
	OAuthClientID     string
	OAuthClientSecret string // decrypted in memory only
}

type GitConnection struct {
	ID            int64
	UserID        int64
	ProviderID    int64
	ExternalLogin string
	AccessToken   string // decrypted in memory only, never logged
	RefreshToken  string
	Scopes        []string
	ExpiresAt     time.Time
}

type Repo struct {
	ProviderID    int64
	FullName      string // owner/name
	DefaultBranch string
	Private       bool
	CloneURL      string
	UpdatedAt     time.Time
}

type Workspace struct {
	ID           int64
	Name         string // DNS label, used in <name>.ws.<domain>
	OwnerID      int64
	ProviderID   int64
	RepoFullName string
	Branch       string
	CommitSHA    string
	MachineSize  string // key in webforge.yml locked.resources.sizes
	State        State
	ContainerID  string
	VolumeName   string
	LastActiveAt time.Time
	CreatedAt    time.Time
}

type Port struct {
	WorkspaceID int64
	Port        int
	Label       string
	Visibility  Visibility
	Source      string // "forwardPorts" or "agent"
}

type Build struct {
	ID          int64
	WorkspaceID int64
	Status      string // running, succeeded, failed, canceled
	Step        string
	StartedAt   time.Time
	FinishedAt  *time.Time
	LogRef      string
}

type Event struct {
	ID          int64
	WorkspaceID int64
	ActorID     *int64
	Kind        string
	Message     string
	CreatedAt   time.Time
}

type Secret struct {
	ID        int64
	UserID    int64
	Name      string
	Value     string // decrypted in memory only
	ScopeRepo *string
}

type UserSettings struct {
	UserID          int64
	DotfilesRepo    string
	DotfilesInstall string
	DefaultSize     string
	IdleMinutes     int
}

// Heartbeat is what the in-workspace agent posts every 30 s.
type Heartbeat struct {
	WorkspaceID     int64     `json:"workspace_id"`
	EditorClients   int       `json:"editor_clients"`
	LastTerminalIn  time.Time `json:"last_terminal_input"`
	LastPortTraffic time.Time `json:"last_port_traffic"`
	ListeningPorts  []int     `json:"listening_ports"`
	Hooks           []Hook    `json:"hooks"`
}

type Hook struct {
	Name   string `json:"name"`   // onCreateCommand, postCreateCommand, postStartCommand
	Status string `json:"status"` // pending, running, ok, failed
}
