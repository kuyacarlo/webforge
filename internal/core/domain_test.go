package core

import "testing"

func TestCanTransition(t *testing.T) {
	cases := []struct {
		from, to State
		ok       bool
	}{
		{StatePending, StateBuilding, true},
		{StateBuilding, StateRunning, true},
		{StateRunning, StateStopping, true},
		{StateStopped, StateStarting, true},
		{StateStopped, StateBuilding, true}, // rebuild
		{StateRunning, StateStarting, false},
		{StateDeleted, StateRunning, false},
		{StatePending, StateRunning, false},
	}
	for _, c := range cases {
		if got := CanTransition(c.from, c.to); got != c.ok {
			t.Errorf("%s -> %s = %v, want %v", c.from, c.to, got, c.ok)
		}
	}
}
