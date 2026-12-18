package idle

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"webforge/internal/core"
)

func TestDecide(t *testing.T) {
	m := time.Minute
	cases := []struct {
		idle, timeout time.Duration
		act           Action
		msg           string
	}{
		{0, 30 * m, None, ""},
		{24*m + 59*time.Second, 30 * m, None, ""},
		{25 * m, 30 * m, Warn, "Idle for 25 min. Stopping in 5 min"},
		{27*m + 30*time.Second, 30 * m, Warn, "Idle for 27 min. Stopping in 3 min"},
		{29*m + 59*time.Second, 30 * m, Warn, "Idle for 29 min. Stopping in 1 min"},
		{30 * m, 30 * m, Stop, ""},
		{3 * time.Hour, 30 * m, Stop, ""},
		{55 * m, 60 * m, Warn, "Idle for 55 min. Stopping in 5 min"},
		{2 * m, 3 * m, Warn, "Idle for 2 min. Stopping in 1 min"}, // timeout shorter than the warning lead
		{0, 3 * m, None, ""},
	}
	for _, c := range cases {
		act, msg := Decide(c.idle, c.timeout)
		if act != c.act || msg != c.msg {
			t.Errorf("Decide(%v, %v) = %v %q, want %v %q", c.idle, c.timeout, act, msg, c.act, c.msg)
		}
	}
}

type fakeList struct {
	ws  []core.Workspace
	err error
}

func (f *fakeList) Workspaces(context.Context, int64) ([]core.Workspace, error) { return f.ws, f.err }

type fakeStopper struct {
	stopped []int64
	err     error
}

func (f *fakeStopper) StopIdle(_ context.Context, id int64) error {
	f.stopped = append(f.stopped, id)
	return f.err
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func setup(ws ...core.Workspace) (*Reaper, *fakeList, *fakeStopper, *clock) {
	l, s := &fakeList{ws: ws}, &fakeStopper{}
	c := &clock{t: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
	r := New(l, s, 30*time.Minute)
	r.now = c.now
	return r, l, s, c
}

// prime makes the reaper see every workspace an hour before t0, so the
// "first seen" floor does not mask LastActiveAt in tests.
func prime(r *Reaper, c *clock) {
	t0 := c.t
	c.t = t0.Add(-time.Hour)
	r.Tick(context.Background())
	c.t = t0
}

func TestReaperWarnsThenStops(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	r, l, s, c := setup(
		core.Workspace{ID: 1, State: core.StateRunning, LastActiveAt: t0.Add(-26 * time.Minute)},
		core.Workspace{ID: 2, State: core.StateRunning, LastActiveAt: t0.Add(-31 * time.Minute)},
		core.Workspace{ID: 3, State: core.StateRunning, LastActiveAt: t0.Add(-time.Minute)},
		core.Workspace{ID: 4, State: core.StateStopped, LastActiveAt: t0.Add(-5 * time.Hour)},
	)
	ctx := context.Background()
	prime(r, c)
	r.Tick(ctx)

	if !reflect.DeepEqual(s.stopped, []int64{2}) {
		t.Fatalf("stopped %v, want [2]", s.stopped)
	}
	w, ok := r.Warning(1)
	if !ok || w.Message != "Idle for 26 min. Stopping in 4 min" || !w.StopAt.Equal(t0.Add(4*time.Minute)) {
		t.Fatalf("warning 1 = %+v %v", w, ok)
	}
	for _, id := range []int64{2, 3, 4} {
		if _, ok := r.Warning(id); ok {
			t.Errorf("unexpected warning for %d", id)
		}
	}

	// Workspace 1 sees activity: warning clears.
	l.ws[0].LastActiveAt = c.t
	c.t = c.t.Add(time.Minute)
	r.Tick(ctx)
	if _, ok := r.Warning(1); ok {
		t.Error("warning should clear after activity")
	}
}

func TestReaperKeepRunning(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	r, _, s, c := setup(core.Workspace{ID: 1, State: core.StateRunning, LastActiveAt: t0.Add(-25 * time.Minute)})
	ctx := context.Background()
	prime(r, c)
	r.Tick(ctx)
	if _, ok := r.Warning(1); !ok {
		t.Fatal("want warning before Keep running")
	}

	r.KeepRunning(1)
	if _, ok := r.Warning(1); ok {
		t.Fatal("Keep running must clear the warning at once")
	}

	// 20 min later: still inside the fresh 30 min window.
	c.t = t0.Add(20 * time.Minute)
	r.Tick(ctx)
	if len(s.stopped) != 0 {
		t.Fatal("stopped despite Keep running")
	}
	if _, ok := r.Warning(1); ok {
		t.Fatal("no warning expected 20 min after Keep running")
	}
	// 25 min after Keep running: warns again; 30 min: stops.
	c.t = t0.Add(25 * time.Minute)
	r.Tick(ctx)
	if w, ok := r.Warning(1); !ok || w.Message != "Idle for 25 min. Stopping in 5 min" {
		t.Fatalf("warning = %+v %v", w, ok)
	}
	c.t = t0.Add(30 * time.Minute)
	r.Tick(ctx)
	if !reflect.DeepEqual(s.stopped, []int64{1}) {
		t.Fatalf("stopped %v", s.stopped)
	}
}

func TestReaperFreshStartAndMissingActivity(t *testing.T) {
	// A running workspace with stale or no recorded activity (fresh start,
	// API restart) gets a full timeout from when the reaper first sees it.
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	r, _, s, c := setup(
		core.Workspace{ID: 1, State: core.StateRunning},
		core.Workspace{ID: 2, State: core.StateRunning, LastActiveAt: t0.Add(-5 * time.Hour)},
	)
	ctx := context.Background()
	r.Tick(ctx)
	if len(s.stopped) != 0 {
		t.Fatal("stopped on first sight")
	}
	c.t = c.t.Add(30 * time.Minute)
	r.Tick(ctx)
	if !reflect.DeepEqual(s.stopped, []int64{1, 2}) {
		t.Fatalf("stopped %v", s.stopped)
	}
}

func TestReaperErrors(t *testing.T) {
	t0 := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	r, l, s, c := setup(core.Workspace{ID: 1, State: core.StateRunning, LastActiveAt: t0.Add(-time.Hour)})
	ctx := context.Background()
	prime(r, c)

	l.err = errors.New("db down")
	r.Tick(ctx) // must not panic or stop anything
	if len(s.stopped) != 0 {
		t.Fatal("stopped without a list")
	}

	// A failed stop is retried on the next tick.
	l.err, s.err = nil, errors.New("engine busy")
	r.Tick(ctx)
	s.err = nil
	r.Tick(ctx)
	if !reflect.DeepEqual(s.stopped, []int64{1, 1}) {
		t.Fatalf("stopped %v, want retry", s.stopped)
	}
}
