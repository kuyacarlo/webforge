package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"webforge/internal/core"
)

type portRow struct {
	core.Port
	URL string
}

type configLine struct {
	Key, Value, Layer string
	Locked            bool
}

type hookRow struct {
	HookRun
	Result, Tone string
}

type eventRow struct{ When, Msg string }

type wsView struct {
	W           core.Workspace
	Tab         string
	Tabs        []filterTab
	Machine     string
	DiskGB      int64
	Usage       *Usage
	IdleMinutes int
	Overlay     bool
	Uptime      string
	Ports       []portRow
	PublicOK    bool
	Config      []configLine
	RawURL      string
	Hooks       []hookRow
	Events      []eventRow
}

var wsTabs = [][2]string{{"ports", "Ports"}, {"config", "Config"}, {"lifecycle", "Lifecycle"}, {"events", "Events"}}

// workspace renders the detail page; tabs are links that htmx swaps in place.
func (h *Handler) workspace(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws, err := h.ownedWorkspace(ctx, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	u, _ := h.d.CurrentUser(r)
	v := wsView{W: ws, Tab: r.URL.Query().Get("tab")}
	if v.Tab == "" {
		v.Tab = "ports"
	}
	for _, t := range wsTabs {
		v.Tabs = append(v.Tabs, filterTab{ID: t[0], Label: t[1], Selected: t[0] == v.Tab, Href: fmt.Sprintf("/w/%d?tab=%s", ws.ID, t[0])})
	}
	machines, _ := h.d.Lifecycle.Machines(ctx)
	v.Machine = machineSpec(machines, ws.MachineSize)
	for _, m := range machines {
		if m.Key == ws.MachineSize {
			v.DiskGB = m.DiskGB
		}
	}
	st, _ := h.d.Store.Settings(ctx, ws.OwnerID)
	v.IdleMinutes = st.IdleMinutes
	if h.d.Policies != nil {
		if pol, err := h.d.Policies.Get(ctx); err == nil {
			v.PublicOK = pol.PublicPorts
			if pol.IdleMaxMinutes > 0 && (v.IdleMinutes == 0 || v.IdleMinutes > pol.IdleMaxMinutes) {
				v.IdleMinutes = pol.IdleMaxMinutes
			}
		}
	}
	if h.d.Runtime != nil {
		if use, err := h.d.Runtime.Usage(ctx, ws.ID); err == nil {
			v.Usage = &use
		}
	}

	ports, err := h.d.Store.Ports(ctx, ws.ID)
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	for _, p := range ports {
		v.Ports = append(v.Ports, portRow{Port: p, URL: h.d.PortURL(ws, p)})
	}

	resolved, sources, dcPath, err := h.d.Store.Config(ctx, ws.ID)
	if err == nil {
		v.Overlay = dcPath != ""
		v.Config = configLines(resolved, sources)
		if dcPath != "" {
			if prov, err := h.d.Store.ProviderByID(ctx, ws.ProviderID); err == nil {
				v.RawURL = rawFileURL(prov, ws.RepoFullName, ws.Branch, dcPath)
			}
		}
	}

	if h.d.Runtime != nil {
		hooks, _ := h.d.Runtime.Hooks(ctx, ws.ID)
		for _, hk := range hooks {
			v.Hooks = append(v.Hooks, hookView(hk))
		}
	}

	events, _ := h.d.Store.Events(ctx, ws.ID, 50)
	for _, e := range events {
		v.Events = append(v.Events, eventRow{When: clock(e.CreatedAt), Msg: e.Message})
		if v.Uptime == "" && ws.State == core.StateRunning && (e.Kind == "started" || e.Kind == "build_finished") {
			v.Uptime = "up " + shortDuration(now().Sub(e.CreatedAt))
		}
	}
	_ = u
	h.render(w, r, http.StatusOK, "workspace", "", h.page(w, r, ws.Name, "workspaces", v))
}

// configLines turns the stored resolved config into "key: value  # layer" rows.
// resolved_json is a storedConfig object; the display rows live in its fields
// array. A bare []core.ResolvedField and a flat object + field->layer map are
// also accepted for older rows and tests.
func configLines(resolved, sources []byte) []configLine {
	var fields []core.ResolvedField
	var wrapped struct {
		Fields []core.ResolvedField `json:"fields"`
	}
	switch {
	case json.Unmarshal(resolved, &fields) == nil && len(fields) > 0:
	case json.Unmarshal(resolved, &wrapped) == nil && len(wrapped.Fields) > 0:
		fields = wrapped.Fields
	default:
		return configLinesFlat(resolved, sources)
	}
	out := make([]configLine, 0, len(fields))
	for _, f := range fields {
		out = append(out, configLine{Key: f.Path, Value: f.Value, Layer: string(f.Layer), Locked: isLocked(f)})
	}
	return out
}

// configLinesFlat handles a flat {key: value} object plus a sources layer map.
func configLinesFlat(resolved, sources []byte) []configLine {
	var obj map[string]any
	var src map[string]string
	if json.Unmarshal(resolved, &obj) != nil {
		return nil
	}
	json.Unmarshal(sources, &src)
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]configLine, 0, len(keys))
	for _, k := range keys {
		val, _ := json.Marshal(obj[k])
		s := strings.Trim(string(val), `"`)
		layer := src[k]
		out = append(out, configLine{Key: k, Value: s, Layer: layer, Locked: isLocked(core.ResolvedField{Path: k, Layer: core.Layer(layer)})})
	}
	return out
}

