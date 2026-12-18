package agentapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"testing"
	"time"

	"webforge/internal/core"
)

// fakeStore keeps ports, touches and events in memory.
type fakeStore struct {
	known   map[int64]bool
	ports   map[int64][]core.Port
	touched []int64
	events  []core.Event
}

func newFake(ids ...int64) *fakeStore {
	f := &fakeStore{known: map[int64]bool{}, ports: map[int64][]core.Port{}}
	for _, id := range ids {
		f.known[id] = true
	}
	return f
}

func (f *fakeStore) TouchActivity(_ context.Context, id int64) error {
	if !f.known[id] {
		return core.ErrNotFound
	}
	f.touched = append(f.touched, id)
	return nil
}

func (f *fakeStore) Ports(_ context.Context, id int64) ([]core.Port, error) {
	if !f.known[id] {
		return nil, core.ErrNotFound
	}
	return f.ports[id], nil
}

func (f *fakeStore) UpsertPort(_ context.Context, p core.Port) error {
	for i, q := range f.ports[p.WorkspaceID] {
		if q.Port == p.Port {
			f.ports[p.WorkspaceID][i] = p
			return nil
		}
	}
	f.ports[p.WorkspaceID] = append(f.ports[p.WorkspaceID], p)
	return nil
}

func (f *fakeStore) AddEvent(_ context.Context, e core.Event) error {
	f.events = append(f.events, e)
	return nil
}

var now = time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)

func newServer(st Store) (*Server, *http.ServeMux) {
	s := New([]byte("test-secret-key"), st)
	s.now = func() time.Time { return now }
	mux := http.NewServeMux()
	s.Routes(mux)
	return s, mux
}

func post(mux *http.ServeMux, token string, hb core.Heartbeat) int {
	body, _ := json.Marshal(hb)
	req := httptest.NewRequest(http.MethodPost, "/agent/heartbeat", bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Code
}

func TestTokens(t *testing.T) {
	a, b := NewTokens([]byte("k1")), NewTokens([]byte("k2"))
	if a.TokenFor(1) == a.TokenFor(2) || a.TokenFor(1) == b.TokenFor(1) || a.TokenFor(1) == a.IDETokenFor(1) {
		t.Fatal("tokens must differ by id, key and purpose")
	}
	if a.TokenFor(1) != NewTokens([]byte("k1")).TokenFor(1) || len(a.TokenFor(1)) != 64 {
		t.Fatal("token must be deterministic hex sha256")
	}
	if !a.Valid(1, a.TokenFor(1)) || a.Valid(1, a.TokenFor(2)) || a.Valid(1, "") {
		t.Fatal("Valid wrong")
	}
}

func TestHeartbeatAuth(t *testing.T) {
	st := newFake(1, 2)
	s, mux := newServer(st)
	cases := []struct {
		name  string
		token string
		id    int64
		want  int
	}{
		{"no token", "", 1, http.StatusUnauthorized},
		{"other workspace's token", s.TokenFor(2), 1, http.StatusUnauthorized},
		{"garbage", "abc", 1, http.StatusUnauthorized},
		{"bad id", s.TokenFor(0), 0, http.StatusBadRequest},
		{"unknown workspace", s.TokenFor(9), 9, http.StatusNotFound},
		{"ok", s.TokenFor(1), 1, http.StatusNoContent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := post(mux, c.token, core.Heartbeat{WorkspaceID: c.id, ListeningPorts: []int{}}); got != c.want {
				t.Errorf("status %d, want %d", got, c.want)
			}
		})
	}
	if len(st.events) != 0 || len(st.touched) != 0 {
		t.Errorf("rejected heartbeats must not write: %+v %+v", st.events, st.touched)
	}

	// Wrong method and oversized bodies.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/agent/heartbeat", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET = %d", rec.Code)
	}
	big := bytes.Repeat([]byte(" "), 2<<20)
	req := httptest.NewRequest(http.MethodPost, "/agent/heartbeat", bytes.NewReader(big))
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("oversized = %d", rec.Code)
	}
}

