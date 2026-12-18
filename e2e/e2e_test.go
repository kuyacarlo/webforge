// Package e2e drives the real webforge binary on rootless Podman: a local
// fake GitHub (OAuth + API) fronts real git repos served by git-http-backend,
// workspaces build through @devcontainers/cli, and every browser request
// goes through the proxy with Host headers (no DNS, no TLS).
//
// Run: WEBFORGE_E2E=1 WEBFORGE_TEST_DATABASE_URL=... DOCKER_HOST=unix:///run/user/1000/podman/podman.sock \
//
//	go test -count=1 -timeout 60m -v ./e2e/
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/cookiejar"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"webforge/internal/core"
	"webforge/internal/provider/providertest"
)

const (
	domain = "example.test"
	dash   = "http://webforge." + domain
	prefix = "wftest-integration-"
	// hostAlias is how containers reach services on the host (rootless Podman).
	hostAlias = "host.containers.internal"
)

// e2eConfig is the platform layer for the run. The base image is a stand-in:
// the real default (webforge/base:bookworm) is an owner placeholder.
const e2eConfig = `defaults:
  image: docker.io/library/debian:bookworm-slim
  features: []
  ide: openvscode-server
locked:
  resources:
    sizes:
      small: { cpu: 1, memory: 2Gi, disk: 10Gi }
    maxPerUser: 2
  idleTimeout: 3m
  network: isolated
  portVisibility: { default: private, max: org }
  runArgs: deny
overlay:
  devcontainer: true
  allowFeatures: ["ghcr.io/devcontainers/*"]
`

// appDevcontainer: image + 2 features + postCreateCommand + forwardPorts,
// asking for more CPU than the locked size.
const appDevcontainer = `{
  "image": "docker.io/library/node:22-bookworm-slim",
  "features": {
    "ghcr.io/devcontainers/features/common-utils:2": {"installZsh": false, "installOhMyZsh": false, "upgradePackages": false, "username": "none"},
    "ghcr.io/devcontainers/features/git:1": {"version": "os-provided", "ppa": false}
  },
  "hostRequirements": {"cpus": 8},
  "forwardPorts": [3000],
  "postCreateCommand": "echo created > .wf-created",
  "postStartCommand": "nohup node -e \"require('http').createServer((q,s)=>s.end('hello from 3000')).listen(3000)\" > /tmp/app.log 2>&1 &"
}
`

