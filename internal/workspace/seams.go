package workspace

import (
	"context"

	"webforge/internal/core"
)

// Resolver is the seam to the config lane (internal/config). It owns
// webforge.yml parsing and the layered merge with devcontainer.json.
type Resolver interface {
	// Policy returns the admin's locked policy from webforge.yml.
	Policy(ctx context.Context) (Policy, error)
	// Resolve merges webforge.yml, the repo's devcontainer.json (nil when the
	// repo has none) and the user layer for one machine size.
	Resolve(ctx context.Context, in ResolveInput) (Resolved, error)
}

// Policy is the slice of webforge.yml "locked:" the lifecycle needs.
type Policy struct {
	Sizes      []core.MachineOption // Disabled is ignored; Machines fills it
	MaxPerUser int                  // 0 = unlimited
}

// ResolveInput is everything the resolver merges.
type ResolveInput struct {
	RepoFullName     string
	Branch           string
	Size             string
	DevcontainerPath string // "" when the repo has none
	DevcontainerJSON []byte // nil when the repo has none
	Settings         core.UserSettings
	SecretNames      []string // values never reach the resolver
}

// Resolved is the merged config. Fields feed the "Resolved config" panel;
// the rest drives the build. It is stored as workspace_configs.resolved_json
// so Start can rerun the container without resolving again.
type Resolved struct {
	Fields            []core.ResolvedField `json:"fields"`
	Image             string               `json:"image"`
	CPUs              float64              `json:"cpus"`
	MemoryMB          int64                `json:"memory_mb"`
	DiskGB            int64                `json:"disk_gb"`
	Env               map[string]string    `json:"env,omitempty"`
	ForwardPorts      []int                `json:"forward_ports,omitempty"`
	OnCreateCommand   string               `json:"on_create_command,omitempty"`
	PostCreateCommand string               `json:"post_create_command,omitempty"`
	PostStartCommand  string               `json:"post_start_command,omitempty"`
	Privileged        bool                 `json:"privileged,omitempty"` // only when admin policy allows
	// DevcontainerJSON is the generated file handed to @devcontainers/cli.
	DevcontainerJSON []byte `json:"devcontainer_json,omitempty"`
	// Notes are capped/ignored-field messages; each goes into the build log.
	Notes []string `json:"notes,omitempty"`
}

// DevcontainerRunner is the seam to the @devcontainers/cli wrapper
// (cmd/forge-container). Build covers the "build image" and "install
// features" steps; Up starts the workspace container from spec.
type DevcontainerRunner interface {
	Build(ctx context.Context, req BuildRequest, log func(line string)) (image string, err error)
	Up(ctx context.Context, spec core.ContainerSpec, log func(line string)) (containerID string, err error)
	// PrebuildTag returns the shared image ref for a prebuild key and whether
	// the engine already has it. The key is opaque to the runner.
	PrebuildTag(ctx context.Context, key string) (tag string, exists bool, err error)
}

// BuildRequest is one image build. The repo is already cloned into Volume at
// RepoDir (container path); DevcontainerJSON is the generated config.
type BuildRequest struct {
	WorkspaceID      int64
	WorkspaceName    string
	Volume           string
	RepoDir          string
	BaseImage        string
	DevcontainerJSON []byte
	// PrebuildKey, when set, makes the build land on the shared prebuild tag
	// for that key instead of a per-workspace image.
	PrebuildKey string
}
