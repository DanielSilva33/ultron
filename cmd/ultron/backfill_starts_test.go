package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/backfill"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/service/auth"
)

// The rows that rest on a first call are the ones a person has to read: none
// is hidden, whatever their number.
func TestStartsReportHidesNoUsageRow(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	to := t0.Add(time.Hour)
	res := api.RunStarts{Runs: 67, Right: 11}
	for _, by := range []string{api.StartByHook, api.StartByUsage} {
		for i := range 7 {
			res.Inherited = append(res.Inherited, fmt.Sprint(by, i))
		}
	}
	for i := range 7 {
		for _, by := range []string{api.StartByHook, api.StartByUsage} {
			res.Fixes = append(res.Fixes, api.StartFix{Run: fmt.Sprint(by, i), From: t0, To: to, By: by, Called: true})
		}
		for _, w := range lookReasons {
			res.Looks = append(res.Looks, api.StartLook{Run: fmt.Sprint(w, i), From: t0, To: &to, Why: w})
		}
	}
	for _, all := range []bool{false, true} {
		var b strings.Builder
		startsReport(res, backfill.PlanStarts(res, nil, nil, false), true, all, &b)
		out := b.String()
		if !strings.HasPrefix(out, "subagent_runs=67 right=11 keep=0 skip=0 move=14 look=42 dry_run=true\nmove: by_start=7 by_usage=7 doubtful=0\nmove and skip, by the birth of the transcript: agrees=0 differs=0 not_checked=14\n") {
			t.Errorf("all=%t: totals\n%s", all, out)
		}
		for kind, partial := range map[string]int{"(+1h0m0s, start)": shownFixes, "(+1h0m0s, usage)": 7, "(+1h0m0s, usage_over_start)": 7,
			"(+1h0m0s, usage_not_inherited)": 7, "(+1h0m0s, event_over_start)": 0, "(+1h0m0s, events_only)": 0, "(+1h0m0s, no_evidence)": 0, "(+1h0m0s, late)": 0} {
			want := partial
			if all {
				want = 7
			}
			if n := strings.Count(out, kind+" birth not checked\n"); n != want {
				t.Errorf("all=%t: %d rows of %s, want %d", all, n, kind, want)
			}
		}
		if strings.HasSuffix(out, "\nrows not shown: 30 (--all prints them)\n") == all {
			t.Errorf("all=%t: ends\n%s", all, out[len(out)-120:])
		}
	}
}

// A move by a hook's start with nothing behind it is printed without --all
// even when five sound ones are wider, and takes none of their places.
func TestStartsReportHidesNoDoubtfulMove(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	res := api.RunStarts{Runs: 9}
	add := func(run string, called, inherited bool) {
		gap := time.Hour - time.Duration(len(res.Fixes))*time.Minute
		res.Fixes = append(res.Fixes, api.StartFix{Run: run, From: t0, To: t0.Add(gap), By: api.StartByHook, Called: called})
		if inherited {
			res.Inherited = append(res.Inherited, run)
		}
	}
	add("wide", false, true)
	for i := range 6 {
		add(fmt.Sprint("sound", i), true, true)
	}
	add("own", true, false)
	add("bare", false, false)
	for _, doubtful := range []bool{false, true} {
		var b strings.Builder
		startsReport(res, backfill.PlanStarts(res, nil, nil, doubtful), true, false, &b)
		out, verb, totals := b.String(), "skip", " skip=3 move=6 look=0 dry_run=true\nmove: by_start=6 by_usage=0 doubtful=0\n"
		if doubtful {
			verb, totals = "move", " skip=0 move=9 look=0 dry_run=true\nmove: by_start=9 by_usage=0 doubtful=3\n"
		}
		const times = " 2026-12-22T05:00:00Z -> "
		for _, want := range []string{totals, "  " + verb + " wide" + times + "2026-12-22T06:00:00Z (+1h0m0s, start, doubtful: no call) birth not checked\n", "  move sound4 ",
			"  " + verb + " own" + times + "2026-12-22T05:53:00Z (+53m0s, start, doubtful: not inherited) birth not checked\n",
			"  " + verb + " bare" + times + "2026-12-22T05:52:00Z (+52m0s, start, doubtful: not inherited, no call) birth not checked\n", "\nrows not shown: 1 (--all prints them)\n"} {
			if !strings.Contains(out, want) {
				t.Errorf("doubtful=%t: no %q in\n%s", doubtful, want, out)
			}
		}
		if strings.Contains(out, "sound5") {
			t.Errorf("doubtful=%t: a sixth sound move is shown\n%s", doubtful, out)
		}
	}
}

