package lane

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// Entry is one line of a project's journal: a claim, a start, its exit, a
// gate, or a reset of the breaker after the operator's unblock. Append-only; the brain never sees it.
type Entry struct {
	At      time.Time         `json:"at"`
	Kind    string            `json:"kind"`
	Item    string            `json:"item,omitempty"`
	Role    string            `json:"role,omitempty"`
	Round   int               `json:"round,omitempty"`
	Session string            `json:"session,omitempty"`
	PID     int               `json:"pid,omitempty"`  // leader of the session's process group
	Born    string            `json:"born,omitempty"` // its start time: with PID, the process's identity
	Base    string            `json:"base,omitempty"`
	Head    string            `json:"head,omitempty"`
	From    string            `json:"from,omitempty"`  // a gate's: the session's own commit that Head was written from
	Names   map[string]string `json:"names,omitempty"` // Taken.Names
	Exit    dlane.Exit        `json:"exit,omitempty"`
	Why     string            `json:"why,omitempty"`
	Events  int               `json:"events,omitempty"`
	Turns   int               `json:"turns,omitempty"`
	Tokens  int64             `json:"tokens,omitempty"`
	Cost    float64           `json:"cost_usd,omitempty"`
	Denials int               `json:"denials,omitempty"`
	Unsure  bool              `json:"unsure,omitempty"` // killed with no answer to its request: what it used is not known
	Meter   *dlane.Meter      `json:"meter,omitempty"`

	Posted   bool      `json:"posted,omitempty"` // a gate's verdict reached the brain, which renews the claim for it
	By       string    `json:"by,omitempty"`     // the reviewer, as its verdict names it; of a gate: who sent the head before this one back, the lane itself apart
	Findings []Finding `json:"findings,omitempty"`
	Asked    []string  `json:"asked,omitempty"` // of a question: the ids of the texts it may be filed under

	Seq     int64  `json:"seq,omitempty"`  // of a session's start and exit: the last line of the item's journal it was told of
	Kept    int    `json:"kept,omitempty"` // of a link check
	Dropped []Drop `json:"dropped,omitempty"`

	Tip  string      `json:"tip,omitempty"` // of a send that is looked at: main of the address after it; of a look by hand: the newest send that Head holds
	Live *dlane.Live `json:"live,omitempty"`
}

const (
	EntryStart = "start"
	EntryExit  = "exit"
	EntryReset = "reset"
	EntryClaim = "claim" // written before the brain is asked: Session is the holder
	EntryGate  = "gate"  // Exit is gate_red, or empty for green

	EntryNotRun     = "not_run"     // a gate that said nothing about Head
	EntryNotStarted = "not_started" // a start that failed before its session
	EntryLand       = "land"        // Exit is changes or conflict, or empty for landed
	EntryExecutor   = "executor"    // PID and Born are the executor's own
	EntryResume     = "resume"      // the operator's: the lane's own stops count anew
	EntryClone      = "clone"       // Base is the commit of main the item's clone was cut from
	EntryClaimed    = "claimed"     // the brain took the claim of Head's landing: main may hold it from here
	EntryEnded      = "ended"       // what was said of the item ended a hand-in, an approval or a landing: Why. No attempt
	EntryAsk        = "ask"         // a question to the operator: written before the brain is asked, but for a landing's
)

type Journal struct{ Path string }

// Append writes one line and syncs it: a start is on disk before the
// session's first event is read.
func (j Journal) Append(e Entry) error {
	b, err := json.Marshal(e)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(j.Path, os.O_RDWR|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if err = dropTorn(f); err != nil {
		return errors.Join(err, f.Close())
	}
	if _, err = f.Write(append(b, '\n')); err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// dropTorn cuts a last line a crash left without its end, which Read skips
// too: the next line would join it and break the journal. The lock, gone
// with f, keeps a line another process is writing.
func dropTorn(f *os.File) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	size, b := fi.Size(), []byte{0}
	for ; size > 0; size-- {
		if _, err := f.ReadAt(b, size-1); err != nil {
			return err
		}
		if b[0] == '\n' {
			break
		}
	}
	if size == fi.Size() {
		return nil
	}
	return f.Truncate(size)
}

// Read returns every whole line. A last line cut by a crash is dropped; a
// broken line before it is an error, because counts would be wrong.
func (j Journal) Read() ([]Entry, error) {
	f, err := os.OpenFile(j.Path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer f.Close()
	var es []Entry
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return es, nil // no newline: never fully written
		}
		var e Entry
		if err := json.Unmarshal(bytes.TrimSpace(line), &e); err != nil {
			return nil, errors.New(j.Path + ": line " + strconv.Itoa(len(es)+1) + ": " + err.Error())
		}
		es = append(es, e)
	}
}

