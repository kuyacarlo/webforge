// Package idle stops running workspaces that have had no activity for the
// idle timeout, and exposes a warning for the IDE page shortly before.
package idle

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"webforge/internal/core"
)

// WarnBefore is how long before the stop the IDE shows its warning.
const WarnBefore = 5 * time.Minute

// Lister is the slice of core.Store the reaper reads.
type Lister interface {
	Workspaces(ctx context.Context, ownerID int64) ([]core.Workspace, error)
}

// Stopper stops one idle workspace (the workspace service's StopIdle).
type Stopper interface {
	StopIdle(ctx context.Context, id int64) error
}

type Action int

const (
	None Action = iota
	Warn
	Stop
)

func (a Action) String() string { return [...]string{"none", "warn", "stop"}[a] }

// Decide maps idle time to an action. Warnings say whole minutes idle
// (rounded down) and minutes left (rounded up), e.g. "Idle for 25 min.
// Stopping in 5 min" for a 30 min timeout.
func Decide(idle, timeout time.Duration) (Action, string) {
	warnAt := max(timeout-WarnBefore, 0)
	switch {
	case idle >= timeout:
		return Stop, ""
	case idle >= warnAt && idle > 0:
		left := timeout - idle
		return Warn, fmt.Sprintf("Idle for %d min. Stopping in %d min",
			int(idle/time.Minute), int((left+time.Minute-1)/time.Minute))
	}
	return None, ""
}

// Warning is what the IDE page shows above the editor.
type Warning struct {
	Message string
	StopAt  time.Time
}

// Reaper checks running workspaces on every Tick.
type Reaper struct {
	list    Lister
	stopper Stopper
	timeout time.Duration
	now     func() time.Time
	log     *slog.Logger

	mu       sync.Mutex
	seen     map[int64]time.Time // first time seen running: floor for stale LastActiveAt
	keep     map[int64]time.Time // last Keep running click
	warnings map[int64]Warning
}

// New builds a reaper; timeout <= 0 means the 30 min default.
func New(list Lister, stopper Stopper, timeout time.Duration) *Reaper {
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	return &Reaper{
		list: list, stopper: stopper, timeout: timeout, now: time.Now, log: slog.Default(),
		seen: map[int64]time.Time{}, keep: map[int64]time.Time{}, warnings: map[int64]Warning{},
	}
}

// Warning returns the current idle warning for a workspace, if any.
func (r *Reaper) Warning(id int64) (Warning, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w, ok := r.warnings[id]
	return w, ok
}

// KeepRunning restarts the idle timer (the IDE's Keep running button).
func (r *Reaper) KeepRunning(id int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keep[id] = r.now()
	delete(r.warnings, id)
}

// Tick evaluates every running workspace once: warn, stop, or clear.
func (r *Reaper) Tick(ctx context.Context) {
	all, err := r.list.Workspaces(ctx, 0)
	if err != nil {
		r.log.Error("idle: list workspaces", "err", err)
		return
	}
	now := r.now()
	var toStop []int64

	r.mu.Lock()
	running := map[int64]bool{}
	for _, w := range all {
		if w.State != core.StateRunning {
			continue
		}
		running[w.ID] = true
		if _, ok := r.seen[w.ID]; !ok {
			r.seen[w.ID] = now
		}
		last := latest(w.LastActiveAt, r.seen[w.ID], r.keep[w.ID])
		act, msg := Decide(now.Sub(last), r.timeout)
		switch act {
		case Warn:
			r.warnings[w.ID] = Warning{Message: msg, StopAt: last.Add(r.timeout)}
		case Stop:
			delete(r.warnings, w.ID)
			toStop = append(toStop, w.ID)
		default:
			delete(r.warnings, w.ID)
		}
	}
	// Forget workspaces that are no longer running, so a restart starts fresh.
	for _, m := range []map[int64]time.Time{r.seen, r.keep} {
		for id := range m {
			if !running[id] {
				delete(m, id)
			}
		}
	}
	for id := range r.warnings {
		if !running[id] {
			delete(r.warnings, id)
		}
	}
	r.mu.Unlock()

	// Stop outside the lock; failures are retried next tick.
	for _, id := range toStop {
		if err := r.stopper.StopIdle(ctx, id); err != nil {
			r.log.Error("idle: stop", "workspace", id, "err", err)
		}
	}
}

// Run ticks every interval until ctx ends.
func (r *Reaper) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		r.Tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func latest(ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.After(out) {
			out = t
		}
	}
	return out
}
