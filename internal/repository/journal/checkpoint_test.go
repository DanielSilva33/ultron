package journal

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const bigJournal = 50_000

// bigLines is n remember lines with a record of about 300 bytes each.
func bigLines(n int) []Line {
	lines := make([]Line, n)
	for i := range lines {
		id := fmt.Sprintf("mem_%026d", i)
		rec, _ := json.Marshal(map[string]string{"id": id, "body": strings.Repeat("a line of memory. ", 16)})
		lines[i] = Line{TS: "2026-12-01T09:00:00.000000Z", Op: OpRemember, ID: id, By: "operator", Rec: rec}
	}
	return lines
}

func heap() int64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

func allocated(f func()) int64 {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return int64(b.TotalAlloc - a.TotalAlloc)
}

// ULT-22b2c scope 3: a journal of 50 000 lines is verified one line at a time
// and held as a checkpoint, and a call that finds the files unmoved reads
// nothing. Read is the anchor: it holds what the others must not.
func TestABigJournalIsNeverHeldInMemory(t *testing.T) {
	const mib = 1 << 20
	dir := t.TempDir()
	j, err := Start(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := j.Init(bigLines(bigJournal)); err != nil {
		t.Fatal(err)
	}
	_ = j.Close()
	base := heap()

	lines, err := Read(dir)
	held := heap() - base
	if err != nil || len(lines) != bigJournal || held < 10*mib {
		t.Fatalf("anchor: Read holds every line: %d lines, %d bytes over the baseline, %v", len(lines), held, err)
	}
	runtime.KeepAlive(lines)
	lines = nil

	n, peak := 0, int64(0)
	st, err := Scan(dir, func(Line) error {
		if n++; n%5000 == 0 {
			peak = max(peak, heap()-base)
		}
		return nil
	})
	if err != nil || n != bigJournal || st.Seq != bigJournal || peak > mib {
		t.Fatalf("Scan of %d lines: saw %d, head %d, peak %d bytes over the baseline (want under %d), %v", bigJournal, n, st.Seq, peak, mib, err)
	}

	j, err = Start(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if held := heap() - base; held > mib || j.seq != bigJournal {
		t.Fatalf("an open journal holds %d bytes over the baseline (want under %d), head %d", held, mib, j.seq)
	}
	if got := allocated(func() { _, _ = Scan(dir, nil) }); got < 10*mib {
		t.Fatalf("anchor: a scan allocates per line: %d bytes", got)
	}
	check := func(when string) {
		t.Helper()
		var err error
		if got := allocated(func() { err = j.Check() }); err != nil || got > 64<<10 {
			t.Fatalf("Check %s: %v, %d bytes allocated: it read the chain again", when, err, got)
		}
	}
	check("on unmoved files")
	var l Line
	if got := allocated(func() { l, err = j.Append(bigLines(1)[0]) }); err != nil || l.Seq != bigJournal+1 || got > 64<<10 {
		t.Fatalf("Append: seq %d, %v, %d bytes allocated", l.Seq, err, got)
	}
	check("after this writer's own append")
}

// twoMonths is a held journal of four lines over two files.
func twoMonths(t *testing.T) (*Journal, string) {
	t.Helper()
	dir := t.TempDir()
	j, err := Start(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	for i, ts := range []string{"2026-11-30T09:00:00.000000Z", "2026-11-30T09:00:01.000000Z", "2026-12-01T09:00:00.000000Z", "2026-12-01T09:00:01.000000Z"} {
		l := bigLines(i + 1)[i]
		l.TS = ts
		if _, err := j.Append(l); err != nil {
			t.Fatal(err)
		}
	}
	return j, dir
}

// edit flips one byte of the first record in path, keeping size and mtime.
func edit(t *testing.T, path string, write func(string, []byte)) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	i := bytes.Index(b, []byte("a line of memory"))
	if i < 0 {
		t.Fatal("anchor: the record text is in the file")
	}
	b[i] = 'A'
	write(path, b)
	if err := os.Chtimes(path, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if now, _ := os.Stat(path); now.Size() != fi.Size() || !now.ModTime().Equal(fi.ModTime()) {
		t.Fatalf("anchor: size and mtime are as before the edit: %v %v", now.Size(), now.ModTime())
	}
}

// ULT-22b2c scope 3: the checkpoint must not hide what a full read showed.
// Every change that moves a file's size, times or inode is seen by the next
// Check, whatever the file's age; the error is the one a full read gives.
func TestCheckSeesEveryFileThatMoved(t *testing.T) {
	inPlace := func(path string, b []byte) {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteAt(b, 0); err != nil {
			t.Fatal(err)
		}
	}
	byRename := func(path string, b []byte) {
		if err := os.WriteFile(path+".new", b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	old, last := "2026-11.jsonl", "2026-12.jsonl"
	for _, c := range []struct {
		name   string
		tamper func(dir string)
		want   string // a substring of the error; empty: the files still hold the chain
	}{
		{"the newest file cut mid-line", func(dir string) {
			fi, _ := os.Stat(filepath.Join(dir, last))
			_ = os.Truncate(filepath.Join(dir, last), fi.Size()-10)
		}, "truncated tail in 2026-12.jsonl"},
		{"the newest file cut back by one whole line", func(dir string) {
			b, _ := os.ReadFile(filepath.Join(dir, last))
			_ = os.Truncate(filepath.Join(dir, last), int64(bytes.IndexByte(b, '\n')+1))
		}, "changed under the writer (held seq 4, file has 3 lines)"},
		{"an old file edited in place, same size and mtime", func(dir string) { edit(t, filepath.Join(dir, old), inPlace) },
			"chain broken at 2026-11.jsonl:1: sum mismatch"},
		{"an old file swapped by a rename, same size and mtime", func(dir string) { edit(t, filepath.Join(dir, old), byRename) },
			"chain broken at 2026-11.jsonl:1: sum mismatch"},
		{"an old file removed", func(dir string) { _ = os.Remove(filepath.Join(dir, old)) }, "chain broken at 2026-12.jsonl:1: seq 3, want 1"},
		{"a line appended by another hand", func(dir string) {
			l := Line{Seq: 5, TS: "2026-12-01T09:00:02.000000Z", Op: OpForget, ID: "mem_" + strings.Repeat("0", 26), By: "operator",
				Salt: strings.Repeat("0", 32), Rec: []byte(`{"reason":"x"}`)}
			lines, _ := Read(dir)
			l.Prev = lines[3].Sum
			l.Sum = l.sum()
			raw, _ := json.Marshal(l)
			f, _ := os.OpenFile(filepath.Join(dir, last), os.O_WRONLY|os.O_APPEND, 0)
			_, _ = f.Write(append(raw, '\n'))
			_ = f.Close()
		}, "changed under the writer (held seq 4, file has 5 lines)"},
		{"an old file rewritten with the same bytes", func(dir string) {
			b, _ := os.ReadFile(filepath.Join(dir, old))
			time.Sleep(10 * time.Millisecond)
			byRename(filepath.Join(dir, old), b)
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			j, dir := twoMonths(t)
			if err := j.Check(); err != nil || !j.unmoved() {
				t.Fatalf("anchor: an untouched journal checks without a read: %v", err)
			}
			c.tamper(dir)
			if j.unmoved() {
				t.Fatal("the marks did not move: the change waits for the next start")
			}
			err := j.Check()
			if c.want == "" {
				if err != nil || !j.unmoved() {
					t.Fatalf("the same chain in a new file: %v, marks current %v", err, j.unmoved())
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Check: %v\nwant %s", err, c.want)
			}
			if _, err := j.Append(bigLines(1)[0]); err == nil {
				t.Error("an append went through after the files moved")
			}
		})
	}
}

// The one change the marks cannot see is made below the file system (a raw
// device write, or a clock set back so ctime repeats): it is stubbed here by
// freezing stat. Check then passes, and that is the stated limit: the next
// read of the chain (a start, a replay, a verify that rebuilds) refuses it.
func TestAnEditBelowTheFileSystemWaitsForTheNextRead(t *testing.T) {
	j, dir := twoMonths(t)
	path := filepath.Join(dir, "2026-11.jsonl")
	frozen, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	old := statFile
	t.Cleanup(func() { statFile = old })
	statFile = func(p string) (os.FileInfo, error) {
		if p == path {
			return frozen, nil
		}
		return old(p)
	}
	edit(t, path, func(p string, b []byte) {
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	})
	if err := j.Check(); err != nil {
		t.Fatalf("anchor: with stat frozen the marks cannot see the edit: %v", err)
	}
	var chain *ChainError
	if _, err := Scan(dir, nil); !errors.As(err, &chain) {
		t.Fatalf("a read of the chain over the edit: %v", err)
	}
	_ = j.Close()
	if _, err := Start(dir); !errors.As(err, &chain) {
		t.Fatalf("the next start over the edit: %v", err)
	}
}

// A file this writer wrote and could not stat has
// no mark. "No marks" must never read as "no files": once the file is removed
// both counts are zero, and Check still has to read the chain.
func TestAnUnmarkedFileIsNeverTakenAsUnmoved(t *testing.T) {
	failing := false
	old := statFile
	t.Cleanup(func() { statFile = old })
	statFile = func(p string) (os.FileInfo, error) {
		if failing {
			return nil, errors.New("stat: input/output error")
		}
		return old(p)
	}
	lines := bigLines(2)
	purge := Line{TS: lines[0].TS, Op: OpPurge, ID: lines[0].ID, By: "operator", Rec: []byte(`{"reason":"test"}`)}
	for name, c := range map[string]struct {
		before []Line
		write  func(*Journal) error
	}{
		"after Init": {nil, func(j *Journal) error {
			_, err := j.Init(lines)
			return err
		}},
		"after Redact": {append(lines, purge), func(j *Journal) error {
			files, err := j.Redact(purge.ID)
			if err == nil && len(files) != 1 {
				err = fmt.Errorf("anchor: one file is redacted, got %v", files)
			}
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			j, err := Start(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = j.Close() })
			for _, l := range c.before {
				if _, err := j.Append(l); err != nil {
					t.Fatal(err)
				}
			}
			failing = true
			err = c.write(j)
			failing = false
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(filepath.Join(dir, "2026-12.jsonl")); err != nil {
				t.Fatalf("anchor: the write left one file: %v", err)
			}
			var changed *ChangedError
			if err := j.Check(); !errors.As(err, &changed) || changed.Found != 0 {
				t.Fatalf("Check over an emptied folder: %v, want a ChangedError that found 0 lines", err)
			}
		})
	}
}

// The writer marks a file it has just written
// with whatever stat says then. An edit that keeps the size, landing between
// the check and the write, must not be marked as verified with it.
func TestAnEditDuringAWriteIsNotAdopted(t *testing.T) {
	inPlace := func(path string, b []byte) {
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// start is two records and the purge of the first, in one month file.
	start := func(t *testing.T) (*Journal, string, string) {
		dir := t.TempDir()
		j, err := Start(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = j.Close() })
		lines := bigLines(2)
		for _, l := range append(lines, Line{TS: lines[0].TS, Op: OpPurge, ID: lines[0].ID, By: "operator", Rec: []byte(`{"reason":"test"}`)}) {
			if _, err := j.Append(l); err != nil {
				t.Fatal(err)
			}
		}
		return j, filepath.Join(dir, "2026-12.jsonl"), lines[0].ID
	}
	broken := func(t *testing.T, what string, err error, j *Journal) {
		t.Helper()
		var chain *ChainError
		if !errors.As(err, &chain) {
			t.Errorf("%s: %v, want the chain error a full read gives", what, err)
		}
		if _, serr := Scan(j.dir, nil); !errors.As(serr, &chain) {
			t.Fatalf("anchor: the edit breaks the chain: %v", serr)
		}
		if err := j.Check(); !errors.As(err, &chain) {
			t.Errorf("%s: the next Check takes the edited file as verified: %v", what, err)
		}
	}

	t.Run("between the check and an append", func(t *testing.T) {
		j, path, _ := start(t)
		armed := true
		old := statFile
		t.Cleanup(func() { statFile = old })
		statFile = func(p string) (os.FileInfo, error) {
			fi, err := old(p)
			if armed && p == path {
				armed = false
				edit(t, path, inPlace)
			}
			return fi, err
		}
		before, _ := os.Stat(path)
		l := bigLines(3)[2]
		_, err := j.Append(l)
		if armed {
			t.Fatal("anchor: the edit ran after the check's stat")
		}
		broken(t, "Append", err, j)
		if after, _ := os.Stat(path); after.Size() != before.Size() {
			t.Errorf("a line was chained onto the edited file: %d bytes, was %d", after.Size(), before.Size())
		}
	})

	t.Run("after the rename of a redaction", func(t *testing.T) {
		j, path, id := start(t)
		old := replaceFile
		t.Cleanup(func() { replaceFile = old })
		replaceFile = func(p string, data []byte) error {
			err := old(p, data)
			edit(t, path, inPlace)
			return err
		}
		_, err := j.Redact(id)
		broken(t, "Redact", err, j)
	})

	// Every line still verifies on its own; only the chain shows the swap.
	t.Run("lines swapped before a redaction", func(t *testing.T) {
		j, path, id := start(t)
		raw, _ := os.ReadFile(path)
		lines := bytes.SplitAfter(raw, []byte("\n"))
		swapped := slices.Concat(lines[1], lines[0], lines[2])
		inPlace(path, swapped)
		if _, err := rewrite(path, "2026-12.jsonl", map[string]bool{id: true}, nil); err != nil {
			t.Fatalf("anchor: each swapped line verifies on its own: %v", err)
		}
		_, err := j.Redact(id)
		broken(t, "Redact", err, j)
		if now, _ := os.ReadFile(path); !bytes.Equal(now, swapped) {
			t.Error("the unverified file was rewritten")
		}
	})
}

// The first line of a month file is durable only once
// the folder is synced. When that fails the append is an error, so the line
// must not stay in the file: the head did not move, and every later call
// would find a chain the writer does not hold.
func TestAFirstLineThatIsNotDurableIsTakenBack(t *testing.T) {
	for name, before := range map[string]int{"the first line of the journal": 0, "the first line of a later month": 1} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			j, err := Start(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = j.Close() })
			lines := bigLines(3)
			lines[0].TS = "2026-11-30T09:00:00.000000Z"
			for _, l := range lines[:before] {
				if _, err := j.Append(l); err != nil {
					t.Fatal(err)
				}
			}
			old := syncFolder
			t.Cleanup(func() { syncFolder = old })
			calls := 0
			syncFolder = func(string) error { calls++; return errors.New("fsync: input/output error") }
			_, err = j.Append(lines[1])
			syncFolder = old
			if err == nil || calls != 1 {
				t.Fatalf("anchor: the append fails on the folder sync: %v, %d calls", err, calls)
			}
			st, serr := Scan(dir, nil)
			if seq, _ := j.Head(); serr != nil || st.Seq != seq || seq != int64(before) {
				t.Fatalf("the files hold %d lines (%v), the writer %d, want %d", st.Seq, serr, seq, before)
			}
			if err := j.Check(); err != nil {
				t.Fatalf("Check after the failed append: %v", err)
			}
			if l, err := j.Append(lines[2]); err != nil || l.Seq != int64(before)+1 {
				t.Fatalf("the next append: seq %d, %v", l.Seq, err)
			}
			if st, err := Scan(dir, nil); err != nil || st.Seq != int64(before)+1 {
				t.Fatalf("the chain after it: %d lines, %v", st.Seq, err)
			}
		})
	}
}

// A line is refused at 64 KiB before it is read, so a
// file with one huge line cannot make a scan hold it. A line of exactly the
// limit is the anchor: it still appends and verifies.
func TestALineOverTheLimitIsNeverRead(t *testing.T) {
	const mib = 1 << 20
	body := func(n int) Line {
		rec, _ := json.Marshal(map[string]string{"body": strings.Repeat("a", n)})
		return Line{TS: "2026-12-01T09:00:00.000000Z", Op: OpRemember, ID: fmt.Sprintf("mem_%026d", 1), By: "operator", Rec: rec}
	}
	write := func(n int) (string, error) {
		dir := t.TempDir()
		j, err := Start(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer j.Close()
		_, err = j.Append(body(n))
		return dir, err
	}
	dir, err := write(0)
	if err != nil {
		t.Fatal(err)
	}
	path := func(dir string) string { return filepath.Join(dir, "2026-12.jsonl") }
	fi, _ := os.Stat(path(dir))
	most := maxLine - int(fi.Size())
	full, err := write(most)
	if fi, _ := os.Stat(path(full)); err != nil || fi.Size() != maxLine {
		t.Fatalf("anchor: a line of exactly the limit is written: %d bytes, %v", fi.Size(), err)
	}
	if st, err := Scan(full, nil); err != nil || st.Seq != 1 {
		t.Fatalf("a line of exactly the limit: %d lines, %v", st.Seq, err)
	}
	if _, err := write(most + 1); err == nil || !strings.Contains(err.Error(), "line too long") {
		t.Fatalf("anchor: one byte more is refused by the writer: %v", err)
	}

	f, err := os.OpenFile(path(dir), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	junk := bytes.Repeat([]byte("a"), mib)
	for range 16 {
		if _, err := f.Write(junk); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = f.Write([]byte("\n"))
	_ = f.Close()
	var chain *ChainError
	got := allocated(func() { _, err = Scan(dir, nil) })
	if !errors.As(err, &chain) || chain.LineNo != 2 || chain.Reason != "line too long" {
		t.Fatalf("a 16 MiB line: %v, want a chain error at line 2: line too long", err)
	}
	if got > mib {
		t.Errorf("the scan allocated %d bytes over a 16 MiB line, want under 1 MiB", got)
	}
	got = allocated(func() { _, err = rewrite(path(dir), "2026-12.jsonl", map[string]bool{}, nil) })
	if err == nil || !strings.Contains(err.Error(), "line too long") || got > mib {
		t.Errorf("a redaction pass over it: %v, %d bytes allocated", err, got)
	}
}