func TestPodmanEndToEnd(t *testing.T) {
	if os.Getenv("WEBFORGE_E2E") != "1" {
		t.Skip("set WEBFORGE_E2E=1 (plus WEBFORGE_TEST_DATABASE_URL and DOCKER_HOST) to run the Podman end-to-end test")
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
	makeRepo(t, gitRoot, "acme/app", map[string]string{"README.md": "# app\n", ".devcontainer/devcontainer.json": appDevcontainer})
	makeRepo(t, gitRoot, "acme/plain", map[string]string{"README.md": "# plain\n"})
	fake.Repos = []providertest.Repo{
		{FullName: "acme/app", DefaultBranch: "main", Private: true, Branches: []string{"main"},
			Files: map[string]string{"main:.devcontainer/devcontainer.json": appDevcontainer}},
		{FullName: "acme/plain", DefaultBranch: "main", Private: true, Branches: []string{"main"}},
	}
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
	os.WriteFile(cfgPath, []byte(e2eConfig), 0o600)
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

	owner := h.signIn(fake, "octo")
	other := h.signIn(fake, "hubot")
	provID := h.providerID(owner)

	// Both builds run at the same time on the engine.
	app := h.create(owner, provID, "acme/app")
	plain := h.create(owner, provID, "acme/plain")
	t.Logf("workspaces: app=%s (%d) plain=%s (%d)", app.Name, app.ID, plain.Name, plain.ID)

	stopKeep := h.keepAlive(owner, app.ID, plain.ID)
	h.waitState(owner, plain.ID, "running", 20*time.Minute)
	h.waitState(owner, app.ID, "running", 25*time.Minute)

	report := map[string]string{}
	check := func(item string, fn func() error) {
		if err := fn(); err != nil {
			report[item] = "FAIL: " + err.Error()
			t.Errorf("%s: %v", item, err)
		} else {
			report[item] = "PASS"
		}
	}

	// 1. No devcontainer: the base image, and the IDE through the proxy.
	check("no devcontainer boots on the base image and opens the IDE", func() error {
		img := inspect(t, plain.Name, "{{.ImageName}}")
		if !strings.Contains(img, prefix+"ws-") {
			return fmt.Errorf("container image %q", img)
		}
		return h.eventually(2*time.Minute, func() error {
			code, body := h.browse(owner, "http://"+plain.Name+".ws."+domain+"/")
			if code != 200 || !strings.Contains(strings.ToLower(body), "workbench") {
				return fmt.Errorf("IDE = %d %.120q", code, body)
			}
			return nil
		})
	})

	// 2. Devcontainer: features installed, postCreate ran, Config tab layers.
	check("devcontainer builds and the Config tab shows the layer of every field", func() error {
		if out := execIn(t, app.Name, "sh", "-c", "git --version && cat /workspaces/*/.wf-created"); !strings.Contains(out, "git version") || !strings.Contains(out, "created") {
			return fmt.Errorf("features/postCreate: %q", out)
		}
		// The CLI bakes devcontainer.metadata into the image only when the
		// build has devcontainer content (features, lifecycle); the app repo
		// qualifies, the plain one does not.
		appImg := inspect(t, app.Name, "{{.ImageName}}")
		if base := inspectImage(t, appImg, `{{index .Labels "devcontainer.metadata"}}`); base == "" {
			return fmt.Errorf("built image %s has no devcontainer metadata", appImg)
		}
		code, page := h.browse(owner, fmt.Sprintf("%s/w/%d?tab=config", dash, app.ID))
		if code != 200 {
			return fmt.Errorf("/w/%d = %d", app.ID, code)
		}
		for _, re := range []string{
			`image: docker.io/library/node:22-bookworm-slim\s*<span[^>]*># devcontainer`,
			`features: [^<]*common-utils[^<]*git[^<]*<span[^>]*># devcontainer`,
			`forwardPorts: [^<]*3000[^<]*<span[^>]*># devcontainer`,
			`postCreateCommand: [^<]*<span[^>]*># devcontainer`,
			`resources.cpu: 1 vCPU\s*<span[^>]*># platform, locked`,
			`idleTimeout: [^<]*<span[^>]*># platform, locked`,
		} {
			if !regexp.MustCompile(re).MatchString(page) {
				return fmt.Errorf("Config tab lacks %s", re)
			}
		}
		return nil
	})

	// 3. CPU cap: noted in the build log and enforced on the container.
	check("CPU above the locked size is capped and the log says so", func() error {
		if nano := inspect(t, app.Name, "{{.HostConfig.NanoCpus}}"); nano != "1000000000" {
			return fmt.Errorf("NanoCpus = %s", nano)
		}
		log := h.buildLogs()
		if !regexp.MustCompile(`(?i)note: .*cpu.*cap|note: .*cap.*cpu`).MatchString(log) {
			return fmt.Errorf("no CPU cap note in the build log")
		}
		return nil
	})

	// 4. Port 3000: owner through the proxy, nobody else.
	portURL := "http://3000-" + app.Name + ".ws." + domain + "/"
	check("port 3000 reachable by the owner only", func() error {
		if err := h.eventually(time.Minute, func() error {
			if code, body := h.browse(owner, portURL); code != 200 || body != "hello from 3000" {
				return fmt.Errorf("owner = %d %.80q", code, body)
			}
			return nil
		}); err != nil {
			return err
		}
		if code, _ := h.browse(other, portURL); code != http.StatusForbidden {
			return fmt.Errorf("other user = %d", code)
		}
		anon := &session{c: h.client()}
		if code, _ := h.get(anon, portURL, "application/json"); code != http.StatusForbidden {
			return fmt.Errorf("anonymous = %d", code)
		}
		if code, _ := h.get(anon, portURL, "text/html"); code != http.StatusOK || !strings.Contains(h.lastURL, "/login") {
			return fmt.Errorf("anonymous browser = %d at %s", code, h.lastURL)
		}
		return nil
	})

	// 5. Idle stop keeps the volume; start brings the files back.
	stopKeep()
	check("idle workspace stops on its own and its volume survives stop and start", func() error {
		h.waitState(owner, app.ID, "stopped", 8*time.Minute)
		if out, err := exec.Command("podman", "volume", "exists", prefix+app.Name).CombinedOutput(); err != nil {
			return fmt.Errorf("volume gone after idle stop: %s", out)
		}
		if out, _ := exec.Command("podman", "container", "exists", prefix+app.Name).CombinedOutput(); len(out) > 0 {
			return fmt.Errorf("container exists check: %s", out)
		}
		if !h.hasEvent(owner, app.ID, "idle") {
			return fmt.Errorf("no idle stop event")
		}
		if code := h.post(owner, fmt.Sprintf("/api/workspaces/%d/start", app.ID)); code != http.StatusAccepted {
			return fmt.Errorf("start = %d", code)
		}
		h.waitState(owner, app.ID, "running", 5*time.Minute)
		if out := execIn(t, app.Name, "sh", "-c", "cat /workspaces/*/.wf-created"); !strings.Contains(out, "created") {
			return fmt.Errorf("file lost across stop/start: %q", out)
		}
		return h.eventually(time.Minute, func() error {
			if code, body := h.browse(owner, portURL); code != 200 || body != "hello from 3000" {
				return fmt.Errorf("port after restart = %d %.80q", code, body)
			}
			return nil
		})
	})

	// Delete removes container, volume and network.
	for _, ws := range []wsInfo{app, plain} {
		if code := h.do(owner, "DELETE", fmt.Sprintf("/api/workspaces/%d", ws.ID)); code != http.StatusNoContent {
			t.Errorf("delete %s = %d", ws.Name, code)
		}
	}
	h.eventually(time.Minute, func() error {
		if out, _ := exec.Command("podman", "volume", "ls", "-q", "--filter", "name="+prefix).Output(); len(bytes.TrimSpace(out)) > 0 {
			return fmt.Errorf("volumes left: %s", out)
		}
		return nil
	})

	b, _ := json.MarshalIndent(report, "", "  ")
	t.Logf("done-when report:\n%s", b)
}

// ---- harness ----

type wsInfo struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	State string `json:"state"`
}

