package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"webforge/internal/core"
)

func TestLastTerminalInput(t *testing.T) {
	base := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name  string
		files map[string]time.Time // name -> atime
		want  time.Time
	}{
		{"newest pty atime wins", map[string]time.Time{"0": base, "3": base.Add(time.Minute), "1": base.Add(-time.Hour)}, base.Add(time.Minute)},
		{"ptmx and non-numeric ignored", map[string]time.Time{"ptmx": base.Add(time.Hour), "0": base}, base},
		{"no ptys", map[string]time.Time{"ptmx": base}, time.Time{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, at := range c.files {
				p := filepath.Join(dir, name)
				if err := os.WriteFile(p, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				// mtime is set far in the future to prove only atime counts
				if err := os.Chtimes(p, at, base.Add(24*time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			got, err := LastTerminalInput(dir)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
	if got, err := LastTerminalInput(filepath.Join(t.TempDir(), "missing")); err != nil || !got.IsZero() {
		t.Errorf("missing dir: got %v, %v", got, err)
	}
}

func TestParseHooks(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []core.Hook
	}{
		{"last status per hook, first-seen order", mustRead(t, "testdata/hooks.status"), []core.Hook{
			{Name: "onCreateCommand", Status: "ok"},
			{Name: "postCreateCommand", Status: "failed"},
			{Name: "postStartCommand", Status: "running"},
		}},
		{"empty", "", []core.Hook{}},
		{"junk lines skipped", "onlyname\n  \npostStartCommand ok extra\n", []core.Hook{{Name: "postStartCommand", Status: "ok"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ParseHooks(strings.NewReader(c.in))
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fakeRoot lays out proc/net, dev/pts and a hook file the way a container would.
func fakeRoot(t *testing.T, tcp, tcp6 string, ptyAt time.Time) Config {
	t.Helper()
	root := t.TempDir()
	cfg := Config{
		WorkspaceID: 42,
		IDEPort:     3100,
		ProcNetDir:  filepath.Join(root, "proc/net"),
		PtsDir:      filepath.Join(root, "dev/pts"),
		HookFile:    filepath.Join(root, "hooks.status"),
	}
	for _, d := range []string{cfg.ProcNetDir, cfg.PtsDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	copyFixture(t, tcp, filepath.Join(cfg.ProcNetDir, "tcp"))
	if tcp6 != "" {
		copyFixture(t, tcp6, filepath.Join(cfg.ProcNetDir, "tcp6"))
	}
	copyFixture(t, "hooks.status", cfg.HookFile)
	pty := filepath.Join(cfg.PtsDir, "0")
	if err := os.WriteFile(pty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(pty, ptyAt, ptyAt); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func copyFixture(t *testing.T, name, dst string) {
	t.Helper()
	if err := os.WriteFile(dst, []byte(mustRead(t, "testdata/"+name)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCollectorRemembersPortTraffic(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	cfg := fakeRoot(t, "tcp", "tcp6", t0.Add(-time.Minute))
	c := NewCollector(cfg)

	hb := c.Collect(t0)
	want := core.Heartbeat{
		WorkspaceID:     42,
		EditorClients:   3,
		LastTerminalIn:  t0.Add(-time.Minute),
		LastPortTraffic: t0,
		ListeningPorts:  []int{3000, 5173, 8080},
		Hooks: []core.Hook{
			{Name: "onCreateCommand", Status: "ok"},
			{Name: "postCreateCommand", Status: "failed"},
			{Name: "postStartCommand", Status: "running"},
		},
	}
	if !reflect.DeepEqual(hb, want) {
		t.Fatalf("first collect:\n got %+v\nwant %+v", hb, want)
	}

	// Traffic stops: the last-seen time sticks, clients drop to zero.
	copyFixture(t, "tcp-idle", filepath.Join(cfg.ProcNetDir, "tcp"))
	os.Remove(filepath.Join(cfg.ProcNetDir, "tcp6"))
	hb = c.Collect(t0.Add(30 * time.Second))
	if !hb.LastPortTraffic.Equal(t0) || hb.EditorClients != 0 || len(hb.ListeningPorts) != 0 {
		t.Fatalf("second collect: %+v", hb)
	}
}

func TestSendHeartbeat(t *testing.T) {
	var got core.Heartbeat
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/agent/heartbeat" {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	s := Sender{APIURL: srv.URL + "/", Token: "tok", Client: srv.Client()}
	hb := core.Heartbeat{WorkspaceID: 7, EditorClients: 1, ListeningPorts: []int{3000}}
	if err := s.Send(context.Background(), hb); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer tok" || got.WorkspaceID != 7 || got.EditorClients != 1 {
		t.Fatalf("auth %q body %+v", auth, got)
	}

	s.Token = "bad"
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "no", http.StatusUnauthorized) })
	if err := s.Send(context.Background(), hb); err == nil {
		t.Fatal("want error on 401")
	}
}

func TestConfigFromEnv(t *testing.T) {
	env := map[string]string{
		"WEBFORGE_API_URL":      "http://api:8080",
		"WEBFORGE_AGENT_TOKEN":  "tok",
		"WEBFORGE_WORKSPACE_ID": "12",
	}
	cfg, err := ConfigFromEnv(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.WorkspaceID != 12 || cfg.IDEPort != 3100 || cfg.Interval != 30*time.Second || cfg.ProcNetDir != "/proc/net" || cfg.HookFile != "/tmp/webforge/hooks.status" {
		t.Fatalf("defaults wrong: %+v", cfg)
	}
	env["WEBFORGE_IGNORE_PORTS"] = "22, 9000"
	env["WEBFORGE_IDE_PORT"] = "3200"
	cfg, _ = ConfigFromEnv(func(k string) string { return env[k] })
	if !reflect.DeepEqual(cfg.ExcludePorts(), []int{3200, 22, 9000}) {
		t.Fatalf("exclude = %v", cfg.ExcludePorts())
	}
	delete(env, "WEBFORGE_AGENT_TOKEN")
	if _, err := ConfigFromEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("want error without token")
	}
}
