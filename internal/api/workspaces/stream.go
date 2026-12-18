package workspaces

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"webforge/internal/core"
)

// stream serves GET /api/workspaces/{id}/build/stream as SSE with
// "event: step|line|done". A late subscriber gets the replay first. When no
// build is running, it replays what is buffered and closes with a done
// event derived from the latest build row.
func (h *Handler) stream(w http.ResponseWriter, r *http.Request) {
	ws, ok := h.owned(w, r)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, fmt.Errorf("streaming unsupported"))
		return
	}
	events, cancel := h.Log.Subscribe(ws.ID)
	defer cancel()

	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-cache")
	hdr.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	live := ws.State == core.StateBuilding || ws.State == core.StatePending
	if !live {
		h.replayFinished(w, r, ws, events)
		flusher.Flush()
		return
	}

	every := h.KeepAlive
	if every <= 0 {
		every = 15 * time.Second
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			fmt.Fprint(w, ": keep-alive\n\n")
			flusher.Flush()
		case ev, open := <-events:
			if !open {
				return
			}
			writeEvent(w, ev)
			flusher.Flush()
			if ev.Kind == "done" {
				return
			}
		}
	}
}

// replayFinished drains the buffered replay without waiting and makes sure
// the stream ends with a done event.
func (h *Handler) replayFinished(w http.ResponseWriter, r *http.Request, ws core.Workspace, events <-chan core.BuildEvent) {
drain:
	for {
		select {
		case ev, open := <-events:
			if !open {
				break drain
			}
			writeEvent(w, ev)
			if ev.Kind == "done" {
				return
			}
		default:
			break drain
		}
	}
	done := core.BuildEvent{Kind: "done"}
	if b, err := h.Store.LatestBuild(r.Context(), ws.ID); err == nil && b.Status != "succeeded" && b.Status != "running" {
		done.Err = "build " + b.Status
	}
	writeEvent(w, done)
}

func writeEvent(w http.ResponseWriter, ev core.BuildEvent) {
	var data any
	switch ev.Kind {
	case "step":
		data = map[string]string{"step": ev.Step}
	case "line":
		data = map[string]string{"line": ev.Line}
	case "done":
		data = map[string]string{"error": ev.Err}
	default:
		return
	}
	b, _ := json.Marshal(data)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Kind, b)
}
