package lane

import (
	"strings"
	"testing"
	"time"
)

var (
	liveNew = strings.Repeat("a", 40)
	liveOld = strings.Repeat("a", 12) + strings.Repeat("b", 28) // the same first 12
	liveT0  = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
)

const quarter = 15 * time.Minute

func says(sha string) LiveLook { return LiveLook{Answered: true, Commit: sha, Status: 200} }

// looks takes each look when its pause is over and returns the clock.
func looks(l Live, at time.Time, ks ...LiveLook) (Live, time.Time) {
	for _, k := range ks {
		at = at.Add(l.Pause())
		if l = l.Look(k, at, quarter); l.State != LiveArriving {
			break
		}
	}
	return l, at
}

func awaited() Live { return Live{Head: liveNew, State: LiveArriving, Since: liveT0} }

func times(k LiveLook, n int) (out []LiveLook) {
	for range n {
		out = append(out, k)
	}
	return out
}

func TestLiveTheOldCommitForever(t *testing.T) {
	for name, k := range map[string]LiveLook{"old": says(liveOld), "none": says(""), "500": {Answered: true, Commit: liveNew, Status: 500}} {
		l, at := looks(awaited(), liveT0, times(k, 1000)...)
		if l.State != LiveNever || !l.Holds() || l.Used < quarter || at.Sub(liveT0) > quarter+time.Minute || l.Other != k.Commit {
			t.Errorf("%s: %+v after %s", name, l, at.Sub(liveT0))
		}
	}
}

func TestLiveArrivesAtThreeInARow(t *testing.T) {
	o, n, blind := says(liveOld), says(liveNew), LiveLook{}
	for _, c := range []struct {
		looks []LiveLook
		at    int
	}{{[]LiveLook{o, n, o, n, n, n}, 6}, {[]LiveLook{n, n, blind, n, n, n}, 6}, {[]LiveLook{n, n, n}, 3}} {
		l := awaited()
		for i, k := range c.looks {
			if l, _ = looks(l, liveT0, k); (l.State == LiveChecking) != (i+1 == c.at) {
				t.Errorf("%v: %s at look %d, want an arrival at %d", c.looks, l.State, i+1, c.at)
			}
		}
	}
	// A process that takes over counts from nothing.
	l, _ := looks(awaited(), liveT0, n, n)
	if l, _ = looks(l.Resume(), liveT0, n); l.State != LiveArriving {
		t.Errorf("the older process's answers counted: %+v", l)
	}
	l, _ = looks(awaited(), liveT0, n, n, n)
	if l = l.Resume(); l.State != LiveArriving {
		t.Errorf("a check that was cut is not looked at again: %+v", l)
	}
}

func TestLiveBlindLooksUseNothingUp(t *testing.T) {
	l, at := looks(awaited(), liveT0, times(LiveLook{}, 100)...)
	if l.State != LiveArriving || l.Used != 0 || l.Answered != 0 || l.Blind != 100 {
		t.Fatalf("%+v", l)
	}
	if l, at = looks(l, at, times(says(liveNew), 3)...); l.State != LiveChecking {
		t.Errorf("it came back: %+v", l)
	}
	// A day of it ends as what it is, and not at the first look after a sleep.
	l = awaited()
	for range 3 {
		l = l.Look(LiveLook{}, liveT0.Add(30*time.Hour), quarter)
	}
	if l.State != LiveArriving {
		t.Errorf("three failed looks after a day's sleep: %+v", l)
	}
	if l, at = looks(awaited(), liveT0, times(LiveLook{}, 5000)...); l.State != LiveUnchecked || at.Sub(liveT0) < 24*time.Hour {
		t.Errorf("%+v after %s", l, at.Sub(liveT0))
	}
}

