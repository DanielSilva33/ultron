// Package stream fans projector commits out to SSE subscribers. Publishing
// never blocks: a subscriber whose buffer is full is dropped, so a slow
// client cannot hold up ingest.
package stream

import (
	"errors"
	"sync"
)

// Event is one encoded SSE frame payload with its sequence id.
type Event struct {
	ID   uint64
	Data []byte
}

// Sub is one subscriber. C closes when the hub drops or closes it.
type Sub struct {
	C chan Event
}

var (
	ErrFull   = errors.New("too many subscribers")
	ErrClosed = errors.New("hub closed")
)

type Hub struct {
	mu      sync.Mutex
	subs    map[*Sub]struct{}
	max     int
	buf     int
	seq     uint64
	dropped uint64
	closed  bool
}

// NewHub bounds subscribers to max, each with a buffer of buf events.
func NewHub(max, buf int) *Hub {
	return &Hub{subs: map[*Sub]struct{}{}, max: max, buf: buf}
}

func (h *Hub) Subscribe() (*Sub, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.closed:
		return nil, ErrClosed
	case len(h.subs) >= h.max:
		return nil, ErrFull
	}
	s := &Sub{C: make(chan Event, h.buf)}
	h.subs[s] = struct{}{}
	return s, nil
}

// Unsubscribe is safe after a drop or a close.
func (h *Hub) Unsubscribe(s *Sub) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.remove(s)
}

func (h *Hub) remove(s *Sub) {
	if _, ok := h.subs[s]; ok {
		delete(h.subs, s)
		close(s.C)
	}
}

// Publish sends data to every subscriber that has room and drops the rest.
func (h *Hub) Publish(data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	ev := Event{ID: h.seq, Data: data}
	for s := range h.subs {
		select {
		case s.C <- ev:
		default:
			h.remove(s)
			h.dropped++
		}
	}
}

// Len is the number of subscribers.
func (h *Hub) Len() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Dropped counts subscribers dropped for being slow.
func (h *Hub) Dropped() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.dropped
}

// Close ends every stream and refuses new ones (server shutdown).
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for s := range h.subs {
		h.remove(s)
	}
}
