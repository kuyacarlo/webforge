package buildlog

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"webforge/internal/core"
)

// drain reads until the channel closes or the timeout hits.
func drain(t *testing.T, ch <-chan core.BuildEvent) []core.BuildEvent {
	t.Helper()
	var got []core.BuildEvent
	timeout := time.After(2 * time.Second)
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return got
			}
			got = append(got, ev)
		case <-timeout:
			t.Fatalf("timed out; got %v", got)
		}
	}
}

func TestLiveSubscriberSeesEverythingThenClose(t *testing.T) {
	l := New(t.TempDir(), 10)
	ch, cancel := l.Subscribe(1)
	defer cancel()
	l.Step(1, "clone")
	l.Line(1, "Cloning into...")
	l.Done(1, nil)
	got := drain(t, ch)
	want := []core.BuildEvent{{Kind: "step", Step: "clone"}, {Kind: "line", Line: "Cloning into..."}, {Kind: "done"}}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("event %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestLateSubscriberGetsStepsAndRecentLines(t *testing.T) {
	l := New(t.TempDir(), 3)
	l.Step(7, "clone")
	for i := 0; i < 10; i++ {
		l.Line(7, "line "+string(rune('0'+i)))
	}
	l.Step(7, "resolve config")
	l.Line(7, "capped cpu")

	ch, cancel := l.Subscribe(7)
	defer cancel()
	l.Done(7, errors.New("boom"))
	got := drain(t, ch)

	var kinds []string
	for _, ev := range got {
		kinds = append(kinds, ev.Kind+":"+ev.Step+ev.Line+ev.Err)
	}
	// Both steps survive; only the 3 most recent lines replay, in order.
	want := "step:clone,line:line 8,line:line 9,step:resolve config,line:capped cpu,done:boom"
	if strings.Join(kinds, ",") != want {
		t.Fatalf("replay = %s\nwant     %s", strings.Join(kinds, ","), want)
	}
}

func TestSubscribeAfterDoneReplaysAndCloses(t *testing.T) {
	l := New(t.TempDir(), 10)
	l.Step(2, "ready")
	l.Done(2, nil)
	ch, cancel := l.Subscribe(2)
	defer cancel()
	got := drain(t, ch)
	if len(got) != 2 || got[1].Kind != "done" {
		t.Fatalf("got %v", got)
	}
}

func TestBeginResetsReplayAndPersistsFile(t *testing.T) {
	dir := t.TempDir()
	l := New(dir, 10)
	l.Step(3, "clone")
	l.Done(3, errors.New("old"))

	ref, err := l.Begin(3, 99)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(ref, "logs/99.log") {
		t.Fatalf("ref = %s", ref)
	}
	l.Step(3, "clone")
	l.Line(3, "hello")
	l.Done(3, nil)

	ch, cancel := l.Subscribe(3)
	defer cancel()
	if got := drain(t, ch); len(got) != 3 || got[2].Err != "" {
		t.Fatalf("replay after Begin = %v", got)
	}
	b, err := os.ReadFile(ref)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, "clone") || !strings.Contains(s, "hello") || !strings.Contains(s, "done") {
		t.Fatalf("file = %q", s)
	}
}

func TestCancelStopsDelivery(t *testing.T) {
	l := New(t.TempDir(), 10)
	ch, cancel := l.Subscribe(5)
	cancel()
	l.Line(5, "after cancel") // must not block or panic
	if _, ok := <-ch; ok {
		t.Fatal("channel still open after cancel")
	}
	cancel() // idempotent
}
