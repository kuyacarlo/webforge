package main

import (
	"context"
	"strings"
	"testing"

	"webforge/internal/appconfig"
	"webforge/internal/config"
	"webforge/internal/core"
	"webforge/internal/web"
	"webforge/internal/workspace"
)

func TestWorkspaceURLs(t *testing.T) {
	cfg := appconfig.Config{Domain: "example.com", SecureCookies: true}
	ws := core.Workspace{Name: "acme-app-x1"}
	if got := ideURL(cfg)(ws); got != "https://acme-app-x1.ws.example.com/" {
		t.Fatal(got)
	}
	if got := portURL(cfg)(ws, core.Port{Port: 3000}); got != "https://3000-acme-app-x1.ws.example.com/" {
		t.Fatal(got)
	}
	if got := portURL(cfg)(ws, core.Port{Port: 3100}); got != "" {
		t.Fatalf("IDE port must not get a port URL: %q", got)
	}
	cfg.SecureCookies = false
	if got := ideURL(cfg)(ws); !strings.HasPrefix(got, "http://") {
		t.Fatal(got)
	}
}

func TestValidateConfig(t *testing.T) {
	if issues := validateConfig(testBase); issues != nil {
		t.Fatalf("valid config: %v", issues)
	}
	issues := validateConfig("locked:\n  runArgs: maybe\n  idleTimeout: soon\n")
	if len(issues) < 2 {
		t.Fatalf("issues = %q", issues)
	}
	if issues := validateConfig(":\n- ["); len(issues) != 1 {
		t.Fatalf("syntax error = %q", issues)
	}
}

func TestSetPublicPorts(t *testing.T) {
	on, err := setPublicPorts([]byte(testBase), true)
	if err != nil {
		t.Fatal(err)
	}
	b, err := config.ParseBase(on)
	if err != nil || b.Locked.PortVisibility.Max != core.VisPublic || b.Locked.PortVisibility.Default != core.VisPrivate {
		t.Fatalf("on: %v %+v\n%s", err, b, on)
	}
	if b.Locked.MaxPerUser != 3 || b.Defaults.Image != "example/base:1" {
		t.Fatalf("other fields changed:\n%s", on)
	}
	// Turning it off with a public default lowers the default too.
	pub := strings.Replace(string(on), "default: private", "default: public", 1)
	off, err := setPublicPorts([]byte(pub), false)
	if err != nil {
		t.Fatal(err)
	}
	if b, err = config.ParseBase(off); err != nil || b.Locked.PortVisibility.Max != core.VisOrg || b.Locked.PortVisibility.Default != core.VisOrg {
		t.Fatalf("off: %v\n%s", err, off)
	}
}

func TestPolicies(t *testing.T) {
	ctx := context.Background()
	m := &memAdmin{yml: testBase}
	b := func(ctx context.Context) (*config.Base, error) { return config.ParseBase([]byte(m.yml)) }
	p := policies{base: b, admin: m, flags: &flagFile{path: t.TempDir() + "/flags.json"}}
	got, err := p.Get(ctx)
	if err != nil || got.PublicPorts || !got.OpenSignup || got.IdleMaxMinutes != 30 || got.MaxRunning != 3 {
		t.Fatalf("get = %+v %v", got, err)
	}
	if err := p.Set(ctx, web.PolicyPublicPorts, true); err != nil {
		t.Fatal(err)
	}
	if err := p.Set(ctx, web.PolicyOpenSignup, false); err != nil {
		t.Fatal(err)
	}
	if got, _ = p.Get(ctx); !got.PublicPorts || got.OpenSignup {
		t.Fatalf("after set = %+v", got)
	}
	if err := p.Set(ctx, web.PolicyGVisor, true); err == nil {
		t.Fatal("gVisor cannot be enforced yet; Set(true) must refuse")
	}
	if err := p.Set(ctx, web.PolicyDockerInDocker, false); err != nil {
		t.Fatal(err)
	}
}

func TestHookRuns(t *testing.T) {
	cfg := workspace.Resolved{OnCreateCommand: "npm ci", PostCreateCommand: "make", PostStartCommand: ""}
	status := func(runs []web.HookRun) string {
		s := make([]string, len(runs))
		for i, r := range runs {
			s[i] = r.Status
		}
		return strings.Join(s, ",")
	}
	cases := []struct {
		name  string
		b     core.Build
		hooks []core.Hook
		want  string
	}{
		{"no build yet", core.Build{}, nil, "pending,pending,skipped"},
		{"running onCreate", core.Build{ID: 1, Status: "running", Step: "onCreateCommand"}, nil, "running,pending,skipped"},
		{"failed postCreate", core.Build{ID: 1, Status: "failed", Step: "postCreateCommand"}, nil, "ok,failed,skipped"},
		{"succeeded", core.Build{ID: 1, Status: "succeeded", Step: "ready"}, nil, "ok,ok,skipped"},
		{"agent report wins", core.Build{ID: 1, Status: "succeeded", Step: "ready"}, []core.Hook{{Name: "postCreateCommand", Status: "failed"}}, "ok,failed,skipped"},
	}
	for _, tc := range cases {
		if got := status(hookRuns(cfg, tc.b, tc.hooks)); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}