// Tally is the journal as lane.Next wants it.
type Tally struct {
	Open        *Entry // a start with no exit
	Interrupted int    // in the last hour
	Cut         int    // newest exits in a row that were interrupted, whenever
	CutWhy      string
	DeadCrashes int       // newest exits in a row that crashed before any event, or were refused
	Limited     time.Time // the newest exit by the plan's limit
	NoLogin     string    // the newest exit's reason, when the API refused the login
	Unavailable time.Time // the newest exit by a failure of the API
	Outages     int       // newest exits in a row by one
	Executor    *Entry
	PaidFails   int            // newest exits in a row by the plan or the API, of sessions that had worked
	limits      []*dlane.Meter // of the newest exits in a row by the plan's limit, nil for none given
	starts      []time.Time
	Meter       dlane.Meter
	Items       map[string]ItemTally
	Claims      map[string]bool // holders this lane minted
	Green       map[string]bool // commits its gate or a landing found green
}

type ItemTally struct {
	Attempts int
	Tokens   int64
	Last     dlane.Exit
	LastWhy  string
	Planned  string    // the planner's session whose cards wait to be filed
	Pending  bool      // done, and its head has no gate result
	At       time.Time // of its newest exit, gate or reset

	Judged      Judged    // the newest verdict of a reviewer of ours
	Findings    []Finding // for the next writer, until a head is green again
	Refused     string    // the newest head a gate or a review sent back
	Conflict    Conflict  // the newest head main moved away from, until a head is green again
	Conflicts   int       // such heads since the operator's last unblock
	Ended       int       // rounds since then that what was said of it ended
	EndedWhy    string
	Passed      Passed           // the newest head a reviewer approved and main then moved away from
	told        int64            // the Seq of the newest writer that finished: what the operator said after that, its work does not answer
	heard       map[string]int64 // told, of the writer that made each green head
	claimed     string           // the head whose landing the brain let main move for, until that landing ends
	NotRuns     int              // gates in a row that did not run on notRunAt
	NotRunWhy   string
	notRunAt    string
	ReviewFails int // reviewers in a row that gave no verdict
	NotStarts   int // starts in a row that failed before their session
	NotStartWhy string
	Landed      bool
	Gated       time.Time         // the newest verdict of a gate the brain has
	Asked       time.Time         // of a question to the operator that nothing followed yet
	questions   []asking          // those the board may have as unsaid, oldest first
	names       map[string]string // of every head it had: the lane's commits as its clone knows them
	base        string            // the commit of main its clone was cut from, "" when an older executor made it
	asked       map[string]bool   // every text the lane asked, by textID: no reset forgets one
	Sources     sourcesTally
}

// Judged is a verdict as the journal has it, on the board or not.
type Judged struct {
	SHA, Verdict, By string
	Seq              int64 // Entry.Seq of the reviewer that gave it
}

// Conflict is a head that no longer goes with main, and why.
type Conflict struct{ SHA, Why string }

// Passed is an approved head, and the last line of the item's journal its
// reviewer knew of: 0 from an older executor, which did not say.
type Passed struct {
	SHA string
	Seq int64
}

// approved is the head the next review may start from, "" for a review of the
// whole. An approval holds only while nothing in the item's journal said
// against it after.
func (it ItemTally) approved(evs []api.ItemEvent) string {
	p := it.Passed
	if p.Seq == 0 || slices.ContainsFunc(evs, func(ev api.ItemEvent) bool {
		op := domain.ItemOp(ev.Op)
		d, _ := ev.Data.(map[string]any)
		return ev.Seq > p.Seq && (op == domain.OpSet || d["refused_sha"] != nil || op == domain.OpUnblock && ev.By == string(domain.PrincipalOperator))
	}) {
		return ""
	}
	return p.SHA
}

