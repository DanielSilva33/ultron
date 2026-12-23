//go:build darwin || freebsd || netbsd || openbsd

package shipper

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// fakeBrain ships complete lines from a file and runs hook once, inside the
// first call that matches, the way a hook writes while the brain answers.
type fakeBrain struct {
	lines  atomic.Int64
	once   sync.Once
	onShip bool // hook on the first ShipFile; otherwise on the first Cursor
	hook   func()
}

func (b *fakeBrain) Cursor(context.Context, string, int64) (int64, error) {
	if !b.onShip {
		b.once.Do(b.hook)
	}
	return 0, nil
}

func (b *fakeBrain) ShipFile(_ context.Context, path string, from int64) (brainclient.Stats, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return brainclient.Stats{Cursor: from}, err
	}
	end := int64(bytes.LastIndexByte(data, '\n') + 1)
	st := brainclient.Stats{Cursor: from}
	if end > from {
		n := bytes.Count(data[from:end], []byte("\n"))
		st = brainclient.Stats{Batches: 1, Lines: n, Accepted: n, Cursor: end}
		b.lines.Add(int64(n))
	}
	if b.onShip {
		b.once.Do(b.hook)
	}
	return st, nil
}

func appendLine(t *testing.T, path string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Error(err)
		return
	}
	defer f.Close()
	if _, err := f.WriteString(`{"v":1}` + "\n"); err != nil {
		t.Error(err)
	}
}

// A write that lands after the shipper read a day file's size, but before
// that call returns, still wakes it: the watch is armed before the stat.
// With the poll at a minute, only a kqueue event ships the second line.
func TestWriteDuringSyncWakesTheShipper(t *testing.T) {
	for _, tc := range []struct {
		name   string
		onShip bool
		before int // lines in the day file when the shipper starts
	}{
		{"new empty day file, write during the cursor lookup", false, 0},
		{"write during a ship", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "2026-12-18.jsonl")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			for range tc.before {
				appendLine(t, path)
			}
			b := &fakeBrain{onShip: tc.onShip}
			b.hook = func() { appendLine(t, path) }
			s := &Shipper{Dir: dir, Client: b, Poll: time.Minute}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- s.Run(ctx) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Error(err)
				}
			}()
			want := int64(tc.before + 1)
			deadline := time.Now().Add(3 * time.Second)
			for b.lines.Load() < want && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if got := b.lines.Load(); got != want {
				t.Fatalf("shipped %d lines, want %d: the write during sync raised no wake", got, want)
			}
		})
	}
}

func waitLines(b *fakeBrain, want int64) bool {
	deadline := time.Now().Add(3 * time.Second)
	for b.lines.Load() < want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	return b.lines.Load() == want
}

// A day file replaced under the same name (rename-over, a restore) is a new
// inode: the watch follows it, so a write to the new file still wakes the
// shipper. With the poll at a minute, only a kqueue event ships line 3.
func TestReplacedDayFileStaysWatched(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "2026-12-18.jsonl")
	appendLine(t, path)
	b := &fakeBrain{hook: func() {}}
	s := &Shipper{Dir: dir, Client: b, Poll: time.Minute}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if !waitLines(b, 1) {
		t.Fatalf("shipped %d lines before the replace, want 1", b.lines.Load())
	}

	// Two lines, so the shipper's sync after the rename ships one: that sync
	// has called Watch before the append below.
	repl := filepath.Join(t.TempDir(), "replacement")
	appendLine(t, repl)
	appendLine(t, repl)
	if err := os.Rename(repl, path); err != nil {
		t.Fatal(err)
	}
	if !waitLines(b, 2) {
		t.Fatalf("shipped %d lines after the replace, want 2: the directory write raised no wake", b.lines.Load())
	}
	appendLine(t, path)
	if !waitLines(b, 3) {
		t.Fatalf("shipped %d lines, want 3: the watch stayed on the replaced inode", b.lines.Load())
	}
}

// A kevent error other than EINTR ends the loop; wakes stop for good, so it
// is logged once as a warning rather than left to the poll to hide.
func TestWatchLoopWarnsWhenKeventStops(t *testing.T) {
	var buf bytes.Buffer
	w := &watcher{C: make(chan struct{}, 1), log: slog.New(slog.NewJSONHandler(&buf, nil)), done: make(chan struct{})}
	var calls int
	fake := func(int, []syscall.Kevent_t, []syscall.Kevent_t, *syscall.Timespec) (int, error) {
		calls++
		if calls == 1 {
			return 0, syscall.EINTR
		}
		return 0, syscall.EBADF
	}
	exited := make(chan struct{})
	go func() {
		w.loop(fake)
		close(exited)
	}()
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		close(w.done)
		t.Fatal("the loop kept running after a non-EINTR error")
	}
	if calls != 2 {
		t.Errorf("kevent called %d times, want 2 (EINTR retried, EBADF ends)", calls)
	}
	logs := buf.String()
	if n := strings.Count(logs, `"msg":"shipper_watch_stopped"`); n != 1 || !strings.Contains(logs, `"level":"WARN"`) || !strings.Contains(logs, syscall.EBADF.Error()) {
		t.Errorf("want one WARN shipper_watch_stopped with the error, got %q", logs)
	}
}

// A watch that cannot be armed (EMFILE, a vanished file) leaves the file to
// the poll, and says so at debug level.
func TestWatchFailureIsLogged(t *testing.T) {
	var buf bytes.Buffer
	w, err := newWatcher(t.TempDir(), slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	w.Watch(filepath.Join(t.TempDir(), "2026-12-18.jsonl"))
	w.Close()
	if logs := buf.String(); !strings.Contains(logs, `"msg":"shipper_watch_failed"`) || !strings.Contains(logs, `"file":"2026-12-18.jsonl"`) {
		t.Errorf("want a debug shipper_watch_failed naming the file, got %q", logs)
	}
}
