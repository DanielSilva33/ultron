// Package shipper is the edge half of the spool: it watches the day files
// and ships complete lines to the brain, resuming from the brain's cursors.
// It only ever reads the spool and never takes a lock on it: the hook owns
// LOCK_EX, and nothing here may make a hook wait.
package shipper

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"sync/atomic"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// Client is the part of brainclient the shipper uses.
type Client interface {
	ShipFile(ctx context.Context, path string, from int64) (brainclient.Stats, error)
	Cursor(ctx context.Context, file string, size int64) (int64, error)
}

// Stats are cumulative since Run started.
type Stats struct {
	Lines, Accepted, Duplicate, Rejected atomic.Int64
}

type Shipper struct {
	Dir    string
	Client Client
	Log    *slog.Logger
	// Poll is the safety sweep when kqueue works and the only trigger when
	// it does not. Zero means 5 s (watched) or 250 ms (polling).
	Poll       time.Duration
	MaxBackoff time.Duration // zero means 5 s
	NoWatch    bool          // force polling (tests, odd filesystems)
	// Retry is the pause before a file whose batch the brain refused is tried
	// again. Zero means a minute.
	Retry       time.Duration
	RefusedPath string // names those files for the doctor; "" writes nothing
	Stats       Stats

	cursors map[string]int64 // brain cursor per file, once known
	refused map[string]Refusal
	retryAt map[string]time.Time // of a refused file, in this run
	owed    bool                 // the note is behind refused
	unnoted bool                 // the last write of the note failed, and that is said
}

