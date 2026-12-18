package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"webforge/internal/agentapi"
	"webforge/internal/api/account"
	"webforge/internal/api/workspaces"
	"webforge/internal/appconfig"
	"webforge/internal/auth"
	"webforge/internal/buildlog"
	"webforge/internal/config"
	"webforge/internal/config/devcontainercli"
	"webforge/internal/core"
	"webforge/internal/engine"
	"webforge/internal/idle"
	"webforge/internal/imagegc"
	"webforge/internal/provider"
	"webforge/internal/proxy"
	"webforge/internal/secretbox"
	"webforge/internal/store"
	"webforge/internal/workspace"
	"webforge/migrations"
)

//go:embed default-webforge.yml
var defaultWebforgeYML []byte

// envEnginePrefix names engine objects, so two instances (or tests) can
// share one engine.
const envEnginePrefix = "WEBFORGE_ENGINE_PREFIX"

// envAgentAPIURL overrides where in-workspace agents send heartbeats.
const envAgentAPIURL = "WEBFORGE_AGENT_API_URL"

// run loads config from getenv, wires every component and serves on ln
// (nil = listen on WEBFORGE_LISTEN) until ctx ends.
func run(ctx context.Context, getenv func(string) string, ln net.Listener) error {
	log := slog.Default()
	cfg, err := appconfig.Load(getenv)
	if err != nil {
		return err
	}
	prefix, err := enginePrefix(strings.TrimSpace(getenv(envEnginePrefix)))
	if err != nil {
		return err
	}

	// Postgres, migrations, sealed secrets.
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer pool.Close()
	db := stdlib.OpenDBFromPool(pool)
	err = migrations.Up(ctx, db)
	db.Close()
	if err != nil {
		return err
	}
	box, err := secretbox.New(cfg.SecretKey)
	if err != nil {
		return err
	}
	st := store.New(pool, box)

	// First-boot data: provider rows from env, webforge.yml into admin_config.
	for _, p := range cfg.Providers {
		if _, err := st.UpsertProvider(ctx, core.GitProvider{Kind: p.Kind, BaseURL: p.BaseURL,
			OAuthClientID: p.ClientID, OAuthClientSecret: p.ClientSecret}); err != nil {
			return fmt.Errorf("seed provider %s: %w", p.Kind, err)
		}
	}
	if err := seedAdminConfig(ctx, st, cfg.ConfigPath); err != nil {
		return err
	}
	base := storeBase(st)

	// Auth sees the store through the disabled-user and sign-up checks.
	flags := &flagFile{path: flagPath(cfg)}
	accounts := users{pool: pool, store: st}
	a, err := auth.New(auth.Config{Store: authStore{Store: st, users: accounts, flags: flags}, Box: box,
		BaseURL: cfg.DashboardURL(), SecureCookies: cfg.SecureCookies, LogoutPath: "/signed-out"})
	if err != nil {
		return err
	}
	hostFor := func(ctx context.Context, providerID int64) (core.GitHost, error) {
		p, err := st.ProviderByID(ctx, providerID)
		if err != nil {
			return nil, err
		}
		return provider.New(p, nil)
	}

	// Container engine, build log and the workspace lifecycle.
	eng, err := engine.New(engine.Options{Host: cfg.DockerHost})
	if err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	defer eng.Close()
	pingCtx, cancelPing := context.WithTimeout(ctx, 5*time.Second)
	if err := eng.Ping(pingCtx); err != nil {
		log.Warn("container engine unreachable; workspaces will fail until it is up", "docker_host", cfg.DockerHost, "err", err)
	}
	cancelPing()
	var cli cliBuilder
	if r, err := devcontainercli.Detect(); err != nil {
		log.Warn("@devcontainers/cli not found; image builds will fail", "err", err)
	} else {
		r.Env = append(r.Env, "DOCKER_HOST="+cfg.DockerHost)
		cli = r
	}
	if ln == nil {
		if ln, err = net.Listen("tcp", cfg.Listen); err != nil {
			return err
		}
	}
	blog := buildlog.New(cfg.DataDir, 0)
	svc := workspace.New(workspace.Config{
		Store: st, Engine: eng, Log: blog, Hosts: hostFor,
		Resolver: resolverAdapter{base: base},
		Runner: runnerAdapter{cli: cli, run: publishingRun(cfg.DockerHost), ports: st.Ports, key: cfg.SecretKey, prefix: prefix,
			imageExists: eng.ImageExists,
			apiURL:      agentAPIURL(getenv, ln.Addr())},
		RuntimeDir: cfg.RuntimeDir,
		Prefix:     prefix,
	})
	defer svc.Wait()

	// Background: idle reaper and expired-session cleanup.
	idleTimeout := 30 * time.Minute
	if b, err := base(ctx); err == nil && b.Locked.IdleTimeout > 0 {
		idleTimeout = b.Locked.IdleTimeout
	}
	reaper := idle.New(st, idleStopper{svc}, idleTimeout)
	bg, stopBG := context.WithCancel(ctx)
	defer stopBG()
	go reaper.Run(bg, 30*time.Second)
	// Image GC: collect ws-<id> orphans and unreferenced prebuild tags daily.
	go every(bg, 24*time.Hour, func(ctx context.Context) {
		res, err := imagegc.Run(ctx, imageGC{eng}, st, imagegc.Options{Prefix: prefix})
		if err != nil {
			log.Error("image gc", "err", err)
			return
		}
		if len(res.Removed) > 0 {
			log.Info("image gc", "scanned", res.Scanned, "removed", len(res.Removed), "kept", res.Kept, "tags", res.Removed)
		}
	})
	go every(bg, time.Hour, func(ctx context.Context) {
		if _, err := st.DeleteExpiredSessions(ctx); err != nil {
			log.Error("delete expired sessions", "err", err)
		}
	})

	// Dashboard mux: auth, JSON API, agent endpoint, UI; behind session + CSRF.
	agent := agentapi.New(cfg.SecretKey, st)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", health(pool))
	a.Routes(mux)
	account.New(st, a, func(p core.GitProvider) (core.GitHost, error) { return provider.New(p, nil) }).Routes(mux)
	(&workspaces.Handler{Lifecycle: svc, Store: st, Log: blog, PortPolicy: portPolicy(base)}).Routes(mux)
	agent.Routes(mux)
	mountUI(mux, uiDeps{Config: cfg, Pool: pool, Store: st, Auth: a, Lifecycle: svc, Engine: eng, Log: blog,
		Idle: reaper, IdleTimeout: idleTimeout, Agent: agent, Base: base, Flags: flags, Hosts: hostFor, Logger: log})

	px, err := proxy.New(proxy.Options{
		Domain: cfg.Domain, DashboardHost: cfg.DashboardHost, Secure: cfg.SecureCookies, Key: cfg.SecretKey,
		Dashboard: a.Middleware(mux), SessionCookie: a.SessionCookieName(),
		Workspaces: st, Users: st, Ports: st, Addrs: eng, Sessions: a,
		Orgs:   proxy.GitOrgs{Conns: a, Host: func(id int64) (core.GitHost, error) { return hostFor(context.Background(), id) }},
		Policy: proxy.PolicyFunc(func(ctx context.Context) core.Visibility { return maxVisibility(ctx, base) }),
		Logger: log,
	})
	if err != nil {
		return err
	}

	// Internal hosts (agents, health checks) bypass the Host dispatch.
	internal := http.NewServeMux()
	internal.HandleFunc("GET /healthz", health(pool))
	agent.Routes(internal)
	internal.Handle("/", px)

	srv := &http.Server{
		Handler:           topHandler(cfg, px, internal),
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return context.WithoutCancel(ctx) },
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Info("webforge listening", "addr", ln.Addr().String(), "dashboard", cfg.DashboardURL())
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shut); err != nil {
		return err
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// publishingRun starts a workspace container through an engine client that
// publishes the given ports; engine.Options fixes them per client.
func publishingRun(host string) func(context.Context, core.ContainerSpec, []int) (string, error) {
	return func(ctx context.Context, spec core.ContainerSpec, publish []int) (string, error) {
		e, err := engine.New(engine.Options{Host: host, PublishPorts: publish})
		if err != nil {
			return "", err
		}
		defer e.Close()
		return e.Run(ctx, spec)
	}
}

// topHandler sends the dashboard and *.ws hosts to the proxy and every
// other host (container-internal names, localhost) to the internal mux.
func topHandler(cfg appconfig.Config, px, internal http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.TrimSuffix(strings.ToLower(r.Host), ".")
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host == cfg.DashboardHost || strings.HasSuffix(host, cfg.WorkspaceSuffix()) {
			px.ServeHTTP(w, r)
			return
		}
		internal.ServeHTTP(w, r)
	})
}

