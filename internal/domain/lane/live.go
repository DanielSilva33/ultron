package lane

import "time"

// The states of a send on its way to the public site. pass, fail, never and
// unchecked are verdicts; every one but pass holds the next send.
//
// fail and never need proof that the site was asked and was wrong: a way back
// may start from them, and would take a good version down. What else ends a
// look or a check (this Mac's network, the registry, the disk, a port, a
// signal, a time limit) uses no bound, waits, and ends as unchecked at last.
const (
	LiveArriving  Exit = "arriving"  // the site does not say the commit yet
	LiveChecking  Exit = "checking"  // it does, and the check runs
	LiveRed       Exit = "red"       // one red check: it is tried once more
	LivePass      Exit = "pass"      // green, with the commit there before and after
	LiveFail      Exit = "fail"      // red twice
	LiveNever     Exit = "never"     // the site answered with something else until the bound
	LiveUnchecked Exit = "unchecked" // nobody could look, or run the check: it says nothing about the site
	LiveOvertaken Exit = "overtaken" // a newer send took its place
)

const (
	liveRow     = 3 // equal answers in a row are "arrived"
	LiveStep    = 5 * time.Second
	LiveAgain   = time.Minute // between a red check and the second
	LiveMoves   = 3           // times the commit may be another one after a check
	liveOutside = 24 * time.Hour
	liveBlind   = 10 // failed looks in a row that say it is no short cut
)

// Live.Why, where the state alone would send the operator looking in the wrong place.
const (
	LiveHostBlocks  = "host-blocks"   // unchecked: the host takes this Mac's checks for an attack
	LiveNoAnswer    = "no-answer"     // unchecked: none in the whole bound, while another host answers
	LiveAsksTooMuch = "asks-too-much" // fail: the smoke went over the relay's cap in one of its two reds or both, and nothing is said of the site
)

// LiveLook is one look at the site. It holds nothing the site wrote but a
// commit id and numbers.
type LiveLook struct {
	Answered bool      // or nobody could look: this Mac has no way out, or the host blocks it
	Commit   string    // 40 hex digits, "" for none
	Status   int       // 0: no answer, while another host gave one. It has a bound of its own, and judges no check
	Age      int       // of a cached answer, in seconds
	Until    time.Time // the host blocks this Mac, and is not asked before
}

// Live is where the newest send stands. The counters are apart: only
// answers use up Used, only checks Reds, and a look that failed neither.
type Live struct {
	Head  string `json:"-"`
	State Exit   `json:"-"` // "": nothing is awaited

	Since    time.Time     `json:"since"`
	First    time.Time     `json:"first,omitzero"` // of the looks
	Last     time.Time     `json:"last,omitzero"`
	Answered int           `json:"answered,omitempty"`
	Used     time.Duration `json:"used_ns,omitempty"`   // of the bound, by answered looks alone
	Silent   time.Duration `json:"silent_ns,omitempty"` // as Used, by looks that no site answered and another host did
	Looked   time.Duration `json:"looked_ns,omitempty"` // by all looks and waits, whatever came of them: what a wait will take is in it as it starts
	Until    time.Time     `json:"until,omitzero"`      // the host blocks this Mac: nothing is asked of it before
	Why      string        `json:"why,omitempty"`       // see LiveHostBlocks
	Other    string        `json:"other,omitempty"`     // the newest other commit
	Asked    time.Time     `json:"asked,omitzero"`      // a person asked for a look then, whatever block there was
	Foreign  bool          `json:"foreign,omitempty"`   // main does not hold Other
	Status   int           `json:"status,omitempty"`    // of the newest answer
	Age      int           `json:"age,omitempty"`       // of the newest answer
	Blind    int           `json:"blind,omitempty"`     // looks in a row that failed
	Reds     int           `json:"reds,omitempty"`      // checks
	Exit     int           `json:"exit,omitempty"`      // of the newest red one
	Flooded  bool          `json:"flooded,omitempty"`   // one of Reds went over the relay's cap
	NotRuns  int           `json:"not_runs,omitempty"`  // checks that said nothing
	Moved    int           `json:"moved,omitempty"`     // checks thrown away: the commit was another one after them
	Log      string        `json:"log,omitempty"`       // the file's name

	row  int           // equal answers in a row; an older process's do not count
	wait time.Duration // planned before the next look
}

// Verdict says whether it is over.
func (l Live) Verdict() bool {
	switch l.State {
	case LivePass, LiveFail, LiveNever, LiveUnchecked:
		return true
	}
	return false
}

// Holds says whether the next send must wait.
func (l Live) Holds() bool { return l.State != "" && l.State != LivePass }

// Next is where a newer look for head stands: the host blocks this Mac, not a
// commit.
func (l Live) Next(head string, at time.Time) Live {
	return Live{Head: head, State: LiveArriving, Since: at, Asked: l.Asked}.Heed(l.Until, at)
}

