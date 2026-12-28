// Package appconfig loads the WebForge process configuration from the
// environment. It validates everything up front and reports every problem in
// one error, without ever echoing secret values.
package appconfig

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"webforge/internal/core"
)

// Provider is one Git provider enabled through env (OAuth app credentials).
type Provider struct {
	Kind         core.ProviderKind
	BaseURL      string // no trailing slash
	ClientID     string
	ClientSecret string
}

// Config is the validated process configuration.
type Config struct {
	Domain        string // apex, e.g. example.com; workspaces live on *.ws.<Domain>
	DashboardHost string // webforge.<Domain> unless WEBFORGE_DASHBOARD_HOST says otherwise
	Listen        string // host:port for the Go HTTP server
	DatabaseURL   string
	SecretKey     []byte // 32 raw bytes (AES-256-GCM, HMAC derivations)
	DataDir       string
	RuntimeDir    string // host path mounted read-only at /opt/webforge in workspaces
	ConfigPath    string // optional webforge.yml seed
	DockerHost    string // engine socket, Docker API compatible
	SecureCookies bool   // false only for plain-HTTP local dev
	Providers     []Provider
}

// Scheme is the public URL scheme: https unless secure cookies are off.
func (c Config) Scheme() string {
	if c.SecureCookies {
		return "https"
	}
	return "http"
}

// DashboardURL is the public path-prefix URL of the dashboard.
func (c Config) DashboardURL() string { return c.Scheme() + "://" + c.DashboardHost + "/app" }

// WorkspaceSuffix is the host suffix every workspace and port subdomain ends with.
func (c Config) WorkspaceSuffix() string { return ".ws." + c.Domain }

// FromEnv loads the config from the process environment.
func FromEnv() (Config, error) { return Load(os.Getenv) }

