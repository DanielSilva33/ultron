package limits

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// Sender is the part of brainclient the reader uses.
type Sender interface {
	SendLimits(ctx context.Context, req api.LimitsRequest) (api.LimitsResponse, error)
}

type Source struct {
	Path  string
	Shape string
	Meter domain.Meter
}

// identity binds a reading to the file's bytes without hashing them: mtime
// order alone breaks under mv, cp -p and restores.
type identity struct {
	size, mtimeNS int64
	inode         uint64
}

// maxFile caps a read; a status-line dump is a few KiB.
const maxFile = 1 << 20

// heartbeat is how long an unchanged window goes unshipped: a status line
// rewrites its file on every turn, and the brain keeps one row per ship.
const heartbeat = 10 * time.Minute

type shipped struct {
	utilization float64
	resetsAt    string
	at          time.Time
}

// state is one source's memory: what it last said and how it is faring.
type state struct {
	id      identity
	seen    bool
	windows map[int]shipped
	fails   int
	retryAt time.Time
}

type Reader struct {
	Sources    []Source
	Client     Sender
	Log        *slog.Logger
	Poll       time.Duration    // zero means 5 s
	MaxBackoff time.Duration    // zero means 60 s
	Now        func() time.Time // zero means time.Now

	states   map[string]*state
	readFile func(path string) ([]byte, error) // test seam
}

// Run polls until ctx ends and returns nil on a clean shutdown.
func (r *Reader) Run(ctx context.Context) error {
	poll := r.Poll
	if poll == 0 {
		poll = 5 * time.Second
	}
	for {
		_ = r.Sweep(ctx) // failures are logged and backed off per source
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(poll):
		}
	}
}

// Sweep stats every source and reads only those whose identity changed. A
// source the brain could not take is retried on its own backoff; the others
// still ship. The error joins the transient ones, for the caller's curiosity.
func (r *Reader) Sweep(ctx context.Context) error {
	if r.states == nil {
		r.states = map[string]*state{}
	}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	var errs []error
	for _, s := range r.Sources {
		st := r.states[s.Path]
		if st == nil {
			st = &state{windows: map[int]shipped{}}
			r.states[s.Path] = st
		}
		if err := r.sweepOne(ctx, s, st, now()); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.Meter, err))
		}
	}
	return errors.Join(errs...)
}

func (r *Reader) sweepOne(ctx context.Context, s Source, st *state, now time.Time) error {
	if now.Before(st.retryAt) {
		return nil
	}
	id, mtime, err := stat(s.Path)
	if err != nil {
		return nil // a missing file is a source not written yet
	}
	if st.seen && st.id == id {
		return nil
	}
	b, err := r.read(s.Path)
	if err != nil {
		return nil
	}
	rd, err := Parse(s.Shape, b, mtime)
	if err != nil {
		r.Log.Warn("limits_source_malformed", "meter", string(s.Meter), "shape", s.Shape, "error", err.Error())
		st.id, st.seen = id, true
		return nil
	}
	var out []api.LimitWindowIn
	for _, w := range rd.Windows {
		if p, ok := st.windows[w.Minutes]; ok && p.utilization == w.Utilization && p.resetsAt == w.ResetsAt && now.Sub(p.at) < heartbeat {
			continue
		}
		out = append(out, w)
	}
	if len(out) > 0 {
		req := api.LimitsRequest{Meter: string(s.Meter), SampledAt: rd.SampledAt.UTC().Format(time.RFC3339Nano), Windows: out}
		if _, err := r.Client.SendLimits(ctx, req); err != nil {
			var se *brainclient.StatusError
			if errors.As(err, &se) && se.Status >= 400 && se.Status < 500 && se.Status != http.StatusTooManyRequests {
				// The brain will refuse these bytes again: wait for the file to change.
				r.Log.Warn("limits_ship_refused", "meter", string(s.Meter), "status", se.Status)
				st.id, st.seen = id, true
				return nil
			}
			r.backoff(st, now)
			if st.fails == 1 {
				r.Log.Warn("limits_ship_failed", "meter", string(s.Meter), "error", err.Error())
			}
			return err
		}
		for _, w := range out {
			st.windows[w.Minutes] = shipped{w.Utilization, w.ResetsAt, now}
		}
	}
	if st.fails > 0 {
		r.Log.Info("limits_caught_up", "meter", string(s.Meter))
		st.fails, st.retryAt = 0, time.Time{}
	}
	st.id, st.seen = id, true
	return nil
}

func (r *Reader) backoff(st *state, now time.Time) {
	poll, maxB := r.Poll, r.MaxBackoff
	if poll == 0 {
		poll = 5 * time.Second
	}
	if maxB == 0 {
		maxB = 60 * time.Second
	}
	st.fails++
	d := poll
	for i := 1; i < st.fails && d < maxB; i++ {
		d *= 2
	}
	st.retryAt = now.Add(min(d, maxB))
}

func (r *Reader) read(path string) ([]byte, error) {
	if r.readFile != nil {
		return r.readFile(path)
	}
	return readCapped(path)
}

func stat(path string) (identity, time.Time, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return identity{}, time.Time{}, err
	}
	if !fi.Mode().IsRegular() {
		return identity{}, time.Time{}, errors.New("not a regular file")
	}
	id := identity{size: fi.Size(), mtimeNS: fi.ModTime().UnixNano()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		id.inode = uint64(st.Ino)
	}
	return id, fi.ModTime(), nil
}

func readCapped(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxFile {
		b = nil // reads as malformed, once
	}
	return b, nil
}

// ReadSource parses a source once, for doctor.
func ReadSource(s Source) (Reading, error) {
	_, mtime, err := stat(s.Path)
	if err != nil {
		return Reading{}, err
	}
	b, err := readCapped(s.Path)
	if err != nil {
		return Reading{}, err
	}
	return Parse(s.Shape, b, mtime)
}