// late: something was said after the brain took a claim of ours, so main may
// hold that head, and the landing is seen through.
func (it ItemTally) late(h api.GateHead) bool {
	return it.claimed != "" && h.ApprovedSHA == "" && h.Late != ""
}

// unheard: the operator refused a head after the writer of this one was briefed, so it
// goes to a writer with his words before anyone judges it, whatever other
// writers did since. A head no line of ours names was made by nobody who heard
// him. Which head may be approved is the brain's to say, never this.
func (it ItemTally) unheard(h api.GateHead) bool {
	seq, ours := it.heard[h.SHA]
	if !ours && it.Pending { // its green gate may have lost its line: the hand-in is judged by deaf
		return false
	}
	return h.Refused != nil && h.Refused.Line > seq
}

// deaf is unheard, of the work the newest writer handed in and no gate named yet.
func (it ItemTally) deaf(h api.GateHead) bool {
	return h.Refused != nil && h.Refused.Line > it.told
}

// lastSeq is the newest line of an item's journal.
func lastSeq(evs []api.ItemEvent) (seq int64) {
	for _, ev := range evs {
		seq = max(seq, ev.Seq)
	}
	return seq
}

// reset gives an item its attempts back. What was found about its head stays.
func (it *ItemTally) reset(at time.Time) {
	it.Attempts, it.Tokens, it.Last, it.LastWhy, it.NotRuns, it.NotStarts, it.ReviewFails, it.At = 0, 0, "", "", 0, 0, 0, at
	it.Conflicts, it.Ended = 0, 0
	it.Sources.Fails, it.Sources.Why = 0, ""
	it.Sources.online()
	if n := len(it.questions); n > 0 {
		it.questions[n-1].answered = true
	}
}

func (it *ItemTally) fail(e Entry) {
	it.Attempts++
	it.Refused = or(e.Head, it.Refused)
	it.Last, it.LastWhy = e.Exit, e.Why
}

// conflict is no failure: main moved. The same head handed in again is one.
func (it *ItemTally) conflict(e Entry) {
	it.Conflicts++
	it.Conflict = Conflict{SHA: e.Head, Why: e.Why}
	it.Refused, it.Last, it.LastWhy = e.Head, e.Exit, e.Why
	if it.Judged.SHA == e.Head && it.Judged.Verdict == dlane.VerdictApprove {
		it.Passed = Passed{SHA: e.Head, Seq: it.Judged.Seq}
	}
}