// providerEnv describes how each provider kind is configured.
var providerEnv = []struct {
	kind       core.ProviderKind
	prefix     string
	defaultURL string // "" = URL required (self-hosted only)
}{
	{core.ProviderGitHub, "WEBFORGE_GITHUB", "https://github.com"},
	{core.ProviderGitLab, "WEBFORGE_GITLAB", "https://gitlab.com"},
	{core.ProviderForgejo, "WEBFORGE_FORGEJO", ""},
	{core.ProviderGitea, "WEBFORGE_GITEA", ""},
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Load reads and validates config through getenv (empty string = unset).
func Load(getenv func(string) string) (Config, error) {
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }
	var errs []error
	fail := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	or := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}

	// Hostnames: apex domain plus the shared landing/dashboard host, outside *.ws.
	c := Config{Domain: normHost(get("WEBFORGE_DOMAIN"))}
	if c.Domain == "" {
		fail("WEBFORGE_DOMAIN is required (apex domain, e.g. example.com)")
	} else if !validHostname(c.Domain) {
		fail("WEBFORGE_DOMAIN must be a bare hostname like example.com (no scheme, port or path)")
	}
	c.DashboardHost = normHost(or(get("WEBFORGE_DASHBOARD_HOST"), "webforge."+c.Domain))
	switch {
	case c.Domain == "":
	case !validHostname(c.DashboardHost):
		fail("WEBFORGE_DASHBOARD_HOST must be a bare hostname")
	case c.DashboardHost != c.Domain && !strings.HasSuffix(c.DashboardHost, "."+c.Domain):
		fail("WEBFORGE_DASHBOARD_HOST must be %s or a subdomain of it", c.Domain)
	case c.DashboardHost == "ws."+c.Domain || strings.HasSuffix(c.DashboardHost, c.WorkspaceSuffix()):
		fail("WEBFORGE_DASHBOARD_HOST must not be under ws.%s (that is user content)", c.Domain)
	}

	c.Listen = or(get("WEBFORGE_LISTEN"), ":8080")
	if _, port, err := net.SplitHostPort(c.Listen); err != nil || port == "" {
		fail("WEBFORGE_LISTEN must be host:port, e.g. :8080")
	}

	// Database and secret key; never put their values in an error.
	c.DatabaseURL = get("WEBFORGE_DATABASE_URL")
	if c.DatabaseURL == "" {
		fail("WEBFORGE_DATABASE_URL is required (postgres://user:pass@host:5432/db)")
	} else if u, err := url.Parse(c.DatabaseURL); err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
		fail("WEBFORGE_DATABASE_URL must be a postgres:// URL with a host")
	}
	if raw := get("WEBFORGE_SECRET_KEY"); raw == "" {
		fail("WEBFORGE_SECRET_KEY is required (generate one with: openssl rand -base64 32)")
	} else if key, err := decodeKey(raw); err != nil {
		fail("WEBFORGE_SECRET_KEY %v", err)
	} else {
		c.SecretKey = key
	}

	// Paths: absolute, runtime dir defaults under the data dir.
	c.DataDir = filepath.Clean(or(get("WEBFORGE_DATA_DIR"), "/var/lib/webforge"))
	if !filepath.IsAbs(c.DataDir) {
		fail("WEBFORGE_DATA_DIR must be an absolute path")
	}
	c.RuntimeDir = filepath.Clean(or(get("WEBFORGE_RUNTIME_DIR"), filepath.Join(c.DataDir, "runtime")))
	if !filepath.IsAbs(c.RuntimeDir) {
		fail("WEBFORGE_RUNTIME_DIR must be an absolute host path")
	}
	if c.ConfigPath = get("WEBFORGE_CONFIG"); c.ConfigPath != "" {
		if st, err := os.Stat(c.ConfigPath); err != nil || st.IsDir() {
			fail("WEBFORGE_CONFIG: cannot read webforge.yml at %s", c.ConfigPath)
		}
	}

	c.DockerHost = or(get("DOCKER_HOST"), "unix:///var/run/docker.sock")
	if u, err := url.Parse(c.DockerHost); err != nil || !oneOf(u.Scheme, "unix", "tcp", "ssh", "http", "https") {
		fail("DOCKER_HOST must be a URL like unix:///run/user/1000/podman/podman.sock")
	}

	c.SecureCookies = true
	if v := get("WEBFORGE_SECURE_COOKIES"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			fail("WEBFORGE_SECURE_COOKIES must be true or false")
		}
		c.SecureCookies = b
	}

	// Git providers: enabled by their client id; id and secret go together.
	for _, pe := range providerEnv {
		id, secret, base := get(pe.prefix+"_CLIENT_ID"), get(pe.prefix+"_CLIENT_SECRET"), get(pe.prefix+"_URL")
		if id == "" && secret == "" {
			if base != "" {
				fail("%s_URL is set but %s_CLIENT_ID and %s_CLIENT_SECRET are missing", pe.prefix, pe.prefix, pe.prefix)
			}
			continue
		}
		if id == "" {
			fail("%s_CLIENT_ID is required when %s_CLIENT_SECRET is set", pe.prefix, pe.prefix)
		}
		if secret == "" {
			fail("%s_CLIENT_SECRET is required when %s_CLIENT_ID is set", pe.prefix, pe.prefix)
		}
		base = strings.TrimRight(or(base, pe.defaultURL), "/")
		if base == "" {
			fail("%s_URL is required (base URL of your %s instance)", pe.prefix, pe.kind)
			continue
		}
		if u, err := url.Parse(base); err != nil || !oneOf(u.Scheme, "http", "https") || u.Host == "" {
			fail("%s_URL must be an http(s) URL like https://code.example.com", pe.prefix)
			continue
		}
		c.Providers = append(c.Providers, Provider{Kind: pe.kind, BaseURL: base, ClientID: id, ClientSecret: secret})
	}
	if len(c.Providers) == 0 && len(errs) == 0 {
		fail("no Git provider configured: set e.g. WEBFORGE_GITHUB_CLIENT_ID and WEBFORGE_GITHUB_CLIENT_SECRET")
	}

	if len(errs) > 0 {
		return Config{}, fmt.Errorf("invalid configuration:\n%w", errors.Join(errs...))
	}
	return c, nil
}

// decodeKey accepts standard base64 with or without padding, 32 bytes decoded.
func decodeKey(raw string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		if key, err = base64.RawStdEncoding.DecodeString(raw); err != nil {
			return nil, errors.New("must be base64 (openssl rand -base64 32)")
		}
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("must decode to 32 bytes, got %d", len(key))
	}
	return key, nil
}

func normHost(h string) string { return strings.TrimSuffix(strings.ToLower(h), ".") }

func validHostname(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, l := range strings.Split(h, ".") {
		if !dnsLabel.MatchString(l) {
			return false
		}
	}
	return true
}

func oneOf(s string, opts ...string) bool {
	for _, o := range opts {
		if s == o {
			return true
		}
	}
	return false
}
