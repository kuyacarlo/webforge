// Command webforge-load drives the real workspace proxy under connection
// load without containers: N stub workspaces behind proxy.Handler, each with
// persistent WebSocket sessions plus periodic HTTP fetches, all authenticated
// through the real authorize -> ticket -> host-cookie flow.
//
//	go run ./cmd/webforge-load -workspaces 200 -conns 200 -duration 60s
//
// It prints a JSON report: request counts, latency percentiles, errors,
// goroutines and heap before/after. PERF-6/9 evidence.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"webforge/internal/core"
	"webforge/internal/proxy"
)

const (
	domain   = "load.test"
	dashHost = "webforge." + domain
	sessName = "wf_session"
)

type flags struct {
	workspaces int
	conns      int
	duration   time.Duration
	getEvery   time.Duration
	negProbes  int
	jsonOut    bool
}

func main() {
	var f flags
	flag.IntVar(&f.workspaces, "workspaces", 200, "stub workspaces to create")
	flag.IntVar(&f.conns, "conns", 200, "concurrent WS+HTTP sessions")
	flag.DurationVar(&f.duration, "duration", 60*time.Second, "steady-state duration")
	flag.DurationVar(&f.getEvery, "get-every", 5*time.Second, "HTTP GET interval per session")
	flag.IntVar(&f.negProbes, "neg-probes", 0, "unauthenticated probes per second during load (SEC-9)")
	flag.BoolVar(&f.jsonOut, "json", false, "print only the JSON report")
	flag.Parse()
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	if !f.jsonOut {
		log.Info("webforge-load starting", "workspaces", f.workspaces, "conns", f.conns, "duration", f.duration)
	}

	// Backend: every workspace resolves here; HTTP echoes, /ws upgrades.
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ws" {
			c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
			if err != nil {
				return
			}
			defer c.Close(websocket.StatusNormalClosure, "")
			for {
				mt, data, err := c.Read(r.Context())
				if err != nil {
					return
				}
				if err := c.Write(r.Context(), mt, data); err != nil {
					return
				}
			}
		}
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintln(w, "ok")
	}))
	defer backend.Close()
	backendAddr := strings.TrimPrefix(backend.URL, "http://")

	// Stub stores: one owner (id 1), all workspaces owned by them and running.
	store := &memFinder{byName: map[string]core.Workspace{}}
	for i := 0; i < f.workspaces; i++ {
		name := fmt.Sprintf("ws-%04d", i)
		store.byName[name] = core.Workspace{
			ID: int64(i + 1), Name: name, OwnerID: 1, State: core.StateRunning,
			ContainerID: fmt.Sprintf("stub-%d", i), MachineSize: "small",
		}
	}
	h, err := proxy.New(proxy.Options{
		Domain:        domain,
		DashboardHost: dashHost,
		Secure:        false,
		Key:           []byte("webforge-load-test-key-32b!!"),
		Dashboard:     http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }),
		SessionCookie: sessName,
		Workspaces:    store,
		Users:         userFinder{},
		Ports:         portLister{},
		Addrs:         addrResolver{addr: backendAddr},
		Sessions:      sessionResolver{},
		Logger:        slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		log.Error("proxy.New", "err", err)
		os.Exit(1)
	}
	front := httptest.NewServer(h)
	defer front.Close()
	frontAddr := strings.TrimPrefix(front.URL, "http://")

	// One HTTP client whose dialer always lands on the proxy; the request
	// URL keeps the workspace Host, exactly like Caddy forwarding by Host.
	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, frontAddr)
		},
	}}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Mint a host cookie per workspace through the real authorize flow.
	cookies := map[string]string{}
	for name := range store.byName {
		ck, err := authorize(ctx, client, name)
		if err != nil {
			log.Error("authorize", "workspace", name, "err", err)
			os.Exit(1)
		}
		cookies[name] = ck
	}
	if !f.jsonOut {
		log.Info("cookies minted", "count", len(cookies))
	}

	stats := &metrics{}
	var wg sync.WaitGroup
	runtime.GC()
	var m0 runtime.MemStats
	runtime.ReadMemStats(&m0)
	g0 := runtime.NumGoroutine()

	// conns sessions spread across workspaces; each holds a WS and polls HTTP.
	for i := 0; i < f.conns; i++ {
		name := fmt.Sprintf("ws-%04d", i%f.workspaces)
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			session(ctx, client, frontAddr, name, cookies[name], f.getEvery, stats)
		}(name)
	}

	// SEC-9: unauthenticated probes during load must never reach the backend.
	neg := &negProbe{client: client}
	if f.negProbes > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			neg.run(ctx, f.negProbes, f.workspaces)
		}()
	}

	// Let connections establish, then measure the steady state.
	time.Sleep(5 * time.Second)
	start := time.Now()
	ticker := time.NewTicker(10 * time.Second)
	for {
		select {
		case <-ctx.Done():
			goto done
		case <-ticker.C:
			if time.Since(start) >= f.duration {
				goto done
			}
		}
	}