func Fold(es []Entry, now time.Time) Tally {
	t := Tally{Items: map[string]ItemTally{}, Claims: map[string]bool{}, Green: map[string]bool{}}
	for i, e := range es {
		it := t.Items[e.Item]
		if e.Posted {
			it.Gated = e.At
		}
		it.Asked = time.Time{}
		switch e.Kind {
		case EntryStart:
			t.Open = &es[i]
			t.starts = append(t.starts, e.At)
			it.NotStarts = 0
		case EntryNotStarted:
			it.NotStarts++
			it.NotStartWhy, it.At = e.Why, e.At
		case EntryLinks:
			if e.Exit != dlane.ExitUnavailable {
				it.NotStarts = 0
			}
		case EntryReset:
			it.reset(e.At)
		case EntryResume:
			t.Interrupted, t.Cut, t.DeadCrashes, t.PaidFails, t.Outages, t.NoLogin, t.limits, t.starts = 0, 0, 0, 0, 0, "", nil, nil
		case EntryExecutor:
			t.Executor = &es[i]
		case EntryNotRun:
			if e.Head != "" && it.notRunAt != "" && it.notRunAt != e.Head { // one with no commit is of the same
				it.NotRuns = 0
			}
			it.notRunAt = or(e.Head, it.notRunAt)
			it.NotRuns++
			it.NotRunWhy, it.At = e.Why, e.At
		case EntryClaimed:
			it.claimed = e.Head
		case EntryEnded: // the head is judged anew, and whole
			it.claimed, it.Pending, it.Judged, it.Passed = "", false, Judged{}, Passed{}
			it.Ended, it.EndedWhy = it.Ended+1, e.Why
		case EntryLand:
			it.NotRuns, it.At, it.claimed = 0, e.At, ""
			if it.Landed = e.Exit == ""; it.Landed {
				t.Green[e.Head] = true
			} else if e.Exit.Counts() {
				it.fail(e)
			} else if e.Exit == dlane.ExitConflict {
				it.conflict(e)
			}
		case EntryAsk:
			it.Asked = e.At
			it.notes(e)
			if it.asked == nil {
				it.asked = map[string]bool{}
			}
			for _, id := range e.Asked {
				it.asked[id] = true
			}
		case EntryClone:
			it.base = e.Base
		case EntryClaim:
			t.Claims[e.Session] = true
		case EntryGate:
			it.Pending, it.At, it.NotRuns = false, e.At, 0
			if it.names == nil {
				it.names = map[string]string{}
			}
			maps.Copy(it.names, e.Names)
			if e.By != "" { // it may be of what that approval let through, as a finding of ours
				it.Passed = Passed{}
			}
			if e.Exit.Counts() {
				it.fail(e)
			} else {
				it.Findings, it.Conflict = nil, Conflict{}
				t.Green[e.Head] = true
				if it.heard == nil {
					it.heard = map[string]int64{}
				}
				it.heard[e.Head] = it.told // not of a red one: the same commit handed in again answers the operator no better
			}
		case EntryExit:
			if t.Open != nil && t.Open.Session == e.Session {
				t.Open = nil
				if (e.Exit.APIs() || e.Exit == dlane.ExitRefused) && e.Tokens == 0 && !e.Unsure && len(t.starts) > 0 { // it used nothing, so no reading is owed; a resume meanwhile took the start
					t.starts = t.starts[:len(t.starts)-1]
				}
			}
			it.Tokens += e.Tokens
			it.At = e.At
			if e.Role == dlane.RoleReviewer {
				it.reviewed(e)
			} else if e.Role != dlane.RoleResearch { // that one is no writer's round
				if (e.Role == dlane.RoleWriter || e.Role == dlane.RolePlanner) && e.Exit.Counts() {
					it.Attempts++
				}
				it.Last, it.LastWhy = e.Exit, e.Why
				if e.Role == dlane.RolePlanner && e.Exit == dlane.ExitDone {
					it.Pending, it.Planned = true, e.Session
				} else if it.Pending = e.Role == dlane.RoleWriter && e.Exit == dlane.ExitDone; it.Pending {
					it.told = e.Seq // one cut short, or one with a question, has not done what the operator said
				}
			}
			if e.Exit == dlane.ExitLimit {
				t.Limited = e.At
			}
			if t.limits = append(t.limits, e.Meter); e.Exit != dlane.ExitLimit {
				t.limits = nil
			}
			if !e.Exit.APIs() {
				t.PaidFails = 0
			} else if e.Turns > 0 { // one with no turn cost nothing and says nothing
				t.PaidFails++
			}
			if t.NoLogin = ""; e.Exit == dlane.ExitNoLogin {
				t.NoLogin = or(e.Why, "no reason given")
			}
			if e.Exit == dlane.ExitUnavailable {
				t.Unavailable = e.At
				t.Outages++
			} else {
				t.Outages = 0
			}
			if e.Exit != dlane.ExitInterrupted {
				t.Cut = 0
			} else if t.Cut, t.CutWhy = t.Cut+1, e.Why; now.Sub(e.At) < time.Hour {
				t.Interrupted++
			}
			if e.Exit == dlane.ExitCrash && e.Events == 0 || e.Exit == dlane.ExitRefused {
				t.DeadCrashes++
			} else {
				t.DeadCrashes = 0
			}
			if e.Meter != nil && e.Meter.At.After(t.Meter.At) {
				t.Meter = *e.Meter
			}
		}
		if e.Item != "" {
			it.Sources.fold(e)
			t.Items[e.Item] = it
		}
	}
	return t
}

// Blind counts the starts since the newest reading, however long ago, but for
// those the API or the executor turned away.
func (t Tally) Blind(read time.Time) (n int) {
	for _, at := range t.starts {
		if at.After(read) {
			n++
		}
	}
	return n
}

// LastStart is the newest start that counts for Blind.
func (t Tally) LastStart() (at time.Time) {
	if n := len(t.starts); n > 0 {
		at = t.starts[n-1]
	}
	return at
}

// BlindLimits counts the newest exits in a row by the plan's limit that no
// reading explains: nothing says when the plan opens again.
func (t Tally) BlindLimits(hold5h, hold7d float64) (n int) {
	for i := len(t.limits) - 1; i >= 0 && (t.limits[i] == nil || !t.limits[i].Holds(hold5h, hold7d)); i-- {
		n++
	}
	return n
}

