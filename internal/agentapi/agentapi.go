// Package agentapi is the server side of the in-workspace agent: it
// authenticates heartbeats with per-workspace tokens and turns them into
// activity, discovered ports and lifecycle-hook events.
package agentapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"webforge/internal/core"
)

// Store is the slice of core.Store the heartbeat handler needs.
type Store interface {
	TouchActivity(ctx context.Context, id int64) error
	Ports(ctx context.Context, workspaceID int64) ([]core.Port, error)
	UpsertPort(ctx context.Context, p core.Port) error
	AddEvent(ctx context.Context, e core.Event) error
}

// Tokens derives per-workspace secrets from WEBFORGE_SECRET_KEY. Nothing is
// stored: the engine puts TokenFor(id) into the container env, the agent
// sends it back, and the server recomputes it.
type Tokens struct{ key []byte }

func NewTokens(secretKey []byte) Tokens {
	m := hmac.New(sha256.New, secretKey)
	m.Write([]byte("webforge agent tokens v1"))
	return Tokens{key: m.Sum(nil)}
}

func (t Tokens) derive(purpose string, id int64) string {
	m := hmac.New(sha256.New, t.key)
	m.Write([]byte(purpose + ":" + strconv.FormatInt(id, 10)))
	return hex.EncodeToString(m.Sum(nil))
}

// TokenFor is the agent bearer token for workspace id (WEBFORGE_AGENT_TOKEN).
func (t Tokens) TokenFor(id int64) string { return t.derive("agent", id) }

// IDETokenFor is the openvscode-server connection token for workspace id
// (WEBFORGE_IDE_TOKEN); the proxy injects the same value.
func (t Tokens) IDETokenFor(id int64) string { return t.derive("ide", id) }

// Valid reports whether token is the agent token for id, in constant time.
func (t Tokens) Valid(id int64, token string) bool {
	return hmac.Equal([]byte(token), []byte(t.TokenFor(id)))
}

// Server handles POST /agent/heartbeat.
type Server struct {
	Tokens
	store Store
	now   func() time.Time
	log   *slog.Logger
	// ActivityWindow: terminal input or port traffic newer than this counts.
	// Two heartbeat intervals plus the 8 s pty atime granularity.
	ActivityWindow time.Duration

	mu      sync.Mutex
	editors map[int64]int         // last editor client count per workspace
	hooks   map[int64][]core.Hook // last reported hook statuses
}

func New(secretKey []byte, st Store) *Server {
	return &Server{
		Tokens:         NewTokens(secretKey),
		store:          st,
		now:            time.Now,
		log:            slog.Default(),
		ActivityWindow: 90 * time.Second,
		editors:        map[int64]int{},
		hooks:          map[int64][]core.Hook{},
	}
}

func (s *Server) Routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /agent/heartbeat", s.heartbeat)
}

// Hooks returns the hook statuses from the workspace's latest heartbeat.
func (s *Server) Hooks(id int64) []core.Hook {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.hooks[id])
}

func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	// Decode, then authenticate against the claimed workspace id.
	var hb core.Heartbeat
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&hb); err != nil {
		http.Error(w, "bad heartbeat", http.StatusBadRequest)
		return
	}
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !s.Valid(hb.WorkspaceID, token) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if hb.WorkspaceID <= 0 {
		http.Error(w, "bad workspace id", http.StatusBadRequest)
		return
	}

	if err := s.apply(r.Context(), hb); err != nil {
		if errors.Is(err, core.ErrNotFound) {
			http.Error(w, "unknown workspace", http.StatusNotFound)
			return
		}
		s.log.Error("heartbeat", "workspace", hb.WorkspaceID, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// apply records activity, new ports and hook status changes.
func (s *Server) apply(ctx context.Context, hb core.Heartbeat) error {
	id := hb.WorkspaceID
	now := s.now()

	// Activity: recent typing or port use, or an editor tab newly opened. An
	// editor that merely stays open does not count, so idle stop still works
	// (and the IDE can show its warning) while a tab is left open.
	s.mu.Lock()
	newEditor := hb.EditorClients > s.editors[id]
	s.editors[id] = hb.EditorClients
	s.mu.Unlock()
	recent := func(t time.Time) bool { return !t.IsZero() && now.Sub(t) <= s.ActivityWindow }
	if newEditor || recent(hb.LastTerminalIn) || recent(hb.LastPortTraffic) {
		if err := s.store.TouchActivity(ctx, id); err != nil {
			return err
		}
	}

	// Ports: add newly discovered ones as private; never touch existing rows,
	// so forwardPorts labels and user-chosen visibility survive.
	existing, err := s.store.Ports(ctx, id)
	if err != nil {
		return err
	}
	for _, p := range hb.ListeningPorts {
		if p <= 0 || p > 65535 || slices.ContainsFunc(existing, func(e core.Port) bool { return e.Port == p }) {
			continue
		}
		if err := s.store.UpsertPort(ctx, core.Port{WorkspaceID: id, Port: p, Visibility: core.VisPrivate, Source: "agent"}); err != nil {
			return err
		}
	}

	// Hooks: one event per status change.
	s.mu.Lock()
	prev := s.hooks[id]
	s.hooks[id] = slices.Clone(hb.Hooks)
	s.mu.Unlock()
	for _, h := range hb.Hooks {
		if slices.Contains(prev, h) {
			continue
		}
		if err := s.store.AddEvent(ctx, core.Event{WorkspaceID: id, Kind: "hook", Message: h.Name + " " + h.Status, CreatedAt: now}); err != nil {
			return err
		}
	}
	return nil
}