func TestHeartbeatActivity(t *testing.T) {
	cases := []struct {
		name  string
		beats []core.Heartbeat
		want  int // TouchActivity calls
	}{
		{"nothing happening", []core.Heartbeat{{}}, 0},
		{"recent terminal input", []core.Heartbeat{{LastTerminalIn: now.Add(-20 * time.Second)}}, 1},
		{"stale terminal input", []core.Heartbeat{{LastTerminalIn: now.Add(-10 * time.Minute)}}, 0},
		{"recent port traffic", []core.Heartbeat{{LastPortTraffic: now.Add(-5 * time.Second)}}, 1},
		// An open editor alone is not activity, otherwise the IDE could never
		// show the idle warning. A newly opened editor is.
		{"editor opened then stays open", []core.Heartbeat{{EditorClients: 1}, {EditorClients: 1}, {EditorClients: 1}}, 1},
		{"second tab opens", []core.Heartbeat{{EditorClients: 1}, {EditorClients: 2}}, 2},
		{"editor closes and reopens", []core.Heartbeat{{EditorClients: 1}, {EditorClients: 0}, {EditorClients: 1}}, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := newFake(1)
			s, mux := newServer(st)
			for _, hb := range c.beats {
				hb.WorkspaceID = 1
				if code := post(mux, s.TokenFor(1), hb); code != http.StatusNoContent {
					t.Fatalf("status %d", code)
				}
			}
			if len(st.touched) != c.want {
				t.Errorf("touched %d times, want %d", len(st.touched), c.want)
			}
		})
	}
}

func TestHeartbeatPorts(t *testing.T) {
	st := newFake(1)
	st.ports[1] = []core.Port{
		{WorkspaceID: 1, Port: 3000, Label: "web", Visibility: core.VisOrg, Source: "forwardPorts"},
		{WorkspaceID: 1, Port: 8080, Visibility: core.VisPublic, Source: "agent"},
	}
	s, mux := newServer(st)
	if code := post(mux, s.TokenFor(1), core.Heartbeat{WorkspaceID: 1, ListeningPorts: []int{3000, 5173, 8080}}); code != http.StatusNoContent {
		t.Fatalf("status %d", code)
	}
	got := st.ports[1]
	sort.Slice(got, func(i, j int) bool { return got[i].Port < got[j].Port })
	want := []core.Port{
		{WorkspaceID: 1, Port: 3000, Label: "web", Visibility: core.VisOrg, Source: "forwardPorts"},
		{WorkspaceID: 1, Port: 5173, Visibility: core.VisPrivate, Source: "agent"},
		{WorkspaceID: 1, Port: 8080, Visibility: core.VisPublic, Source: "agent"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ports\n got %+v\nwant %+v", got, want)
	}
}

func TestHeartbeatHookEvents(t *testing.T) {
	st := newFake(1)
	s, mux := newServer(st)
	send := func(hooks ...core.Hook) {
		t.Helper()
		if code := post(mux, s.TokenFor(1), core.Heartbeat{WorkspaceID: 1, Hooks: hooks}); code != http.StatusNoContent {
			t.Fatalf("status %d", code)
		}
	}
	send(core.Hook{Name: "postStartCommand", Status: "running"})
	send(core.Hook{Name: "postStartCommand", Status: "running"}) // unchanged: no event
	send(core.Hook{Name: "onCreateCommand", Status: "ok"}, core.Hook{Name: "postStartCommand", Status: "failed"})

	var got []string
	for _, e := range st.events {
		if e.Kind != "hook" || e.WorkspaceID != 1 || e.ActorID != nil {
			t.Errorf("bad event %+v", e)
		}
		got = append(got, e.Message)
	}
	want := []string{"postStartCommand running", "onCreateCommand ok", "postStartCommand failed"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if hooks := s.Hooks(1); !reflect.DeepEqual(hooks, []core.Hook{{Name: "onCreateCommand", Status: "ok"}, {Name: "postStartCommand", Status: "failed"}}) {
		t.Errorf("Hooks(1) = %+v", hooks)
	}
}
