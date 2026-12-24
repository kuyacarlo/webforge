package e2e

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5"

	"webforge/internal/core"
	"webforge/internal/provider/providertest"
)

// e2eEnv is one booted webforge server: the real binary on a fresh database
// schema, a fake Git host behind git-http-backend and the runtime dir. Tests
// declare their own repos through newE2E's setup callback.
type e2eEnv struct {
	t          *testing.T
	h          *harness
	fake       *providertest.Fake
	conn       *pgx.Conn
	dsn        string
	dockerHost string
}

// newE2E boots the real binary with the given platform config. setup runs
// first with the fake Git host and the bare-repo root, so the repos exist
// before the server starts.
func newE2E(t *testing.T, cfgYAML string, setup func(fake *providertest.Fake, gitRoot string)) *e2eEnv {
	t.Helper()
	if os.Getenv("WEBFORGE_E2E") != "1" {
		t.Skip("set WEBFORGE_E2E=1 (plus WEBFORGE_TEST_DATABASE_URL and DOCKER_HOST) to run the Podman end-to-end tests")
	}
	dockerHost := os.Getenv("DOCKER_HOST")
	if dockerHost == "" || os.Getenv("WEBFORGE_TEST_DATABASE_URL") == "" {
		t.Fatal("WEBFORGE_TEST_DATABASE_URL and DOCKER_HOST are required")
	}
	work := os.Getenv("WEBFORGE_E2E_DIR")
	if work == "" {
		work = t.TempDir()
	}
	cleanupEngine(t) // leftovers of an aborted run
	t.Cleanup(func() { cleanupEngine(t) })

	// Fixture repos on a git smart-HTTP server behind the fake GitHub.
	fake := providertest.New(t, core.ProviderGitHub)
	gitRoot := filepath.Join(work, "git")
	setup(fake, gitRoot)
	frontPort := serveFront(t, fake, gitRoot)
	providerURL := fmt.Sprintf("http://%s:%d", hostAlias, frontPort)

	// The host cannot resolve host.containers.internal: an HTTP proxy for the
	// webforge process maps it to loopback, so the server and the containers
	// use the same provider URL.
	proxyURL := serveAliasProxy(t)

	// Binary, runtime dir, config, database schema.
	root, _ := filepath.Abs("..")
	bin := filepath.Join(work, "webforge")
	run(t, root, "go", "build", "-o", bin, "./cmd/webforge")
	runtimeDir := filepath.Join(work, "runtime")
	run(t, root, "scripts/build-runtime.sh", runtimeDir)
	cfgPath := filepath.Join(work, "webforge.yml")
	os.WriteFile(cfgPath, []byte(cfgYAML), 0o600)
	dsn := freshSchema(t)
	dataDir := filepath.Join(work, "data")

	port := freePort(t)
	key := make([]byte, 32)
	rand.Read(key)
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "XDG_RUNTIME_DIR=" + os.Getenv("XDG_RUNTIME_DIR"),
		"WEBFORGE_DOMAIN=" + domain,
		"WEBFORGE_LISTEN=" + fmt.Sprintf("0.0.0.0:%d", port),
		"WEBFORGE_DATABASE_URL=" + dsn,
		"WEBFORGE_SECRET_KEY=" + base64.StdEncoding.EncodeToString(key),
		"WEBFORGE_DATA_DIR=" + dataDir,
		"WEBFORGE_RUNTIME_DIR=" + runtimeDir,
		"WEBFORGE_CONFIG=" + cfgPath,
		"WEBFORGE_SECURE_COOKIES=false",
		"WEBFORGE_ENGINE_PREFIX=" + prefix,
		"WEBFORGE_GITHUB_CLIENT_ID=" + fake.ClientID,
		"WEBFORGE_GITHUB_CLIENT_SECRET=" + fake.ClientSecret,
		"WEBFORGE_GITHUB_URL=" + providerURL,
		"DOCKER_HOST=" + dockerHost,
		"HTTP_PROXY=" + proxyURL,
	}
	logPath := filepath.Join(work, "webforge.log")
	startServer(t, bin, env, logPath)
	h := newHarness(t, port, logPath, dataDir)
	h.waitHealthy()

	conn, err := pgx.Connect(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return &e2eEnv{t: t, h: h, fake: fake, conn: conn, dsn: dsn, dockerHost: dockerHost}
}

// builtImage reads the image the service recorded for a workspace.
func (e *e2eEnv) builtImage(wsID int64) string {
	e.t.Helper()
	var img string
	if err := e.conn.QueryRow(context.Background(),
		`SELECT resolved_json->>'built_image' FROM workspace_configs WHERE workspace_id = $1`, wsID).Scan(&img); err != nil {
		e.t.Fatalf("built image for workspace %d: %v", wsID, err)
	}
	return img
}

// buildLog reads the persisted log of a workspace's latest build.
func (e *e2eEnv) buildLog(wsID int64) string {
	e.t.Helper()
	var ref string
	if err := e.conn.QueryRow(context.Background(),
		`SELECT log_ref FROM builds WHERE workspace_id = $1 ORDER BY id DESC LIMIT 1`, wsID).Scan(&ref); err != nil {
		e.t.Fatalf("latest build for workspace %d: %v", wsID, err)
	}
	raw, err := os.ReadFile(ref)
	if err != nil {
		e.t.Fatalf("read build log %s: %v", ref, err)
	}
	return string(raw)
}