// rawFileURL links to the devcontainer file on the Git host's web UI.
func rawFileURL(p core.GitProvider, repo, branch, path string) string {
	base := strings.TrimSuffix(p.BaseURL, "/")
	switch p.Kind {
	case core.ProviderGitLab:
		return fmt.Sprintf("%s/%s/-/blob/%s/%s", base, repo, branch, path)
	case core.ProviderForgejo, core.ProviderGitea:
		return fmt.Sprintf("%s/%s/src/branch/%s/%s", base, repo, branch, path)
	}
	return fmt.Sprintf("%s/%s/blob/%s/%s", base, repo, branch, path)
}

func hookView(hk HookRun) hookRow {
	row := hookRow{HookRun: hk, Tone: "bg-surface-hover text-text-2"}
	switch hk.Status {
	case "ok":
		row.Result, row.Tone = "Done", "bg-running-bg text-running"
		if hk.Duration > 0 {
			row.Result += " · " + shortDuration(hk.Duration)
		}
	case "failed":
		row.Result, row.Tone = "Failed", "bg-failed-bg text-failed"
	case "running":
		row.Result, row.Tone = "Running", "bg-building-bg text-building"
	case "pending":
		row.Result = "Pending"
	default:
		row.Result = "Skipped"
	}
	return row
}

func shortDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
}

// workspaceAction handles start, stop, rebuild, cancel and delete.
func (h *Handler) workspaceAction(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws, err := h.ownedWorkspace(ctx, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	u, _ := h.d.CurrentUser(r)
	lc := h.d.Lifecycle
	to, msg := "", ""
	switch r.PathValue("action") {
	case "start":
		err, msg = lc.Start(ctx, u, ws.ID), "Starting "+ws.Name+"."
	case "stop":
		err, msg = lc.Stop(ctx, u, ws.ID), "Stopping "+ws.Name+". Files on the volume are kept."
	case "rebuild":
		err, to = lc.Rebuild(ctx, u, ws.ID), fmt.Sprintf("/w/%d/build", ws.ID)
	case "cancel":
		err, msg = lc.CancelBuild(ctx, u, ws.ID), "Build cancelled. The workspace is stopped; start it again to rebuild."
	case "delete":
		if r.PostFormValue("confirm") != ws.Name {
			h.done(w, r, "", "Type the workspace name exactly to delete it.")
			return
		}
		err, to, msg = lc.Delete(ctx, u, ws.ID), "/", "Deleting "+ws.Name+" and its volume."
	default:
		h.notFound(w, r)
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	h.done(w, r, to, msg)
}

// portVisibility changes one port's visibility; Public needs the admin policy.
func (h *Handler) portVisibility(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws, err := h.ownedWorkspace(ctx, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	port, err := strconv.Atoi(r.PathValue("port"))
	if err != nil {
		h.notFound(w, r)
		return
	}
	vis := core.Visibility(r.PostFormValue("visibility"))
	switch vis {
	case core.VisPrivate, core.VisOrg:
	case core.VisPublic:
		pol := Policy{}
		if h.d.Policies != nil {
			pol, _ = h.d.Policies.Get(ctx)
		}
		if !pol.PublicPorts {
			h.done(w, r, "", "Public ports are disabled by your admin.")
			return
		}
	default:
		h.done(w, r, "", "Unknown visibility.")
		return
	}
	if err := h.d.Store.SetPortVisibility(ctx, ws.ID, port, vis); err != nil {
		h.fail(w, r, err)
		return
	}
	h.done(w, r, "", fmt.Sprintf("Port %d is now %s.", port, visLabel(vis)))
}

func visLabel(v core.Visibility) string {
	switch v {
	case core.VisOrg:
		return "Org"
	case core.VisPublic:
		return "Public"
	}
	return "Private"
}

// ide wraps the editor iframe with the WebForge bar, ports popover and idle warning.
func (h *Handler) ide(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws, err := h.ownedWorkspace(ctx, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	ports, _ := h.d.Store.Ports(ctx, ws.ID)
	var rows []portRow
	for _, p := range ports {
		rows = append(rows, portRow{Port: p, URL: h.d.PortURL(ws, p)})
	}
	v := map[string]any{"W": ws, "Ports": rows, "IDEURL": h.d.IDEURL(ws), "Running": ws.State == core.StateRunning}
	h.render(w, r, http.StatusOK, "ide", "", h.page(w, r, ws.Name, "", v))
}

// idle is polled by the IDE page; it renders the warning banner or nothing.
func (h *Handler) idle(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws, err := h.ownedWorkspace(ctx, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	var st Idle
	if h.d.IdleWarning != nil && ws.State == core.StateRunning {
		st, _ = h.d.IdleWarning(ctx, ws.ID)
	}
	h.render(w, r, http.StatusOK, "ide", "idle-banner", h.page(w, r, ws.Name, "", map[string]any{"W": ws, "Idle": st}))
}

// keepAlive resets the idle clock and clears the banner.
func (h *Handler) keepAlive(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	ws, err := h.ownedWorkspace(ctx, r)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if err := h.d.Store.TouchActivity(ctx, ws.ID); err != nil {
		h.fail(w, r, err)
		return
	}
	if !isHX(r) {
		h.done(w, r, fmt.Sprintf("/w/%d/ide", ws.ID), "")
		return
	}
	h.render(w, r, http.StatusOK, "ide", "idle-banner", h.page(w, r, ws.Name, "", map[string]any{"W": ws, "Idle": Idle{}}))
}