// TestLiveNoAnswerIsNoProof: another host answers, so the bound ends it. But
// a name that is filtered here looks the same as a site that is down.
func TestLiveNoAnswerIsNoProof(t *testing.T) {
	silent := LiveLook{Answered: true}
	l, at := looks(awaited(), liveT0, times(silent, 1000)...)
	if l.State != LiveUnchecked || l.Why != LiveNoAnswer || l.Used != 0 || l.Answered != 0 || at.Sub(liveT0) < quarter || at.Sub(liveT0) > quarter+time.Minute {
		t.Errorf("%+v after %s", l, at.Sub(liveT0))
	}
	// Each kind has a bound of its own: what was answered before is no proof of it.
	l, at = looks(awaited(), liveT0, says(liveOld))
	for l.Used < quarter-time.Minute {
		l, at = looks(l, at, says(liveOld))
	}
	if l, _ = looks(l, at, times(silent, 5)...); l.State != LiveArriving {
		t.Errorf("a few looks with no answer: %+v", l)
	}
}

// TestLiveTheHostBlocks: it uses no bound, and is told by its own name.
func TestLiveTheHostBlocks(t *testing.T) {
	l, at := looks(awaited(), liveT0, says(liveOld))
	used, until := l.Used, at.Add(quarter)
	l = l.Look(LiveLook{Until: until}, at, quarter)
	if l.State != LiveArriving || l.Why != LiveHostBlocks || !l.Until.Equal(until) {
		t.Fatalf("%+v", l)
	}
	if l = l.Look(says(liveOld), until, quarter); l.Used != used || l.Why != "" {
		t.Errorf("the wait counted for the site: %+v", l)
	}
	l = awaited()
	for at = liveT0; l.State == LiveArriving && at.Sub(liveT0) < 48*time.Hour; at = at.Add(quarter) {
		l = l.Look(LiveLook{Until: at.Add(quarter)}, at, quarter)
	}
	if d := at.Sub(liveT0); l.State != LiveUnchecked || l.Why != LiveHostBlocks || d < 24*time.Hour || d > 25*time.Hour {
		t.Errorf("%+v after %s", l, d)
	}
	l = awaited()
	for n := range MaxNotRuns {
		if l = l.Checked(LiveCheck{Until: until}, LiveLook{}, until.Add(-quarter)); l.Why != LiveHostBlocks || !l.Until.Equal(until) || l.Reds != 0 || (l.State == LiveUnchecked) != (n == MaxNotRuns-1) {
			t.Fatalf("check %d: %+v", n+1, l)
		}
	}
	// Green, but nobody could confirm it: the look after it was blocked.
	if l = awaited().Checked(LiveCheck{Ran: true}, LiveLook{Until: until}, until.Add(-quarter)); l.State != LiveArriving || !l.Until.Equal(until) {
		t.Errorf("%+v", l)
	}
	if l = l.Resume(); !l.Until.Equal(until) {
		t.Error("a new process forgets the block")
	}
}

// TestLiveTheWholeWaitIsADay: the site says the commit and the host blocks each
// check, or a look and a check by turns, for as long as it likes.
func TestLiveTheWholeWaitIsADay(t *testing.T) {
	for _, looked := range []bool{false, true} {
		for _, wait := range []time.Duration{quarter, 5 * time.Hour, 23 * time.Hour, 24 * time.Hour} {
			before := awaited()
			before.Until = liveT0.Add(wait - time.Minute) // of the send before this one
			for name, l := range map[string]Live{"": awaited(), "a newer send, ": before.Next(liveNew, liveT0)} {
				at := liveT0
				if l.Until.After(at) {
					at = l.Until
				}
				for n := 0; l.State == LiveArriving && n < 200; n++ {
					if looked && n%2 == 1 {
						l = l.Look(LiveLook{Until: at.Add(wait)}, at, quarter)
					} else {
						if l, at = looks(l, at, times(says(liveNew), 3)...); l.State != LiveChecking {
							t.Fatalf("%sblocks of %s: %+v after %s", name, wait, l, at.Sub(liveT0))
						}
						l = l.Checked(LiveCheck{Until: at.Add(wait)}, LiveLook{}, at)
					}
					if l.State == LiveArriving {
						at = l.Until
					}
				}
				if d := at.Sub(liveT0); l.State != LiveUnchecked || l.Why != LiveHostBlocks || d > 24*time.Hour+time.Minute {
					t.Errorf("%sblocks of %s, looks too: %v: %+v after %s", name, wait, looked, l, d)
				}
			}
		}
	}
}