// seedAdminConfig stores webforge.yml on first boot only: WEBFORGE_CONFIG
// when set, else the built-in default. Later edits live in the database.
func seedAdminConfig(ctx context.Context, st interface {
	AdminConfig(ctx context.Context) (string, error)
	SaveAdminConfig(ctx context.Context, yml string) error
}, path string) error {
	cur, err := st.AdminConfig(ctx)
	switch {
	case err == nil && strings.TrimSpace(cur) != "":
		return nil
	case err != nil && !errors.Is(err, core.ErrNotFound):
		return fmt.Errorf("admin config: %w", err)
	}
	yml, src := defaultWebforgeYML, "built-in default"
	if path != "" {
		if yml, err = os.ReadFile(path); err != nil {
			return fmt.Errorf("WEBFORGE_CONFIG: %w", err)
		}
		src = path
	}
	if _, err := config.ParseBase(yml); err != nil {
		return fmt.Errorf("webforge.yml (%s): %w", src, err)
	}
	return st.SaveAdminConfig(ctx, string(yml))
}

// agentAPIURL is the heartbeat base URL handed to workspaces: the override,
// else the host gateway name rootless Podman and Docker Desktop provide.
func agentAPIURL(getenv func(string) string, addr net.Addr) string {
	if v := strings.TrimSpace(getenv(envAgentAPIURL)); v != "" {
		return strings.TrimRight(v, "/")
	}
	_, port, _ := net.SplitHostPort(addr.String())
	return "http://host.containers.internal:" + port
}

