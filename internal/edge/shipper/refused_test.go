package shipper

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// brain answers like the real one, but for what refuse says of a batch.
type brain struct {
	mu     sync.Mutex
	at     map[string]int64
	tries  map[string]int
	refuse func(file string) int // a status, 0 to take it
}

func (b *brain) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var req api.IngestRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusTeapot)
		return
	}
	reply := func(status int, v any) { w.WriteHeader(status); _ = json.NewEncoder(w).Encode(v) }
	if req.Offset > b.at[req.File] {
		reply(http.StatusConflict, api.CursorGap{Error: api.ErrorDetail{Code: "cursor_gap"}, Cursor: b.at[req.File]})
		return
	}
	if len(req.Lines) > 0 {
		b.tries[req.File]++
		if status := b.refuse(req.File); status != 0 {
			reply(status, map[string]any{"error": api.ErrorDetail{Code: "invalid_batch", Message: "no"}})
			return
		}
		b.at[req.File] = req.End
	}
	reply(http.StatusOK, api.IngestResponse{Accepted: len(req.Lines), Cursor: b.at[req.File]})
}

func (b *brain) seen(file string) (at int64, tries int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.at[file], b.tries[file]
}

func (b *brain) says(f func(string) int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refuse = f
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never: %s", what)
		}
	}
}

const bad, good = "2026-12-21.jsonl", "2026-12-22.jsonl"

// start ships two day files, bad and good, to a brain until stop is called.
func start(t *testing.T, retry time.Duration, dir, note string, b *brain) (log *bytes.Buffer, stop func()) {
	t.Helper()
	srv := httptest.NewServer(b)
	log = &bytes.Buffer{} // read once Run has ended
	s := &Shipper{Dir: dir, NoWatch: true, Poll: 5 * time.Millisecond, MaxBackoff: 10 * time.Millisecond, Retry: retry, RefusedPath: note,
		Client: &brainclient.Client{BaseURL: srv.URL, Token: "t", Host: "mac-1", HostKind: "mac"}, Log: slog.New(slog.NewTextHandler(log, nil))}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
			srv.Close()
		})
	}
	t.Cleanup(stop)
	return log, stop
}

