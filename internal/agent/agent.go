package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"webforge/internal/core"
)

// Config is everything the agent needs; ConfigFromEnv fills it in a workspace.
type Config struct {
	APIURL      string
	Token       string
	WorkspaceID int64
	IDEPort     int
	IgnorePorts []int
	Interval    time.Duration
	ProcNetDir  string // /proc/net
	PtsDir      string // /dev/pts
	HookFile    string // written by /opt/webforge/bin/hook
}

// ConfigFromEnv reads WEBFORGE_* variables; getenv is os.Getenv outside tests.
func ConfigFromEnv(getenv func(string) string) (Config, error) {
	cfg := Config{
		APIURL:     strings.TrimRight(getenv("WEBFORGE_API_URL"), "/"),
		Token:      getenv("WEBFORGE_AGENT_TOKEN"),
		IDEPort:    3100,
		Interval:   30 * time.Second,
		ProcNetDir: "/proc/net",
		PtsDir:     "/dev/pts",
		HookFile:   "/tmp/webforge/hooks.status",
	}
	if cfg.APIURL == "" || cfg.Token == "" {
		return cfg, errors.New("WEBFORGE_API_URL and WEBFORGE_AGENT_TOKEN are required")
	}
	id, err := strconv.ParseInt(getenv("WEBFORGE_WORKSPACE_ID"), 10, 64)
	if err != nil || id <= 0 {
		return cfg, errors.New("WEBFORGE_WORKSPACE_ID must be a positive integer")
	}
	cfg.WorkspaceID = id

	// Optional overrides.
	if v := getenv("WEBFORGE_IDE_PORT"); v != "" {
		if cfg.IDEPort, err = strconv.Atoi(v); err != nil {
			return cfg, fmt.Errorf("WEBFORGE_IDE_PORT: %w", err)
		}
	}
	if v := getenv("WEBFORGE_HEARTBEAT_INTERVAL"); v != "" {
		if cfg.Interval, err = time.ParseDuration(v); err != nil {
			return cfg, fmt.Errorf("WEBFORGE_HEARTBEAT_INTERVAL: %w", err)
		}
	}
	if v := getenv("WEBFORGE_STATE_DIR"); v != "" {
		cfg.HookFile = filepath.Join(v, "hooks.status")
	}
	for _, p := range strings.Split(getenv("WEBFORGE_IGNORE_PORTS"), ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
			cfg.IgnorePorts = append(cfg.IgnorePorts, n)
		}
	}
	return cfg, nil
}

// ExcludePorts are never reported as listening ports: the IDE plus extras.
func (c Config) ExcludePorts() []int { return append([]int{c.IDEPort}, c.IgnorePorts...) }

// LastTerminalInput returns the newest atime among /dev/pts/<n>. The kernel
// bumps a tty's atime when a process reads input from it (what `w` shows as
// idle time) and its mtime on output, so atime tracks typing, not builds
// printing logs. The kernel only updates it in 8 s steps. Missing dir = zero.
func LastTerminalInput(ptsDir string) (time.Time, error) {
	entries, err := os.ReadDir(ptsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	var last time.Time
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue // ptmx
		}
		info, err := e.Info()
		if err != nil {
			continue // pty closed between ReadDir and Stat
		}
		if at := atime(info); at.After(last) {
			last = at
		}
	}
	return last, nil
}

// ParseHooks reads the hook status file: one "<hook> <status>" per line,
// appended over time. The last status per hook wins; order is first seen.
func ParseHooks(r io.Reader) []core.Hook {
	out := []core.Hook{}
	idx := map[string]int{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 {
			continue
		}
		if i, ok := idx[f[0]]; ok {
			out[i].Status = f[1]
			continue
		}
		idx[f[0]] = len(out)
		out = append(out, core.Hook{Name: f[0], Status: f[1]})
	}
	return out
}

// Collector builds heartbeats. It remembers when port traffic was last seen
// because /proc only shows connections open right now.
type Collector struct {
	cfg         Config
	lastTraffic time.Time
	log         *slog.Logger
}

func NewCollector(cfg Config) *Collector {
	return &Collector{cfg: cfg, log: slog.Default()}
}

// Collect samples the container at now. Read errors are logged and the
// affected fields left empty, so one bad source never stops heartbeats.
func (c *Collector) Collect(now time.Time) core.Heartbeat {
	hb := core.Heartbeat{WorkspaceID: c.cfg.WorkspaceID, ListeningPorts: []int{}, Hooks: []core.Hook{}}

	// Sockets: listeners, IDE clients, forwarded-port traffic.
	var socks []Socket
	for _, name := range []string{"tcp", "tcp6"} {
		f, err := os.Open(filepath.Join(c.cfg.ProcNetDir, name))
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				c.log.Warn("read sockets", "file", name, "err", err)
			}
			continue
		}
		s, err := ParseProcNet(f)
		f.Close()
		if err != nil {
			c.log.Warn("parse sockets", "file", name, "err", err)
		}
		socks = append(socks, s...)
	}
	hb.ListeningPorts = ListeningPorts(socks, c.cfg.ExcludePorts())
	hb.EditorClients = EditorClients(socks, c.cfg.IDEPort)
	if PortTraffic(socks, hb.ListeningPorts) {
		c.lastTraffic = now
	}
	hb.LastPortTraffic = c.lastTraffic

	// Terminal input and lifecycle hooks.
	var err error
	if hb.LastTerminalIn, err = LastTerminalInput(c.cfg.PtsDir); err != nil {
		c.log.Warn("read ptys", "err", err)
	}
	if f, err := os.Open(c.cfg.HookFile); err == nil {
		hb.Hooks = ParseHooks(f)
		f.Close()
	}
	return hb
}

// Sender posts heartbeats to the API.
type Sender struct {
	APIURL string
	Token  string
	Client *http.Client
}

func (s Sender) Send(ctx context.Context, hb core.Heartbeat) error {
	body, err := json.Marshal(hb)
	if err != nil {
		return err
	}
	url := strings.TrimRight(s.APIURL, "/") + "/agent/heartbeat"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("heartbeat: %s", resp.Status)
	}
	return nil
}

// Run sends a heartbeat right away and then every cfg.Interval until ctx ends.
func Run(ctx context.Context, cfg Config) {
	col := NewCollector(cfg)
	snd := Sender{APIURL: cfg.APIURL, Token: cfg.Token, Client: &http.Client{Timeout: 10 * time.Second}}
	tick := time.NewTicker(cfg.Interval)
	defer tick.Stop()
	for {
		if err := snd.Send(ctx, col.Collect(time.Now())); err != nil && ctx.Err() == nil {
			col.log.Warn("heartbeat failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