done:
	stop()
	wg.Wait()

	var m1 runtime.MemStats
	runtime.ReadMemStats(&m1)
	report := map[string]any{
		"workspaces":    f.workspaces,
		"sessions":      f.conns,
		"duration_s":    time.Since(start).Seconds(),
		"requests":      stats.total.Load(),
		"errors":        stats.errs.Load(),
		"ws_connects":   stats.wsOK.Load(),
		"ws_failures":   stats.wsErr.Load(),
		"latency_ms":    stats.summary(),
		"statuses":      stats.statusSnapshot(),
		"neg_probes":    neg.snapshot(),
		"goroutines":    []int{g0, runtime.NumGoroutine()},
		"heap_alloc_mb": []float64{float64(m0.HeapAlloc) / 1e6, float64(m1.HeapAlloc) / 1e6},
	}
	out, _ := json.MarshalIndent(report, "", "  ")
	fmt.Println(string(out))
}

// session holds one WebSocket and polls HTTP until ctx ends.
func session(ctx context.Context, c *http.Client, addr, wsName, cookie string, every time.Duration, st *metrics) {
	base := "http://" + wsName + ".ws." + domain
	// WebSocket through the proxy: coder/websocket dials the URL host, so a
	// custom dialer maps every host onto the front server.
	// Timeout must be 0: for upgraded connections it would kill the socket.
	wsClient := *c
	wsClient.Timeout = 0
	wsClient.Transport = &http.Transport{DialContext: func(ctx context.Context, network, a string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}}
	dctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for {
			conn, _, err := websocket.Dial(dctx, "ws://"+wsName+".ws."+domain+"/ws", &websocket.DialOptions{
				HTTPClient:   &wsClient,
				HTTPHeader:   http.Header{"Cookie": {cookie}},
				Subprotocols: []string{"echo"},
			})
			if err != nil {
				select {
				case <-dctx.Done():
					return
				case <-time.After(2 * time.Second):
				}
				select {
				case <-dctx.Done():
					return
				default:
				}
				st.wsErr.Add(1)
				continue
			}
			st.wsOK.Add(1)
			// Reads process pong replies; Ping alone never sees them.
			go func() {
				for {
					if _, _, err := conn.Read(dctx); err != nil {
						return
					}
				}
			}()
			// Ping-pong until the connection drops or ctx ends.
			for {
				wctx, wcancel := context.WithTimeout(dctx, 10*time.Second)
				err := conn.Ping(wctx)
				wcancel()
				if err != nil {
					conn.CloseNow()
					break
				}
				select {
				case <-dctx.Done():
					conn.CloseNow()
					return
				case <-time.After(time.Second):
				}
			}
		}
	}()

	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", base+"/", nil)
		req.Header.Set("Cookie", cookie)
		start := time.Now()
		resp, err := c.Do(req)
		st.observe(time.Since(start), err)
		if err == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 200 {
				st.errs.Add(1)
				st.status(strconv.Itoa(resp.StatusCode))
			}
		}
	}
}

// authorize runs the real dashboard flow for one ws host and returns the
// host cookie value the browser would hold afterwards. Redirects are not
// followed: each hop is asserted explicitly.
func authorize(ctx context.Context, c *http.Client, wsName string) (string, error) {
	noRedirect := *c
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c = &noRedirect
	wsHost := wsName + ".ws." + domain
	// 1. ws host redirects a browser to the dashboard authorize endpoint.
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+wsHost+"/", nil)
	req.Header.Set("Accept", "text/html")
	resp, err := c.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", fmt.Errorf("no redirect to authorize (status %d)", resp.StatusCode)
	}
	// 2. Dashboard authorize with a session cookie -> ticket redirect.
	req, _ = http.NewRequestWithContext(ctx, "GET", loc, nil)
	req.Header.Set("Cookie", sessName+"=load")
	resp, err = c.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	loc = resp.Header.Get("Location")
	if loc == "" || !strings.Contains(loc, "/__webforge/callback") {
		return "", fmt.Errorf("authorize did not redirect to callback (status %d loc %q)", resp.StatusCode, loc)
	}
	// 3. Callback on the ws host sets the host cookie, then redirects.
	req, _ = http.NewRequestWithContext(ctx, "GET", loc, nil)
	resp, err = c.Do(req)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	for _, ck := range resp.Cookies() {
		if ck.Name == "webforge_ws" || ck.Name == "__Host-webforge_ws" {
			return ck.Name + "=" + ck.Value, nil
		}
	}
	return "", fmt.Errorf("callback set no ws cookie (status %d)", resp.StatusCode)
}

