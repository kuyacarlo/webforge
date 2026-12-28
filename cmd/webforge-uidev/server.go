package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"webforge/internal/core"
	"webforge/internal/store/memstore"
	"webforge/internal/web"
)

// Sample values. The domain is the owner's homelab name used on the design
// canvas; it is a placeholder for the real instance domain.
const (
	sampleDomain = "kuyacarlo.dev" // PLACEHOLDER: instance/product domain (owner's call)
	csrfToken    = "uidev-csrf-token"
	signedOutCk  = "uidev_signed_out"
)

// app holds the seeded store and the fakes shared by the handlers.
type app struct {
	mu     sync.Mutex
	kept   map[int64]time.Time // workspace -> last Keep running press
	st     *memstore.Store
	me     core.User
	logs   *buildLogs
	lc     *lifecycle
	pol    *policies
	usage  map[string]web.Usage
	hooks  map[string][]web.HookRun
	logger *slog.Logger
}

func newServer(logger *slog.Logger) http.Handler {
	return newServerAt(logger, "/app")
}

func newServerAt(logger *slog.Logger, basePath string) http.Handler {
	_, h := build(logger)
	prefixed, err := appPrefix(h, basePath)
	if err != nil {
		panic(err)
	}
	return prefixed
}

// build seeds the sample data and wires the UI plus the fake auth and engine routes.
func build(logger *slog.Logger) (*app, http.Handler) {
	a := seed(logger)
	h := web.New(web.Deps{
		Store:     uiStore{a.st, a},
		Lifecycle: a.lc,
		CSRFToken: func(*http.Request) string { return csrfToken },
		CurrentUser: func(r *http.Request) (core.User, bool) {
			if c, err := r.Cookie(signedOutCk); err == nil && c.Value == "1" {
				return core.User{}, false
			}
			return a.me, true
		},
		HostStats:      a.hostStats,
		IdleWarning:    a.idleWarning,
		ValidateConfig: validateYAML,
		Policies:       a.pol,
		Repos:          repos{},
		Admin:          admin{a.st},
		Runtime:        runtime{a},
		IDEURL:         func(core.Workspace) string { return "/uidev/editor" },
		PortURL: func(w core.Workspace, p core.Port) string {
			if p.Port == 5432 {
				return "" // database port: reachable inside the workspace only
			}
			return fmt.Sprintf("https://%d-%s.ws.%s", p.Port, w.Name, sampleDomain)
		},
		Logger: logger,
	})
	mux := http.NewServeMux()
	h.Routes(mux)

	// Stand-ins for the auth lane and the engine's build stream.
	mux.HandleFunc("GET /auth/{provider}/login", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: signedOutCk, Path: "/", MaxAge: -1})
		http.Redirect(w, r, "/", http.StatusFound)
	})
	mux.HandleFunc("POST /auth/logout", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-CSRF-Token") != csrfToken && r.PostFormValue(web.CSRFField) != csrfToken {
			http.Error(w, "invalid CSRF token", http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: signedOutCk, Value: "1", Path: "/", HttpOnly: true})
		http.Redirect(w, r, "/signed-out", http.StatusSeeOther)
	})
	mux.HandleFunc("GET /api/workspaces/{id}/build/stream", a.stream)
	mux.HandleFunc("GET /uidev/editor", editor)
	return a, mux
}

