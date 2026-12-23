package lane

import (
	"fmt"
	"testing"
	"time"

	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

func TestAnswersAreOnlyTheWorkersWords(t *testing.T) {
	at := time.Date(2026, 1, 19, 8, 0, 0, 0, time.UTC)
	exit, failed := readResult([]byte(`{"status":"failed","summary":"the mock is missing"}`)) // pins gaveUp
	e := func(kind, role string, exit dlane.Exit, why string) Entry {
		return Entry{At: at, Kind: kind, Item: "DEMO-1", Role: role, Session: "s-" + why, Exit: exit, Why: why}
	}
	w, r := dlane.RoleWriter, dlane.RoleReviewer
	changes := e(EntryExit, r, dlane.ExitChanges, "one defect")
	changes.Findings = []Finding{{Severity: "M", File: "a.go", Line: 7, Defect: "it leaks"}}
	got := Answers([]Entry{
		e(EntryStart, w, "", "start"), e(EntryExit, w, dlane.ExitDone, "did it"), e(EntryExit, w, dlane.ExitBlocked, "which port?"), e(EntryExit, w, exit, failed),
		changes, e(EntryExit, r, dlane.ExitDone, "reads well"),
		// The executor's own words, a check's, and a list of links.
		e(EntryExit, w, dlane.ExitCrash, "exit 1 with no result"), e(EntryExit, w, dlane.ExitTimeout, "over 200 turns"), e(EntryExit, w, dlane.ExitInterrupted, "ended by a halt"),
		e(EntryGate, w, dlane.ExitGateRed, "red"), e(EntryLand, w, dlane.ExitChanges, "a conflict"), e(EntryExit, dlane.RoleResearch, dlane.ExitDone, "it named 3 links"),
	})
	var texts []string
	for _, s := range got {
		if s.Item != "DEMO-1" || s.Session == "" || !s.At.Equal(at) {
			t.Errorf("answer %+v", s)
		}
		texts = append(texts, s.Text)
	}
	want := []string{"did it", "which port?", "the mock is missing", "one defect\n[M] a.go:7 it leaks", "reads well"}
	if fmt.Sprintf("%q", texts) != fmt.Sprintf("%q", want) {
		t.Errorf("got  %q\nwant %q", texts, want)
	}
}