var dayFile = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}\.jsonl$`)

// Run ships until ctx ends; it returns nil on a clean shutdown. Errors from
// the brain are logged and retried with backoff, never returned.
func (s *Shipper) Run(ctx context.Context) error {
	if s.Log == nil {
		s.Log = slog.New(slog.DiscardHandler)
	}
	s.cursors, s.retryAt = map[string]int64{}, map[string]time.Time{}
	var err error
	s.refused, err = ReadRefused(s.RefusedPath)
	s.owed, s.unnoted = err != nil, false // one that does not read is written again
	if err != nil || s.refused == nil {
		s.refused = map[string]Refusal{}
	}
	maxBackoff := s.MaxBackoff
	if maxBackoff == 0 {
		maxBackoff = 5 * time.Second
	}
	var w *watcher
	if !s.NoWatch {
		var err error
		if w, err = newWatcher(s.Dir, s.Log); err != nil {
			s.Log.Warn("shipper_watch_unavailable", "error", err.Error())
			w = nil
		} else {
			defer w.Close()
		}
	}
	poll := s.Poll
	if poll == 0 {
		poll = 250 * time.Millisecond
		if w != nil {
			poll = 5 * time.Second
		}
	}
	var wake <-chan struct{}
	if w != nil {
		wake = w.C
	}
	backoff, down := time.Duration(0), false
	for {
		err := s.sync(ctx, w)
		wait := poll
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil:
			backoff = min(max(2*backoff, 100*time.Millisecond), maxBackoff)
			wait = backoff
			if !down {
				s.Log.Warn("shipper_brain_unreachable", "error", err.Error())
				down = true
			}
		default:
			if down {
				s.Log.Info("shipper_caught_up")
			}
			backoff, down = 0, false
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-wake:
			if backoff > 0 { // the brain is down: a write does not cut the backoff short
				select {
				case <-ctx.Done():
					t.Stop()
					return nil
				case <-t.C:
				}
			}
		case <-t.C:
		}
		t.Stop()
	}
}

// sync ships every day file whose size passed the brain's cursor, oldest
// first. The newest day file, the one being written, is watched before any
// size is read: a write after the stat then always raises an event.
func (s *Shipper) sync(ctx context.Context, w *watcher) error {
	ents, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var files []string
	for _, e := range ents {
		if e.Type().IsRegular() && dayFile.MatchString(e.Name()) {
			files = append(files, filepath.Join(s.Dir, e.Name()))
		}
	}
	sort.Strings(files)
	// Only the newest file is watched: a late write to an older one waits for the poll.
	if w != nil && len(files) > 0 {
		w.Watch(files[len(files)-1])
	}
	for name := range s.refused {
		if !slices.Contains(files, filepath.Join(s.Dir, name)) {
			s.settle(name, nil)
		}
	}
	var down error
	for _, f := range files {
		name := filepath.Base(f)
		if time.Now().Before(s.retryAt[name]) {
			continue
		}
		err := s.shipFile(ctx, f)
		no := refusal(err)
		if err != nil && no == nil {
			down = err
			break
		}
		s.settle(name, no)
	}
	if s.owed {
		s.note()
	}
	return down
}

// settle keeps or forgets the refusal of a file: only that file waits for it.
func (s *Shipper) settle(name string, no *brainclient.StatusError) {
	was, known := s.refused[name]
	if no == nil {
		delete(s.refused, name)
		delete(s.retryAt, name)
		s.owed = s.owed || known
		return
	}
	if _, said := s.retryAt[name]; !said {
		s.Log.Warn("shipper_batch_refused", "file", name, "status", no.Status, "code", no.Code)
	}
	s.retryAt[name] = time.Now().Add(cmp.Or(s.Retry, time.Minute))
	is := Refusal{Status: no.Status, Code: no.Code, Since: time.Now().UTC()}
	if known {
		is.Since = was.Since
	}
	s.refused[name] = is
	s.owed = s.owed || is != was
}

// refusal is the answer that is about the batch itself, so the same bytes get
// it again: nil for a brain that is down or busy, or does not know this Mac.
func refusal(err error) *brainclient.StatusError {
	if se, ok := errors.AsType[*brainclient.StatusError](err); ok {
		switch se.Status {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
			return se
		}
	}
	return nil
}

// note writes what the doctor reads. One that fails is owed until it stands.
func (s *Shipper) note() {
	if s.RefusedPath == "" {
		s.owed = false
		return
	}
	b, err := json.Marshal(s.refused)
	if err == nil {
		err = config.WriteSecret(s.RefusedPath, b)
	}
	if err != nil && !s.unnoted {
		s.Log.Warn("shipper_refusal_not_noted", "error", err.Error())
	}
	s.owed, s.unnoted = err != nil, err != nil
}

func (s *Shipper) shipFile(ctx context.Context, path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	size := fi.Size()
	cur, known := s.cursors[path]
	if !known {
		if cur, err = s.Client.Cursor(ctx, path, size); err != nil {
			return err
		}
		s.cursors[path] = cur
	}
	// A gap means the brain lost bytes it once had (a restored database):
	// resend from its cursor. Two in a row would be a bug; stop and retry.
	for range 2 {
		if size <= cur {
			return nil
		}
		st, err := s.Client.ShipFile(ctx, path, cur)
		s.Stats.Lines.Add(int64(st.Lines))
		s.Stats.Accepted.Add(int64(st.Accepted))
		s.Stats.Duplicate.Add(int64(st.Duplicate))
		s.Stats.Rejected.Add(int64(st.Rejected))
		if st.Batches > 0 {
			s.cursors[path], cur = st.Cursor, st.Cursor
			s.Log.Debug("shipper_shipped", "file", filepath.Base(path), "lines", st.Lines, "cursor", st.Cursor)
		}
		var gap *brainclient.GapError
		if errors.As(err, &gap) {
			s.Log.Warn("shipper_cursor_gap", "file", filepath.Base(path), "from", cur, "brain", gap.Cursor)
			s.cursors[path], cur = gap.Cursor, gap.Cursor
			continue
		}
		if err != nil || st.Cursor >= size {
			return err
		}
		return nil // a trailing partial line: the next write wakes us
	}
	return errors.New("repeated cursor gap")
}

// Refusal is why a day file waits: the brain's answer to its next batch.
type Refusal struct {
	Status int       `json:"status"`
	Code   string    `json:"code,omitempty"`
	Since  time.Time `json:"since"`
}

// ReadRefused is what a shipper noted at path, by file name.
func ReadRefused(path string) (map[string]Refusal, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out map[string]Refusal
	return out, json.Unmarshal(b, &out)
}
