// Package workspaces serves the workspace JSON API and the build SSE stream.
// Auth middleware must put the user on the context (core.WithUser) and
// enforce CSRF on writes before these handlers run.
package workspaces

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"webforge/internal/core"
	"webforge/internal/workspace"
)

// PortPolicy decides whether a port may get visibility v. Return an error
// (wrapping core.ErrForbidden) to refuse.
type PortPolicy func(ctx context.Context, ws core.Workspace, v core.Visibility) error

// DenyPublic is the default policy: private and org only.
func DenyPublic(_ context.Context, _ core.Workspace, v core.Visibility) error {
	if v == core.VisPublic {
		return fmt.Errorf("%w: public ports are disabled by the admin policy", core.ErrForbidden)
	}
	return nil
}

// Handler holds the workspace API dependencies.
type Handler struct {
	Lifecycle  core.Lifecycle
	Store      core.Store
	Log        core.BuildLog
	PortPolicy PortPolicy    // nil = DenyPublic
	KeepAlive  time.Duration // SSE comment interval, default 15s
}

// Routes registers every workspace route on mux (Go 1.22 patterns).
func (h *Handler) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/workspaces", h.list)
	mux.HandleFunc("POST /api/workspaces", h.create)
	mux.HandleFunc("GET /api/workspaces/{id}", h.get)
	mux.HandleFunc("DELETE /api/workspaces/{id}", h.action(func(ctx context.Context, u core.User, id int64) error { return h.Lifecycle.Delete(ctx, u, id) }, http.StatusNoContent))
	mux.HandleFunc("POST /api/workspaces/{id}/start", h.action(func(ctx context.Context, u core.User, id int64) error { return h.Lifecycle.Start(ctx, u, id) }, http.StatusAccepted))
	mux.HandleFunc("POST /api/workspaces/{id}/stop", h.action(func(ctx context.Context, u core.User, id int64) error { return h.Lifecycle.Stop(ctx, u, id) }, http.StatusAccepted))
	mux.HandleFunc("POST /api/workspaces/{id}/rebuild", h.action(func(ctx context.Context, u core.User, id int64) error { return h.Lifecycle.Rebuild(ctx, u, id) }, http.StatusAccepted))
	mux.HandleFunc("POST /api/workspaces/{id}/build/cancel", h.action(func(ctx context.Context, u core.User, id int64) error { return h.Lifecycle.CancelBuild(ctx, u, id) }, http.StatusAccepted))
	mux.HandleFunc("GET /api/workspaces/{id}/build/stream", h.stream)
	mux.HandleFunc("GET /api/workspaces/{id}/ports", h.ports)
	mux.HandleFunc("PATCH /api/workspaces/{id}/ports/{port}", h.setPort)
	mux.HandleFunc("GET /api/workspaces/{id}/events", h.events)
	mux.HandleFunc("POST /api/config/resolve", h.resolve)
	mux.HandleFunc("GET /api/machines", h.machines)
}

// JSON shapes.

type workspaceJSON struct {
	ID           int64      `json:"id"`
	Name         string     `json:"name"`
	OwnerID      int64      `json:"owner_id"`
	ProviderID   int64      `json:"provider_id"`
	Repo         string     `json:"repo"`
	Branch       string     `json:"branch"`
	CommitSHA    string     `json:"commit_sha,omitempty"`
	MachineSize  string     `json:"machine_size"`
	State        core.State `json:"state"`
	LastActiveAt *time.Time `json:"last_active_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}

func toJSON(w core.Workspace) workspaceJSON {
	out := workspaceJSON{
		ID: w.ID, Name: w.Name, OwnerID: w.OwnerID, ProviderID: w.ProviderID,
		Repo: w.RepoFullName, Branch: w.Branch, CommitSHA: w.CommitSHA,
		MachineSize: w.MachineSize, State: w.State, CreatedAt: w.CreatedAt,
	}
	if !w.LastActiveAt.IsZero() {
		t := w.LastActiveAt
		out.LastActiveAt = &t
	}
	return out
}

type createJSON struct {
	ProviderID int64  `json:"provider_id"`
	Repo       string `json:"repo"`
	Branch     string `json:"branch"`
	Size       string `json:"size"`
}

func (c createJSON) req() core.CreateRequest {
	return core.CreateRequest{ProviderID: c.ProviderID, RepoFullName: c.Repo, Branch: c.Branch, MachineSize: c.Size}
}

type portJSON struct {
	Port       int             `json:"port"`
	Label      string          `json:"label,omitempty"`
	Visibility core.Visibility `json:"visibility"`
	Source     string          `json:"source"`
}

type eventJSON struct {
	ID        int64     `json:"id"`
	ActorID   *int64    `json:"actor_id,omitempty"`
	Kind      string    `json:"kind"`
	Message   string    `json:"message,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type machineJSON struct {
	Key      string  `json:"key"`
	CPUs     float64 `json:"cpus"`
	MemoryMB int64   `json:"memory_mb"`
	DiskGB   int64   `json:"disk_gb"`
	Disabled string  `json:"disabled,omitempty"`
}

// Handlers.

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	u, ok := h.user(w, r)
	if !ok {
		return
	}
	owner := u.ID
	if u.IsAdmin && r.URL.Query().Get("all") == "1" {
		owner = 0
	}
	list, err := h.Store.Workspaces(r.Context(), owner)
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]workspaceJSON, 0, len(list))
	for _, ws := range list {
		if ws.State != core.StateDeleted {
			out = append(out, toJSON(ws))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	u, ok := h.user(w, r)
	if !ok {
		return
	}
	var body createJSON
	if !decode(w, r, &body) {
		return
	}
	ws, err := h.Lifecycle.Create(r.Context(), u, body.req())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, toJSON(ws))
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	if ws, ok := h.owned(w, r); ok {
		writeJSON(w, http.StatusOK, toJSON(ws))
	}
}