// negProbe fires unauthenticated requests at random workspaces while load is
// running. Any response that is not a redirect-to-authorize or a 4xx is a
// potential auth bypass (SEC-9).
type negProbe struct {
	client *http.Client
	mu     sync.Mutex
	total  int
	bad    map[int]int
}

func (n *negProbe) run(ctx context.Context, perSecond, workspaces int) {
	n.bad = map[int]int{}
	t := time.NewTicker(time.Second / time.Duration(perSecond))
	defer t.Stop()
	i := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		name := fmt.Sprintf("ws-%04d", i%workspaces)
		i++
		req, _ := http.NewRequestWithContext(ctx, "GET",
			"http://"+name+".ws."+domain+"/", nil)
		// Non-HTML accept: a signed-out browser gets a 302 to authorize, an
		// API client must get 403 — never workspace content.
		req.Header.Set("Accept", "application/json")
		resp, err := n.client.Do(req)
		if err != nil {
			continue
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 200 {
			n.mu.Lock()
			n.bad[200]++
			n.mu.Unlock()
		}
		n.mu.Lock()
		n.total++
		n.mu.Unlock()
	}
}

func (n *negProbe) snapshot() map[string]int {
	n.mu.Lock()
	defer n.mu.Unlock()
	out := map[string]int{"total": n.total, "bypasses": 0}
	for code, c := range n.bad {
		out["status_"+strconv.Itoa(code)] = c
		out["bypasses"] += c
	}
	return out
}

// ---- stub stores ----

type memFinder struct {
	mu     sync.RWMutex
	byName map[string]core.Workspace
}

func (s *memFinder) WorkspaceByName(_ context.Context, name string) (core.Workspace, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	ws, ok := s.byName[name]
	if !ok {
		return core.Workspace{}, core.ErrNotFound
	}
	return ws, nil
}

type userFinder struct{}

func (userFinder) UserByID(_ context.Context, id int64) (core.User, error) {
	return core.User{ID: id, DisplayName: "loader", IsAdmin: true}, nil
}

type portLister struct{}

func (portLister) Ports(context.Context, int64) ([]core.Port, error) { return nil, nil }

type addrResolver struct{ addr string }

func (a addrResolver) Addr(context.Context, string, int) (string, error) { return a.addr, nil }

type sessionResolver struct{}

func (sessionResolver) UserFromRequestCookie(_ context.Context, v string) (core.User, error) {
	if v == "" {
		return core.User{}, fmt.Errorf("no session")
	}
	return core.User{ID: 1, DisplayName: "loader", IsAdmin: true}, nil
}

// ---- metrics ----

type metrics struct {
	total    atomic.Int64
	errs     atomic.Int64
	wsOK     atomic.Int64
	wsErr    atomic.Int64
	mu       sync.Mutex
	lat      []time.Duration
	statuses map[string]int64
}

func (m *metrics) status(code string) {
	m.mu.Lock()
	if m.statuses == nil {
		m.statuses = map[string]int64{}
	}
	m.statuses[code]++
	m.mu.Unlock()
}

func (m *metrics) observe(d time.Duration, err error) {
	m.total.Add(1)
	if err != nil && !errors.Is(err, context.Canceled) {
		m.errs.Add(1)
	}
	m.mu.Lock()
	m.lat = append(m.lat, d)
	m.mu.Unlock()
}

func (m *metrics) statusSnapshot() map[string]int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]int64{}
	for k, v := range m.statuses {
		out[k] = v
	}
	return out
}

func (m *metrics) summary() map[string]float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.lat) == 0 {
		return nil
	}
	s := append([]time.Duration(nil), m.lat...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	p := func(q float64) float64 { return float64(s[int(float64(len(s)-1)*q)].Microseconds()) / 1000 }
	return map[string]float64{
		"count": float64(len(s)), "p50_ms": p(0.50), "p95_ms": p(0.95),
		"p99_ms": p(0.99), "max_ms": float64(s[len(s)-1].Microseconds()) / 1000,
	}
}

var _ = url.Values{} // keep net/url import if unused paths change
