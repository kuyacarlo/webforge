package core

import "context"

// ResolvedField is one row of the "Resolved config" panel: which layer set it,
// and a note when a locked limit capped or a policy ignored the repo's value.
type ResolvedField struct {
	Path  string `json:"path"`  // e.g. "image", "features", "resources.cpu"
	Value string `json:"value"` // display form
	Layer Layer  `json:"layer"`
	Note  string `json:"note,omitempty"` // e.g. "capped from 8 to 4 (locked size medium)"
}

// CreateRequest is what the New workspace form submits.
type CreateRequest struct {
	ProviderID   int64
	RepoFullName string
	Branch       string
	MachineSize  string
}

// MachineOption is one radio card on New workspace; Disabled carries the reason.
type MachineOption struct {
	Key      string // small, medium
	CPUs     float64
	MemoryMB int64
	DiskGB   int64
	Disabled string // "" or e.g. "Not enough free memory"
}

// Lifecycle is the workspace service used by HTTP handlers. Implemented by
// internal/workspace. Every method checks that user owns the workspace
// (or is admin) and returns ErrForbidden otherwise.
type Lifecycle interface {
	Resolve(ctx context.Context, user User, req CreateRequest) ([]ResolvedField, error)
	Machines(ctx context.Context) ([]MachineOption, error)
	Create(ctx context.Context, user User, req CreateRequest) (Workspace, error) // returns at StateBuilding; build runs async
	Start(ctx context.Context, user User, id int64) error
	Stop(ctx context.Context, user User, id int64) error
	Rebuild(ctx context.Context, user User, id int64) error
	CancelBuild(ctx context.Context, user User, id int64) error
	Delete(ctx context.Context, user User, id int64) error
}

type ctxKey int

const userKey ctxKey = 1

// WithUser stores the signed-in user on a request context (set by auth middleware).
func WithUser(ctx context.Context, u User) context.Context { return context.WithValue(ctx, userKey, u) }

// UserFrom returns the signed-in user, if any.
func UserFrom(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(userKey).(User)
	return u, ok
}
