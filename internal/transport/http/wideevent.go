package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

type ctxKey int

const (
	keyEvent ctxKey = iota
	keyRequestID
	keyClass
)

type event struct {
	mu    sync.Mutex
	attrs []slog.Attr
	route string // the inner mux's pattern, when a sub-mux matched
}

// routeRecorder reports the pattern a sub-mux matched: the outer
// request only sees the mount point ("/v1/").
type routeRecorder struct{ mux *http.ServeMux }

func (h routeRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer func() {
		if e, ok := r.Context().Value(keyEvent).(*event); ok && r.Pattern != "" {
			e.mu.Lock()
			e.route = r.Pattern
			e.mu.Unlock()
		}
	}()
	h.mux.ServeHTTP(w, r)
}

// Add enriches the request's single log line from any layer.
func Add(ctx context.Context, key string, value any) {
	if e, ok := ctx.Value(keyEvent).(*event); ok {
		e.mu.Lock()
		e.attrs = append(e.attrs, slog.Any(key, value))
		e.mu.Unlock()
	}
}

func requestID(ctx context.Context) string {
	id, _ := ctx.Value(keyRequestID).(string)
	return id
}

type recorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += n
	return n, err
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// wideEvent emits one JSON log line per request. It never logs headers,
// bodies or query strings.
func wideEvent(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		b := make([]byte, 8)
		_, _ = rand.Read(b)
		id := hex.EncodeToString(b)
		ev := &event{}
		ctx := context.WithValue(context.WithValue(r.Context(), keyEvent, ev), keyRequestID, id)
		r = r.WithContext(ctx)
		w.Header().Set("X-Request-Id", id)
		rec := &recorder{ResponseWriter: w}
		defer func() {
			if p := recover(); p != nil {
				Add(ctx, "panic", true)
				if rec.status == 0 {
					writeError(rec, r, http.StatusInternalServerError, "internal", "internal error")
				}
			}
			level := slog.LevelInfo
			switch {
			case rec.status >= 500:
				level = slog.LevelError
			case r.Pattern == "GET /healthz" && rec.status == http.StatusOK:
				level = slog.LevelDebug // the compose healthcheck polls it
			}
			ev.mu.Lock()
			route := r.Pattern
			if ev.route != "" {
				route = ev.route
			}
			attrs := append([]slog.Attr{
				slog.String("request_id", id),
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.String("route", route),
				slog.Int("status", rec.status),
				slog.Int("bytes", rec.bytes),
				slog.Float64("duration_ms", float64(time.Since(start).Microseconds())/1000),
			}, ev.attrs...)
			ev.mu.Unlock()
			log.LogAttrs(context.Background(), level, "http_request", attrs...)
		}()
		next.ServeHTTP(rec, r)
	})
}
