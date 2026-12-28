package appconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webforge/internal/core"
)

// 32 zero bytes, base64.
const testKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

// minimal returns a valid env; cases override or delete keys from it.
func minimal() map[string]string {
	return map[string]string{
		"WEBFORGE_DOMAIN":               "example.com",
		"WEBFORGE_DATABASE_URL":         "postgres://u:p@db:5432/webforge?sslmode=disable",
		"WEBFORGE_SECRET_KEY":           testKey,
		"WEBFORGE_GITHUB_CLIENT_ID":     "gh-id",
		"WEBFORGE_GITHUB_CLIENT_SECRET": "gh-secret",
	}
}

func TestLoadDefaults(t *testing.T) {
	c, err := Load(env(minimal()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Domain != "example.com" || c.DashboardHost != "webforge.example.com" || c.WorkspaceSuffix() != ".ws.example.com" {
		t.Errorf("hosts: %+v", c)
	}
	if c.Listen != ":8080" || c.DataDir != "/var/lib/webforge" || c.RuntimeDir != "/var/lib/webforge/runtime" {
		t.Errorf("defaults: listen=%q data=%q runtime=%q", c.Listen, c.DataDir, c.RuntimeDir)
	}
	if c.DockerHost != "unix:///var/run/docker.sock" {
		t.Errorf("docker host = %q", c.DockerHost)
	}
	if !c.SecureCookies || c.Scheme() != "https" || c.DashboardURL() != "https://webforge.example.com/app" {
		t.Errorf("secure defaults: %v %q %q", c.SecureCookies, c.Scheme(), c.DashboardURL())
	}
	if len(c.SecretKey) != 32 {
		t.Errorf("key len %d", len(c.SecretKey))
	}
	want := []Provider{{Kind: core.ProviderGitHub, BaseURL: "https://github.com", ClientID: "gh-id", ClientSecret: "gh-secret"}}
	if len(c.Providers) != 1 || c.Providers[0] != want[0] {
		t.Errorf("providers = %+v", c.Providers)
	}
}

func TestLoadOverrides(t *testing.T) {
	seed := filepath.Join(t.TempDir(), "webforge.yml")
	if err := os.WriteFile(seed, []byte("defaults: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := minimal()
	for k, v := range map[string]string{
		"WEBFORGE_DOMAIN":                "Dev.Example.COM.",
		"WEBFORGE_DASHBOARD_HOST":        "dev.example.com",
		"WEBFORGE_LISTEN":                "127.0.0.1:9000",
		"WEBFORGE_DATA_DIR":              "/srv/wf",
		"WEBFORGE_CONFIG":                seed,
		"DOCKER_HOST":                    "unix:///run/user/1000/podman/podman.sock",
		"WEBFORGE_SECURE_COOKIES":        "false",
		"WEBFORGE_GITLAB_CLIENT_ID":      "gl-id",
		"WEBFORGE_GITLAB_CLIENT_SECRET":  "gl-secret",
		"WEBFORGE_FORGEJO_URL":           "https://code.example.com/",
		"WEBFORGE_FORGEJO_CLIENT_ID":     "fj-id",
		"WEBFORGE_FORGEJO_CLIENT_SECRET": "fj-secret",
		"WEBFORGE_GITEA_URL":             "http://gitea.lan:3000",
		"WEBFORGE_GITEA_CLIENT_ID":       "gt-id",
		"WEBFORGE_GITEA_CLIENT_SECRET":   "gt-secret",
	} {
		m[k] = v
	}
	c, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if c.Domain != "dev.example.com" || c.DashboardHost != "dev.example.com" {
		t.Errorf("domain=%q dash=%q", c.Domain, c.DashboardHost)
	}
	if c.Listen != "127.0.0.1:9000" || c.RuntimeDir != "/srv/wf/runtime" || c.ConfigPath != seed {
		t.Errorf("paths: %+v", c)
	}
	if c.SecureCookies || c.DashboardURL() != "http://dev.example.com/app" {
		t.Errorf("insecure: %v %q", c.SecureCookies, c.DashboardURL())
	}
	got := map[core.ProviderKind]string{}
	for _, p := range c.Providers {
		got[p.Kind] = p.BaseURL
	}
	want := map[core.ProviderKind]string{
		core.ProviderGitHub:  "https://github.com",
		core.ProviderGitLab:  "https://gitlab.com",
		core.ProviderForgejo: "https://code.example.com",
		core.ProviderGitea:   "http://gitea.lan:3000",
	}
	if len(got) != len(want) {
		t.Fatalf("providers = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s base = %q, want %q", k, got[k], v)
		}
	}
}

func TestLoadErrors(t *testing.T) {
	cases := []struct {
		name string
		set  map[string]string // "" value deletes the key
		want string            // substring of the error
	}{
		{"missing domain", map[string]string{"WEBFORGE_DOMAIN": ""}, "WEBFORGE_DOMAIN is required"},
		{"domain with scheme", map[string]string{"WEBFORGE_DOMAIN": "https://example.com"}, "WEBFORGE_DOMAIN"},
		{"domain with port", map[string]string{"WEBFORGE_DOMAIN": "example.com:8443"}, "WEBFORGE_DOMAIN"},
		{"domain bad label", map[string]string{"WEBFORGE_DOMAIN": "exa_mple.com"}, "WEBFORGE_DOMAIN"},
		{"dashboard under ws", map[string]string{"WEBFORGE_DASHBOARD_HOST": "x.ws.example.com"}, "WEBFORGE_DASHBOARD_HOST"},
		{"dashboard other domain", map[string]string{"WEBFORGE_DASHBOARD_HOST": "evil.com"}, "WEBFORGE_DASHBOARD_HOST"},
		{"bad listen", map[string]string{"WEBFORGE_LISTEN": "8080"}, "WEBFORGE_LISTEN"},
		{"missing db", map[string]string{"WEBFORGE_DATABASE_URL": ""}, "WEBFORGE_DATABASE_URL is required"},
		{"db not postgres", map[string]string{"WEBFORGE_DATABASE_URL": "mysql://x"}, "WEBFORGE_DATABASE_URL"},
		{"missing key", map[string]string{"WEBFORGE_SECRET_KEY": ""}, "WEBFORGE_SECRET_KEY is required"},
		{"key not base64", map[string]string{"WEBFORGE_SECRET_KEY": "not base64!!"}, "WEBFORGE_SECRET_KEY"},
		{"key wrong size", map[string]string{"WEBFORGE_SECRET_KEY": "AAAA"}, "32 bytes"},
		{"relative data dir", map[string]string{"WEBFORGE_DATA_DIR": "data"}, "WEBFORGE_DATA_DIR"},
		{"relative runtime dir", map[string]string{"WEBFORGE_RUNTIME_DIR": "rt"}, "WEBFORGE_RUNTIME_DIR"},
		{"missing seed", map[string]string{"WEBFORGE_CONFIG": "/nonexistent/webforge.yml"}, "WEBFORGE_CONFIG"},
		{"bad docker host", map[string]string{"DOCKER_HOST": "/var/run/docker.sock"}, "DOCKER_HOST"},
		{"bad bool", map[string]string{"WEBFORGE_SECURE_COOKIES": "maybe"}, "WEBFORGE_SECURE_COOKIES"},
		{"no providers", map[string]string{"WEBFORGE_GITHUB_CLIENT_ID": "", "WEBFORGE_GITHUB_CLIENT_SECRET": ""}, "no Git provider"},
		{"id without secret", map[string]string{"WEBFORGE_GITHUB_CLIENT_SECRET": ""}, "WEBFORGE_GITHUB_CLIENT_SECRET"},
		{"forgejo without url", map[string]string{"WEBFORGE_FORGEJO_CLIENT_ID": "a", "WEBFORGE_FORGEJO_CLIENT_SECRET": "b"}, "WEBFORGE_FORGEJO_URL is required"},
		{"url without id", map[string]string{"WEBFORGE_GITEA_URL": "https://gitea.com"}, "WEBFORGE_GITEA_CLIENT_ID"},
		{"bad provider url", map[string]string{"WEBFORGE_GITLAB_URL": "gitlab.example.com", "WEBFORGE_GITLAB_CLIENT_ID": "a", "WEBFORGE_GITLAB_CLIENT_SECRET": "b"}, "WEBFORGE_GITLAB_URL"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := minimal()
			for k, v := range c.set {
				if v == "" {
					delete(m, k)
				} else {
					m[k] = v
				}
			}
			_, err := Load(env(m))
			if err == nil {
				t.Fatalf("want error containing %q", c.want)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %q does not mention %q", err, c.want)
			}
		})
	}
}

// Every problem is reported at once, and secrets never appear in errors.
func TestLoadJoinsErrorsWithoutSecrets(t *testing.T) {
	m := minimal()
	m["WEBFORGE_SECRET_KEY"] = "c3VwZXJzZWNyZXQ="
	m["WEBFORGE_DOMAIN"] = ""
	m["WEBFORGE_DATABASE_URL"] = "mysql://user:hunter2@db"
	_, err := Load(env(m))
	if err == nil {
		t.Fatal("want error")
	}
	msg := err.Error()
	for _, want := range []string{"WEBFORGE_DOMAIN", "WEBFORGE_DATABASE_URL", "WEBFORGE_SECRET_KEY"} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing %s in %q", want, msg)
		}
	}
	for _, leak := range []string{"c3VwZXJzZWNyZXQ", "hunter2"} {
		if strings.Contains(msg, leak) {
			t.Errorf("error leaks %q: %q", leak, msg)
		}
	}
}
