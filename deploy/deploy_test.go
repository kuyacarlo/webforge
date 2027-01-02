// Package deploy holds no Go code; these tests guard the deploy files.
package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// Each sidecar gets its own env file with only the keys it needs; the app's
// .env (secret key, OAuth secrets, database URL) never reaches it.
var sidecars = []struct {
	service, unit, envFile string
	allowed                []string
}{
	{"caddy", "quadlet/webforge-caddy.container", "caddy.env",
		[]string{"WEBFORGE_DOMAIN", "WEBFORGE_DASHBOARD_HOST", "WEBFORGE_ACME_EMAIL", "CLOUDFLARE_API_TOKEN"}},
	{"postgres", "quadlet/webforge-postgres.container", "postgres.env",
		[]string{"POSTGRES_USER", "POSTGRES_PASSWORD", "POSTGRES_DB"}},
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// composeService returns the text of one top-level service block.
func composeService(t *testing.T, compose, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(compose, "\n  "+name+":\n")
	if !ok {
		t.Fatalf("service %s not found", name)
	}
	if i := regexp.MustCompile(`\n(  \S|\S)`).FindStringIndex(rest); i != nil {
		rest = rest[:i[0]]
	}
	return rest
}

func TestSidecarEnvFiles(t *testing.T) {
	compose := read(t, "compose.yaml")
	for _, s := range sidecars {
		t.Run(s.service, func(t *testing.T) {
			// compose: env_file is the sidecar's own file; inline keys are allowed ones.
			block := composeService(t, compose, s.service)
			for _, m := range regexp.MustCompile(`(?m)(?:^\s*-\s*|env_file:\s*)(\S*\.env)\s*$`).FindAllStringSubmatch(block, -1) {
				if m[1] != s.envFile {
					t.Errorf("compose %s loads %s", s.service, m[1])
				}
			}
			if !strings.Contains(block, "env_file: "+s.envFile) {
				t.Errorf("compose %s does not load %s", s.service, s.envFile)
			}
			for _, m := range regexp.MustCompile(`(?m)^\s{6}([A-Z_0-9]+):`).FindAllStringSubmatch(block, -1) {
				if !slices.Contains(s.allowed, m[1]) {
					t.Errorf("compose %s environment has %s", s.service, m[1])
				}
			}

			// Quadlet: same rules for EnvironmentFile= and Environment=.
			unit := read(t, s.unit)
			for _, line := range strings.Split(unit, "\n") {
				if v, ok := strings.CutPrefix(line, "EnvironmentFile="); ok && filepath.Base(v) != s.envFile {
					t.Errorf("%s loads %s", s.unit, v)
				}
				if v, ok := strings.CutPrefix(line, "Environment="); ok {
					for _, kv := range strings.Fields(v) {
						if k, _, _ := strings.Cut(kv, "="); !slices.Contains(s.allowed, k) {
							t.Errorf("%s sets %s", s.unit, k)
						}
					}
				}
			}
			if !strings.Contains(unit, "EnvironmentFile=%E/webforge/"+s.envFile) {
				t.Errorf("%s does not load %s", s.unit, s.envFile)
			}
		})
	}
}

// dryRun runs install.sh --dry-run against a config dir and returns its output.
func dryRun(t *testing.T, dir, mode string) string {
	t.Helper()
	cmd := exec.Command("sh", "install.sh", "--dry-run", "-y", "--mode", mode,
		"--domain", "example.com", "--email", "admin@example.com",
		"--client-id", "id", "--client-secret", "sec")
	cmd.Env = append(os.Environ(), "XDG_CONFIG_HOME="+filepath.Join(dir, "cfg"), "XDG_STATE_HOME="+filepath.Join(dir, "state"))
	out, err := cmd.CombinedOutput()
	if err != nil && strings.Contains(string(out), "needs Podman") {
		t.Skipf("%s: %s", mode, out)
	}
	if err != nil {
		t.Fatalf("%s: %v\n%s", mode, err, out)
	}
	return string(out)
}

func TestInstallKeepsLandingAndDashboardOnSeparatePaths(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("install.sh targets Linux")
	}
	out := dryRun(t, t.TempDir(), "compose")
	if !strings.Contains(out, "Dashboard:       https://webforge.example.com/app") {
		t.Fatalf("default dashboard URL is missing:\n%s", out)
	}
	site := read(t, "../site/wrangler.jsonc")
	if !strings.Contains(site, `"pattern": "webforge.kuyacarlo.dev"`) || !strings.Contains(site, `"run_worker_first": ["/app", "/app/*", "/.well-known/acme-challenge/*"]`) {
		t.Fatalf("static site root and dashboard path must have separate routing:\n%s", site)
	}
	landing := read(t, "../site/src/index.html")
	hasDemoLink := strings.Contains(landing, `href="/app/"`) && strings.Contains(landing, `>View demo</a>`)
	hasInstallLink := strings.Contains(landing, `href="selfhost.html"`) && strings.Contains(landing, `>Install app</a>`)
	hasOldCTA := strings.Contains(landing, `href="/app/login"`) || strings.Contains(landing, `href="/app/signup"`) || strings.Contains(landing, "Read the docs") || strings.Contains(landing, "Install on your server")
	if !hasDemoLink || !hasInstallLink || hasOldCTA {
		t.Fatalf("landing page must offer View demo and Install app without the old CTAs:\n%s", landing)
	}
}

func writeEnv(t *testing.T, dir, name, body string) {
	t.Helper()
	cfg := filepath.Join(dir, "cfg", "webforge")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// install.sh writes each sidecar env file with only its keys, also when a
// user copied secrets below the marker of an existing file.
func TestInstallSidecarEnvKeys(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("install.sh targets Linux")
	}
	dir := t.TempDir()
	marker := "# --- your additions (kept on re-run) ---\n"
	writeEnv(t, dir, "caddy.env", "WEBFORGE_DOMAIN=example.com\n"+marker+"CLOUDFLARE_API_TOKEN=tok\nWEBFORGE_SECRET_KEY=leak\nPOSTGRES_PASSWORD=leak\n")
	writeEnv(t, dir, "postgres.env", "POSTGRES_PASSWORD=pg\n"+marker+"WEBFORGE_SECRET_KEY=leak\n")
	for _, mode := range []string{"quadlet", "compose"} {
		out := dryRun(t, dir, mode)
		for _, s := range sidecars {
			m := regexp.MustCompile(`(?m)^  ` + regexp.QuoteMeta(s.envFile) + ` keys: (.*)$`).FindStringSubmatch(out)
			if m == nil {
				t.Errorf("%s: no %s keys line in dry-run output:\n%s", mode, s.envFile, out)
				continue
			}
			keys := strings.Fields(m[1])
			slices.Sort(keys)
			want := slices.Clone(s.allowed)
			slices.Sort(want)
			if !slices.Equal(keys, want) {
				t.Errorf("%s: %s keys %v, want %v", mode, s.envFile, keys, want)
			}
		}
	}
}

// The database password never changes once an install has one.
func TestInstallKeepsPostgresPassword(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("install.sh targets Linux")
	}
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"fresh", nil, "postgres password: generated"},
		{"from .env", map[string]string{".env": "POSTGRES_PASSWORD=pg1\n"}, "postgres password: kept"},
		{"from postgres.env", map[string]string{"postgres.env": "POSTGRES_PASSWORD=pg2\n"}, "postgres password: kept"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range c.files {
				writeEnv(t, dir, name, body)
			}
			if out := dryRun(t, dir, "compose"); !strings.Contains(out, c.want) {
				t.Errorf("want %q in:\n%s", c.want, out)
			}
		})
	}
}
