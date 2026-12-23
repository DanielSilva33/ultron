package lane

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// EntryStopped is the lane's own stop, By its code. The stop file alone does
// not tell it from the operator's.
const EntryStopped = "stopped"

// staleError ends a loop between two steps, for launchd to start the next one.
type staleError string

func (e staleError) Error() string { return "the executor ends to start again: " + string(e) }

// stale is asked before each step, never inside one. By hand (once) nothing
// would start the executor again.
func (r Runner) stale(once bool) error {
	if r.Stale == nil || once {
		return nil
	}
	if why := r.Stale(); why != "" {
		return staleError(why)
	}
	return nil
}

func (r Runner) stopItself(a dlane.Action) error {
	if err := r.journal().Append(Entry{At: r.Now(), Kind: EntryStopped, By: a.Stops, Why: a.Why}); err != nil {
		return err
	}
	return WriteStop(r.Dir, a.Why)
}

// OwnStop is the code and the reason of a stop the lane gave itself, "" when
// it is not stopped or the operator stopped it.
func OwnStop(dir string) (code, why string, err error) {
	why, err = Stopped(dir)
	if err != nil || why == "" {
		return "", "", err
	}
	es, err := journalOf(dir).Read()
	for _, e := range slices.Backward(es) {
		if e.Kind == EntryResume {
			break
		}
		if e.Kind == EntryStopped {
			if oneLine(oneLine(e.Why, 200), 200) == why { // cut as it is written, then as it is read
				return e.By, why, err
			}
			break
		}
	}
	return "", "", err
}

// pauses are the items whose last step failed, held as long as the executor
// that saw it would have: a new one must not burn their tries.
func pauses(es []Entry, now time.Time) map[string]wait {
	last := map[string]Entry{}
	for _, e := range es {
		switch e.Kind {
		case EntryNotStarted, EntryNotRun:
			last[e.Item] = e
		case EntryStart, EntryGate, EntryLand, EntryReset, EntryAsk, EntryLinks: // with no network too: a day bounds those, no count
			delete(last, e.Item)
		}
	}
	t, held := Fold(es, now), map[string]wait{}
	for id, e := range last {
		n := t.Items[id].NotRuns
		if e.Kind == EntryNotStarted {
			n = t.Items[id].NotStarts
		}
		held[id] = failedWait(e.At, n, e.Why)
	}
	return held
}

func failedWait(at time.Time, n int, why string) wait {
	return wait{until: at.Add(dlane.Backoff(n)), why: "its last step failed, it is tried again: " + clip(why), long: n > outagesAwake}
}

// How long a pause may last for the Mac to be kept awake through it: awakeFor
// is over every pause the lane sets itself, powerFor a whole 5h window, and
// that one only on power. For the week's window, a question or nothing to do
// it may sleep.
const (
	awakeFor = 65 * time.Minute
	powerFor = 5*time.Hour + 5*time.Minute

	// outagesAwake is how many failures in a row may be a short trouble. Most
	// steps end in a question by then; an outage of the API and links with no
	// network are tried on, and a battery has an end.
	outagesAwake = dlane.MaxNotStarts

	awakeSoon    = "soon"
	awakeOnPower = "on power"
)

func keepsAwake(now, until time.Time) string {
	switch left := until.Sub(now); {
	case left <= 0:
		return ""
	case left <= awakeFor:
		return awakeSoon
	case left <= powerFor:
		return awakeOnPower
	}
	return ""
}

// pause is what the loop knows of its own waiting.
type pause struct {
	until time.Time // the newest decision's
	long  bool      // that one may come again and again
	halt  bool
	how   string
	sleep func()
}

// restHow is what keeps the Mac awake until the next look, "" for nothing.
func (r Runner) restHow() string {
	if r.pause.halt || exists(stopPath(r.Dir)) {
		return ""
	}
	now := r.Now()
	var ends, long []time.Time
	for _, w := range append(slices.Collect(maps.Values(r.waits)), wait{until: r.pause.until, long: r.pause.long}) {
		if w.long {
			long = append(long, w.until)
		} else {
			ends = append(ends, w.until)
		}
	}
	if r.Publish != nil {
		ends = append(ends, r.Publish.next())
	}
	how := keepsAwake(now, soonest(now, ends))
	if how == "" && keepsAwake(now, soonest(now, long)) != "" {
		how = awakeOnPower
	}
	return how
}

// soonest is the first of ends after now, zero for none.
func soonest(now time.Time, ends []time.Time) (first time.Time) {
	for _, at := range ends {
		if at.After(now) && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	return first
}

// rest keeps the Mac awake until the next look when the pause ends soon.
func (r Runner) rest() {
	how := r.restHow()
	if how == r.pause.how {
		return
	}
	r.wake()
	switch r.pause.how = how; how {
	case awakeSoon:
		r.pause.sleep = r.awake(r.Awake)
	case awakeOnPower:
		r.pause.sleep = r.awake(r.OnPower)
	}
}

// wake ends what rest began.
func (r Runner) wake() {
	if r.pause.sleep != nil {
		r.pause.sleep()
	}
	r.pause.how, r.pause.sleep = "", nil
}

// next is when what is owed is tried again by itself, zero for never.
func (p Publisher) next() time.Time {
	es, err := journalOf(p.Dir).Read()
	held := p.LiveErr != nil || p.Live != nil && foldLive(es).Holds()
	if d := foldDebt(es); err == nil && d.waits() && !held {
		return d.Next
	}
	return time.Time{}
}

func (d Debt) waits() bool { return d.Head != "" && !d.Refused && d.Fails < sendMost }

// Living says whether an executor of the project's folder dir runs now.
func Living(dir string) (bool, error) {
	es, err := journalOf(dir).Read()
	if err != nil {
		return false, err
	}
	x := Fold(es, time.Now()).Executor
	return x != nil && x.Born != "" && Born(x.PID) == x.Born, nil
}

// Loop's own words when it ends for a new one.
func (r Runner) ends(err error) bool {
	why := staleError("")
	if errors.As(err, &why) {
		r.say("%s: %s", r.Project, fmt.Sprint(why))
		return true
	}
	return false
}

// Work is the first thing an executor of the project's folder dir would do
// with the board's items, "" for nothing: an item ready under the operator's live ok,
// one the lane has in hand, or a send that is owed. live is whether the
// project has a live block.
func Work(dir string, items []api.Item, live bool, now time.Time) (string, error) {
	es, err := journalOf(dir).Read()
	if err != nil {
		return "", err
	}
	t := Fold(es, now)
	for _, it := range items {
		if it.LaneUntil == nil || !now.Before(*it.LaneUntil) {
			continue
		}
		_, ours := t.Items[it.ID]
		switch it.State {
		case dlane.StateReady:
			return it.ID, nil
		case dlane.StateRunning, dlane.StateReview, dlane.StateLanding:
			if ours {
				return it.ID, nil
			}
		}
	}
	// No executor sends what a bad verdict holds: that waits for the operator.
	if d, l := foldDebt(es), foldLive(es); d.waits() && !(live && l.Verdict() && l.Holds()) {
		return "the send of " + d.Item, nil
	}
	return "", nil
}