// action wraps a lifecycle call; on success it returns the fresh workspace
// (or no body for 204).
func (h *Handler) action(fn func(context.Context, core.User, int64) error, status int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := h.user(w, r)
		if !ok {
			return
		}
		id, ok := pathID(w, r)
		if !ok {
			return
		}
		if err := fn(r.Context(), u, id); err != nil {
			writeErr(w, err)
			return
		}
		if status == http.StatusNoContent {
			w.WriteHeader(status)
			return
		}
		ws, err := h.Store.Workspace(r.Context(), id)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, status, toJSON(ws))
	}
}

func (h *Handler) ports(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.owned(w, r)
	if !ok {
		return
	}
	ports, err := h.Store.Ports(r.Context(), ws.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]portJSON, 0, len(ports))
	for _, p := range ports {
		out = append(out, portJSON{Port: p.Port, Label: p.Label, Visibility: p.Visibility, Source: p.Source})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) setPort(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.owned(w, r)
	if !ok {
		return
	}
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || port < 1 || port > 65535 {
		writeErr(w, fmt.Errorf("%w: bad port", workspace.ErrInvalid))
		return
	}
	var body struct {
		Visibility core.Visibility `json:"visibility"`
	}
	if !decode(w, r, &body) {
		return
	}
	switch body.Visibility {
	case core.VisPrivate, core.VisOrg, core.VisPublic:
	default:
		writeErr(w, fmt.Errorf("%w: visibility must be private, org or public", workspace.ErrInvalid))
		return
	}
	policy := h.PortPolicy
	if policy == nil {
		policy = DenyPublic
	}
	if err := policy(r.Context(), ws, body.Visibility); err != nil {
		writeErr(w, err)
		return
	}
	if err := h.Store.SetPortVisibility(r.Context(), ws.ID, port, body.Visibility); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, portJSON{Port: port, Visibility: body.Visibility})
}

func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.owned(w, r)
	if !ok {
		return
	}
	evs, err := h.Store.Events(r.Context(), ws.ID, 100)
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]eventJSON, 0, len(evs))
	for _, e := range evs {
		out = append(out, eventJSON{ID: e.ID, ActorID: e.ActorID, Kind: e.Kind, Message: e.Message, CreatedAt: e.CreatedAt})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) resolve(w http.ResponseWriter, r *http.Request) {
	u, ok := h.user(w, r)
	if !ok {
		return
	}
	var body createJSON
	if !decode(w, r, &body) {
		return
	}
	fields, err := h.Lifecycle.Resolve(r.Context(), u, body.req())
	if err != nil {
		writeErr(w, err)
		return
	}
	if fields == nil {
		fields = []core.ResolvedField{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"fields": fields})
}

func (h *Handler) machines(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.user(w, r); !ok {
		return
	}
	ms, err := h.Lifecycle.Machines(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]machineJSON, 0, len(ms))
	for _, m := range ms {
		out = append(out, machineJSON{Key: m.Key, CPUs: m.CPUs, MemoryMB: m.MemoryMB, DiskGB: m.DiskGB, Disabled: m.Disabled})
	}
	writeJSON(w, http.StatusOK, out)
}

// Helpers.

func (h *Handler) user(w http.ResponseWriter, r *http.Request) (core.User, bool) {
	u, ok := core.UserFrom(r.Context())
	if !ok {
		writeErr(w, core.ErrUnauthenticated)
	}
	return u, ok
}

// owned loads the {id} workspace for its owner or an admin.
func (h *Handler) owned(w http.ResponseWriter, r *http.Request) (core.Workspace, bool) {
	u, ok := h.user(w, r)
	if !ok {
		return core.Workspace{}, false
	}
	id, ok := pathID(w, r)
	if !ok {
		return core.Workspace{}, false
	}
	ws, err := h.Store.Workspace(r.Context(), id)
	if err != nil {
		writeErr(w, err)
		return core.Workspace{}, false
	}
	if ws.OwnerID != u.ID && !u.IsAdmin {
		writeErr(w, core.ErrForbidden)
		return core.Workspace{}, false
	}
	return ws, true
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, core.ErrNotFound)
		return 0, false
	}
	return id, true
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErr(w, fmt.Errorf("%w: %v", workspace.ErrInvalid, err))
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr maps domain errors to HTTP status codes.
func writeErr(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	msg := "internal error"
	switch {
	case errors.Is(err, core.ErrUnauthenticated):
		status, msg = http.StatusUnauthorized, err.Error()
	case errors.Is(err, core.ErrForbidden):
		status, msg = http.StatusForbidden, err.Error()
	case errors.Is(err, core.ErrNotFound):
		status, msg = http.StatusNotFound, "not found"
	case errors.Is(err, core.ErrIllegalTransition), errors.Is(err, core.ErrQuota), errors.Is(err, workspace.ErrUnavailable):
		status, msg = http.StatusConflict, err.Error()
	case errors.Is(err, workspace.ErrInvalid):
		status, msg = http.StatusBadRequest, err.Error()
	}
	if status == http.StatusInternalServerError {
		slog.Error("workspace api", "err", err)
	}
	writeJSON(w, status, map[string]string{"error": msg})
}