func spoolOf(t *testing.T) (dir, note string, size int64) {
	t.Helper()
	dir = t.TempDir()
	line := []byte(`{"v":1}` + "\n")
	for _, f := range []string{bad, good} {
		if err := os.WriteFile(filepath.Join(dir, f), line, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, filepath.Join(t.TempDir(), "state", "refused.json"), int64(len(line))
}

// One batch that the brain always refuses keeps no later day from it.
func TestARefusedBatchHoldsOnlyItsOwnFile(t *testing.T) {
	for _, status := range []int{400, 413, 422} {
		dir, note, size := spoolOf(t)
		b := &brain{at: map[string]int64{}, tries: map[string]int{}, refuse: func(f string) int {
			if f == bad {
				return status
			}
			return 0
		}}
		log, stop := start(t, time.Hour, dir, note, b)
		eventually(t, "the later day arrives", func() bool { at, _ := b.seen(good); return at == size })
		eventually(t, "the refusal is noted", func() bool { r, _ := ReadRefused(note); return len(r) == 1 })
		time.Sleep(50 * time.Millisecond) // ten polls
		at, tries := b.seen(bad)
		if at != 0 || tries != 1 {
			t.Errorf("%d: the refused file is at %d after %d tries in one pause", status, at, tries)
		}
		first, err := ReadRefused(note)
		if err != nil || first[bad].Status != status || first[bad].Code != "invalid_batch" || time.Since(first[bad].Since) > time.Minute {
			t.Errorf("%d: noted %+v %v", status, first, err)
		}
		stop()
		if n := strings.Count(log.String(), "shipper_batch_refused"); n != 1 || strings.Contains(log.String(), "unreachable") {
			t.Errorf("%d: logged %d times:\n%s", status, n, log)
		}

		// A later run keeps the time of the first refusal, tries again after
		// each pause, says it once, and forgets it when the brain takes it.
		log, stop = start(t, 5*time.Millisecond, dir, note, b)
		eventually(t, "more tries", func() bool { _, n := b.seen(bad); return n > 4 })
		if again, _ := ReadRefused(note); !again[bad].Since.Equal(first[bad].Since) {
			t.Errorf("%d: since %v, first %v", status, again[bad].Since, first[bad].Since)
		}
		b.says(func(string) int { return 0 })
		eventually(t, "the refused file arrives", func() bool { at, _ := b.seen(bad); return at == size })
		eventually(t, "the note goes", func() bool { r, err := ReadRefused(note); return err == nil && len(r) == 0 })
		stop()
		if n := strings.Count(log.String(), "shipper_batch_refused"); n != 1 {
			t.Errorf("%d: logged %d times:\n%s", status, n, log)
		}
	}
}

// What is not about the batch waits, in order, as before.
func TestABrainThatIsDownIsNoRefusal(t *testing.T) {
	for _, status := range []int{500, 503, 401, 403, 404, 429} {
		dir, note, size := spoolOf(t)
		b := &brain{at: map[string]int64{}, tries: map[string]int{}, refuse: func(string) int { return status }}
		log, stop := start(t, time.Hour, dir, note, b)
		eventually(t, "it is tried again", func() bool { _, n := b.seen(bad); return n > 3 })
		if _, n := b.seen(good); n != 0 {
			t.Errorf("%d: a later day went first", status)
		}
		b.says(func(string) int { return 0 })
		eventually(t, "both arrive", func() bool { x, _ := b.seen(bad); y, _ := b.seen(good); return x == size && y == size })
		stop()
		if _, err := os.Stat(note); err == nil || strings.Contains(log.String(), "refused") {
			t.Errorf("%d: taken for a refusal:\n%s", status, log)
		}
	}
}

// A day file that is gone is not waited for.
func TestTheNoteOfADeletedFileGoes(t *testing.T) {
	dir, note, _ := spoolOf(t)
	b := &brain{at: map[string]int64{}, tries: map[string]int{}, refuse: func(string) int { return 400 }}
	_, stop := start(t, time.Hour, dir, note, b)
	eventually(t, "both are noted", func() bool { r, _ := ReadRefused(note); return len(r) == 2 })
	if err := os.Remove(filepath.Join(dir, bad)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "one is left", func() bool { r, _ := ReadRefused(note); _, there := r[good]; return len(r) == 1 && there })
	stop()
}

// A note that could not be written, or read, is written again without a new
// refusal: the doctor reads nothing else.
func TestTheNoteCatchesUp(t *testing.T) {
	refuseBad := func(f string) int {
		if f == bad {
			return 400
		}
		return 0
	}
	t.Run("no room at the first refusal", func(t *testing.T) {
		dir, note, size := spoolOf(t)
		if err := os.WriteFile(filepath.Dir(note), nil, 0o600); err != nil { // a file where the folder goes
			t.Fatal(err)
		}
		b := &brain{at: map[string]int64{}, tries: map[string]int{}, refuse: refuseBad}
		log, stop := start(t, time.Hour, dir, note, b)
		eventually(t, "the later day arrives", func() bool { at, _ := b.seen(good); return at == size })
		time.Sleep(50 * time.Millisecond) // ten polls
		if err := os.Remove(filepath.Dir(note)); err != nil {
			t.Fatal(err)
		}
		eventually(t, "the refusal is noted", func() bool { r, _ := ReadRefused(note); return len(r) == 1 })
		stop()
		if n := strings.Count(log.String(), "shipper_refusal_not_noted"); n != 1 {
			t.Errorf("logged %d times:\n%s", n, log)
		}
	})
	t.Run("a note cut by a crash", func(t *testing.T) {
		dir, note, _ := spoolOf(t)
		if err := os.MkdirAll(filepath.Dir(note), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(note, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadRefused(note); err == nil {
			t.Fatal("an empty note reads as a whole one")
		}
		b := &brain{at: map[string]int64{}, tries: map[string]int{}, refuse: func(string) int { return 0 }}
		_, stop := start(t, time.Hour, dir, note, b)
		eventually(t, "the note reads again", func() bool { r, err := ReadRefused(note); return err == nil && len(r) == 0 })
		stop()
	})
}
