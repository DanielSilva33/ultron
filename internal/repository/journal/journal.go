// Package journal is the append-only, hash-chained log of memory mutations:
// the source of truth the memory tables are projected from.
//
// One JSON line per mutation in <dir>/<YYYY-MM>.jsonl (0600, dir 0700), one
// chain across every file. A line's sum covers its header and a salted digest
// of its record, never the record bytes themselves, so a purge can replace a
// record with that digest and leave every sum, seq and later file untouched.
// There is no key: the chain shows truncation, corruption and naive edits;
// the head the database keeps is the second witness.
package journal

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"syscall"
	"time"
)

const (
	OpRemember  = "remember"
	OpSupersede = "supersede"
	OpForget    = "forget"
	OpPurge     = "purge"
	OpImport    = "import"
	OpPropose   = "propose"
	// OpFlag's id is the flagged memory, so a purge of it redacts the note;
	// the review item's own id is in the record.
	OpFlag = "flag"
	// Inbox decisions on a proposal (the line's id). An accept may name the
	// active memory the proposal replaces in ref; a merge names its target.
	OpAccept = "accept"
	OpReject = "reject"
	OpMerge  = "merge"
	// OpExpire is the brain's own: a proposal nobody touched in time.
	OpExpire = "expire"
	// OpHarvest stores a row a model read out of a person's words.
	OpHarvest = "harvest"
	// OpUndo retires a harvested row.
	OpUndo = "undo"
	// ByBrain is the caller of an expire line, and of nothing else.
	ByBrain = "brain"

	// TimeLayout is fixed-width UTC at the microsecond Postgres keeps.
	TimeLayout = "2006-01-02T15:04:05.000000Z"

	domainTag = "ultron-memory-journal/v1"
	maxLine   = 64 << 10
	lockFile  = "LOCK"
)