// reviewed folds a reviewer's exit. Only a verdict says something about the
// head; changes cost the writer an attempt.
func (it *ItemTally) reviewed(e Entry) {
	judged := func(verdict string) {
		it.Judged, it.ReviewFails = Judged{SHA: e.Head, Verdict: verdict, By: e.By, Seq: e.Seq}, 0
	}
	switch e.Exit {
	case dlane.ExitDone:
		judged(dlane.VerdictApprove)
	case dlane.ExitChanges:
		judged(dlane.VerdictChanges)
		it.Findings, it.Passed = e.Findings, Passed{} // it may be of what that approval let through
		it.fail(e)
	case dlane.ExitCrash, dlane.ExitTimeout:
		it.ReviewFails++
	}
}

var ps = "/bin/ps"

// Born is the start time of pid as ps prints it, "" when no process has it.
// With the pid it names one process: a reused pid has another start time.
func Born(pid int) string {
	cmd := exec.Command(ps, "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = []string{"LC_ALL=C", "TZ=UTC"} // two terminals must read the same
	b, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// groupLives says whether any process is left in the group pid led.
func groupLives(pid int) bool { return syscall.Kill(-pid, 0) != syscall.ESRCH }

// KillGroup ends the process group that (pid, born) led: SIGTERM, then
// SIGKILL after grace. A pid is not reused while its group lives, so a
// leader with another start time means the group is gone, and a dead leader
// with a live group is still ours.
func KillGroup(pid int, born string, grace time.Duration) (killed bool) {
	if pid <= 1 || born == "" {
		return false
	}
	if now := Born(pid); now != "" && now != born || !groupLives(pid) {
		return false
	}
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	for end := time.Now().Add(grace); time.Now().Before(end) && groupLives(pid); {
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(-pid, syscall.SIGKILL)
	return true
}

// Recover closes the start a dead executor left open: its group is killed
// and one interrupted exit is written, which costs the item no attempt. What
// the session used and read of the plan is in the stream it left.
func (j Journal) Recover(now time.Time, grace time.Duration) (*Entry, error) {
	es, err := j.Read()
	if err != nil {
		return nil, err
	}
	open := Fold(es, now).Open
	if open == nil {
		return nil, nil
	}
	why := "the executor died; nothing of the session was left"
	if KillGroup(open.PID, open.Born, grace) {
		why = "the executor died; the session's process group was killed"
	}
	e := Entry{At: now, Kind: EntryExit, Item: open.Item, Role: open.Role, Round: open.Round,
		Session: open.Session, Exit: dlane.ExitInterrupted, Why: why}
	o := streamed(logPath(filepath.Dir(j.Path), open.Item, open.Session)+".jsonl", open.At)
	if e.Events, e.Turns, e.Tokens, e.Cost = o.Events, o.Turns, o.Tokens, o.Cost; !o.Meter.At.IsZero() {
		e.Meter = &o.Meter
	}
	return open, j.Append(e)
}

// logPath is where a session's files are, without their extension.
func logPath(dir, item, session string) string {
	return filepath.Join(dir, "log", item+"-"+session)
}

// streamed is what the stream of a session that began at says of its use. A
// reading in it has no time of its own: it is taken for the oldest it can be.
func streamed(path string, at time.Time) (o Outcome) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return o
	}
	defer f.Close()
	seen, total := map[string]int64{}, int64(-1)
	for br := bufio.NewReaderSize(f, 1<<16); err == nil; {
		var line []byte
		line, err = br.ReadBytes('\n')
		var ev event
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		o.Events++
		switch {
		case ev.Type == "assistant" && ev.Error == "" && ev.Message.ID != "":
			seen[ev.Message.ID] = max(seen[ev.Message.ID], tokens(ev.Message.Usage))
		case ev.Type == "rate_limit_event":
			if m, read, _ := ev.meter(); read {
				o.Meter, o.Meter.At = m, at
			}
		case ev.Type == "result":
			total, o.Cost = tokens(ev.Usage), ev.Cost
		}
	}
	o.Turns = len(seen)
	if o.Tokens = total; total < 0 {
		o.Tokens = 0
		for _, n := range seen {
			o.Tokens += n
		}
	}
	return o
}
