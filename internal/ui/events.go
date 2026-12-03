package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/hillelcoren/paasout/internal/commands"
)

// message is one server-sent event: a command starting, a progress event, or its end.
type message struct {
	Type    string          `json:"type"` // start, event, done
	Run     string          `json:"run"`
	Command string          `json:"command"`
	Event   *commands.Event `json:"event,omitempty"`
	OK      bool            `json:"ok,omitempty"`
	Error   *commands.Error `json:"error,omitempty"`
}

// hub fans events out to every open page and keeps the last few, so a page opened (or
// reloaded) during a long apply catches up.
type hub struct {
	mu     sync.Mutex
	subs   map[chan []byte]struct{}
	recent [][]byte
	closed bool
}

const keepRecent = 400

func newHub() *hub { return &hub{subs: map[chan []byte]struct{}{}} }

func (h *hub) publish(m message) {
	data, err := json.Marshal(m)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recent = append(h.recent, data)
	if len(h.recent) > keepRecent {
		h.recent = h.recent[len(h.recent)-keepRecent:]
	}
	for ch := range h.subs {
		select {
		case ch <- data:
		default: // a stalled page misses events rather than blocking a deploy
		}
	}
}

func (h *hub) subscribe() (chan []byte, [][]byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch := make(chan []byte, 256)
	if h.closed {
		close(ch)
		return ch, nil
	}
	h.subs[ch] = struct{}{}
	return ch, append([][]byte(nil), h.recent...)
}

func (h *hub) unsubscribe(ch chan []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		close(ch)
	}
}

func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for ch := range h.subs {
		delete(h.subs, ch)
		close(ch)
	}
}

// events streams progress as server-sent events.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	ch, backlog := s.hub.subscribe()
	defer s.hub.unsubscribe(ch)
	if r.URL.Query().Get("replay") != "0" {
		for _, data := range backlog {
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
	}
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case data, ok := <-ch:
			if !ok {
				return
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			fl.Flush()
		case <-tick.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		}
	}
}