// seed fills the store with the same sample data the design canvas shows.
func seed(logger *slog.Logger) *app {
	ctx := context.Background()
	st := memstore.New()
	gh := st.AddProvider(core.GitProvider{Kind: core.ProviderGitHub, BaseURL: "https://github.com", OAuthClientID: "Iv1.uidev"})
	fj := st.AddProvider(core.GitProvider{Kind: core.ProviderForgejo, BaseURL: "https://git." + sampleDomain, OAuthClientID: "uidev"})
	_ = fj

	me, _ := st.UpsertUserFromProvider(ctx, gh.ID, "kuya-carlo", "kuya-carlo", "carlo@"+sampleDomain, "")
	mara, _ := st.UpsertUserFromProvider(ctx, gh.ID, "mara-santos", "mara-santos", "mara@"+sampleDomain, "")
	aya, _ := st.UpsertUserFromProvider(ctx, gh.ID, "aya.m", "aya.m", "aya@"+sampleDomain, "")
	st.SetUserDisabled(ctx, aya.ID, true)
	st.SaveConnection(ctx, core.GitConnection{UserID: me.ID, ProviderID: gh.ID, ExternalLogin: "kuya-carlo", Scopes: []string{"read:user", "repo"}})
	st.SaveConnection(ctx, core.GitConnection{UserID: mara.ID, ProviderID: gh.ID, ExternalLogin: "mara-santos", Scopes: []string{"read:user", "repo"}})

	now := time.Now()
	a := &app{st: st, me: me, logs: newBuildLogs(), kept: map[int64]time.Time{}, pol: &policies{p: web.Policy{OpenSignup: true, IdleMaxMinutes: 60, MaxRunning: 4}}, logger: logger,
		usage: map[string]web.Usage{
			"para-po": {MemoryMB: 3174, DiskUsedGB: 6.2}, "webforge-api": {MemoryMB: 1434, DiskUsedGB: 3.8},
			"sgsite": {DiskUsedGB: 2.1}, "mangalake-etl": {DiskUsedGB: 9.4}, "freestack": {DiskUsedGB: 1.2}, "jeepney-map": {DiskUsedGB: 0.8},
		},
		hooks: map[string][]web.HookRun{"para-po": {
			{Name: "initializeCommand", Status: "skipped"},
			{Name: "onCreateCommand", Command: "pnpm install --frozen-lockfile", Status: "ok", Duration: 41 * time.Second},
			{Name: "updateContentCommand", Status: "skipped"},
			{Name: "postCreateCommand", Command: "pnpm db:migrate", Status: "ok", Duration: 6 * time.Second},
			{Name: "postStartCommand", Command: "docker compose up -d db", Status: "ok", Duration: 3 * time.Second},
		}},
	}
	a.lc = &lifecycle{app: a}

	type seedWS struct {
		name, repo, branch, size string
		state                    core.State
		last                     time.Duration
		owner                    int64
	}
	ws := map[string]core.Workspace{}
	for _, s := range []seedWS{
		{"para-po", "kuya-carlo/para-po", "main", "medium", core.StateRunning, 0, me.ID},
		{"webforge-api", "kuya-carlo/webforge", "feat/proxy", "small", core.StateRunning, 6 * time.Minute, me.ID},
		{"freestack", "freestackhq/freestack", "redesign", "small", core.StateBuilding, 0, me.ID},
		{"sgsite", "seekers-guild/sgsite", "main", "small", core.StateStopped, 26 * time.Hour, me.ID},
		{"mangalake-etl", "kuya-carlo/mangalake", "dev", "medium", core.StateFailed, 3 * 24 * time.Hour, me.ID},
		{"jeepney-map", "mara-santos/jeepney-map", "main", "small", core.StateStopped, 4 * 24 * time.Hour, mara.ID},
	} {
		w, _ := st.CreateWorkspace(ctx, core.Workspace{Name: s.name, OwnerID: s.owner, ProviderID: gh.ID, RepoFullName: s.repo, Branch: s.branch,
			CommitSHA: "3f9c2e1a7b", MachineSize: s.size, State: s.state, CreatedAt: now.Add(-30 * 24 * time.Hour), LastActiveAt: now.Add(-s.last)})
		ws[s.name] = w
	}

	pp := ws["para-po"].ID
	for _, p := range []core.Port{
		{WorkspaceID: pp, Port: 3000, Label: "Web app", Visibility: core.VisPrivate, Source: "forwardPorts"},
		{WorkspaceID: pp, Port: 5432, Label: "Postgres", Visibility: core.VisPrivate, Source: "forwardPorts"},
		{WorkspaceID: pp, Port: 8080, Visibility: core.VisPrivate, Source: "agent"},
	} {
		st.UpsertPort(ctx, p)
	}
	st.UpsertPort(ctx, core.Port{WorkspaceID: ws["webforge-api"].ID, Port: 8080, Label: "API", Visibility: core.VisPrivate, Source: "forwardPorts"})

	fields, _ := json.Marshal(resolveFields(true, "medium"))
	st.SaveConfig(ctx, pp, fields, nil, ".devcontainer/devcontainer.json")
	today := func(h, m int) time.Time {
		return time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
	}
	yesterday := now.AddDate(0, 0, -1)
	for _, e := range []core.Event{
		{Kind: "created", Message: "Created from kuya-carlo/para-po@main", CreatedAt: yesterday.Add(-time.Hour)},
		{Kind: "stopped", Message: "Auto-stopped after 30 min idle", CreatedAt: yesterday},
		{Kind: "build_finished", Message: "Build finished (cache hit, 47s)", CreatedAt: today(9, 30)},
		{Kind: "started", Message: "Workspace started", CreatedAt: today(9, 31)},
		{Kind: "port", Message: "Port 8080 detected by agent", CreatedAt: today(10, 42)},
	} {
		e.WorkspaceID = pp
		if e.CreatedAt.After(now) { // early in the day: keep the order, stay in the past
			e.CreatedAt = now.Add(-time.Duration(len(e.Message)) * time.Minute)
		}
		st.AddEvent(ctx, e)
	}

	st.SaveSettings(ctx, core.UserSettings{UserID: me.ID, DotfilesRepo: "github.com/kuya-carlo/dotfiles", DotfilesInstall: "./install.sh", DefaultSize: "medium", IdleMinutes: 30})
	for _, s := range []core.Secret{
		{Name: "DATABASE_URL", Value: "postgres://dev@localhost/para_po", ScopeRepo: ptr("kuya-carlo/para-po")},
		{Name: "MAPBOX_TOKEN", Value: "pk.uidev", ScopeRepo: ptr("kuya-carlo/para-po")},
		{Name: "NPM_TOKEN", Value: "npm_uidev"},
	} {
		s.UserID = me.ID
		st.PutSecret(ctx, s)
	}
	st.SaveAdminConfig(ctx, baseConfig)

	// freestack is mid-build and stays at onCreateCommand so the Building
	// screen always has something live; new workspaces build to completion.
	a.lc.startBuild(ws["freestack"].ID, true)
	return a
}