var (
	fileRE = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])\.jsonl$`)
	idRE   = regexp.MustCompile(`^mem_[0-9A-HJKMNP-TV-Z]{26}$`)
	byRE   = regexp.MustCompile(`^(edge|agent|operator)$`)
	hexRE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	saltRE = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// Line is one mutation. Exactly one of Rec and Purged is set.
type Line struct {
	Seq    int64           `json:"seq"`
	TS     string          `json:"ts"`
	Op     string          `json:"op"`
	ID     string          `json:"id"`
	Ref    string          `json:"ref,omitempty"`  // the memory a supersede replaces
	By     string          `json:"by"`             // caller class; a bearer token attests nothing
	Salt   string          `json:"salt,omitempty"` // dropped with Rec on purge, so the digest cannot be guessed
	Rec    json.RawMessage `json:"rec,omitempty"`
	Purged string          `json:"purged,omitempty"` // the digest of a purged record
	Prev   string          `json:"prev"`
	Sum    string          `json:"sum"`
}

// Time parses TS.
func (l Line) Time() time.Time {
	t, _ := time.Parse(TimeLayout, l.TS)
	return t
}

func (l Line) digest() string {
	if l.Purged != "" {
		return l.Purged
	}
	h := sha256.New()
	h.Write([]byte(l.Salt + "\n"))
	h.Write(l.Rec)
	return hex.EncodeToString(h.Sum(nil))
}

// sum is the chain hash. Every field is validated to hold no newline, so
// the framing is unambiguous.
func (l Line) sum() string {
	s := domainTag + "\n" + strconv.FormatInt(l.Seq, 10) + "\n" + l.TS + "\n" + l.Op + "\n" + l.ID + "\n" +
		l.Ref + "\n" + l.By + "\n" + l.digest() + "\n" + l.Prev + "\n"
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func (l Line) check() error {
	switch l.Op {
	case OpRemember, OpSupersede, OpForget, OpPurge, OpImport, OpPropose, OpFlag, OpAccept, OpReject, OpMerge, OpExpire, OpHarvest, OpUndo:
	default:
		return errors.New("unknown op")
	}
	t, err := time.Parse(TimeLayout, l.TS)
	switch {
	case err != nil || t.Format(TimeLayout) != l.TS:
		return errors.New("bad ts")
	case !idRE.MatchString(l.ID):
		return errors.New("bad id")
	case l.Ref != "" && (!idRE.MatchString(l.Ref) || l.Op != OpSupersede && l.Op != OpAccept && l.Op != OpMerge || l.Ref == l.ID):
		return errors.New("bad ref")
	case (l.Op == OpSupersede || l.Op == OpMerge) && l.Ref == "":
		return errors.New("supersede or merge without a ref")
	case (l.By == ByBrain) != (l.Op == OpExpire), l.By != ByBrain && !byRE.MatchString(l.By):
		return errors.New("bad caller class")
	case (len(l.Rec) > 0) == (l.Purged != ""):
		return errors.New("want exactly one of rec and purged")
	case len(l.Rec) > 0 && !saltRE.MatchString(l.Salt), l.Purged != "" && (l.Salt != "" || !hexRE.MatchString(l.Purged)):
		return errors.New("bad salt or digest")
	case l.Purged != "" && l.Op == OpPurge:
		return errors.New("a purge op is never redacted")
	case l.Sum != l.sum():
		return errors.New("sum mismatch")
	}
	return nil
}

// TailError is a final line cut short: the mark of a crash mid-append or of
// a truncated file. Offset is where the last whole line ends.
type TailError struct {
	File   string
	Offset int64
	Seq    int64 // last good seq
}

func (e *TailError) Error() string {
	return fmt.Sprintf("journal: truncated tail in %s after byte %d (last good seq %d)", e.File, e.Offset, e.Seq)
}

// ChainError is any other break: a bad line, a gap, a sum that does not match.
type ChainError struct {
	File   string
	LineNo int
	Reason string
}

func (e *ChainError) Error() string {
	return fmt.Sprintf("journal: chain broken at %s:%d: %s", e.File, e.LineNo, e.Reason)
}

func files(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if fileRE.MatchString(e.Name()) && e.Type().IsRegular() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// State is what a verified chain leaves behind: its head, every id a purge
// op names, and a mark of each file as it was read.
type State struct {
	Seq    int64
	Sum    string
	Purged map[string]bool
	marks  []mark
}

// mark pins a file to the bytes that were verified. A write, a truncation, a
// rename over it or a utimes call moves at least one field (the last one
// moves ctime, which no call sets back).
type mark struct {
	name               string
	size, mtime, ctime int64
	dev, ino           uint64
}

func markOf(name string, fi os.FileInfo, size int64) mark {
	m := mark{name: name, size: size, mtime: fi.ModTime().UnixNano()}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		m.dev, m.ino, m.ctime = uint64(st.Dev), uint64(st.Ino), ctimeOf(st)
	}
	return m
}

// Scan verifies the whole chain without taking the writer lock and hands each
// line to fn (which may be nil) as it goes, so no caller holds them all. On
// an error the state is that of the good prefix, whose lines fn has seen.
func Scan(dir string, fn func(Line) error) (State, error) {
	st := State{Purged: map[string]bool{}}
	names, err := files(dir)
	if err != nil {
		return st, err
	}
	redacted := map[string]string{} // id -> where
	var torn error
	for i, name := range names {
		m, err := scanFile(dir, name, i == len(names)-1, &st, redacted, fn)
		if _, tail := errors.AsType[*TailError](err); tail {
			torn = err // of the last file; it is alone only if the rest is whole
			break
		}
		if err != nil {
			return st, err
		}
		st.marks = append(st.marks, m)
	}
	for id, where := range redacted {
		if !st.Purged[id] {
			return st, &ChainError{where, 0, "record redacted without a purge op"}
		}
	}
	return st, torn
}

func scanFile(dir, name string, last bool, st *State, redacted map[string]string, fn func(Line) error) (mark, error) {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return mark{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return mark{}, err
	}
	r := bufio.NewReaderSize(f, maxLine)
	var off int64
	for n := 1; ; n++ {
		raw, rerr := readLine(r)
		if rerr == errLong {
			return mark{}, &ChainError{name, n, rerr.Error()}
		}
		if rerr == io.EOF {
			if len(raw) == 0 {
				// The size is what was verified, not what stat said.
				return markOf(name, fi, off), nil
			}
			if last {
				return mark{}, &TailError{File: name, Offset: off, Seq: st.Seq}
			}
			return mark{}, &ChainError{name, n, "partial line before a later file"}
		}
		if rerr != nil {
			return mark{}, rerr
		}
		l, err := parse(raw)
		switch {
		case err != nil:
		case l.Seq != st.Seq+1:
			err = fmt.Errorf("seq %d, want %d", l.Seq, st.Seq+1)
		case l.Prev != st.Sum:
			err = errors.New("prev does not match the line before")
		}
		if err != nil {
			return mark{}, &ChainError{name, n, err.Error()}
		}
		if l.Purged != "" {
			redacted[l.ID] = name + ":" + strconv.Itoa(n)
		}
		if l.Op == OpPurge {
			st.Purged[l.ID] = true
		}
		st.Seq, st.Sum, off = l.Seq, l.Sum, off+int64(len(raw))
		if fn != nil {
			if err := fn(l); err != nil {
				return mark{}, err
			}
		}
	}
}

// Read is Scan for a caller that wants every line in memory. On an error it
// still returns the good prefix.
func Read(dir string) ([]Line, error) {
	var lines []Line
	_, err := Scan(dir, func(l Line) error {
		lines = append(lines, l)
		return nil
	})
	return lines, err
}

var errLong = errors.New("line too long")

// readLine is the next line with its newline, or the rest of the file with
// io.EOF. r is maxLine bytes wide, so a longer line is refused before it is
// read: the bytes are valid only until the next call.
func readLine(r *bufio.Reader) ([]byte, error) {
	raw, err := r.ReadSlice('\n')
	if err == bufio.ErrBufferFull {
		return nil, errLong
	}
	return raw, err
}

func parse(raw []byte) (Line, error) {
	var l Line
	if len(raw) > maxLine {
		return l, errLong
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return l, errors.New("not a journal line")
	}
	if _, err := dec.Token(); err != io.EOF {
		return l, errors.New("trailing data")
	}
	return l, l.check()
}

// setAside copies the bytes behind the last whole line to a file of their own,
// and cuts them off once that file is on disk. The name comes from the bytes:
// a crash in between makes no second copy.
func setAside(dir string, t TailError) (string, error) {
	f, err := os.OpenFile(filepath.Join(dir, t.File), os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.NewSectionReader(f, t.Offset, maxLine+1))
	if err != nil {
		return "", err
	}
	if len(b) == 0 || len(b) > maxLine || bytes.IndexByte(b, '\n') >= 0 {
		return "", fmt.Errorf("journal: what is behind byte %d of %s is not one torn line", t.Offset, t.File)
	}
	sum := sha256.Sum256(b)
	aside := filepath.Join(dir, fmt.Sprintf("torn-%s-%d-%x.part", t.File[:7], t.Offset, sum[:6]))
	if err := replaceFile(aside, b); err != nil {
		return "", err
	}
	return aside, errors.Join(f.Truncate(t.Offset), f.Sync())
}

// Torn lists the files that hold what a crash left of a last line.
func Torn(dir string) ([]string, error) { return filepath.Glob(filepath.Join(dir, "torn-*.part")) }

// PurgedIDs lists every id a purge op names.
func PurgedIDs(lines []Line) map[string]bool {
	out := map[string]bool{}
	for _, l := range lines {
		if l.Op == OpPurge {
			out[l.ID] = true
		}
	}
	return out
}

// Journal is the single writer. Start holds an exclusive lock on <dir>/LOCK
// until Close, so a second process cannot interleave appends. It keeps a
// checkpoint of the chain it verified (head, purged ids, file marks) and
// never the lines.
type Journal struct {
	dir     string
	lock    *os.File
	seq     int64
	sum     string
	last    string          // newest file name
	marks   []mark          // one per file, as verified or as written here
	unknown bool            // a file written here could not be marked: the next Check reads the chain
	purged  map[string]bool // every id a purge op names
	pending map[string]bool // purged here, redaction not yet known complete
	bad     error           // a failed append the file could not be rolled back from
	me      writer
	stop    chan struct{}
	done    chan struct{}
}

// ChangedError: the files verify, but not as the chain this writer holds.
type ChangedError struct{ Held, Found int64 }

func (e *ChangedError) Error() string {
	return fmt.Sprintf("journal changed under the writer (held seq %d, file has %d lines)", e.Held, e.Found)
}

// Start verifies the whole chain and finishes any purge a crash left half
// done. A broken chain is an error: nothing may be appended to it.
func Start(dir string) (*Journal, error) {
	j, _, err := start(dir, nil)
	return j, err
}

// StartPast is Start that first moves the torn line t names out of the
// journal, into the file it returns ("" when the line is no longer there).
// Only the caller knows that nothing has applied that line.
func StartPast(dir string, t TailError) (*Journal, string, error) { return start(dir, &t) }

func start(dir string, torn *TailError) (_ *Journal, aside string, _ error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", err
	}
	lock, err := os.OpenFile(filepath.Join(dir, lockFile), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, "", err
	}
	if err := flock(lock); err != nil {
		lock.Close()
		return nil, "", fmt.Errorf("journal: %s is held by another writer: %w", dir, err)
	}
	me := self()
	if err := claim(dir, me); err != nil {
		lock.Close()
		return nil, "", err
	}
	// A crash mid-replace leaves a full month copy, other ids' plaintext
	// included. Only the claim holder sweeps: a live peer may be mid-replace.
	temps, _ := filepath.Glob(filepath.Join(dir, ".redact-*"))
	for _, t := range temps {
		if err := os.Remove(t); err != nil {
			release(dir, me)
			lock.Close()
			return nil, "", err
		}
	}
	st, err := Scan(dir, nil)
	if t, ok := errors.AsType[*TailError](err); ok && torn != nil && *t == *torn {
		if aside, err = setAside(dir, *t); err == nil {
			st, err = Scan(dir, nil)
		}
	}
	if err != nil {
		release(dir, me)
		lock.Close()
		return nil, aside, err
	}
	j := &Journal{dir: dir, lock: lock, me: me, stop: make(chan struct{}), done: make(chan struct{}),
		seq: st.Seq, sum: st.Sum, marks: st.marks, purged: st.Purged, pending: map[string]bool{}}
	go j.beat()
	if names, _ := files(dir); len(names) > 0 {
		j.last = names[len(names)-1]
	}
	if len(j.purged) > 0 {
		if _, err := j.redact(j.purged); err != nil {
			_ = j.Close()
			return nil, aside, err
		}
	}
	return j, aside, nil
}

// Open is Start for a caller that wants every line in memory as well. On a
// chain error it still returns the good prefix.
func Open(dir string) (*Journal, []Line, error) {
	j, err := Start(dir)
	var chain *ChainError
	var tail *TailError
	if err != nil && !errors.As(err, &chain) && !errors.As(err, &tail) {
		return nil, nil, err
	}
	lines, rerr := Read(dir)
	if err == nil && rerr != nil {
		_ = j.Close()
		j, err = nil, rerr
	}
	return j, lines, err
}

// Check proves the files still hold the chain this writer verified. It
// compares each file's size, times and inode first and reads the chain again
// only when one of them moved, so the common call reads no line.
func (j *Journal) Check() error {
	if j.unmoved() {
		return nil
	}
	return j.rescan()
}

var statFile = os.Stat

func (j *Journal) unmoved() bool {
	names, err := files(j.dir)
	if err != nil || j.unknown || len(names) != len(j.marks) {
		return false
	}
	for i, name := range names {
		fi, err := statFile(filepath.Join(j.dir, name))
		if err != nil || markOf(name, fi, fi.Size()) != j.marks[i] {
			return false
		}
	}
	return true
}

func (j *Journal) rescan() error {
	st, err := Scan(j.dir, nil)
	if err != nil {
		return err
	}
	if st.Seq != j.seq || st.Sum != j.sum {
		return &ChangedError{Held: j.seq, Found: st.Seq}
	}
	j.marks, j.unknown = st.marks, false
	return nil
}

// verified reports whether fi is the file the checkpoint holds under name. A
// name it does not hold is a month this writer is about to start.
func (j *Journal) verified(name string, fi os.FileInfo) bool {
	if i := slices.IndexFunc(j.marks, func(o mark) bool { return o.name == name }); i >= 0 {
		return markOf(name, fi, fi.Size()) == j.marks[i]
	}
	return fi.Size() == 0
}

// remark takes the mark of a file this writer has just written: size bytes,
// all of them its own.
func (j *Journal) remark(name string, fi os.FileInfo, size int64) {
	m := markOf(name, fi, size)
	if i := slices.IndexFunc(j.marks, func(o mark) bool { return o.name == name }); i >= 0 {
		j.marks[i] = m
		return
	}
	j.marks = append(j.marks, m)
}

// Purged lists every id a purge op names. The map is the caller's.
func (j *Journal) Purged() map[string]bool { return maps.Clone(j.purged) }

// Unredacted lists the ids purged through this writer whose records a failed
// Redact may have left in the files.
func (j *Journal) Unredacted() []string { return slices.Sorted(maps.Keys(j.pending)) }

// Close stops the beat, removes WRITER if it is still ours and drops the
// lock. A second Close does nothing.
func (j *Journal) Close() error {
	select {
	case <-j.stop:
		return nil
	default:
	}
	close(j.stop)
	<-j.done
	release(j.dir, j.me)
	return j.lock.Close()
}

// Lost reports whether the journal closed itself on a lost writer claim.
// Every later call fails with ErrLostClaim; a fresh Open claims again.
func (j *Journal) Lost() bool { return errors.Is(j.bad, ErrLostClaim) }

// Held checks the claim before a caller reads the files as its own: a lost
// claim closes the journal (see Lost).
func (j *Journal) Held() error {
	if j.bad != nil {
		return j.bad
	}
	return j.hold()
}

// hold is owned for a caller: a lost claim closes the journal, so it stops
// holding flock and fails fast from then on.
func (j *Journal) hold() error {
	if err := j.owned(); err != nil {
		_ = j.Close()
		j.bad = err
		return err
	}
	return nil
}

// Head is the seq and sum of the last line; (0, "") when empty.
func (j *Journal) Head() (int64, string) { return j.seq, j.sum }

// Append checks the files against the checkpoint, seals l (seq, prev, salt,
// sum) and writes it durably: one write, then fsync. A partial write is rolled back; if that fails too the journal
// refuses further appends.
func (j *Journal) Append(l Line) (Line, error) {
	if j.bad != nil {
		return l, j.bad
	}
	if err := j.hold(); err != nil {
		return l, err
	}
	// Nothing is chained onto files that are no longer the verified ones.
	if err := j.Check(); err != nil {
		return l, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return l, err
	}
	l.Seq, l.Prev, l.Salt, l.Purged = j.seq+1, j.sum, hex.EncodeToString(salt), ""
	l.Sum = l.sum()
	raw, err := json.Marshal(l)
	if err != nil {
		return l, err
	}
	raw = append(raw, '\n')
	// The encoder may re-escape rec: what is written must verify as written.
	if back, err := parse(raw); err != nil {
		return l, fmt.Errorf("journal: line does not verify: %w", err)
	} else if !bytes.Equal(back.Rec, l.Rec) {
		return l, errors.New("journal: rec is not canonical JSON")
	}
	name := l.TS[:7] + ".jsonl"
	if name < j.last {
		name = j.last // a clock that went back never reopens an older month
	}
	path := filepath.Join(j.dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return l, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return l, err
	}
	// O_APPEND would chain this line after bytes nobody verified: the open
	// file must match its whole mark, not only its size. One that moved
	// since Check is read again before anything is written.
	if !j.verified(name, st) {
		if err := j.rescan(); err != nil {
			return l, err
		}
		if st, err = f.Stat(); err != nil {
			return l, err
		}
		if !j.verified(name, st) {
			return l, fmt.Errorf("journal changed under the writer (%s is not the file that was verified)", name)
		}
	}
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if err != nil {
		if terr := f.Truncate(st.Size()); terr != nil {
			j.bad = fmt.Errorf("journal: append failed and could not be rolled back: %w", err)
		}
		return l, err
	}
	if st.Size() == 0 {
		// A month's first line is durable only with its directory entry.
		// Left in the file past a head that did not move, it would be a
		// chain this writer no longer holds: take it back.
		if err := syncFolder(j.dir); err != nil {
			terr := f.Truncate(0)
			if terr == nil {
				terr = f.Sync()
			}
			if terr != nil {
				j.bad = fmt.Errorf("journal: append failed and could not be rolled back: %w", err)
			}
			return l, err
		}
	}
	j.seq, j.sum, j.last = l.Seq, l.Sum, name
	if fi, err := f.Stat(); err == nil {
		j.remark(name, fi, st.Size()+int64(len(raw)))
	} else {
		j.unknown = true
	}
	if l.Op == OpPurge {
		j.purged[l.ID], j.pending[l.ID] = true, true
	}
	return l, nil
}

// Init writes lines as the first journal file in one rename, so a restore is
// all or nothing. It refuses a journal that already has a line.
func (j *Journal) Init(lines []Line) ([]Line, error) {
	if j.bad != nil {
		return nil, j.bad
	}
	if names, err := files(j.dir); err != nil || j.seq != 0 || len(names) != 0 {
		return nil, errors.Join(errors.New("journal: not empty"), err)
	}
	if len(lines) == 0 {
		return nil, nil
	}
	if err := j.hold(); err != nil {
		return nil, err
	}
	var (
		buf  bytes.Buffer
		prev string
	)
	out := make([]Line, len(lines))
	for i, l := range lines {
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			return nil, err
		}
		l.Seq, l.Prev, l.Salt, l.Purged = int64(i)+1, prev, hex.EncodeToString(salt), ""
		l.Sum = l.sum()
		raw, err := json.Marshal(l)
		if err != nil {
			return nil, err
		}
		raw = append(raw, '\n')
		if back, err := parse(raw); err != nil || !bytes.Equal(back.Rec, l.Rec) {
			return nil, errors.Join(errors.New("journal: line does not verify as written"), err)
		}
		buf.Write(raw)
		out[i], prev = l, l.Sum
	}
	name := lines[0].TS[:7] + ".jsonl"
	if err := replace(filepath.Join(j.dir, name), buf.Bytes()); err != nil {
		return nil, err
	}
	j.seq, j.sum, j.last, j.marks = int64(len(out)), prev, name, nil
	if fi, err := statFile(filepath.Join(j.dir, name)); err == nil {
		j.remark(name, fi, int64(buf.Len()))
	} else {
		j.unknown = true
	}
	for _, l := range out {
		if l.Op == OpPurge {
			j.purged[l.ID], j.pending[l.ID] = true, true
		}
	}
	return out, nil
}

var (
	replaceFile = replace
	syncFolder  = syncDir
)

// Redact replaces every record of id with its digest, file by file through a
// rename, each after a fresh claim check and a check of the files against
// the checkpoint; it then verifies the chain again. Sums do not change, so it
// is idempotent and safe to repeat after a crash. The purge op line itself
// stays. It returns the files rewritten.
func (j *Journal) Redact(id string) ([]string, error) {
	return j.redact(map[string]bool{id: true})
}

func (j *Journal) redact(ids map[string]bool) ([]string, error) {
	if j.bad != nil {
		return nil, j.bad
	}
	if err := j.hold(); err != nil {
		return nil, err
	}
	// A digest with no purge op behind it is a broken chain.
	for id := range ids {
		if !j.purged[id] {
			return nil, fmt.Errorf("journal: no purge op names %s", id)
		}
	}
	// rewrite checks each line on its own, never the chain: only files that
	// are still the verified ones are read, and replaced.
	if err := j.Check(); err != nil {
		return nil, err
	}
	names, err := files(j.dir)
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, name := range names {
		path := filepath.Join(j.dir, name)
		// A first pass that keeps nothing: most files hold no such record.
		if dirty, err := rewrite(path, name, ids, nil); err != nil || !dirty {
			if err != nil {
				return changed, err
			}
			continue
		}
		var out bytes.Buffer
		if _, err := rewrite(path, name, ids, &out); err != nil {
			return changed, err
		}
		// A writer frozen past the window may have lost WRITER mid-loop.
		if err := j.hold(); err != nil {
			return changed, err
		}
		if err := j.Check(); err != nil {
			return changed, err
		}
		if err := replaceFile(path, out.Bytes()); err != nil {
			return changed, err
		}
		// A stat now would mark whatever is there since the rename: the
		// file is unknown until the chain is read again.
		j.unknown = true
		changed = append(changed, name)
	}
	if len(changed) > 0 {
		if err := j.rescan(); err != nil {
			return changed, err
		}
	}
	for id := range ids {
		delete(j.pending, id)
	}
	return changed, nil
}

// rewrite streams one file and reports whether a record of ids is still in
// it. With out set it writes the file as it reads after the redaction.
func rewrite(path, name string, ids map[string]bool, out *bytes.Buffer) (dirty bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, maxLine)
	for {
		raw, rerr := readLine(r)
		if rerr == errLong {
			return dirty, fmt.Errorf("journal: %s: %w", name, rerr)
		}
		if rerr != nil && rerr != io.EOF {
			return dirty, rerr
		}
		if len(raw) > 0 {
			l, err := parse(raw)
			if err != nil {
				return dirty, fmt.Errorf("journal: %s: %w", name, err)
			}
			if ids[l.ID] && l.Op != OpPurge && l.Purged == "" {
				dirty = true
				l.Purged, l.Rec, l.Salt = l.digest(), nil, ""
				if raw, err = json.Marshal(l); err != nil {
					return dirty, err
				}
				raw = append(raw, '\n')
			}
			if out != nil {
				out.Write(raw)
			}
		}
		if rerr == io.EOF {
			return dirty, nil
		}
	}
}

func replace(path string, data []byte) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".redact-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name())
		}
	}()
	if err = f.Chmod(0o600); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