// startsBrain answers the read with res and records what a write moves.
func startsBrain(t *testing.T, res *api.RunStarts) (run func(args ...string) (string, error), moved *[]api.StartMove, home string) {
	t.Helper()
	moved, home = new([]api.StartMove), t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(res)
			return
		}
		var req api.StartMovesRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		*moved = append(*moved, req.Moves...)
		_ = json.NewEncoder(w).Encode(api.StartMovesResponse{Moved: len(req.Moves)})
	}))
	t.Cleanup(srv.Close)
	hashes := map[domain.Class]string{}
	for _, c := range []domain.Class{domain.ClassAgent, domain.ClassOperator} {
		tok, _ := auth.Generate(c)
		hashes[c] = auth.Hash(tok)
		if err := config.WriteSecret(config.TokenPath(home, c), []byte(tok+"\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.WriteTokenHashes(config.TokenHashesPath(home), hashes); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "projects"), 0o700); err != nil {
		t.Fatal(err)
	}
	return func(args ...string) (string, error) {
		var b strings.Builder
		err := backfillCmd(context.Background(), home, append([]string{"--starts", "--brain", srv.URL, "--root", filepath.Join(home, "projects")}, args...), &b)
		return b.String(), err
	}, moved, home
}

// expected is the id a dry run ends with.
func expected(t *testing.T, out string) string {
	t.Helper()
	_, id, ok := strings.Cut(out, " and with --expect ")
	if !ok || !strings.HasSuffix(id, "\n") {
		t.Fatalf("no id at the end of\n%s", out)
	}
	return strings.TrimSpace(id)
}

// The write compares its list with the one that was read: another run, other
// times or a --keep left out stop it before the undo file.
func TestStartsRepairWritesOnlyTheListThatWasRead(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	fix := func(run string) api.StartFix {
		return api.StartFix{Run: run, From: t0, To: t0.Add(time.Hour), By: api.StartByUsage, Called: true}
	}
	res := &api.RunStarts{Runs: 9, Inherited: []string{"a", "b", "c"}, Fixes: []api.StartFix{fix("a"), fix("b")}}
	run, moved, home := startsBrain(t, res)
	read := func(args ...string) string {
		t.Helper()
		out, err := run(append(args, "--dry-run")...)
		if err != nil {
			t.Fatal(err)
		}
		return expected(t, out)
	}
	id := read()
	refused := func(name, want string, args ...string) {
		t.Helper()
		_, err := run(args...)
		if err == nil || !strings.Contains(err.Error(), want) || len(*moved) != 0 {
			t.Errorf("%s: %v, moved %v", name, err, *moved)
		}
		if fs, _ := filepath.Glob(filepath.Join(home, "backfill", "*")); len(fs) != 0 {
			t.Errorf("%s: left %v", name, fs)
		}
	}
	const changed = "the list changed since it was read"
	refused("no id", "a write needs --expect")
	refused("a --keep left out", changed, "--expect", read("--keep", "b"))
	res.Fixes = []api.StartFix{fix("a"), fix("c")}
	refused("another run", changed, "--expect", id)
	res.Fixes = []api.StartFix{fix("a"), fix("b")}
	res.Fixes[1].To = res.Fixes[1].To.Add(time.Microsecond)
	refused("another time", changed, "--expect", id)
	res.Fixes = []api.StartFix{fix("b"), fix("a")} // the order is no change, nor are the totals
	res.Runs, res.Right = 12, 3
	if out, err := run("--expect", id); err != nil || len(*moved) != 2 || !strings.HasSuffix(out, "moved=2 left=0\n") {
		t.Errorf("%v, moved %v\n%s", err, *moved, out)
	}
	res.Fixes = nil
	if _, err := run("--expect", id); err != nil || len(*moved) != 2 {
		t.Errorf("again: %v, moved %v", err, *moved)
	}
}

// A mistyped --root would leave every row unchecked, in the dry run and in
// the write alike, under one id.
func TestStartsRepairNeedsItsRoot(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	run, moved, home := startsBrain(t, &api.RunStarts{Runs: 1, Fixes: []api.StartFix{{Run: "a", From: t0, To: t0.Add(time.Hour), By: api.StartByUsage, Called: true}}})
	for _, mode := range [][]string{{"--dry-run"}, {"--expect", "1-0"}} {
		out, err := run(append(mode, "--root", filepath.Join(home, "typo"))...)
		if err == nil || !strings.Contains(err.Error(), "transcripts root") || strings.Contains(out, "--expect") || len(*moved) != 0 {
			t.Errorf("%v: %v, moved %v\n%s", mode, err, *moved, out)
		}
	}
}

func TestStartsRepairWritesNoRunToKeep(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	res := &api.RunStarts{Runs: 4, Inherited: []string{"a", "b", "c"}, Looks: []api.StartLook{{Run: "bare", From: t0, Why: api.LookNoEvidence}}}
	for _, r := range res.Inherited {
		res.Fixes = append(res.Fixes, api.StartFix{Run: r, From: t0, To: t0.Add(time.Hour), By: api.StartByUsage, Called: true})
	}
	run, moved, home := startsBrain(t, res)
	if out, err := run("--expect", "1-0", "--keep", "a", "--keep", "typo"); err == nil || !strings.Contains(err.Error(), "--keep typo: no such row") || len(*moved) != 0 || !strings.Contains(out, "  keep a ") {
		t.Errorf("a mistyped run: %v, moved %v\n%s", err, *moved, out)
	}
	if fs, _ := filepath.Glob(filepath.Join(home, "backfill", "*")); len(fs) != 0 {
		t.Errorf("it left %v", fs)
	}
	args := []string{"--dry-run"}
	for range 2 {
		out, err := run(append(args, "--keep", "a", "--keep", "c", "--keep", "bare")...)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{" keep=2 skip=0 move=1 look=1 ", "  keep a 2026-12-20T05:00:00Z, not 2026-12-20T06:00:00Z (usage, --keep) birth not checked\n", "  keep c ", "  move b ", "  look bare "} {
			if !strings.Contains(out, want) {
				t.Errorf("%v: no %q in\n%s", args, want, out)
			}
		}
		if args[0] == "--dry-run" {
			args = []string{"--expect", expected(t, out)}
		}
	}
	if len(*moved) != 1 || (*moved)[0].Run != "b" {
		t.Errorf("moved %+v", *moved)
	}
}

// A doubtful move is written only on request, and the request is part of what
// the dry run's id stands for.
func TestStartsRepairWritesADoubtfulMoveOnlyWhenAsked(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 5, 0, 0, 0, time.UTC)
	res := &api.RunStarts{Runs: 2, Inherited: []string{"sound"}}
	for _, r := range []string{"own", "sound"} {
		res.Fixes = append(res.Fixes, api.StartFix{Run: r, From: t0, To: t0.Add(time.Hour), By: api.StartByHook, Called: true})
	}
	run, moved, home := startsBrain(t, res)
	read := func(last string, args ...string) string {
		t.Helper()
		out, err := run(append(args, "--dry-run")...)
		if err != nil || !strings.Contains(out, last) {
			t.Fatalf("%v: %v, no %q in\n%s", args, err, last, out)
		}
		return expected(t, out)
	}
	const how = ": the same command without --dry-run and with --expect "
	sound := read("\nto write 1 moves (1 doubtful left out, --doubtful writes them too)" + how)
	both := read("\nto write 2 moves (1 of them doubtful)"+how, "--doubtful")
	for _, args := range [][]string{{"--expect", both}, {"--doubtful", "--expect", sound}} {
		if _, err := run(args...); err == nil || !strings.Contains(err.Error(), "the list changed since it was read") || len(*moved) != 0 {
			t.Errorf("%v: %v, moved %v", args, err, *moved)
		}
	}
	res.Inherited = []string{"own", "sound"}
	read("\nto write 2 moves (none doubtful)" + how)
	res.Inherited = nil // the sound one turned doubtful since
	if _, err := run("--expect", sound); err == nil || !strings.Contains(err.Error(), "the list changed since it was read") || len(*moved) != 0 {
		t.Errorf("turned doubtful: %v, moved %v", err, *moved)
	}
	empty := backfill.PlanStarts(*res, nil, nil, false).ID() // a list with no move has nothing to agree to
	if _, err := run("--expect", empty); err == nil || !strings.Contains(err.Error(), "nothing to write (2 doubtful left out") {
		t.Errorf("only doubtful ones, with the id of that list: %v", err)
	}
	if fs, _ := filepath.Glob(filepath.Join(home, "backfill", "*")); len(fs) != 0 {
		t.Errorf("a refused write left %v", fs)
	}
	if out, err := run("--dry-run"); err != nil || !strings.HasSuffix(out, "\nnothing to write (2 doubtful left out, --doubtful writes them too)\n") {
		t.Errorf("only doubtful ones: %v\n%s", err, out)
	}
	res.Inherited = []string{"sound"}
	if _, err := run("--expect", sound); err != nil || len(*moved) != 1 || (*moved)[0].Run != "sound" {
		t.Errorf("default: %v, moved %v", err, *moved)
	}
	*moved = nil
	if _, err := run("--doubtful", "--expect", both); err != nil || len(*moved) != 2 {
		t.Errorf("--doubtful: %v, moved %v", err, *moved)
	}
}

