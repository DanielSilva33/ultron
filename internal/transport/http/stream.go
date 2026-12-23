package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/DanielSilva33/ultron/internal/service/stream"
)

// Streamer hands out stream subscriptions.
type Streamer interface {
	Subscribe() (*stream.Sub, error)
	Unsubscribe(*stream.Sub)
}

// StreamOptions: zero values take the defaults.
type StreamOptions struct {
	Heartbeat    time.Duration // comment frame interval, default 15 s
	WriteTimeout time.Duration // per-frame write deadline, default 10 s
}

func (o StreamOptions) withDefaults() StreamOptions {
	if o.Heartbeat <= 0 {
		o.Heartbeat = 15 * time.Second
	}
	if o.WriteTimeout <= 0 {
		o.WriteTimeout = 10 * time.Second
	}
	return o
}

// streamEvents serves /v1/stream. It lifts the server's write timeout for
// this request only and puts a deadline on each frame instead (net/http
// already clears the read deadline once the request is read):
// an idle stream lives as long as the client, a stuck one dies at the next
// frame. The owner's ends with his session. Last-Event-ID is not replayed; a client refetches on reconnect.
func streamEvents(s Streamer, o StreamOptions) http.HandlerFunc {
	o = o.withDefaults()
	return func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		if err := rc.SetWriteDeadline(time.Time{}); err != nil {
			writeError(w, r, http.StatusInternalServerError, "stream_unsupported", "streaming not supported")
			return
		}
		sub, err := s.Subscribe()
		switch {
		case errors.Is(err, stream.ErrFull):
			w.Header().Set("Retry-After", "5")
			writeError(w, r, http.StatusServiceUnavailable, "too_many_streams", "stream subscriber limit reached")
			return
		case err != nil:
			writeError(w, r, http.StatusServiceUnavailable, "stream_closed", "stream unavailable")
			return
		}
		defer s.Unsubscribe(sub)

		h := w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		write := func(frame []byte) bool {
			if err := rc.SetWriteDeadline(time.Now().Add(o.WriteTimeout)); err != nil {
				return false
			}
			if _, err := w.Write(frame); err != nil {
				return false
			}
			return rc.Flush() == nil
		}
		if !write([]byte(": connected\nretry: 3000\n\n")) {
			Add(r.Context(), "stream_end", "write")
			return
		}
		tick := time.NewTicker(o.Heartbeat)
		defer tick.Stop()
		var ended <-chan struct{}
		his, _ := r.Context().Value(ownerKey{}).(*ownerWatch)
		if his != nil {
			ended = his.ended
		}
		over := func() bool {
			if his == nil || his.live(r.Context()) {
				return false
			}
			Add(r.Context(), "stream_end", "owner")
			return true
		}
		frames := 0
		defer func() { Add(r.Context(), "stream_frames", frames) }()
		for {
			select {
			case <-r.Context().Done():
				Add(r.Context(), "stream_end", "client")
				return
			case ev, ok := <-sub.C:
				if !ok {
					Add(r.Context(), "stream_end", "dropped")
					return
				}
				frame := make([]byte, 0, len(ev.Data)+32)
				frame = append(frame, "id: "...)
				frame = strconv.AppendUint(frame, ev.ID, 10)
				frame = append(frame, "\ndata: "...)
				frame = append(frame, ev.Data...)
				frame = append(frame, "\n\n"...)
				if !write(frame) {
					Add(r.Context(), "stream_end", "write")
					return
				}
				frames++
			case <-ended:
				if over() {
					return
				}
				ended = his.ended
			case <-tick.C: // a session may also run out
				if over() {
					return
				}
				if !write([]byte(": ping\n\n")) {
					Add(r.Context(), "stream_end", "write")
					return
				}
			}
		}
	}
}