type session struct {
	c    *http.Client
	csrf string
}

type harness struct {
	t       *testing.T
	port    int
	logPath string
	dataDir string
	lastURL string
}

func newHarness(t *testing.T, port int, logPath, dataDir string) *harness {
	return &harness{t: t, port: port, logPath: logPath, dataDir: dataDir}
}

// client resolves *.example.test and host.containers.internal to the server.
func (h *harness) client() *http.Client {
	jar, _ := cookiejar.New(nil)
	d := &net.Dialer{}
	return &http.Client{Jar: jar, Timeout: 30 * time.Second, Transport: &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, _ := net.SplitHostPort(addr)
			switch {
			case strings.HasSuffix(host, "."+domain):
				addr = fmt.Sprintf("127.0.0.1:%d", h.port)
			case host == hostAlias:
				addr = "127.0.0.1:" + port
			}
			return d.DialContext(ctx, network, addr)
		},
	}}
}

func (h *harness) waitHealthy() {
	h.t.Helper()
	if err := h.eventually(time.Minute, func() error {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", h.port))
		if err != nil {
			return err
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("healthz %d", resp.StatusCode)
		}
		return nil
	}); err != nil {
		h.fatal("server not healthy: %v", err)
	}
}

func (h *harness) signIn(fake *providertest.Fake, login string) *session {
	h.t.Helper()
	fake.Login = login
	s := &session{c: h.client()}
	resp, err := s.c.Get(dash + "/auth/github/login?next=/api/me")
	if err != nil {
		h.fatal("sign-in %s: %v", login, err)
	}
	defer resp.Body.Close()
	var me struct {
		CSRF string `json:"csrf_token"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(resp.Body).Decode(&me) != nil || me.CSRF == "" {
		h.fatal("sign-in %s ended at %s (%d)", login, resp.Request.URL, resp.StatusCode)
	}
	s.csrf = me.CSRF
	return s
}

func (h *harness) providerID(s *session) int64 {
	var me struct {
		Connections []struct {
			ProviderID int64 `json:"provider_id"`
		} `json:"connections"`
	}
	h.getJSON(s, "/api/me", &me)
	if len(me.Connections) != 1 {
		h.fatal("connections = %+v", me)
	}
	return me.Connections[0].ProviderID
}

func (h *harness) create(s *session, providerID int64, repo string) wsInfo {
	h.t.Helper()
	body, _ := json.Marshal(map[string]any{"provider_id": providerID, "repo": repo, "branch": "main", "size": "small"})
	req, _ := http.NewRequest("POST", dash+"/api/workspaces", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", s.csrf)
	resp, err := s.c.Do(req)
	if err != nil {
		h.fatal("create %s: %v", repo, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var ws wsInfo
	if resp.StatusCode/100 != 2 || json.Unmarshal(raw, &ws) != nil || ws.ID == 0 {
		h.fatal("create %s = %d %s", repo, resp.StatusCode, raw)
	}
	return ws
}

func (h *harness) getJSON(s *session, path string, out any) int {
	req, _ := http.NewRequest("GET", dash+path, nil)
	req.Header.Set("Accept", "application/json")
	resp, err := s.c.Do(req)
	if err != nil {
		h.fatal("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func (h *harness) do(s *session, method, path string) int {
	req, _ := http.NewRequest(method, dash+path, nil)
	req.Header.Set("X-CSRF-Token", s.csrf)
	req.Header.Set("Accept", "application/json")
	resp, err := s.c.Do(req)
	if err != nil {
		h.fatal("%s %s: %v", method, path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (h *harness) post(s *session, path string) int { return h.do(s, "POST", path) }

// browse is a browser GET (follows the proxy's sign-in redirects).
func (h *harness) browse(s *session, rawURL string) (int, string) {
	return h.get(s, rawURL, "text/html")
}

func (h *harness) get(s *session, rawURL, accept string) (int, string) {
	req, _ := http.NewRequest("GET", rawURL, nil)
	req.Header.Set("Accept", accept)
	resp, err := s.c.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	h.lastURL = resp.Request.URL.String()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// waitState polls the workspace until it reaches want (or fails).
func (h *harness) waitState(s *session, id int64, want string, timeout time.Duration) {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	last := ""
	for time.Now().Before(deadline) {
		var ws wsInfo
		h.getJSON(s, fmt.Sprintf("/api/workspaces/%d", id), &ws)
		if ws.State != last {
			h.t.Logf("workspace %d: %s", id, ws.State)
			last = ws.State
		}
		if ws.State == want {
			return
		}
		if ws.State == "failed" {
			h.fatal("workspace %d failed:\n%s", id, tail(h.buildLogs(), 60))
		}
		time.Sleep(3 * time.Second)
	}
	h.fatal("workspace %d still %s after %s:\n%s", id, last, timeout, tail(h.buildLogs(), 40))
}

// keepAlive marks the workspaces active until the returned stop is called,
// so the short e2e idle timeout only bites when the test wants it to.
func (h *harness) keepAlive(s *session, ids ...int64) func() {
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			for _, id := range ids {
				req, _ := http.NewRequest("POST", fmt.Sprintf("%s/w/%d/keep-alive", dash, id), strings.NewReader(url.Values{"csrf_token": {s.csrf}}.Encode()))
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				req.Header.Set("HX-Request", "true")
				if resp, err := s.c.Do(req); err == nil {
					resp.Body.Close()
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(20 * time.Second):
			}
		}
	}()
	return func() { cancel(); wg.Wait() }
}

func (h *harness) hasEvent(s *session, id int64, kind string) bool {
	var evs []map[string]any
	h.getJSON(s, fmt.Sprintf("/api/workspaces/%d/events", id), &evs)
	for _, e := range evs {
		if strings.Contains(fmt.Sprint(e["kind"]), kind) {
			return true
		}
	}
	return false
}

// buildLogs concatenates every persisted build log.
func (h *harness) buildLogs() string {
	var b strings.Builder
	files, _ := filepath.Glob(filepath.Join(h.dataDir, "logs", "*"))
	for _, f := range files {
		raw, _ := os.ReadFile(f)
		b.Write(raw)
	}
	return b.String()
}

func (h *harness) eventually(d time.Duration, fn func() error) error {
	deadline := time.Now().Add(d)
	for {
		err := fn()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(2 * time.Second)
	}
}

func (h *harness) fatal(format string, a ...any) {
	h.t.Helper()
	srv, _ := os.ReadFile(h.logPath)
	h.t.Fatalf(format+"\n--- webforge.log (tail) ---\n%s", append(a, tail(string(srv), 40))...)
}

// ---- fixtures and helpers ----

// makeRepo creates a bare repo with one commit on main.
func makeRepo(t *testing.T, root, fullName string, files map[string]string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "src")
	for name, content := range files {
		p := filepath.Join(src, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(content), 0o644)
	}
	bare := filepath.Join(root, fullName+".git")
	// Plumbing builds the fixture commit: it is test data, not a commit of
	// ours, and the identity comes from the environment, not git config.
	run(t, src, "git", "init", "-q", "-b", "main")
	run(t, src, "git", "add", ".")
	tree := output(t, src, nil, "git", "write-tree")
	sha := output(t, src, []string{"GIT_AUTHOR_NAME=e2e", "GIT_AUTHOR_EMAIL=e2e@example.test",
		"GIT_COMMITTER_NAME=e2e", "GIT_COMMITTER_EMAIL=e2e@example.test"}, "git", "commit-tree", tree, "-m", "fixture")
	run(t, src, "git", "update-ref", "refs/heads/main", sha)
	os.MkdirAll(filepath.Dir(bare), 0o755)
	run(t, src, "git", "clone", "-q", "--bare", src, bare)
}

// serveFront listens on all interfaces (containers reach it through
// host.containers.internal): /<owner>/<repo>.git/* goes to git-http-backend
// and requires the fake's current token, everything else to the fake.
func serveFront(t *testing.T, fake *providertest.Fake, gitRoot string) int {
	t.Helper()
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{
		Path: filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend"),
		Env:  []string{"GIT_PROJECT_ROOT=" + gitRoot, "GIT_HTTP_EXPORT_ALL=1"},
	}
	target, _ := url.Parse(fake.URL())
	api := httputil.NewSingleHostReverseProxy(target)
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, ".git/") {
			if _, pw, ok := r.BasicAuth(); !ok || pw != fake.CurrentToken() {
				w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
				http.Error(w, "token required", http.StatusUnauthorized)
				return
			}
			backend.ServeHTTP(w, r)
			return
		}
		r.Host = target.Host
		api.ServeHTTP(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// serveAliasProxy is a forward HTTP proxy that sends host.containers.internal
// to loopback (and everything else where it asked to go).
func serveAliasProxy(t *testing.T) string {
	t.Helper()
	rp := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		u := *pr.In.URL
		if host, port, err := net.SplitHostPort(u.Host); err == nil && host == hostAlias {
			u.Host = "127.0.0.1:" + port
		}
		pr.Out.URL = &u
		pr.Out.Host = pr.In.Host
	}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: rp}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return "http://" + ln.Addr().String()
}

func freshSchema(t *testing.T) string {
	t.Helper()
	base := os.Getenv("WEBFORGE_TEST_DATABASE_URL")
	ctx := context.Background()
	b := make([]byte, 6)
	rand.Read(b)
	schema := "wftest_e2e_" + hex.EncodeToString(b)
	conn, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		conn.Close(ctx)
	})
	u, _ := url.Parse(base)
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}

func startServer(t *testing.T, bin string, env []string, logPath string) {
	t.Helper()
	logf, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		cmd.Process.Signal(os.Interrupt)
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			cmd.Process.Kill()
		}
		logf.Close()
	})
}

func freePort(t *testing.T) int {
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func run(t *testing.T, dir string, name string, args ...string) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
}

func output(t *testing.T, dir string, env []string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	return strings.TrimSpace(string(out))
}

func inspect(t *testing.T, container, format string) string {
	out, _ := exec.Command("podman", "inspect", "--type", "container", "--format", format, prefix+container).CombinedOutput()
	return strings.TrimSpace(string(out))
}

func inspectImage(t *testing.T, image, format string) string {
	out, _ := exec.Command("podman", "image", "inspect", "--format", format, image).CombinedOutput()
	return strings.TrimSpace(string(out))
}

func execIn(t *testing.T, container string, cmd ...string) string {
	out, _ := exec.Command("podman", append([]string{"exec", prefix + container}, cmd...)...).CombinedOutput()
	return string(out)
}

// cleanupEngine removes every engine object with the test prefix except the
// test database container.
func cleanupEngine(t *testing.T) {
	list := func(args ...string) []string {
		out, _ := exec.Command("podman", args...).Output()
		var names []string
		sc := bufio.NewScanner(bytes.NewReader(out))
		for sc.Scan() {
			if n := strings.TrimSpace(sc.Text()); strings.HasPrefix(n, prefix) && n != prefix+"pg" {
				names = append(names, n)
			}
		}
		return names
	}
	for _, c := range list("ps", "-a", "--format", "{{.Names}}") {
		exec.Command("podman", "rm", "-f", "-t", "0", c).Run()
	}
	for _, v := range list("volume", "ls", "--format", "{{.Name}}") {
		exec.Command("podman", "volume", "rm", "-f", v).Run()
	}
	for _, n := range list("network", "ls", "--format", "{{.Name}}") {
		exec.Command("podman", "network", "rm", "-f", n).Run()
	}
	out, _ := exec.Command("podman", "images", "--format", "{{.Repository}}").Output()
	for _, img := range strings.Fields(string(out)) {
		if strings.HasPrefix(img, "localhost/"+prefix) {
			exec.Command("podman", "rmi", "-f", img).Run()
		}
	}
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
