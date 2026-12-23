package governor

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/DanielSilva33/ultron/internal/ident"
)

// Budget bounds the whole check. The hook's p95 budget is 15 ms; this is
// the worst case, for a disk that does not answer.
const Budget = 100 * time.Millisecond

// Outcome is a decision and, when a fact it needs was missing, which.
type Outcome struct {
	Decision
	Fail string
}

// Check reads the halt switch and the state, and decides. It fails open on
// everything: a state that cannot be used, a panic, a slow disk. The halt
// switch is read first and needs none of them. An event of another tool reads nothing.
func Check(home string, ev Event, rules Rules, now time.Time) Outcome {
	return check(Load, Budget, home, ev, rules, now)
}

func Governed(tool string) bool { return tool == "Agent" || tool == "Task" || tool == "SendMessage" }

func check(load func(string, time.Time) (*State, string), budget time.Duration, home string, ev Event, rules Rules, now time.Time) Outcome {
	if !Governed(ev.Tool) {
		return Outcome{}
	}
	done, halts := make(chan Outcome, 1), make(chan *Halt, 1)
	// A check that broke or ran late still holds a halt it has read.
	broken := func(fail string) Outcome {
		o := Outcome{Fail: fail}
		select {
		case halt := <-halts:
			o.Decision = Decide(ev, &State{Halt: halt}, onlyHalt(rules), now)
		default:
		}
		return o
	}
	go func() {
		defer func() {
			if recover() != nil {
				done <- Outcome{Fail: FailPanic}
			}
		}()
		rules := rules // its own: after a timeout broken reads the caller's
		halt := ReadHalt(home)
		halts <- halt
		st, fail := load(StatePath(home), now)
		if fail != "" {
			st = &State{}
			rules = onlyHalt(rules)
		}
		st.Halt = halt
		var l *ledger
		if fail == "" {
			var err error
			if l, err = openLedger(LedgerPath(home)); err == nil {
				defer l.close()
				st.Recent, _, err = l.recent(now)
			}
			if err != nil {
				fail = FailLedger
			}
		}
		o := Outcome{Decision: Decide(ev, st, rules, now), Fail: fail}
		if l != nil && o.Spawn && o.Deny() == nil && l.add(Started{TS: now.UTC(), To: ev.To}) != nil {
			o.Fail = FailLedger
		}
		if o.Fail == "" && o.Unknown {
			o.Fail = FailUnknownAgent
		}
		if o.Fail == "" && o.NoMeter {
			o.Fail = FailNoMeter
		}
		done <- o
	}()
	select {
	case o := <-done:
		if o.Fail == FailPanic {
			return broken(FailPanic)
		}
		return o
	case <-time.After(budget):
		return broken(FailTimeout)
	}
}

// onlyHalt is what holds without a state.
func onlyHalt(r Rules) Rules {
	m := map[Rule]Mode{}
	for _, rule := range AllRules {
		m[rule] = ModeOff
	}
	m[RuleHalt] = r.Mode(RuleHalt)
	r.Modes = m
	return r
}

// Entry is one line of the governor's log: a rule that fired (Mode says
// whether it refused), a check that failed open, or both. It holds ids and
// enums, never a description.
type Entry struct {
	TS   time.Time `json:"ts"`
	Tool string    `json:"tool"`
	Rule Rule      `json:"rule,omitempty"`
	Mode Mode      `json:"mode,omitempty"`
	Fail string    `json:"fail,omitempty"`
	Item string    `json:"item,omitempty"`
}

func LogPath(home string) string { return filepath.Join(home, "state", "governor.log") }

// maxLogBytes is when the log moves to ".1", replacing the one before.
const maxLogBytes = 1 << 20

// Record appends what the check found: one line per finding, the first of
// them with the fail-open if there was one, or a line for that alone. An
// allow with nothing to say writes nothing.
func Record(path string, now time.Time, ev Event, o Outcome) error {
	var es []Entry
	e := Entry{TS: now.UTC(), Tool: ev.Tool}
	e.Item, _ = ident.AgentItem(ev.Description)
	e.Fail = o.Fail
	for _, f := range o.Findings {
		e.Rule, e.Mode = f.Rule, f.Mode
		es = append(es, e)
		e.Fail = ""
	}
	if e.Fail != "" {
		es = append(es, e)
	}
	if len(es) == 0 {
		return nil
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	for _, e := range es {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	if fi, err := os.Stat(path); err == nil && fi.Size() > maxLogBytes {
		_ = os.Rename(path, path+".1")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b.Bytes())
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// ReadLog returns the entries at or after since, oldest first, from the
// log and the one before it. A line that does not parse is skipped.
func ReadLog(path string, since time.Time) []Entry {
	var out []Entry
	for _, p := range []string{path + ".1", path} {
		b, err := os.ReadFile(p) // Record rotates it at maxLogBytes
		if err != nil {
			continue
		}
		for line := range bytes.Lines(b) {
			var e Entry
			if json.Unmarshal(line, &e) == nil && !e.TS.IsZero() && !e.TS.Before(since) {
				out = append(out, e)
			}
		}
	}
	return out
}
