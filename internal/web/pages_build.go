package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"webforge/internal/core"
)

// stepLabels maps core.BuildSteps keys to the Building screen's copy.
var stepLabels = map[string][2]string{
	"clone":              {"Clone repository", "git clone --depth 1"},
	"resolve config":     {"Resolve config", "base + devcontainer overlay"},
	"build image":        {"Build image", "BuildKit, layer cache"},
	"install features":   {"Install features", "devcontainer features"},
	"inject IDE + agent": {"Inject IDE & agent", "openvscode-server, webforge-agent"},
	"onCreateCommand":    {"onCreateCommand", "lifecycle hook"},
	"postCreateCommand":  {"postCreateCommand", "lifecycle hook"},
	"apply dotfiles":     {"Apply dotfiles", "your dotfiles repo"},
	"ready":              {"Ready", "starting the editor"},
}

type stepRow struct {
	N                  int
	Key, Label, Detail string
	Done, Current      bool
}

type buildView struct {
	W         core.Workspace
	Machine   string
	Steps     []stepRow
	Pct       int
	Ready     bool
	Failed    bool
	Running   bool // build still in progress: connect SSE
	FailMsg   string
	CSRF      string
	IDEHref   string
	StreamURL string
}

// stepIndex returns the position of step in core.BuildSteps, or -1.
func stepIndex(step string) int {
	for i, s := range core.BuildSteps {
		if s == step {
			return i
		}
	}
	return -1
}

// buildState renders the step list for "current step = cur" (-1 = not started).
func buildState(cur int, ready, failed bool) ([]stepRow, int) {
	n := len(core.BuildSteps)
	if ready {
		cur = n
	}
	var rows []stepRow
	for i, key := range core.BuildSteps {
		l := stepLabels[key]
		rows = append(rows, stepRow{N: i + 1, Key: key, Label: l[0], Detail: l[1], Done: i < cur || ready, Current: i == cur && !ready && !failed})
	}
	pct := 0
	if cur > 0 {
		pct = cur * 100 / (n - 1)
	}
	if pct > 100 || ready {
		pct = 100
	}
	return rows, pct
}

func (h *Handler) ownedWorkspace(ctx context.Context, r *http.Request) (core.Workspace, error) {
	id, ok := pathID(r, "id")
	if !ok {
		return core.Workspace{}, core.ErrNotFound
	}
	ws, err := h.d.Store.Workspace(ctx, id)
	if err != nil {
		return ws, err
	}
	if u, _ := h.d.CurrentUser(r); ws.OwnerID != u.ID && !u.IsAdmin {
		return ws, core.ErrForbidden
	}
	return ws, nil
}

func (h *Handler) buildView(ctx context.Context, r *http.Request, ws core.Workspace) buildView {
	machines, _ := h.d.Lifecycle.Machines(ctx)
	v := buildView{W: ws, Machine: machineSpec(machines, ws.MachineSize), IDEHref: fmt.Sprintf("/app/w/%d/ide", ws.ID),
		StreamURL: fmt.Sprintf("api/workspaces/%d/build/stream", ws.ID)}
	if h.d.CSRFToken != nil {
		v.CSRF = h.d.CSRFToken(r)
	}
	b, err := h.d.Store.LatestBuild(ctx, ws.ID)
	cur := -1
	if err == nil {
		cur = stepIndex(b.Step)
	}
	switch {
	case ws.State == core.StateBuilding || ws.State == core.StatePending:
		v.Running = true
	case ws.State == core.StateFailed || (err == nil && (b.Status == "failed" || b.Status == "canceled")):
		v.Failed = true
		v.FailMsg = "The build stopped. Check the log, then rebuild."
		if b.Status == "canceled" {
			v.FailMsg = "Build cancelled. The workspace is stopped; start it again to rebuild."
		}
	default:
		v.Ready = true
	}
	v.Steps, v.Pct = buildState(cur, v.Ready, v.Failed)
	return v
}

// building renders the Building screen. While the build runs, the page reads
// the engine's JSON SSE stream; on "done" it refetches #build-head with
// ?done=1 (and &error=...) so the outcome renders server-side.
func (h *Handler) building(w http.ResponseWriter, r *http.Request) {
	ws, err := h.ownedWorkspace(r.Context(), r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	v := h.buildView(r.Context(), r, ws)
	if q := r.URL.Query(); q.Get("done") == "1" {
		v.Running = false
		if msg := strings.TrimSpace(q.Get("error")); msg != "" {
			v.Ready, v.Failed, v.FailMsg = false, true, "The build stopped: "+msg+". Check the log, then rebuild."
			v.Steps, v.Pct = buildState(-1, false, true)
		} else {
			v.Ready, v.Failed, v.FailMsg = true, false, ""
			v.Steps, v.Pct = buildState(len(core.BuildSteps), true, false)
		}
	}
	h.render(w, r, http.StatusOK, "build", "", h.page(w, r, ws.Name+" · Building", "", v))
}