// Heed is l with a block it may not know of.
func (l Live) Heed(until, at time.Time) Live {
	if until.After(at) && until.After(l.Until) {
		l.Looked += until.Sub(at) - max(0, l.Until.Sub(at))
		l.Until, l.Why = until, LiveHostBlocks
	}
	return l
}

// Resume is l for a process that has not looked itself: what was seen before
// proves nothing now.
func (l Live) Resume() Live {
	if l.State != "" && !l.Verdict() {
		l.State = LiveArriving
	}
	l.row, l.wait, l.Last = 0, 0, time.Time{}
	return l
}

// Look takes one look at at. A gap counts at most twice what was planned: a
// Mac that slept did not wait for the site.
func (l Live) Look(k LiveLook, at time.Time, bound time.Duration) Live {
	gap := time.Duration(0)
	if !l.Last.IsZero() {
		gap = max(0, min(at.Sub(l.Last), 2*l.wait))
	} else if l.First.IsZero() {
		l.First = at
	}
	l.Last = at
	l.Looked += gap
	l.Why = ""
	switch {
	case !k.Until.IsZero():
		l.row, l.Until, l.Why = 0, k.Until, LiveHostBlocks
		l.Blind++
		l.Looked += max(0, k.Until.Sub(at))
		l.Last = time.Time{} // that wait uses no bound
	case !k.Answered:
		l.row = 0
		if l.Blind++; l.Blind >= liveBlind && at.Sub(l.Since) >= liveOutside {
			l.State = LiveUnchecked
		}
	case k.Status == 0:
		l.row, l.Blind, l.Status, l.Age, l.Other = 0, 0, 0, 0, ""
		if l.Silent += gap; l.Silent >= bound {
			l.State, l.Why = LiveUnchecked, LiveNoAnswer
		}
	default:
		l.Blind, l.Status, l.Age = 0, k.Status, k.Age
		l.Answered++
		l.Used += gap
		if k.Commit == l.Head && k.Status == 200 {
			l.row++
		} else {
			l.row = 0
			l.Other = k.Commit
		}
		if l.row >= liveRow {
			l.State = LiveChecking
		} else if l.row == 0 && l.Used >= bound { // seen at last, it has the two looks that are left
			l.State = LiveNever
		}
	}
	if l.State == LiveArriving && l.row == 0 && l.Looked >= liveOutside { // as above: two looks are left
		l.State = LiveUnchecked
	}
	l.wait = l.pause()
	return l
}

// Pause is how long the next look waits.
func (l Live) Pause() time.Duration { return l.wait }

func (l Live) pause() time.Duration {
	switch {
	case l.row > 0:
		return LiveStep
	case l.Used+l.Silent >= 5*time.Minute || l.Blind > liveBlind:
		return 30 * time.Second
	case l.Used+l.Silent >= time.Minute:
		return 15 * time.Second
	}
	return LiveStep
}

// LiveCheck is what a check of the site said. Neither Ran nor Exit 0 is a red
// one; not Ran is a check that says nothing.
type LiveCheck struct {
	Ran  bool
	Exit int // 0: green

	Until   time.Time // the host blocked it, and is not asked before
	Flooded bool      // it went over the relay's cap
}

// Checked takes a check and the look that came after it: only one that found
// the same commit makes the check a word about it.
func (l Live) Checked(c LiveCheck, after LiveLook, at time.Time) Live {
	l.row, l.Why = 0, ""
	if after.Until.After(c.Until) {
		c.Until = after.Until
	}
	switch {
	case !c.Until.IsZero():
		l.Until, l.Why = c.Until, LiveHostBlocks
		l = l.notRun(at)
	case after.Status != 0 && (after.Commit != l.Head || after.Status != 200):
		l.State, l.Other, l.Status = LiveArriving, after.Commit, after.Status
		if l.Moved++; l.Moved >= LiveMoves {
			l.State = LiveNever
		}
	case !c.Ran || after.Status == 0:
		l = l.notRun(at)
	case c.Exit == 0:
		l.State = LivePass
	default:
		l.State, l.Exit = LiveRed, c.Exit
		if l.Flooded = l.Flooded || c.Flooded; l.Flooded {
			l.Why = LiveAsksTooMuch
		}
		if l.Reds++; l.Reds > 1 {
			l.State = LiveFail
		}
	}
	return l
}

func (l Live) notRun(at time.Time) Live {
	l.NotRuns++
	l.Last, l.wait = time.Time{}, Backoff(l.NotRuns) // a gate waits as long; the bound does not run
	l.Looked += max(l.wait, l.Until.Sub(at))
	l.State = LiveArriving
	if l.NotRuns >= MaxNotRuns || l.Looked >= liveOutside {
		l.State = LiveUnchecked
	}
	return l
}

// Waited is l with d of its pause over.
func (l Live) Waited(d time.Duration) Live { l.wait -= d; return l }
