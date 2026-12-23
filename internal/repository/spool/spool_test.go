package spool

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestAppendConcurrentLinesStayWhole(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	now := time.Date(2026, 12, 17, 23, 59, 0, 0, time.UTC)
	const n = 64
	pad := strings.Repeat("x", 3000)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			line := fmt.Sprintf(`{"i":%d,"pad":%q}`, i, pad)
			if err := Append(dir, now, []byte(line)); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	f, err := os.Open(filepath.Join(dir, "2026-12-17.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, MaxLine), MaxLine)
	seen := map[int]bool{}
	for sc.Scan() {
		var v struct{ I int }
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			t.Fatalf("torn line: %v", err)
		}
		seen[v.I] = true
	}
	if len(seen) != n {
		t.Fatalf("got %d distinct lines, want %d", len(seen), n)
	}
	st, _ := os.Stat(filepath.Join(dir, "2026-12-17.jsonl"))
	dst, _ := os.Stat(dir)
	if st.Mode().Perm() != 0o600 || dst.Mode().Perm() != 0o700 {
		t.Errorf("modes file=%v dir=%v", st.Mode().Perm(), dst.Mode().Perm())
	}
}

func TestAppendRejectsLongLine(t *testing.T) {
	if err := Append(t.TempDir(), time.Now(), make([]byte, MaxLine)); err != ErrLineTooLong {
		t.Fatalf("err = %v", err)
	}
}

// A short write (ENOSPC) must not leave half a line for the next append to
// glue onto: the file goes back to its size before the write.
func TestAppendShortWriteTruncates(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	if err := Append(dir, now, []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(Path(dir, now))
	if err != nil {
		t.Fatal(err)
	}
	writeLine = func(f *os.File, b []byte) (int, error) {
		n, _ := f.Write(b[:len(b)/2])
		return n, syscall.ENOSPC
	}
	t.Cleanup(func() { writeLine = (*os.File).Write })
	if err := Append(dir, now, []byte(`{"b":2,"pad":"xxxxxxxxxxxxxxxx"}`)); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("err = %v, want ENOSPC", err)
	}
	after, _ := os.Stat(Path(dir, now))
	if after.Size() != st.Size() {
		t.Errorf("size %d after a short write, want %d", after.Size(), st.Size())
	}
	writeLine = (*os.File).Write
	if err := Append(dir, now, []byte(`{"c":3}`)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(Path(dir, now)); string(b) != "{\"a\":1}\n{\"c\":3}\n" {
		t.Errorf("file = %q", b)
	}
}

// A signal in the middle of the wait for the lock loses no line.
func TestAppendWaitsPastASignal(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	dir, left := filepath.Join(t.TempDir(), "spool"), 3
	real := flock
	t.Cleanup(func() { flock = real })
	flock = func(fd, how int) error {
		if left--; left >= 0 {
			return syscall.EINTR
		}
		return real(fd, how)
	}
	if err := Append(dir, now, []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(Path(dir, now)); string(b) != "{\"a\":1}\n" {
		t.Errorf("file = %q", b)
	}
	flock = func(int, int) error { return syscall.ENOLCK }
	if err := Append(dir, now, []byte(`{"b":2}`)); !errors.Is(err, syscall.ENOLCK) {
		t.Errorf("another error of the lock: %v", err)
	}
}
