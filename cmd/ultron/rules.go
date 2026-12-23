package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

const (
	ruleOK    = "ok"
	ruleWatch = "watch"
	ruleAct   = "act"
	ruleOff   = "off"
	ruleFew   = "too few"
)

// rule is a kill rule beside the number it judges. Action is what a person
// would do on act; nothing does it alone.
type rule struct {
	Name   string `json:"name"`
	Number string `json:"number"`
	Target string `json:"target"`
	State  string `json:"state"`
	Action string `json:"action"`
}

const (
	minAged = 200 // rows older than 4 weeks before their use is judged
	minWeek = 50  // rows of the week before their retractions are
)

const maxSecretIDs = 10 // printed; --json has them all

// secretRows names the rows to purge by id.
func (w week) secretRows() string {
	if len(w.SecretIDs) == 0 {
		return ""
	}
	ids := w.SecretIDs[:min(len(w.SecretIDs), maxSecretIDs)]
	s := ": " + queryText(strings.Join(ids, " "), false)
	if n := len(w.SecretIDs) - len(ids); n > 0 {
		s += fmt.Sprintf(" and %d more (--json)", n)
	}
	return s
}

func (w week) rules(now time.Time) []rule {
	h := w.Harvest
	noHarvest := h.Rows == 0
	rs := []rule{
		{Name: "rows a day", Target: "10 to 40", Action: "halve the cap of the model harvest"},
		{Name: "yesterday probe", Target: "4 of 5 or more", Action: "keep the capture and open a search item"},
		{Name: "used rate", Target: "15% or more after 4 weeks", Action: "harvest corrections and preferences only"},
		{Name: "retract rate", Target: "under 3% a week", Action: "stop the model harvest and roll the week back by batch"},
		{Name: "secrets", Target: "0", Action: "stop every writer and purge the row"},
		{Name: "authority lint", Target: "none past it", Action: "stop the model harvest"},
		{Name: "mirror parity", Target: "files = docs in each root", Action: "run ultron doctor --index, then ultron index, and read their lines"},
	}
	judge := func(i int, state, number string, a ...any) {
		rs[i].State, rs[i].Number = state, fmt.Sprintf(number, a...)
	}
	level := func(act, watch bool) string {
		if act {
			return ruleAct
		} else if watch {
			return ruleWatch
		}
		return ruleOK
	}

	perDay := float64(h.Week) / max(now.Sub(w.Since).Hours()/24, 1)
	if noHarvest {
		judge(0, ruleOff, "no harvester has written a row")
	} else {
		judge(0, level(h.OverDays >= 3, h.OverDays > 0 || perDay < 10 || perDay > api.HarvestBudget), "%.1f, over the budget on %d of the last 3 days; %d of %d with a quote you typed", perDay, h.OverDays, h.Proven, h.Week)
	}

	judged, low, latest := 0, 0, probeDay{} // a quiet day is neither
	for _, p := range w.Probes {
		if !p.judged() {
			continue
		}
		if judged++; judged == 1 {
			latest = p
		}
		if p.Found < probeLow {
			low++
		}
	}
	if judged < probeMin {
		judge(1, ruleFew, "no history yet, %d of the last %d days have an answer to judge and the rule needs %d", judged, probeDays, probeMin)
	} else {
		judge(1, level(low == judged, low > 0 || latest.Found < probeGood), "%s on %s, under %d on %d of %d days", latest.text(), latest.Day, probeLow, low, judged)
	}

	unlogged := ""
	if h.Unlogged > 0 {
		unlogged = fmt.Sprintf("; left out: %d of projects without a logged search", h.Unlogged)
	}
	switch {
	case noHarvest:
		judge(2, ruleOff, "no harvester has written a row")
	case !w.SearchOn:
		judge(2, ruleOff, "search log off, so no use is recorded")
	case h.Aged < minAged:
		judge(2, ruleFew, "%s older than 4 weeks, judged from %d%s", count(h.Aged, "row", "rows"), minAged, unlogged)
	default:
		judge(2, level(h.Used*100 < h.Aged*5, h.Used*100 < h.Aged*15), "%d of %d%s", h.Used, h.Aged, unlogged)
	}

	switch {
	case noHarvest:
		judge(3, ruleOff, "no harvester has written a row")
	case h.Week < minWeek:
		judge(3, ruleFew, "%s since, judged from %d", count(h.Week, "row", "rows"), minWeek)
	default:
		judge(3, level(h.Retracted*100 > h.Week*10, h.Retracted*100 >= h.Week*3), "%d of the %d rows since", h.Retracted, h.Week)
	}

	if w.Rescanned == 0 {
		judge(4, ruleFew, "no memory row to rescan")
	} else {
		judge(4, level(w.Secrets > 0, false), "%d in %s rescanned%s", w.Secrets, count(w.Rescanned, "memory row", "memory rows"), w.secretRows())
	}

	if h.LintRefused == nil || h.LintPast == nil {
		judge(5, ruleOff, "no writer runs it yet")
	} else {
		judge(5, level(*h.LintPast > 0, false), "%d refused, %d past it", *h.LintRefused, *h.LintPast)
	}

	if w.Mirror.At.IsZero() {
		judge(6, ruleOff, "ultron doctor --index has not run")
	} else {
		old := ""
		if w.Mirror.stale(now) {
			old = ", and no check has finished since"
		}
		judge(6, level(len(w.Mirror.failing()) > 0, len(w.Mirror.Gaps) > 0 || old != ""), "%d of %s with a gap at %s%s", len(w.Mirror.Gaps), count(w.Mirror.Roots, "root", "roots"), stamp(w.Mirror.At), old)
	}
	return rs
}
