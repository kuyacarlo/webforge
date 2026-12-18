package main

import (
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"webforge/internal/agentapi"
	"webforge/internal/appconfig"
	"webforge/internal/auth"
	"webforge/internal/buildlog"
	"webforge/internal/core"
	"webforge/internal/idle"
	"webforge/internal/store"
	"webforge/internal/web"
	"webforge/internal/workspace"
)

// uiDeps is everything the web UI needs from the wired server.
type uiDeps struct {
	Config      appconfig.Config
	Pool        *pgxpool.Pool
	Store       *store.Store
	Auth        *auth.Auth
	Lifecycle   *workspace.Service
	Engine      core.Engine
	Log         *buildlog.Log
	Idle        *idle.Reaper
	IdleTimeout time.Duration
	Agent       *agentapi.Server
	Base        baseSource
	Flags       *flagFile
	Hosts       func(ctx context.Context, providerID int64) (core.GitHost, error)
	Logger      *slog.Logger
}

// mountUI registers the web UI (internal/web) on the dashboard mux, inside
// the auth middleware. Its catch-all "/" serves the 404 page; every API and
// auth route uses a more specific pattern, so they still win.
func mountUI(mux *http.ServeMux, d uiDeps) {
	web.New(web.Deps{
		Store:     d.Store,
		Lifecycle: d.Lifecycle,
		CSRFToken: auth.CSRFToken,
		LoginURL:  func(p core.GitProvider) string { return "/auth/" + string(p.Kind) + "/login" },

		HostStats:      d.Engine.HostStats,
		IdleWarning:    idleWarning(d.Idle, d.Store, d.IdleTimeout, time.Now),
		ValidateConfig: validateConfig,
		Policies:       policies{base: d.Base, admin: d.Store, flags: d.Flags},
		Repos:          repos{store: d.Store, conn: d.Auth.Connection, host: d.Hosts},
		Admin:          users{pool: d.Pool, store: d.Store},
		Runtime:        runtimeInfo{store: d.Store, agentHooks: d.Agent.Hooks},

		IDEURL:  ideURL(d.Config),
		PortURL: portURL(d.Config),
		Logger:  d.Logger,
	}).Routes(mux)
}

// flagPath is where instance switches without a webforge.yml field live.
func flagPath(cfg appconfig.Config) string { return filepath.Join(cfg.DataDir, "flags.json") }