// TestLiveSeenAsTheDayEnds: it has the two looks that are left, as at the end
// of the bound.
func TestLiveSeenAsTheDayEnds(t *testing.T) {
	was := Live{Until: liveT0.Add(24*time.Hour - 3*time.Second)}
	if l, _ := looks(was.Next(liveNew, liveT0), was.Until, times(says(liveNew), 3)...); l.State != LiveChecking {
		t.Errorf("%+v", l)
	}
	if l, _ := looks(was.Next(liveNew, liveT0), was.Until, says(liveNew), says(liveOld)); l.State != LiveUnchecked {
		t.Errorf("another one as it ends: %+v", l)
	}
}

func TestLiveHeed(t *testing.T) {
	had := awaited()
	had.Until, had.Looked = liveT0.Add(time.Hour), time.Hour
	old := awaited()
	old.Until, old.Looked = liveT0.Add(-time.Hour), time.Hour
	for name, c := range map[string]struct {
		l             Live
		ends          time.Duration // of the block, from now
		until, looked time.Duration
	}{
		"one it did not know":  {awaited(), 3 * time.Hour, 3 * time.Hour, 3 * time.Hour},
		"a longer one":         {had, 3 * time.Hour, 3 * time.Hour, 3 * time.Hour}, // an hour of it is counted
		"the one it has":       {had, time.Hour, time.Hour, time.Hour},
		"one after an old one": {old, 3 * time.Hour, 3 * time.Hour, 4 * time.Hour},
		"one that is over":     {old, -time.Minute, -time.Hour, time.Hour},
	} {
		if l := c.l.Heed(liveT0.Add(c.ends), liveT0); !l.Until.Equal(liveT0.Add(c.until)) || l.Looked != c.looked {
			t.Errorf("%s: until %s, looked %s", name, l.Until.Sub(liveT0), l.Looked)
		}
	}
}

// TestLiveASmokeThatAsksTooMuch: one red that is the smoke's own leaves only
// one of the site's, whatever comes between them.
func TestLiveASmokeThatAsksTooMuch(t *testing.T) {
	n := says(liveNew)
	flood, red, cut := LiveCheck{Ran: true, Exit: 1, Flooded: true}, LiveCheck{Ran: true, Exit: 1}, LiveCheck{}
	for name, c := range map[string]struct {
		checks []LiveCheck
		state  Exit
		why    string
	}{
		"both":               {[]LiveCheck{flood, flood}, LiveFail, LiveAsksTooMuch},
		"the first":          {[]LiveCheck{flood, red}, LiveFail, LiveAsksTooMuch},
		"the second":         {[]LiveCheck{red, flood}, LiveFail, LiveAsksTooMuch},
		"one that never ran": {[]LiveCheck{flood, cut, red}, LiveFail, LiveAsksTooMuch},
		"none":               {[]LiveCheck{red, red}, LiveFail, ""},
		"green at last":      {[]LiveCheck{flood, {Ran: true}}, LivePass, ""},
	} {
		l := awaited()
		for _, check := range c.checks {
			if l = l.Checked(check, n, liveT0); l.State == LiveArriving {
				l, _ = looks(l, liveT0, times(n, 3)...)
			}
		}
		if l.State != c.state || l.Why != c.why {
			t.Errorf("%s: %+v", name, l)
		}
	}
}

// TestLiveANetThatFlaps: never three answers in a row and never ten failed
// looks in a row, so only the whole wait ends it.
func TestLiveANetThatFlaps(t *testing.T) {
	flaps := []LiveLook{says(liveNew), says(liveNew), {}, {}}
	l, at := awaited(), liveT0
	for l.State == LiveArriving && at.Sub(liveT0) < 48*time.Hour {
		l, at = looks(l, at, flaps...)
		if l.State == LiveNever {
			break
		}
		l.Used = 0 // a bound that no look reaches
	}
	if d := at.Sub(liveT0); l.State != LiveUnchecked || l.Why != "" || d < 24*time.Hour || d > 24*time.Hour+time.Minute {
		t.Errorf("%+v after %s", l, d)
	}
}

func TestLiveASleepIsNotAWait(t *testing.T) {
	l, at := looks(awaited(), liveT0, times(says(liveOld), 3)...)
	l = l.Look(says(liveOld), at.Add(8*time.Hour), quarter)
	if l.State != LiveArriving || l.Used > time.Minute {
		t.Errorf("%+v", l)
	}
}

