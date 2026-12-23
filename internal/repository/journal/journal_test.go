package journal

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	idA = "mem_01JFA0000000000000000000AA"
	idB = "mem_01JFA0000000000000000000BB"
	ts1 = "2026-11-30T23:59:59.000001Z"
	ts2 = "2026-12-01T00:00:00.000002Z"
)

func line(op, id, ts, rec string) Line {
	return Line{TS: ts, Op: op, ID: id, By: "operator", Rec: []byte(rec)}
}

func open(t *testing.T, dir string) *Journal {
	t.Helper()
	j, _, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j
}

func appendAll(t *testing.T, j *Journal, ls ...Line) []Line {
	t.Helper()
	var out []Line
	for _, l := range ls {
		w, err := j.Append(l)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, w)
	}
	return out
}

func TestAppendChainsAcrossMonthFiles(t *testing.T) {
	dir := t.TempDir()
	j := open(t, dir)
	w := appendAll(t, j, line(OpRemember, idA, ts1, `{"id":"a"}`), line(OpRemember, idB, ts2, `{"id":"b \u003c\u0026\u003e é"}`),
		line(OpForget, idA, ts1, `{"reason":"clock went back"}`))
	if w[0].Prev != "" || w[1].Prev != w[0].Sum || w[2].Prev != w[1].Sum || w[2].Seq != 3 {
		t.Fatalf("chain: %+v", w)
	}
	names, _ := files(dir)
	if strings.Join(names, " ") != "2026-11.jsonl 2026-12.jsonl" {
		t.Fatalf("files %v: a clock set back must not reopen an older month", names)
	}
	for _, n := range names {
		if st, _ := os.Stat(filepath.Join(dir, n)); st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", n, st.Mode())
		}
	}
	got, err := Read(dir)
	if err != nil || len(got) != 3 || !bytes.Equal(got[1].Rec, w[1].Rec) {
		t.Fatalf("read: %v %+v", err, got)
	}
	_ = j.Close()
	j2 := open(t, dir)
	if seq, sum := j2.Head(); seq != 3 || sum != w[2].Sum {
		t.Fatalf("reopen head %d %s", seq, sum)
	}
	if w4 := appendAll(t, j2, line(OpRemember, idB, ts2, `{}`)); w4[0].Seq != 4 || w4[0].Prev != w[2].Sum {
		t.Fatalf("append after reopen: %+v", w4)
	}
}

// A final line cut short is reported with the offset of the last whole line,
// and nothing may be appended behind it.
func TestTruncatedTailIsReported(t *testing.T) {
	dir := t.TempDir()
	j := open(t, dir)
	appendAll(t, j, line(OpRemember, idA, ts2, `{"id":"a"}`), line(OpRemember, idB, ts2, `{"id":"b"}`))
	_ = j.Close()
	path := filepath.Join(dir, "2026-12.jsonl")
	b, _ := os.ReadFile(path)
	first := int64(bytes.IndexByte(b, '\n') + 1)
	if err := os.Truncate(path, int64(len(b))-9); err != nil {
		t.Fatal(err)
	}
	lines, err := Read(dir)
	var tail *TailError
	if !errors.As(err, &tail) || tail.File != "2026-12.jsonl" || tail.Offset != first || tail.Seq != 1 || len(lines) != 1 {
		t.Fatalf("want a TailError at byte %d after seq 1, got %v (%d lines)", first, err, len(lines))
	}
	if _, _, err := Open(dir); !errors.As(err, &tail) {
		t.Fatalf("Open on a torn tail: %v", err)
	}
}

