package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"webforge/internal/core"
)

type meter struct {
	Label, Value, Bar string
	Pct               int
}

type policyRow struct {
	Key, Label, Hint string
	On               bool
}

type userRow struct {
	AdminUser
	Meta string
}

type adminWSRow struct {
	W       core.Workspace
	Owner   string
	Mem     string
	Disk    string
	Running bool
}

var policyDefs = []policyRow{
	{Key: PolicyDockerInDocker, Label: "Docker-in-Docker", Hint: "Lets workspaces run containers; weakens isolation"},
	{Key: PolicyPublicPorts, Label: "Public ports", Hint: "Anyone with the link can reach a port"},
	{Key: PolicyOpenSignup, Label: "Open sign-up", Hint: "Any user of an allowed Git provider can sign in"},
	{Key: PolicyGVisor, Label: "gVisor runtime", Hint: "Stronger sandbox for untrusted repos"},
}

// meterBar picks the bar colour: grey normally, amber from 70%, red from 90%.
func meterBar(pct int) string {
	switch {
	case pct >= 90:
		return "bg-dot-failed"
	case pct >= 70:
		return "bg-dot-building"
	}
	return "bg-text-2"
}

func pct(used, total float64) int {
	if total <= 0 {
		return 0
	}
	p := int(used * 100 / total)
	if p > 100 {
		p = 100
	}
	return p
}

func (h *Handler) policyRows(r *http.Request) ([]policyRow, Policy) {
	var pol Policy
	if h.d.Policies != nil {
		pol, _ = h.d.Policies.Get(r.Context())
	}
	on := map[string]bool{PolicyDockerInDocker: pol.DockerInDocker, PolicyPublicPorts: pol.PublicPorts, PolicyOpenSignup: pol.OpenSignup, PolicyGVisor: pol.GVisor}
	rows := make([]policyRow, len(policyDefs))
	for i, p := range policyDefs {
		p.On = on[p.Key]
		rows[i] = p
	}
	return rows, pol
}

// admin renders host meters, webforge.yml, policies, providers, users and all workspaces.
func (h *Handler) admin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	policies, pol := h.policyRows(r)
	d := map[string]any{"Policies": policies}

	if h.d.HostStats != nil {
		if hs, err := h.d.HostStats(ctx); err == nil {
			cpuUsed := hs.CPUPercent * float64(hs.CPUs) / 100
			ms := []meter{
				{Label: "CPU", Value: fmt.Sprintf("%s / %d cores", trimFloat(cpuUsed), hs.CPUs), Pct: pct(cpuUsed, float64(hs.CPUs))},
				{Label: "Memory", Value: fmt.Sprintf("%s / %s GB", trimFloat(float64(hs.MemUsedMB)/1024), trimFloat(float64(hs.MemTotalMB)/1024)), Pct: pct(float64(hs.MemUsedMB), float64(hs.MemTotalMB))},
				{Label: "Disk", Value: fmt.Sprintf("%d / %d GB", hs.DiskUsedGB, hs.DiskTotalGB), Pct: pct(float64(hs.DiskUsedGB), float64(hs.DiskTotalGB))},
			}
			for i := range ms {
				ms[i].Bar = meterBar(ms[i].Pct)
			}
			run := meter{Label: "Running", Value: fmt.Sprint(hs.RunningCount), Bar: "bg-dot-running", Pct: 100}
			if pol.MaxRunning > 0 {
				run.Value = fmt.Sprintf("%d / %d max", hs.RunningCount, pol.MaxRunning)
				run.Pct = pct(float64(hs.RunningCount), float64(pol.MaxRunning))
			}
			d["Meters"] = append(ms, run)
		} else {
			h.log.Warn("host stats", "err", err)
		}
	}

	yml, err := h.d.Store.AdminConfig(ctx)
	if err != nil {
		h.serverError(w, r, err)
		return
	}
	d["YAML"] = yml

	provs, _ := h.d.Store.Providers(ctx)
	var provRows []map[string]string
	for _, p := range provs {
		provRows = append(provRows, map[string]string{"Host": hostOf(p.BaseURL), "Kind": kindName(p.Kind)})
	}
	d["Providers"] = provRows

	all, _ := h.d.Store.Workspaces(ctx, 0)
	perOwner := map[int64]int{}
	for _, ws := range all {
		perOwner[ws.OwnerID]++
	}
	uq := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("uq")))
	d["UQ"] = r.URL.Query().Get("uq")
	names := map[int64]string{}
	if h.d.Admin != nil {
		users, _ := h.d.Admin.Users(ctx)
		var rows []userRow
		for _, u := range users {
			names[u.User.ID] = u.Login
			if uq != "" && !strings.Contains(strings.ToLower(u.Login+" "+u.User.Email), uq) {
				continue
			}
			role := "Member"
			if u.User.IsAdmin {
				role = "Admin"
			}
			n := perOwner[u.User.ID]
			meta := fmt.Sprintf("%s · %d workspaces", role, n)
			if n == 1 {
				meta = fmt.Sprintf("%s · 1 workspace", role)
			}
			rows = append(rows, userRow{AdminUser: u, Meta: meta})
		}
		d["Users"] = rows
	}

	var wsRows []adminWSRow
	for _, ws := range all {
		owner := names[ws.OwnerID]
		if owner == "" {
			if u, err := h.d.Store.UserByID(ctx, ws.OwnerID); err == nil {
				owner = u.DisplayName
			}
		}
		row := adminWSRow{W: ws, Owner: owner, Mem: "—", Disk: "—", Running: ws.State == core.StateRunning}
		if h.d.Runtime != nil {
			if use, err := h.d.Runtime.Usage(ctx, ws.ID); err == nil {
				if use.MemoryMB > 0 {
					row.Mem = trimFloat(float64(use.MemoryMB)/1024) + " GB"
				}
				row.Disk = trimFloat(use.DiskUsedGB) + " GB"
			}
		}
		wsRows = append(wsRows, row)
	}
	d["Workspaces"] = wsRows
	d["Kinds"] = []core.ProviderKind{core.ProviderGitHub, core.ProviderGitLab, core.ProviderForgejo, core.ProviderGitea}
	h.render(w, r, http.StatusOK, "admin", "", h.page(w, r, "Instance admin", "admin", d))
}