// A look its transcript settles is counted, and has a row when it is named or
// everything is listed.
func TestStartsReportShowsASettledLook(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)
	to := t0.Add(time.Hour)
	res := api.RunStarts{Runs: 2, Looks: []api.StartLook{{Run: "slow", From: t0, To: &to, Why: api.LookUsageNotInherited}, {Run: "bare", From: t0, Why: api.LookNoEvidence}}}
	births := map[string]time.Time{"slow": t0.Add(time.Second), "bare": t0}
	const slow = "  right slow 2026-12-22T05:00:00Z, evidence 2026-12-22T06:00:00Z (+1h0m0s, usage_not_inherited, birth agrees) birth 2026-12-22T05:00:01Z\n"
	const bare = "  right bare 2026-12-22T05:00:00Z (no_evidence, birth agrees) birth 2026-12-22T05:00:00Z\n"
	for _, c := range []struct {
		keep []string
		all  bool
		rows string
	}{
		{nil, false, "rows not shown: 2 (--all prints them)\n"},
		{[]string{"slow"}, false, slow + "rows not shown: 1 (--all prints them)\n"},
		{nil, true, slow + bare},
	} {
		var b strings.Builder
		startsReport(res, backfill.PlanStarts(res, births, c.keep, false), true, c.all, &b)
		out := b.String()
		if !strings.HasPrefix(out, "subagent_runs=2 right=2 ") || !strings.Contains(out, "\nlook, settled by the birth of the transcript (counted as right): 2\n") || !strings.HasSuffix(out, "projects=0\n"+c.rows) {
			t.Errorf("keep=%v all=%t:\n%s", c.keep, c.all, out)
		}
	}
}

func TestHelpNamesTheStartRepair(t *testing.T) {
	line := func(verb string) string {
		_, s, _ := strings.Cut(usage, "\n  "+verb+" ")
		if i := strings.Index(s, "\n  "); i >= 0 {
			for strings.HasPrefix(s[i:], "\n   ") { // a continuation line
				j := strings.Index(s[i+1:], "\n  ")
				if j < 0 {
					return s
				}
				i += 1 + j
			}
			s = s[:i]
		}
		return s
	}
	for _, want := range []string{"--starts", "--dry-run", "--expect ID", "--keep RUN", "--doubtful", "--undo FILE"} {
		if !strings.Contains(line("backfill"), want) {
			t.Errorf("backfill does not name %s: %q", want, line("backfill"))
		}
	}
	if !strings.Contains(line("doctor"), "--starts") {
		t.Errorf("doctor does not name --starts: %q", line("doctor"))
	}
}