func ptr(s string) *string { return &s }

func (a *app) hostStats(ctx context.Context) (core.HostStats, error) {
	all, _ := a.st.Workspaces(ctx, 0)
	running := 0
	for _, w := range all {
		if w.State == core.StateRunning {
			running++
		}
	}
	return core.HostStats{CPUs: 8, CPUPercent: 41, MemTotalMB: 32768, MemUsedMB: 19046, DiskTotalGB: 500, DiskUsedGB: 170,
		RunningCount: running, EngineName: "podman", EngineVersion: "5.8.9"}, nil
}

// idleWarning shows the canvas banner on para-po until Keep running is pressed.
func (a *app) idleWarning(ctx context.Context, id int64) (web.Idle, error) {
	w, err := a.st.Workspace(ctx, id)
	if err != nil || w.Name != "para-po" {
		return web.Idle{}, err
	}
	a.mu.Lock()
	kept := time.Since(a.kept[id]) < 10*time.Minute
	a.mu.Unlock()
	if kept {
		return web.Idle{}, nil
	}
	return web.Idle{Warn: true, IdleMinutes: 25, StopInMinutes: 5}, nil
}

// uiStore records Keep running presses so the idle banner goes away.
type uiStore struct {
	*memstore.Store
	app *app
}

func (s uiStore) TouchActivity(ctx context.Context, id int64) error {
	s.app.mu.Lock()
	s.app.kept[id] = time.Now()
	s.app.mu.Unlock()
	return s.Store.TouchActivity(ctx, id)
}

const baseConfig = `# Applied to every workspace before the repo overlay
defaults:
  image: webforge/base:bookworm
  features:
    - ghcr.io/devcontainers/features/common-utils:2
    - ghcr.io/devcontainers/features/git:1
  ide: openvscode-server

# Repo devcontainer.json can never override these
locked:
  resources:
    sizes:
      small:  { cpu: 2, memory: 4Gi, disk: 10Gi }
      medium: { cpu: 4, memory: 8Gi, disk: 20Gi }
    maxPerUser: 2
  idleTimeout: 30m
  network: isolated
  portVisibility: { default: private, max: org }
  runArgs: deny           # ignore --privileged etc.

overlay:
  devcontainer: true      # read .devcontainer/ when present
  allowFeatures: ["ghcr.io/devcontainers/*"]
`

// validateYAML is a stand-in for the config lane's validator: it rejects
// tabs and unknown top-level keys, with line numbers.
func validateYAML(y string) []string {
	var errs []string
	known := map[string]bool{"defaults": true, "locked": true, "overlay": true}
	for i, line := range strings.Split(y, "\n") {
		if strings.Contains(line, "\t") {
			errs = append(errs, fmt.Sprintf("line %d: tabs are not allowed in YAML; indent with spaces", i+1))
			continue
		}
		if line == "" || line[0] == ' ' || line[0] == '#' {
			continue
		}
		key, _, ok := strings.Cut(line, ":")
		if !ok {
			errs = append(errs, fmt.Sprintf("line %d: expected \"key: value\"", i+1))
		} else if !known[key] {
			errs = append(errs, fmt.Sprintf("line %d: unknown top-level key %q (allowed: defaults, locked, overlay)", i+1, key))
		}
	}
	return errs
}