func TestLiveChecks(t *testing.T) {
	green, red, cut := LiveCheck{Ran: true}, LiveCheck{Ran: true, Exit: 1}, LiveCheck{}
	n, o, silent := says(liveNew), says(liveOld), LiveLook{Answered: true} // another host answers
	type step struct {
		c     LiveCheck
		after LiveLook
		want  Exit
	}
	for name, steps := range map[string][]step{
		"green":                    {{green, n, LivePass}},
		"red, then green":          {{red, n, LiveRed}, {green, n, LivePass}},
		"red and red":              {{red, n, LiveRed}, {red, n, LiveFail}},
		"another commit after it":  {{green, o, LiveArriving}, {green, o, LiveArriving}, {green, o, LiveNever}},
		"a red of another commit":  {{red, o, LiveArriving}, {red, n, LiveRed}},
		"a green nobody confirmed": {{green, LiveLook{}, LiveArriving}, {green, n, LivePass}},
		"no answer after it":       {{red, silent, LiveArriving}, {red, silent, LiveArriving}, {red, silent, LiveArriving}, {green, silent, LiveArriving}, {green, n, LivePass}},
		"it never ran":             {{cut, n, LiveArriving}, {cut, n, LiveArriving}, {cut, n, LiveArriving}, {cut, n, LiveArriving}, {cut, n, LiveArriving}, {cut, n, LiveUnchecked}},
	} {
		l := awaited()
		for i, s := range steps {
			if l = l.Checked(s.c, s.after, liveT0); l.State != s.want {
				t.Errorf("%s, step %d: %s, want %s", name, i+1, l.State, s.want)
			}
		}
		if l.Holds() != (l.State != LivePass) {
			t.Errorf("%s: holds %v at %s", name, l.Holds(), l.State)
		}
	}
	if (Live{}).Holds() {
		t.Error("nothing awaited holds a send")
	}
}

// TestLiveANotRunWaits: a taken port or a registry's bad minutes must not
// use the six tries up, and the wait is not the site's.
func TestLiveANotRunWaits(t *testing.T) {
	l, at := looks(awaited(), liveT0, times(says(liveNew), 3)...)
	began, used := at, l.Used
	for n := 1; ; n++ {
		if l = l.Checked(LiveCheck{}, says(liveNew), at); l.State == LiveUnchecked {
			break
		}
		if l.Pause() != Backoff(n) {
			t.Fatalf("after %d: the next look waits %s, want %s", n, l.Pause(), Backoff(n))
		}
		was := at
		if l, at = looks(l, at, says(liveOld)); l.Used != used {
			t.Fatalf("the wait of %s used %s of the bound: %+v", at.Sub(was), l.Used-used, l)
		}
		l, at = looks(l, at, times(says(liveNew), 3)...)
		used = l.Used
	}
	if d := at.Sub(began); d < 2*time.Hour || l.NotRuns != MaxNotRuns {
		t.Errorf("unchecked after %s: %+v", d, l)
	}
	l = awaited().Checked(LiveCheck{}, says(liveNew), at)
	if l = l.Waited(4 * time.Minute); l.Pause() != Backoff(1)-4*time.Minute {
		t.Errorf("%s are left", l.Pause())
	}
}

// TestLiveSeenAsTheBoundEnds: a slow build is there at last, and the bound
// does not cut the three looks short.
func TestLiveSeenAsTheBoundEnds(t *testing.T) {
	late := func() (Live, time.Time) {
		l, at := looks(awaited(), liveT0, says(liveOld))
		for l.Used+l.Pause() < quarter {
			l, at = looks(l, at, says(liveOld))
		}
		return looks(l, at, says(liveNew))
	}
	l, at := late()
	if l.State != LiveArriving || l.Used < quarter {
		t.Fatalf("%+v", l)
	}
	if l, _ = looks(l, at, times(says(liveNew), 2)...); l.State != LiveChecking {
		t.Errorf("%+v", l)
	}
	// It is no way round the bound: the next other answer ends it, by its name.
	l, at = late()
	gone := says(strings.Repeat("c", 40))
	if l, _ = looks(l, at, says(liveNew), gone); l.State != LiveNever || l.Other != gone.Commit {
		t.Errorf("%+v", l)
	}
}
