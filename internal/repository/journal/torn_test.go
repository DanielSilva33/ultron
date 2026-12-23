package journal

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func tornJournal(t *testing.T) (dir, path string, tail TailError) {
	t.Helper()
	dir = t.TempDir()
	j := open(t, dir)
	appendAll(t, j, line(OpRemember, idA, ts2, `{"id":"a"}`), line(OpRemember, idB, ts2, `{"id":"b"}`))
	_ = j.Close()
	path = filepath.Join(dir, "2026-12.jsonl")
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, fi.Size()-9); err != nil {
		t.Fatal(err)
	}
	_, err = Read(dir)
	got, ok := errors.AsType[*TailError](err)
	if !ok {
		t.Fatalf("anchor: %v", err)
	}
	return dir, path, *got
}

// The bytes are on disk before the cut, so a cut that fails, or a crash before
// it, loses nothing, and the next start makes no second copy.
func TestStartPastKeepsTheBytesFirst(t *testing.T) {
	dir, path, tail := tornJournal(t)
	before, _ := os.ReadFile(path)
	other := tail
	other.Offset++
	if _, aside, err := StartPast(dir, other); err == nil || aside != "" {
		t.Fatalf("a tail nobody looked at was cut: %q %v", aside, err)
	}
	t.Cleanup(func() { replaceFile = replace })
	replaceFile = func(string, []byte) error { return errors.New("no space left on device") }
	if _, _, err := StartPast(dir, tail); err == nil {
		t.Fatal("cut with no copy made")
	}
	if now, _ := os.ReadFile(path); !bytes.Equal(now, before) {
		t.Fatal("the journal was cut with no copy made")
	}
	replaceFile = replace
	if err := os.Chmod(path, 0o400); err != nil { // as a crash between the copy and the cut
		t.Fatal(err)
	}
	if _, _, err := StartPast(dir, tail); err == nil && os.Geteuid() != 0 {
		t.Fatal("anchor: a file that cannot be cut")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := setAside(dir, tail); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	j, aside, err := StartPast(dir, tail)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	names, _ := Torn(dir)
	if len(names) != 1 || names[0] != aside {
		t.Fatalf("copies %v, want only %s", names, aside)
	}
	if b, _ := os.ReadFile(aside); !bytes.Equal(b, before[tail.Offset:]) {
		t.Errorf("kept %q, want %q", b, before[tail.Offset:])
	}
	if seq, _ := j.Head(); seq != 1 {
		t.Errorf("head %d", seq)
	}
	appendAll(t, j, line(OpRemember, idB, ts2, `{"id":"b"}`))
}

// A torn line beside another fault is not alone, and the other one is named.
func TestATornLineHidesNoBrokenRecord(t *testing.T) {
	dir, path, _ := tornJournal(t)
	b, _ := os.ReadFile(path)
	l, err := parse(b[:bytes.IndexByte(b, '\n')+1])
	if err != nil {
		t.Fatal(err)
	}
	l.Purged, l.Rec, l.Salt = l.digest(), nil, ""
	first := marshalLine(t, l)
	if err := os.WriteFile(path, append(first, b[bytes.IndexByte(b, '\n')+1:]...), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Read(dir)
	if _, ok := errors.AsType[*ChainError](err); !ok {
		t.Fatalf("a record redacted by nobody is hidden by the torn line: %v", err)
	}
}

func marshalLine(t *testing.T, l Line) []byte {
	t.Helper()
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}
