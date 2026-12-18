package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"webforge/internal/core"
)

type wsRow struct {
	W           core.Workspace
	Machine     string
	Last        string
	Primary     string
	PrimaryHref string
	PrimaryPost bool // Start is a POST, the others are links
}

type filterTab struct {
	ID, Label, Href string
	Count           int
	Selected        bool
}

// dashboard lists the user's workspaces with live-recounting filter tabs and search.
// htmx requests for the same URL get the same page; the client selects #ws-table.
func (h *Handler) dashboard(w http.ResponseWriter, r *http.Request) {
	u, _ := h.d.CurrentUser(r)
	ctx := r.Context()
	all, err := h.d.Store.Workspaces(ctx, u.ID)
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	if len(all) == 0 && !isHX(r) {
		http.Redirect(w, r, "/welcome", http.StatusSeeOther)
		return
	}
	machines, _ := h.d.Lifecycle.Machines(ctx)
	filter := r.URL.Query().Get("filter")
	if filter != "running" && filter != "stopped" {
		filter = "all"
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	lq := strings.ToLower(q)

	counts := map[string]int{}
	var rows []wsRow
	poll := false
	for _, ws := range all {
		if ws.State == core.StateDeleted {
			continue
		}
		poll = poll || transitional(ws.State)
		if lq != "" && !strings.Contains(strings.ToLower(ws.Name+" "+ws.RepoFullName), lq) {
			continue
		}
		bucket := "stopped"
		if active(ws.State) {
			bucket = "running"
		}
		counts["all"]++
		counts[bucket]++
		if filter != "all" && filter != bucket {
			continue
		}
		rows = append(rows, h.wsRow(ws, machines))
	}

	tabs := []filterTab{{ID: "all", Label: "All"}, {ID: "running", Label: "Active"}, {ID: "stopped", Label: "Stopped"}}
	for i := range tabs {
		t := &tabs[i]
		t.Count, t.Selected = counts[t.ID], t.ID == filter
		v := url.Values{"filter": {t.ID}}
		if q != "" {
			v.Set("q", q)
		}
		t.Href = "/?" + v.Encode()
	}
	self := "/?" + url.Values{"filter": {filter}, "q": {q}}.Encode()
	d := map[string]any{"Filter": filter, "Q": q, "Tabs": tabs, "Rows": rows, "Poll": poll, "Self": self}
	h.render(w, r, http.StatusOK, "main", "", h.page(w, r, "Workspaces", "workspaces", d))
}

func (h *Handler) wsRow(ws core.Workspace, machines []core.MachineOption) wsRow {
	row := wsRow{W: ws, Machine: machineSpec(machines, ws.MachineSize), Last: ago(ws.LastActiveAt)}
	id := fmt.Sprint(ws.ID)
	switch ws.State {
	case core.StateRunning:
		row.Primary, row.PrimaryHref = "Open", "/w/"+id+"/ide"
	case core.StateBuilding, core.StatePending:
		row.Primary, row.PrimaryHref, row.Last = "View logs", "/w/"+id+"/build", "Building…"
	case core.StateStopped:
		row.Primary, row.PrimaryHref, row.PrimaryPost = "Start", "/w/"+id+"/start", true
	default:
		row.Primary, row.PrimaryHref = "Details", "/w/"+id
	}
	return row
}