func (h *Handler) validate(yml string) []string {
	if h.d.ValidateConfig == nil {
		return nil
	}
	return h.d.ValidateConfig(yml)
}

// validateAdminConfig reports errors without saving.
func (h *Handler) validateAdminConfig(w http.ResponseWriter, r *http.Request) {
	errs := h.validate(r.PostFormValue("yaml"))
	h.configResult(w, r, errs, "webforge.yml is valid. 0 errors, 0 warnings.")
}

// saveAdminConfig validates server-side and only saves a valid file.
func (h *Handler) saveAdminConfig(w http.ResponseWriter, r *http.Request) {
	yml := r.PostFormValue("yaml")
	errs := h.validate(yml)
	if len(errs) == 0 {
		if err := h.d.Store.SaveAdminConfig(r.Context(), yml); err != nil {
			h.fail(w, r, err)
			return
		}
	}
	h.configResult(w, r, errs, "Saved. Changes apply to each workspace on its next rebuild.")
}

// configResult renders the error list under the editor (htmx) or redirects with a flash.
func (h *Handler) configResult(w http.ResponseWriter, r *http.Request, errs []string, okMsg string) {
	if !isHX(r) {
		msg := okMsg
		if len(errs) > 0 {
			msg = "webforge.yml has errors: " + strings.Join(errs, "; ")
		}
		h.done(w, r, "/admin", msg)
		return
	}
	var b strings.Builder
	b.WriteString(`<div id="config-errors" hx-swap-oob="true">`)
	if len(errs) > 0 {
		b.WriteString(`<ul class="banner banner-error m-0 mx-4 mb-4 pl-8 flex flex-col gap-1">`)
		for _, e := range errs {
			b.WriteString("<li>" + htmlEscape(e) + "</li>")
		}
		b.WriteString("</ul>")
	}
	b.WriteString("</div>")
	msg := okMsg
	if len(errs) > 0 {
		msg = fmt.Sprintf("webforge.yml has %d error(s). Nothing was saved.", len(errs))
	}
	h.toast(w, msg, b.String())
}

// togglePolicy flips one policy switch and re-renders it.
func (h *Handler) togglePolicy(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	known := false
	for _, p := range policyDefs {
		known = known || p.Key == key
	}
	if !known || h.d.Policies == nil {
		h.notFound(w, r)
		return
	}
	on := r.PostFormValue("on") == "true"
	if err := h.d.Policies.Set(r.Context(), key, on); err != nil {
		h.fail(w, r, err)
		return
	}
	h.adminRefresh(w, r, "Policy updated.")
}

// adminRefresh answers an htmx admin write with the re-rendered page (the
// caller hx-selects its section) and a toast via HX-Trigger.
func (h *Handler) adminRefresh(w http.ResponseWriter, r *http.Request, msg string) {
	if !isHX(r) {
		h.done(w, r, "/admin", msg)
		return
	}
	trig, _ := json.Marshal(map[string]string{"wf-toast": msg})
	w.Header().Set("HX-Trigger", string(trig))
	h.admin(w, r)
}

func (h *Handler) addProvider(w http.ResponseWriter, r *http.Request) {
	kind := core.ProviderKind(r.PostFormValue("kind"))
	base := strings.TrimRight(strings.TrimSpace(r.PostFormValue("base_url")), "/")
	u, err := url.Parse(base)
	if kindName(kind) == string(kind) || err != nil || u.Scheme != "https" || u.Host == "" || r.PostFormValue("client_id") == "" || r.PostFormValue("client_secret") == "" {
		h.done(w, r, "/admin", "Provider needs a type, an https base URL, a client ID and a secret.")
		return
	}
	if h.d.Admin == nil {
		h.notFound(w, r)
		return
	}
	p := core.GitProvider{Kind: kind, BaseURL: base, OAuthClientID: r.PostFormValue("client_id"), OAuthClientSecret: r.PostFormValue("client_secret")}
	if err := h.d.Admin.AddProvider(r.Context(), p); err != nil {
		h.fail(w, r, err)
		return
	}
	h.done(w, r, "/admin", kindName(kind)+" at "+u.Host+" added.")
}

func (h *Handler) userAction(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "uid")
	action := r.PathValue("action")
	if !ok || h.d.Admin == nil || (action != "disable" && action != "enable") {
		h.notFound(w, r)
		return
	}
	if me, _ := h.d.CurrentUser(r); me.ID == id {
		h.done(w, r, "", "You can't disable your own account.")
		return
	}
	if err := h.d.Admin.SetUserDisabled(r.Context(), id, action == "disable"); err != nil {
		h.fail(w, r, err)
		return
	}
	h.adminRefresh(w, r, "User "+action+"d.")
}

// forceStop stops any user's running workspace from the admin table.
func (h *Handler) forceStop(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r, "id")
	if !ok {
		h.notFound(w, r)
		return
	}
	me, _ := h.d.CurrentUser(r)
	if err := h.d.Lifecycle.Stop(r.Context(), me, id); err != nil {
		h.fail(w, r, err)
		return
	}
	h.adminRefresh(w, r, "Stopped. Files on the volume are kept.")
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;").Replace(s)
}