// visRank orders visibilities from most to least restrictive.
var visRank = map[core.Visibility]int{core.VisPrivate: 0, core.VisOrg: 1, core.VisPublic: 2}

// maxVisibility is locked.portVisibility.max; private when it cannot be read.
func maxVisibility(ctx context.Context, base baseSource) core.Visibility {
	b, err := base(ctx)
	if err != nil {
		return core.VisPrivate
	}
	return b.Locked.PortVisibility.Max
}

// portPolicy refuses visibilities above the admin ceiling.
func portPolicy(base baseSource) workspaces.PortPolicy {
	return func(ctx context.Context, _ core.Workspace, v core.Visibility) error {
		max := maxVisibility(ctx, base)
		if visRank[v] > visRank[max] {
			return fmt.Errorf("%w: port visibility above %s is disabled by the admin", core.ErrForbidden, max)
		}
		return nil
	}
}

// idleStopper adapts the workspace service to the reaper.
type idleStopper struct{ svc *workspace.Service }

func (s idleStopper) StopIdle(ctx context.Context, id int64) error {
	return s.svc.StopIdle(ctx, id, "idle timeout")
}

// health answers 200 when the database responds.
func health(pool *pgxpool.Pool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := pool.Ping(ctx); err != nil {
			http.Error(w, "database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write([]byte("ok\n"))
	}
}

// every runs fn now and then on each tick until ctx ends.
func every(ctx context.Context, d time.Duration, fn func(context.Context)) {
	t := time.NewTicker(d)
	defer t.Stop()
	for {
		fn(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
