package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/osama-salman99/deployer/engine"
)

// ---------- the page, kept live ----------
//
// /api/live streams what /api/overview answers: once at once, then every time it changes. One
// loop works the overview out every half second while anyone watches and stops when nobody
// does, so ten open pages cost what one does. A beat every 20 s keeps a quiet line open
// through Caddy and Cloudflare and tells the page the line still works. A line ends after 5
// minutes and the browser opens a new one by itself, which checks the cookie again, so a
// signed-out page stops being fed.

var (
	liveEvery     = 500 * time.Millisecond
	liveHeartbeat = 20 * time.Second
	liveLifetime  = 5 * time.Minute
	liveOverview  = func() any { return engine.TheOverview() }
)

type liveHub struct {
	mu      sync.Mutex
	cur     []byte        // the newest overview, as sent
	changed chan struct{} // closed when cur changes, then replaced
	watch   int           // pages connected
	stop    chan struct{} // ends the loop when the last page leaves
}

var hub = &liveHub{changed: make(chan struct{})}

// join counts a page in, starting the loop for the first, and returns the overview now.
func (h *liveHub) join() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.watch++
	if h.watch == 1 {
		h.refreshLocked()
		h.stop = make(chan struct{})
		go h.loop(h.stop)
		engine.SetWatched(true)
	}
}

func (h *liveHub) leave() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.watch--
	if h.watch == 0 {
		close(h.stop)
		engine.SetWatched(false)
	}
}

func (h *liveHub) loop(stop chan struct{}) {
	t := time.NewTicker(liveEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			h.mu.Lock()
			h.refreshLocked()
			h.mu.Unlock()
		}
	}
}

func (h *liveHub) refreshLocked() {
	b, err := json.Marshal(liveOverview())
	if err != nil || string(b) == string(h.cur) {
		return
	}
	h.cur = b
	close(h.changed)
	h.changed = make(chan struct{})
}

func (h *liveHub) now() ([]byte, chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.cur, h.changed
}

func handleLive(w http.ResponseWriter, r *http.Request) {
	if !onlyGet(w, r) {
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	hd := w.Header()
	hd.Set("Content-Type", "text/event-stream")
	hd.Set("Cache-Control", "no-store")
	hd.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// The browser waits a second before opening a new line after this one ends.
	fmt.Fprint(w, "retry: 1000\n\n")
	fl.Flush()

	hub.join()
	defer hub.leave()
	beat := time.NewTicker(liveHeartbeat)
	defer beat.Stop()
	end := time.NewTimer(liveLifetime)
	defer end.Stop()
	var sent []byte
	for {
		cur, changed := hub.now()
		if string(cur) != string(sent) {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", cur); err != nil {
				return
			}
			fl.Flush()
			sent = cur
		}
		select {
		case <-r.Context().Done():
			return
		case <-end.C:
			return
		case <-beat.C:
			if _, err := fmt.Fprint(w, "event: beat\ndata: 1\n\n"); err != nil {
				return
			}
			fl.Flush()
		case <-changed:
		}
	}
}
