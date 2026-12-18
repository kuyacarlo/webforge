// Package buildlog is the in-memory core.BuildLog: it fans build events out
// to SSE subscribers, keeps a bounded replay per workspace for late
// subscribers, and writes each build's full log to <dataDir>/logs/<id>.log.
package buildlog

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"webforge/internal/core"
)

const subBuffer = 512 // live events a slow subscriber may lag behind

// Log implements core.BuildLog.
type Log struct {
	dir      string
	maxLines int

	mu  sync.Mutex
	ws  map[int64]*stream
	seq int
}

// stream is one workspace's current build: replay state, subscribers, file.
type stream struct {
	steps []entry // every step event of this build
	lines []entry // ring of the most recent line events
	done  *entry
	subs  map[*sub]struct{}
	file  *os.File
}

type entry struct {
	seq int
	ev  core.BuildEvent
}

type sub struct {
	ch     chan core.BuildEvent
	closed bool
}

var _ core.BuildLog = (*Log)(nil)

// New keeps up to maxLines recent lines per workspace for replay and writes
// log files under dataDir/logs (dataDir "" disables files).
func New(dataDir string, maxLines int) *Log {
	if maxLines <= 0 {
		maxLines = 500
	}
	return &Log{dir: dataDir, maxLines: maxLines, ws: map[int64]*stream{}}
}

// Begin starts a new build for a workspace: it clears the replay buffer and
// opens logs/<buildID>.log. The returned path is the build's log_ref.
func (l *Log) Begin(workspaceID, buildID int64) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.stream(workspaceID)
	s.closeFile()
	s.steps, s.lines, s.done = nil, nil, nil
	if l.dir == "" {
		return "", nil
	}
	dir := filepath.Join(l.dir, "logs")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", err
	}
	path := filepath.Join(dir, fmt.Sprintf("%d.log", buildID))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return "", err
	}
	s.file = f
	return path, nil
}

func (l *Log) Step(workspaceID int64, step string) {
	l.publish(workspaceID, core.BuildEvent{Kind: "step", Step: step})
}

func (l *Log) Line(workspaceID int64, line string) {
	l.publish(workspaceID, core.BuildEvent{Kind: "line", Line: line})
}

// Done publishes the final event and closes every subscriber channel.
func (l *Log) Done(workspaceID int64, err error) {
	ev := core.BuildEvent{Kind: "done"}
	if err != nil {
		ev.Err = err.Error()
	}
	l.publish(workspaceID, ev)

	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.stream(workspaceID)
	for su := range s.subs {
		su.close()
	}
	s.subs = map[*sub]struct{}{}
	s.closeFile()
}

// Subscribe replays the current build (all steps, recent lines, done) and
// then streams live events. The channel closes after "done" or cancel.
func (l *Log) Subscribe(workspaceID int64) (<-chan core.BuildEvent, func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.stream(workspaceID)

	replay := mergeBySeq(s.steps, s.lines)
	su := &sub{ch: make(chan core.BuildEvent, len(replay)+subBuffer+1)}
	for _, e := range replay {
		su.ch <- e.ev
	}
	if s.done != nil {
		su.ch <- s.done.ev
		su.close()
		return su.ch, func() {}
	}
	s.subs[su] = struct{}{}

	cancel := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if _, ok := s.subs[su]; ok {
			delete(s.subs, su)
			su.close()
		}
	}
	return su.ch, cancel
}

// publish records the event for replay, writes it to the file and fans it
// out; a subscriber whose buffer is full misses the event rather than
// blocking the build.
func (l *Log) publish(workspaceID int64, ev core.BuildEvent) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.stream(workspaceID)
	l.seq++
	e := entry{seq: l.seq, ev: ev}
	switch ev.Kind {
	case "step":
		s.steps = append(s.steps, e)
	case "line":
		s.lines = append(s.lines, e)
		if len(s.lines) > l.maxLines {
			s.lines = s.lines[len(s.lines)-l.maxLines:]
		}
	case "done":
		s.done = &e
	}
	s.write(ev)
	for su := range s.subs {
		select {
		case su.ch <- ev:
		default:
		}
	}
}

func (l *Log) stream(id int64) *stream {
	s, ok := l.ws[id]
	if !ok {
		s = &stream{subs: map[*sub]struct{}{}}
		l.ws[id] = s
	}
	return s
}

func (s *stream) write(ev core.BuildEvent) {
	if s.file == nil {
		return
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	switch ev.Kind {
	case "step":
		fmt.Fprintf(s.file, "%s ==> %s\n", ts, ev.Step)
	case "line":
		fmt.Fprintf(s.file, "%s %s\n", ts, ev.Line)
	case "done":
		if ev.Err != "" {
			fmt.Fprintf(s.file, "%s ==> done: failed: %s\n", ts, ev.Err)
		} else {
			fmt.Fprintf(s.file, "%s ==> done\n", ts)
		}
	}
}

func (s *stream) closeFile() {
	if s.file != nil {
		s.file.Close()
		s.file = nil
	}
}

func (su *sub) close() {
	if !su.closed {
		su.closed = true
		close(su.ch)
	}
}

// mergeBySeq interleaves two seq-ordered slices.
func mergeBySeq(a, b []entry) []entry {
	out := make([]entry, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		if j >= len(b) || (i < len(a) && a[i].seq < b[j].seq) {
			out = append(out, a[i])
			i++
		} else {
			out = append(out, b[j])
			j++
		}
	}
	return out
}