func TestBrokenChainIsReported(t *testing.T) {
	build := func(t *testing.T) (string, []byte) {
		dir := t.TempDir()
		j := open(t, dir)
		appendAll(t, j, line(OpRemember, idA, ts2, `{"id":"a"}`), line(OpRemember, idB, ts2, `{"id":"b"}`),
			line(OpForget, idA, ts2, `{"reason":"x"}`))
		_ = j.Close()
		b, _ := os.ReadFile(filepath.Join(dir, "2026-12.jsonl"))
		return dir, b
	}
	for name, edit := range map[string]func(b []byte) []byte{
		"record edited": func(b []byte) []byte { return bytes.Replace(b, []byte(`{"id":"b"}`), []byte(`{"id":"c"}`), 1) },
		"line removed":  func(b []byte) []byte { l := bytes.SplitAfter(b, []byte("\n")); return append(l[0], l[2]...) },
		"lines swapped": func(b []byte) []byte {
			l := bytes.SplitAfter(b, []byte("\n"))
			return bytes.Join([][]byte{l[1], l[0], l[2]}, nil)
		},
		"first line gone": func(b []byte) []byte { return b[bytes.IndexByte(b, '\n')+1:] },
		"caller edited":   func(b []byte) []byte { return bytes.Replace(b, []byte(`"by":"operator"`), []byte(`"by":"agent"`), 1) },
		"unknown field":   func(b []byte) []byte { return bytes.Replace(b, []byte(`{"seq":1,`), []byte(`{"seq":1,"x":1,`), 1) },
	} {
		t.Run(name, func(t *testing.T) {
			dir, b := build(t)
			if _, err := Read(dir); err != nil {
				t.Fatalf("anchor: the untouched journal must verify: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, "2026-12.jsonl"), edit(b), 0o600); err != nil {
				t.Fatal(err)
			}
			var chain *ChainError
			if _, err := Read(dir); !errors.As(err, &chain) {
				t.Fatalf("want a ChainError, got %v", err)
			}
		})
	}
}

// Redact removes the record bytes and leaves every sum as it was; a record
// replaced by its digest with no purge op behind it is a broken chain.
func TestRedactKeepsTheChain(t *testing.T) {
	dir := t.TempDir()
	j := open(t, dir)
	w := appendAll(t, j, line(OpRemember, idA, ts1, `{"id":"a","body":"needle-one"}`), line(OpRemember, idB, ts2, `{"id":"b"}`),
		line(OpForget, idA, ts2, `{"reason":"needle-two"}`))
	// The writer refuses to make that file itself (ULT-22b2c L3: it reads the
	// chain after a redaction), so the file is made by hand, in a copy.
	if files, err := j.Redact(idA); err == nil || !strings.Contains(err.Error(), "no purge op names") || len(files) != 0 {
		t.Fatalf("redact with no purge op: %v %v", files, err)
	}
	forged := t.TempDir()
	for _, n := range []string{"2026-11.jsonl", "2026-12.jsonl"} {
		var out bytes.Buffer
		if _, err := rewrite(filepath.Join(dir, n), n, map[string]bool{idA: true}, &out); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(forged, n), out.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Read(forged); err == nil || !strings.Contains(err.Error(), "without a purge op") {
		t.Fatalf("redaction with no purge op must not verify: %v", err)
	}
	p := appendAll(t, j, line(OpPurge, idA, ts2, `{"reason":"leak"}`))
	if changed, err := j.Redact(idA); err != nil || len(changed) != 2 {
		t.Fatalf("redact: %v %v", changed, err)
	}
	changed, err := j.Redact(idA)
	if err != nil || len(changed) != 0 {
		t.Fatalf("second redact: %v %v", changed, err)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i, l := range got[:3] {
		if l.Sum != w[i].Sum {
			t.Errorf("seq %d: sum changed by the redaction", l.Seq)
		}
	}
	if got[0].Purged == "" || got[0].Rec != nil || got[0].Salt != "" || got[2].Purged == "" || got[1].Purged != "" || got[3].Sum != p[0].Sum {
		t.Fatalf("redaction shape: %+v", got)
	}
	for _, n := range []string{"2026-11.jsonl", "2026-12.jsonl"} {
		b, _ := os.ReadFile(filepath.Join(dir, n))
		if bytes.Contains(b, []byte("needle")) {
			t.Errorf("%s still holds the purged record", n)
		}
		if st, _ := os.Stat(filepath.Join(dir, n)); st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v after the rewrite", n, st.Mode())
		}
	}
}

// A crash between the purge append and the rewrite is finished by Open.
func TestOpenFinishesAPurge(t *testing.T) {
	dir := t.TempDir()
	j := open(t, dir)
	appendAll(t, j, line(OpRemember, idA, ts2, `{"body":"needle"}`), line(OpPurge, idA, ts2, `{"reason":""}`))
	_ = j.Close()
	if b, _ := os.ReadFile(filepath.Join(dir, "2026-12.jsonl")); !bytes.Contains(b, []byte("needle")) {
		t.Fatal("anchor: the record is still there before Open")
	}
	_, lines, err := Open(dir)
	if err != nil || lines[0].Purged == "" {
		t.Fatalf("open: %v %+v", err, lines)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "2026-12.jsonl")); bytes.Contains(b, []byte("needle")) {
		t.Fatal("Open left the purged record in the file")
	}
}

func TestOpenRemovesACrashedRedactCopy(t *testing.T) {
	dir := t.TempDir()
	j := open(t, dir)
	appendAll(t, j, line(OpRemember, idA, ts2, `{"body":"kept"}`))
	_ = j.Close()
	temp := filepath.Join(dir, ".redact-123")
	if err := os.WriteFile(temp, []byte(`{"body":"needle"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	open(t, dir)
	if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Open left the redact copy: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "2026-12.jsonl")); err != nil {
		t.Fatalf("anchor: the month file must stay: %v", err)
	}
}

func TestSecondWriterIsRefused(t *testing.T) {
	dir := t.TempDir()
	open(t, dir)
	if _, _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "another writer") {
		t.Fatalf("second Open: %v", err)
	}
}

func TestInitIsAllOrNothing(t *testing.T) {
	dir := t.TempDir()
	j := open(t, dir)
	w, err := j.Init([]Line{line(OpImport, idA, ts2, `{"id":"a"}`), line(OpImport, idB, ts2, `{"id":"b"}`)})
	if err != nil || len(w) != 2 || w[1].Prev != w[0].Sum {
		t.Fatalf("init: %v %+v", err, w)
	}
	if got, err := Read(dir); err != nil || len(got) != 2 {
		t.Fatalf("read: %v", err)
	}
	if _, err := j.Init([]Line{line(OpImport, idA, ts2, `{}`)}); err == nil {
		t.Fatal("Init on a journal with lines must fail")
	}
}

func TestAppendRefusesALineThatWouldNotVerify(t *testing.T) {
	j := open(t, t.TempDir())
	for name, l := range map[string]Line{
		"newline in ts":    {TS: ts2 + "\n", Op: OpRemember, ID: idA, By: "operator", Rec: []byte(`{}`)},
		"bad id":           line(OpRemember, "mem_x\nseq", ts2, `{}`),
		"unknown class":    {TS: ts2, Op: OpRemember, ID: idA, By: "human", Rec: []byte(`{}`)},
		"ref on harvest":   {TS: ts2, Op: OpHarvest, ID: idA, Ref: idB, By: "edge", Rec: []byte(`{}`)},
		"ref on undo":      {TS: ts2, Op: OpUndo, ID: idA, Ref: idB, By: "operator", Rec: []byte(`{}`)},
		"ref on remember":  {TS: ts2, Op: OpRemember, ID: idA, Ref: idB, By: "operator", Rec: []byte(`{}`)},
		"bare supersede":   line(OpSupersede, idA, ts2, `{}`),
		"non-canonical":    line(OpRemember, idA, ts2, `{ "a": 1 }`),
		"raw html chars":   line(OpRemember, idA, ts2, `{"a":"<b>"}`),
		"no record at all": {TS: ts2, Op: OpRemember, ID: idA, By: "operator"},
	} {
		if _, err := j.Append(l); err == nil {
			t.Errorf("%s: appended", name)
		}
	}
	if seq, _ := j.Head(); seq != 0 {
		t.Fatalf("head moved to %d", seq)
	}
}

// crossKernel makes flock pass for everyone, as on a bind mount that does
// not carry it, lets each Open name itself and shrinks the beat window.
func crossKernel(t *testing.T) func(host, kind string) {
	t.Helper()
	oldLock, oldSelf, oldBeat, oldStale, oldPoll, oldPause, oldNow := flock, self, beatEvery, staleAfter, pollEvery, pause, now
	t.Cleanup(func() {
		flock, self, beatEvery, staleAfter, pollEvery, pause, now = oldLock, oldSelf, oldBeat, oldStale, oldPoll, oldPause, oldNow
	})
	flock = func(*os.File) error { return nil }
	beatEvery, staleAfter, pollEvery = 20*time.Millisecond, 300*time.Millisecond, 10*time.Millisecond
	return func(host, kind string) { self = func() writer { return writer{Host: host, PID: 1, Kind: kind} } }
}

func TestALiveForeignWriterIsRefusedPastFlock(t *testing.T) {
	as := crossKernel(t)
	dir := t.TempDir()
	as("mac-1", "host")
	a := open(t, dir)
	as("brain-1", "container")
	if _, _, err := Open(dir); err == nil || !strings.Contains(err.Error(), "held by another writer") {
		t.Fatalf("container Open while the host writes: %v", err)
	}
	appendAll(t, a, line(OpRemember, idA, ts2, `{"body":"a"}`))
	_ = a.Close()
	if _, err := os.Stat(filepath.Join(dir, writerFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Close left WRITER: %v", err)
	}
	b := open(t, dir)
	appendAll(t, b, line(OpRemember, idB, ts2, `{"body":"b"}`))
}

// refused fails unless Open is refused as held by another writer.
func refused(t *testing.T, dir string) {
	t.Helper()
	j, _, err := Open(dir)
	if err == nil {
		_ = j.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "held by another writer") {
		t.Fatalf("Open while another writer beats: %v", err)
	}
}

// crash stops the beat and drops the lock without removing WRITER.
func crash(j *Journal) {
	close(j.stop)
	<-j.done
	_ = j.lock.Close()
}

func TestAStoppedForeignWriterIsTakenOverAfterTheWindow(t *testing.T) {
	as := crossKernel(t)
	dir := t.TempDir()
	as("brain-1", "container")
	a := open(t, dir)
	as("mac-1", "host")
	refused(t, dir)
	crash(a)
	// The dead holder's clock ran ahead: an age check would wait for it.
	ahead := time.Now().Add(120 * time.Second)
	if err := os.Chtimes(filepath.Join(dir, writerFile), ahead, ahead); err != nil {
		t.Fatal(err)
	}
	polls := 0
	pause = func(d time.Duration) { polls++; time.Sleep(d) }
	open(t, dir)
	if want := int(staleAfter / pollEvery); polls != want {
		t.Fatalf("took over after %d polls, want the whole window (%d)", polls, want)
	}
}

func TestABeatingWriterWithASkewedClockIsNotTakenOver(t *testing.T) {
	as := crossKernel(t)
	dir := t.TempDir()
	now = func() time.Time { return time.Now().Add(-120 * time.Second) }
	as("brain-1", "container")
	open(t, dir)
	path := filepath.Join(dir, writerFile)
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if st, err := os.Stat(path); err == nil && time.Since(st.ModTime()) > 100*time.Second {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("anchor: the beat never stamped the skewed clock")
		}
	}
	as("mac-1", "host")
	refused(t, dir)
}

func TestANonOwnerNeverSweepsARedactCopy(t *testing.T) {
	as := crossKernel(t)
	dir := t.TempDir()
	as("brain-1", "container")
	open(t, dir)
	temp := filepath.Join(dir, ".redact-123") // the live writer's, mid-replace
	if err := os.WriteFile(temp, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	as("mac-1", "host")
	refused(t, dir)
	if _, err := os.Stat(temp); err != nil {
		t.Fatalf("a refused Open removed the holder's redact copy: %v", err)
	}
}

func TestAWriterThatLostTheClaimStops(t *testing.T) {
	as := crossKernel(t)
	dir := t.TempDir()
	as("mac-1", "host")
	a := open(t, dir)
	b, _ := json.Marshal(writer{Host: "brain-1", PID: 1, Kind: "container"})
	if err := os.WriteFile(filepath.Join(dir, writerFile), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Append(line(OpRemember, idA, ts2, `{"body":"a"}`)); err == nil || !strings.Contains(err.Error(), "held by another writer") {
		t.Fatalf("append after losing WRITER: %v", err)
	}
	if _, err := a.Redact(idA); err == nil {
		t.Fatal("redact after losing WRITER")
	}
}

func TestALostClaimClosesTheJournal(t *testing.T) {
	dir := t.TempDir() // real flock: a second fd in this process conflicts
	a := open(t, dir)
	path := filepath.Join(dir, writerFile)
	mine, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Append(line(OpRemember, idA, ts2, `{"body":"a"}`)); !errors.Is(err, ErrLostClaim) || !a.Lost() {
		t.Fatalf("append without WRITER: %v (lost %v)", err, a.Lost())
	}
	// Even a WRITER naming it again does not revive it.
	if err := os.WriteFile(path, mine, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Append(line(OpRemember, idA, ts2, `{"body":"a"}`)); !errors.Is(err, ErrLostClaim) {
		t.Fatalf("append after a lost claim: %v", err)
	}
	if _, err := a.Redact(idA); !errors.Is(err, ErrLostClaim) {
		t.Fatalf("redact after a lost claim: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	b := open(t, dir) // the lost journal let go of flock
	appendAll(t, b, line(OpRemember, idB, ts2, `{"body":"b"}`))
}

func TestRedactStopsAtTheFileWhereTheClaimWasLost(t *testing.T) {
	as := crossKernel(t)
	dir := t.TempDir()
	as("mac-1", "host")
	a := open(t, dir)
	appendAll(t, a, line(OpRemember, idA, ts1, `{"body":"needle-nov"}`), line(OpRemember, idA, ts2, `{"body":"needle-dec"}`),
		line(OpPurge, idA, ts2, `{"reason":""}`))
	old := replaceFile
	t.Cleanup(func() { replaceFile = old })
	replaceFile = func(path string, data []byte) error {
		if err := old(path, data); err != nil {
			return err
		}
		b, _ := json.Marshal(writer{Host: "brain-1", PID: 1, Kind: "container"})
		return os.WriteFile(filepath.Join(dir, writerFile), b, 0o600) // a peer took over meanwhile
	}
	changed, err := a.Redact(idA)
	if !errors.Is(err, ErrLostClaim) || len(changed) != 1 || changed[0] != "2026-11.jsonl" {
		t.Fatalf("redact across a lost claim: %v %v", changed, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "2026-11.jsonl")); bytes.Contains(b, []byte("needle-nov")) {
		t.Fatal("anchor: the first file was redacted under the claim")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "2026-12.jsonl")); !bytes.Contains(b, []byte("needle-dec")) {
		t.Fatal("Redact rewrote a file after losing the claim")
	}
}

func TestABeatOutlivesAFailedWriterRead(t *testing.T) {
	as := crossKernel(t)
	var fail, failed atomic.Bool
	orig := readWriter
	readWriter = func(dir string) (writer, time.Time, error) {
		if fail.CompareAndSwap(true, false) {
			defer failed.Store(true)
			return writer{}, time.Time{}, errors.New("input/output error")
		}
		return orig(dir)
	}
	t.Cleanup(func() { readWriter = orig })
	dir := t.TempDir()
	as("brain-1", "container")
	open(t, dir)
	path := filepath.Join(dir, writerFile)
	fail.Store(true)
	for deadline := time.Now().Add(2 * time.Second); !failed.Load(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("anchor: the beat never met the failed read")
		}
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(time.Second); ; time.Sleep(5 * time.Millisecond) {
		if st2, err := os.Stat(path); err == nil && !st2.ModTime().Equal(st.ModTime()) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the beat stopped after one failed WRITER read")
		}
	}
	as("mac-1", "host")
	refused(t, dir)
}
