package lane

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// landsFor is the board as a landing sees it.
type landsFor struct {
	*board
	t *testing.T
}

func (b landsFor) Head(ctx context.Context, id string) (api.GateHead, error) {
	h, err := b.board.Head(ctx, id)
	h.Project = "demo-app"
	return h, err
}
func (b landsFor) Approve(_ context.Context, id, sha, by string, seen int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.approve(id, sha, by, seen)
}
func (b landsFor) Changes(ctx context.Context, id, sha string) error {
	b.mu.Lock()
	b.heads[id].ApprovedSHA = ""
	b.mu.Unlock()
	return b.Refuse(ctx, id, sha, "lane")
}
func (b landsFor) Ask(_ context.Context, id string, _ int64, q string) error {
	b.t.Errorf("%s asks %s", id, q)
	return nil
}

// really makes r land on main itself. before runs ahead of each landing.
func really(t *testing.T, r *Runner, b *board, before func(id string)) {
	reallyGated(t, r, b, func(context.Context, string, string) (string, error) { return "", nil }, before)
}

// reallyGated is really with the check of a merge, which is the item's gated
// head after it, as in the brain.
func reallyGated(t *testing.T, r *Runner, b *board, check Gate, before func(id string)) {
	gate := func(ctx context.Context, id, sha string) (string, error) {
		red, err := check(ctx, id, sha)
		if err == nil {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.posted(id, sha)
			h := b.heads[id]
			if h.SHA, h.Outcome, h.Verdict, h.By = sha, "green", "", ""; red != "" {
				h.Outcome = "red"
			}
		}
		return red, err
	}
	l := Lander{Repo: r.Repo, Brain: landsFor{b, t}, Projects: []string{"demo-app"}, Now: time.Now, Executor: true, Gate: gate}
	r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
		if before != nil {
			before(id)
		}
		l.Seen, l.Dir = seen, r.Dir
		_, err := l.Land(ctx, id, sha, by)
		if err == nil {
			return b.land(ctx, id, sha, by, seen)
		}
		return err
	}
}

// keepsBoth adds the item's own line to a file all of them change, and in a
// round after a conflict takes main in and keeps every line.
const keepsBoth = `if [ -z "$(git log --format=%h main..HEAD)" ]; then echo "$item" >>shared.txt; git add -A; git commit -qm "Add $item"
else line=$(sed -n 's/.*To rebase on main: ` + "`\\(.*\\)`" + `\..*/\1/p' "$PLAY/$item-writer-$n")
  eval "$line" >/dev/null 2>&1 || { sed -i '' '/^[<=>]\{7\}/d' shared.txt; git add -A; GIT_EDITOR=true git rebase --continue >/dev/null; }
fi
`

// TestThreeItemsOnOneFileAllLand: each was right when it was written, each has
// one attempt, and two of them find main moved.
func TestThreeItemsOnOneFileAllLand(t *testing.T) {
	ids := []string{"DEMO-1", "DEMO-2", "DEMO-3"}
	r, b, out, play := looper(t, ids...)
	really(t, &r, b, nil)
	for _, n := range []string{"0", "1", "2"} {
		write(t, play, "do-"+n, keepsBoth)
	}
	ok := b.its[0].LaneUntil
	for _, it := range b.its {
		it.MaxAttempts, it.Touches, it.LaneUntil = 1, []string{"shared.txt"}, nil
	}
	for _, it := range b.its { // a head of each before any of them lands
		it.LaneUntil = ok
		if err := r.Once(context.Background()); err != nil {
			t.Fatal(err)
		}
		it.LaneUntil = nil
	}
	for _, it := range b.its {
		it.LaneUntil = ok
	}
	loop(t, r, func() bool {
		return strings.Count(b.said(), "land ") == 3 || strings.Contains(b.said(), "block ")
	})
	got := sh(t, r.Repo.Path, "show", "main:shared.txt")
	for _, id := range ids {
		if b.state(id) != "done" || strings.Count(got, id) != 1 {
			t.Errorf("%s is %s, main has\n%s", id, b.state(id), got)
		}
	}
	tally := Fold(entries(t, r), time.Now()).Items
	if n := tally["DEMO-1"].Conflicts + tally["DEMO-2"].Conflicts + tally["DEMO-3"].Conflicts; n != 2 || strings.Contains(b.said(), "block") {
		t.Errorf("%d conflicts, want 2:\n%s\n%s", n, b.said(), out)
	}
	brief := played(t, play, "DEMO-2-writer-1")
	for _, want := range []string{"session 1 of 1", "keep both sides of every conflict", "last session ended: conflict\n", `main moved: conflicts with main in ["shared.txt"]`, " Add DEMO-1\n"} {
		if !strings.Contains(brief, want) {
			t.Errorf("no %q in the brief:\n%s", want, brief)
		}
	}
	if first := played(t, play, "DEMO-2-writer-0"); strings.Contains(first, "both sides") || strings.Contains(first, "landed since") {
		t.Errorf("a first round is told of a conflict:\n%s", first)
	}
}

func head(b *board) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.heads["DEMO-1"].SHA
}

// approvedThenMoved has one approved head that main moves away from as it
// lands. writes is the round after it, meanwhile what happens to the item then,
// and before changes the lane ahead of it all.
func approvedThenMoved(t *testing.T, writes string, meanwhile func(Runner, *board), before ...func(*Runner, *board)) (r Runner, play string) {
	t.Helper()
	r, b, _, play := looper(t, "DEMO-1")
	moved := false
	really(t, &r, b, func(string) {
		if !moved {
			moved = true
			commit(t, r.Repo.Path, "shared.txt", "his\n", "Mine")
		}
	})
	for _, do := range before {
		do(&r, b)
	}
	gate := r.Gate
	r.Gate = func(ctx context.Context, id, sha string) (string, error) {
		if moved && meanwhile != nil {
			meanwhile(r, b)
			meanwhile = nil
		}
		return gate(ctx, id, sha)
	}
	write(t, play, "do-0", keepsBoth)
	write(t, play, "do-1", keepsBoth+writes)
	write(t, play, "review-do", `git diff --text joined HEAD -- >"$PLAY/new-$n" 2>&1; git range-diff main..approved main..HEAD >"$PLAY/range-$n" 2>&1; git diff main...HEAD >"$PLAY/whole-$n"`)
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" })
	return r, play
}

const wantsBoth = "FAIL his.txt wants both.txt"

// redWithHis is a check that is red on his file without the one it wants.
func redWithHis(t *testing.T, r Runner) Gate {
	return func(_ context.Context, _, sha string) (string, error) {
		if got := sh(t, r.Repo.Path, "ls-tree", "--name-only", sha); strings.Contains(got, "his.txt") && !strings.Contains(got, "both.txt") {
			return wantsBoth, nil
		}
		return "", nil
	}
}

// TestARedMergeIsNotTheWritersFault: the check is green on the head and red on
// it and main joined, with no conflict. One attempt is enough to land.
func TestARedMergeIsNotTheWritersFault(t *testing.T) {
	r, b, out, play := looper(t, "DEMO-1")
	b.its[0].MaxAttempts = 1
	moved := false
	reallyGated(t, &r, b, redWithHis(t, r), func(string) {
		if !moved {
			moved = true
			commit(t, r.Repo.Path, "his.txt", "his\n", "Mine")
		}
	})
	write(t, play, "do-1", `line=$(sed -n 's/.*To rebase on main: `+"`\\(.*\\)`"+`\..*/\1/p' "$PLAY/$item-writer-$n"); eval "$line" >/dev/null 2>&1; echo x >both.txt; git add -A; git commit -qm "Serve both"`)
	write(t, play, "review-do", `git diff joined HEAD >"$PLAY/new-$n" 2>&1`)
	loop(t, r, func() bool { return b.state("DEMO-1") == "done" || b.state("DEMO-1") == "blocked" })
	if it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]; b.state("DEMO-1") != "done" || it.Attempts != 0 || it.Conflicts != 1 {
		t.Fatalf("%s, %+v\n%s", b.state("DEMO-1"), it, out)
	}
	brief := played(t, play, "DEMO-1-writer-1")
	for _, want := range []string{"session 1 of 1", "or the check is red on both joined", "last session ended: conflict\n", " with main is red: FAIL his.txt wants both.txt\n", " Mine\n",
		"\nmain moved: " + ungatedMain(t, r) + "; the merge of ", "If the check is red on main alone, without your work, that is not yours to mend: change nothing outside your item for it, and end blocked with that as your question.\n"} {
		if !strings.Contains(brief, want) {
			t.Errorf("no %q in the brief:\n%s", want, brief)
		}
	}
	// He is told the bound, and that it is red without what the check printed.
	if got := out.String(); !strings.Contains(got, "writer: "+ungatedMain(t, r)+"; the merge of ") || !strings.Contains(got, "with main is red (its output is in log/)\n") || !strings.Contains(got, "costs no attempt; after 5 of these you are asked, this is number 1\n") {
		t.Errorf("he is told\n%s", got)
	}
	if got := played(t, play, "new-1"); !strings.Contains(got, "both.txt") || strings.Contains(got, "his.txt") || strings.Contains(got, "DEMO-1.txt") {
		t.Errorf("new to the second reviewer:\n%s", got)
	}
}

// ungatedMain is what is said of his commit, the first of main since the item's.
func ungatedMain(t *testing.T, r Runner) string {
	return fmt.Sprintf("main's tip %.12s was never gated green here: it may be red by itself", sh(t, r.Repo.Path, "log", "-1", "--format=%H", "main", "--", "his.txt"))
}

// TestARedMainIsNamedInTheQuestion: every head goes back for what he put on
// main, and the question that ends it says so.
func TestARedMainIsNamedInTheQuestion(t *testing.T) {
	r, b, out, _ := looper(t, "DEMO-1")
	moved := false
	reallyGated(t, &r, b, redWithHis(t, r), func(string) {
		if !moved {
			moved = true
			commit(t, r.Repo.Path, "his.txt", "his\n", "Mine")
		}
	})
	loop(t, r, func() bool { return b.state("DEMO-1") == "blocked" })
	if !strings.Contains(b.said(), "The last one: "+ungatedMain(t, r)+"; the merge of ") {
		t.Errorf("he is asked\n%s\n%s", b.said(), out)
	}
}

// TestOnlyAMainOfAnotherHandIsNamed: a tip the lane gated green, or made and
// landed, is no suspect.
func TestOnlyAMainOfAnotherHandIsNamed(t *testing.T) {
	for name, c := range map[string]struct {
		before func(r Runner, tip string) Entry
		named  bool
	}{
		"his":         {named: true},
		"gated green": {func(_ Runner, tip string) Entry { return Entry{Kind: EntryGate, Item: "X-1", Head: tip} }, false},
		"gated red": {func(_ Runner, tip string) Entry {
			return Entry{Kind: EntryGate, Item: "X-1", Head: tip, Exit: dlane.ExitGateRed}
		}, true},
		"landed as it is": {func(_ Runner, tip string) Entry { return Entry{Kind: EntryLand, Item: "X-1", Head: tip} }, false},
		"sent back": {func(_ Runner, tip string) Entry {
			return Entry{Kind: EntryLand, Item: "X-1", Head: tip, Exit: dlane.ExitChanges}
		}, true},
		"a merge of its own": {func(r Runner, tip string) Entry {
			sh(t, r.Repo.Path, "update-ref", "refs/lane-merge/X-1", tip)
			return Entry{}
		}, false},
	} {
		r, b, out, _ := looper(t, "DEMO-1")
		if err := r.Once(context.Background()); err != nil {
			t.Fatal(err)
		}
		tip := commit(t, r.Repo.Path, "his.txt", "his\n", "Mine")
		if c.before != nil {
			if e := c.before(r, tip); e.Kind != "" {
				if err := r.journal().Append(e); err != nil {
					t.Fatal(err)
				}
			}
		}
		r.Land = func(context.Context, string, string, string, int64) error {
			return &StopError{Why: "the merge is red", Conflict: true, Main: tip}
		}
		loop(t, r, func() bool { return strings.Contains(b.said(), "changes DEMO-1") })
		if got := strings.Contains(out.String(), ungatedMain(t, r)); got != c.named || !strings.Contains(out.String(), "the merge is red") {
			t.Errorf("%s: named %v\n%s", name, got, out)
		}
	}
}

// TestARedMergeOnALaterTryCostsNothing: the first try of a landing left its own
// merge as the gated head. The approved head is still the one that was green.
func TestARedMergeOnALaterTryCostsNothing(t *testing.T) {
	for _, name := range []string{"main moved while a green merge was gated", "the executor died after the red was posted"} {
		r, b, out, play := looper(t, "DEMO-1")
		b.its[0].MaxAttempts = 1
		his, tries := redWithHis(t, r), 0
		reallyGated(t, &r, b, func(ctx context.Context, id, sha string) (string, error) {
			tries++
			if tries == 1 && strings.HasPrefix(name, "main moved") {
				commit(t, r.Repo.Path, "his.txt", "his\n", "Mine")
				return "", nil
			}
			return his(ctx, id, sha)
		}, func(string) {
			if tries == 0 {
				file := "other.txt"
				if strings.HasPrefix(name, "the executor") {
					file = "his.txt"
				}
				commit(t, r.Repo.Path, file, "his\n", "First")
			}
		})
		land := r.Land
		r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
			err := land(ctx, id, sha, by, seen)
			if tries == 1 && err != nil {
				return errors.New("it died")
			}
			return err
		}
		write(t, play, "do-1", `line=$(sed -n 's/.*To rebase on main: `+"`\\(.*\\)`"+`\..*/\1/p' "$PLAY/$item-writer-$n"); eval "$line" >/dev/null 2>&1; echo x >both.txt; git add -A; git commit -qm "Serve both"`)
		for range 9 {
			if _ = r.Once(context.Background()); b.state("DEMO-1") == "done" || b.state("DEMO-1") == "blocked" {
				break
			}
		}
		it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]
		if b.state("DEMO-1") != "done" || tries != 2 || it.Attempts != 0 || it.Conflicts != 1 || !strings.Contains(out.String(), "main moved, so that costs no attempt") {
			t.Errorf("%s: %s after %d merges, %+v\n%s", name, b.state("DEMO-1"), tries, it, out)
		}
	}
}

// TestAGreenMergeIsNoHeadToReview: the approved head goes with main, main
// moves again while their merge is gated, and then the two conflict. The
// newest gated commit is the lane's own merge: nobody reviews it, and the head
// it was made of went back, once.
func TestAGreenMergeIsNoHeadToReview(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ public, runs, lost bool }{
		"in one run":               {false, false, false},
		"each step a run":          {false, true, false},
		"the answer lost":          {false, true, true},
		"published, in one run":    {true, false, false},
		"published, each step one": {true, true, false},
		"published, answer lost":   {true, true, true},
	} {
		r, b, out, play := looper(t, "DEMO-1")
		if c.public {
			r.Repo.Public = NewMachine("/Users/alice", "alice")
		}
		if c.lost {
			b.lost = func() bool { return true }
		}
		b.its[0].MaxAttempts = 1
		lands, merges := 0, 0
		var later atomic.Int64 // seconds, one a look: a run waits 5 minutes after a step that failed
		r.Now = func() time.Time {
			if n := later.Load(); n > 0 && n < 360 {
				later.Add(1)
			}
			return time.Now().Add(time.Duration(later.Load()) * time.Second)
		}
		reallyGated(t, &r, b, func(context.Context, string, string) (string, error) {
			if merges++; merges == 1 {
				later.Store(1)
				commit(t, r.Repo.Path, "shared.txt", "his\n", "Mine")
			}
			return "", nil
		}, func(string) {
			if lands++; lands == 1 {
				commit(t, r.Repo.Path, "his.txt", "his\n", "Beside it")
			}
		})
		write(t, play, "do-0", keepsBoth)
		write(t, play, "do-1", keepsBoth)
		over := func() bool { return b.state("DEMO-1") == "done" || b.state("DEMO-1") == "blocked" }
		if !c.runs {
			loop(t, r, over)
		}
		for i := 0; c.runs && i < 12 && !over(); i++ {
			_ = r.Once(context.Background()) // the landing's own fails: main moved under it
		}
		it, brief := Fold(entries(t, r), time.Now()).Items["DEMO-1"], ""
		if w, n := sessions(t, r, dlane.RoleWriter), sessions(t, r, dlane.RoleReviewer); b.state("DEMO-1") != "done" || merges != 1 || w != 2 || n != 2 || it.Conflicts != 1 || it.Attempts != 0 {
			t.Errorf("%s: %s, %d merges, %d writers, %d reviewers, %d conflicts, %d attempts\n%s", name, b.state("DEMO-1"), merges, w, n, it.Conflicts, it.Attempts, out)
			continue
		}
		if brief = played(t, play, "DEMO-1-reviewer-1"); !strings.Contains(brief, "approved this work as "+it.Passed.SHA) || it.Passed.SHA != firstGated(entries(t, r)) {
			t.Errorf("%s: the second review is not by its difference from the approved head:\n%s", name, brief)
		}
	}
}

func firstGated(es []Entry) string {
	return es[slices.IndexFunc(es, func(e Entry) bool { return e.Kind == EntryGate })].Head
}

// TestMergeOf: only a merge the lane made of this item's head is one, and a
// commit this repository does not have is none.
func TestMergeOf(t *testing.T) {
	t.Parallel()
	r, _ := project(t)
	dir := clone(t, r)
	commit(t, dir, "b.txt", "b\n", "Add")
	head := fetched(t, r, dir)
	tip := commit(t, r.Path, "his.txt", "his\n", "Mine")
	m, err := r.Merge(context.Background(), item, head)
	if err != nil || m.FF {
		t.Fatalf("%+v, %v", m, err)
	}
	his := sh(t, r.Path, "commit-tree", "-p", tip, "-p", head, "-m", "Merge the work", head+"^{tree}")
	for name, c := range map[string]struct{ item, sha, want string }{
		"its merge":            {item, m.SHA, head},
		"another item's merge": {"DEMO-9", m.SHA, ""},
		"a head":               {item, head, ""},
		"his own merge":        {item, his, ""},
		"no commit here":       {item, strings.Repeat("a", 40), ""},
	} {
		if got, err := r.mergeOf(context.Background(), c.item, c.sha); err != nil || got != c.want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
}

// playOf is where the fake claude of r reads what to do.
func playOf(r *Runner) string {
	return strings.TrimPrefix(r.Env[slices.IndexFunc(r.Env, func(v string) bool { return strings.HasPrefix(v, "PLAY=") })], "PLAY=")
}

func TestAReturnedHeadIsReviewedByItsDifference(t *testing.T) {
	for _, public := range []bool{false, true} {
		byItsDifference(t, public)
	}
}

func byItsDifference(t *testing.T, public bool) {
	t.Helper()
	r, play := approvedThenMoved(t, `echo sneaked >>other.txt; git add -A; git commit -qm "Tidy"`, nil, func(r *Runner, _ *board) {
		if public {
			r.Repo.Public = NewMachine("/Users/alice", "alice")
		}
	})
	first, second := played(t, play, "DEMO-1-reviewer-0"), played(t, play, "DEMO-1-reviewer-1")
	if strings.Contains(first, "joined") || !strings.Contains(first, "`git diff main...HEAD` is all of it") {
		t.Errorf("the first review is not of the whole:\n%s", first)
	}
	var approved string
	for _, e := range entries(t, r) {
		if e.Kind == EntryLand && e.Exit == dlane.ExitConflict {
			approved = e.Head
		}
	}
	for _, want := range []string{"approved this work as " + approved, "`git diff --text joined HEAD --`", "your verdict is on the whole commit", "\nconflict: shared.txt\n"} {
		if approved == "" || !strings.Contains(second, want) {
			t.Errorf("no %q in the second brief:\n%s", want, second)
		}
	}
	if got := strings.Contains(second, "`git log -p --text main..HEAD`"); got != public {
		t.Errorf("published %v: the second brief sends its reviewer to each commit %v", public, got)
	}
	// The marks go, and what the writer slipped in beside them shows.
	diff := played(t, play, "new-1")
	for _, want := range []string{"-<<<<<<<", "->>>>>>>", "+sneaked"} {
		if !strings.Contains(diff, want) {
			t.Errorf("no %q in what is new:\n%s", want, diff)
		}
	}
	if strings.Contains(diff, "+DEMO-1") || strings.Contains(diff, "+his") {
		t.Errorf("what both sides had is shown as new:\n%s", diff)
	}
	if got := played(t, play, "range-1"); !strings.Contains(got, "Add DEMO-1") || !strings.Contains(got, "Tidy") {
		t.Errorf("by commit:\n%s", got)
	}
	if !strings.Contains(played(t, play, "whole-1"), "+DEMO-1") {
		t.Error("the whole diff is not there any more")
	}
}

// TestAHeadDoesNotChooseHowItIsJoined: with its .gitattributes the approved
// commit would join main with no mark and no name of the file.
func TestAHeadDoesNotChooseHowItIsJoined(t *testing.T) {
	ctx := context.Background()
	r, _ := project(t)
	dir := clone(t, r)
	commit(t, dir, "shared.txt", "ours\n", "Ours")
	approved := fetched(t, r, dir)
	if err := r.keepApproved(ctx, item, approved); err != nil {
		t.Fatal(err)
	}
	commit(t, r.Path, "shared.txt", "his\n", "Mine")
	sh(t, dir, "fetch", "-q", r.Path, "main")
	sh(t, dir, "reset", "-q", "--hard", "FETCH_HEAD")
	write(t, dir, ".gitattributes", "* merge=union\n")
	commit(t, dir, "shared.txt", "his\nours\n", "Ours again")
	head, dst := fetched(t, r, dir), filepath.Join(t.TempDir(), "review")
	conflicts, joined, err := r.Checkout(ctx, item, head, approved, dst)
	if err != nil || !joined || len(conflicts) != 1 || conflicts[0] != "shared.txt" {
		t.Fatalf("%q, joined %v, %v", conflicts, joined, err)
	}
	if got := sh(t, dst, "show", "joined:shared.txt"); !strings.Contains(got, "<<<<<<<") {
		t.Errorf("no marks:\n%s", got)
	}
	if at := sh(t, dst, "rev-parse", "HEAD"); !strings.HasSuffix(at, head) {
		t.Errorf("the checkout is at %s", at)
	}
}

// TestTheDifferenceHidesNothing: neither a file the head's .gitattributes
// takes for binary, nor all of it behind a file with the branch's name.
func TestTheDifferenceHidesNothing(t *testing.T) {
	ctx := context.Background()
	r, _ := project(t)
	dir := clone(t, r)
	commit(t, dir, "shared.txt", "ours\n", "Ours")
	approved := fetched(t, r, dir)
	if err := r.keepApproved(ctx, item, approved); err != nil {
		t.Fatal(err)
	}
	write(t, dir, ".gitattributes", "other.txt -diff\n")
	write(t, dir, "joined", "x\n")
	commit(t, dir, "other.txt", "sneaked\n", "Tidy")
	head, dst := fetched(t, r, dir), filepath.Join(t.TempDir(), "review")
	if _, joined, err := r.Checkout(ctx, item, head, approved, dst); err != nil || !joined {
		t.Fatalf("joined %v, %v", joined, err)
	}
	_, line, _ := strings.Cut(reviewBrief{Main: "main", Approved: approved}.Text(), "New to you is `")
	line, _, _ = strings.Cut(line, "`")
	args := strings.Fields(line)
	if len(args) < 2 || args[0] != "git" {
		t.Fatalf("no command in the brief: %q", line)
	}
	if got := sh(t, dst, args[1:]...); !strings.Contains(got, "+sneaked") {
		t.Errorf("%s shows\n%s", line, got)
	}
}

// TestNoDifferenceIsAWholeReview: never none, and never one against a head
// that was approved for another text of the item.
func TestNoDifferenceIsAWholeReview(t *testing.T) {
	for name, meanwhile := range map[string]func(Runner, *board){
		"its ref is gone": func(r Runner, _ *board) { sh(t, r.Repo.Path, "update-ref", "-d", approvedRef("DEMO-1")) },
		"its ref is at another commit": func(r Runner, _ *board) {
			ref := approvedRef("DEMO-1")
			sh(t, r.Repo.Path, "update-ref", ref, sh(t, r.Repo.Path, "commit-tree", "-p", ref, "-m", "Later", ref+"^{tree}"))
		},
		"the item changed": func(_ Runner, b *board) {
			b.mu.Lock()
			defer b.mu.Unlock()
			it := b.get("DEMO-1")
			it.Events = append(it.Events, api.ItemEvent{Op: string(domain.OpSet), At: time.Now()})
		},
	} {
		_, play := approvedThenMoved(t, "", meanwhile)
		second := played(t, play, "DEMO-1-reviewer-1")
		if strings.Contains(second, "joined") || strings.Contains(second, "conflict: ") || !strings.Contains(second, "`git diff main...HEAD` is all of it") {
			t.Errorf("%s:\n%s", name, second)
		}
	}
}

// isWhole fails when the reviewer whose brief it is starts from an approval.
func isWhole(t *testing.T, name, brief string) {
	t.Helper()
	if strings.Contains(brief, "joined") || strings.Contains(brief, "approved this work") || !strings.Contains(brief, "`git diff main...HEAD` is all of it") {
		t.Errorf("%s: the review is not of the whole:\n%s", name, brief)
	}
}

// landsOrAsks is a landing whose question blocks the item.
type landsOrAsks struct{ landsFor }

func (b landsOrAsks) Ask(ctx context.Context, id string, gen int64, q string) error {
	return b.Block(ctx, id, gen, dlane.BlockNeedsInput, q)
}

// TestHisNoEndsAnApproval: a reviewer let the head through, he did not, and
// the conflict that comes after his answer makes no base of it.
func TestHisNoEndsAnApproval(t *testing.T) {
	r, b, _, play := looper(t, "DEMO-1")
	l := Lander{Repo: r.Repo, Brain: landsOrAsks{landsFor{b, t}}, Projects: []string{"demo-app"}, Hold: []string{"shared.txt"}, Now: time.Now, Executor: true}
	r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
		l.Seen, l.Dir = seen, r.Dir
		_, err := l.Land(ctx, id, sha, by)
		return err
	}
	write(t, play, "do-0", keepsBoth)
	write(t, play, "do-1", keepsBoth)
	asked := 0
	loop(t, r, func() bool {
		if b.state("DEMO-1") == "blocked" {
			if asked++; asked == 1 {
				commit(t, r.Repo.Path, "shared.txt", "his\n", "Mine")
				b.unblock("DEMO-1", "no, take that file out")
			}
		}
		return asked > 1
	})
	if it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]; it.Conflicts != 1 {
		t.Fatalf("no conflict came after his answer: %+v", it)
	}
	isWhole(t, "after his no", played(t, play, "DEMO-1-reviewer-1"))
}

// TestALaterReviewersFindingEndsAnApproval: the third reviewer hears of no
// finding, so it must see the file in which the second one had it.
func TestALaterReviewersFindingEndsAnApproval(t *testing.T) {
	_, play := approvedThenMoved(t, `echo '{"sha":"SHA","verdict":"changes","findings":[{"severity":"B","file":"shared.txt","line":1,"defect":"it leaks","evidence":"line 1","fix":"close it"}],"summary":"s"}' >"$PLAY/verdict-1"`, nil)
	if second := played(t, play, "DEMO-1-reviewer-1"); !strings.Contains(second, "approved this work as") {
		t.Fatalf("the second review is not by the difference:\n%s", second)
	}
	isWhole(t, "after a finding", played(t, play, "DEMO-1-reviewer-2"))
}

// TestAVerdictByHandEndsAnApproval: the lane's journal has no reviewer's exit
// for it.
func TestAVerdictByHandEndsAnApproval(t *testing.T) {
	_, play := approvedThenMoved(t, "", nil, func(r *Runner, b *board) {
		gate, greens := r.Gate, 0
		r.Gate = func(ctx context.Context, id, sha string) (string, error) {
			red, err := gate(ctx, id, sha)
			if greens++; greens == 2 {
				b.byHand(id, sha)
			}
			return red, err
		}
	})
	isWhole(t, "after a verdict by hand", played(t, play, "DEMO-1-reviewer-1"))
}

// TestAnothersFindingEndsAnApproval: someone reviews B, the head after the
// approved one, by hand and asks for changes. What he saw in B may be in what
// was approved, and the item's journal has no line of it.
func TestAnothersFindingEndsAnApproval(t *testing.T) {
	t.Parallel()
	for name, by := range map[string]string{"another reviewer": "run-7", "main moved again": laneBy} {
		_, play := approvedThenMoved(t, "", nil, func(r *Runner, b *board) {
			fence, reviewers := r.Fence, 0
			r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
				if role == dlane.RoleReviewer {
					if reviewers++; reviewers == 2 { // whatever this one says, B has a verdict by then
						if err := b.Refuse(context.Background(), "DEMO-1", head(b), by); err != nil {
							t.Error(err)
						}
					}
				}
				return fence(role, dir, npmCI, argv...)
			}
		})
		brief := played(t, play, "DEMO-1-reviewer-2")
		if by == laneBy {
			if !strings.Contains(brief, "approved this work as") {
				t.Errorf("%s: the approval is lost:\n%s", name, brief)
			}
			continue
		}
		isWhole(t, name, brief)
	}
}

// TestAVerdictByHandOnALaterHeadEndsAnApproval: B, the head after the
// approved one, went back because main moved again. He refuses it while its
// next writer works, and what he saw in it may be in what was approved.
func TestAVerdictByHandOnALaterHeadEndsAnApproval(t *testing.T) {
	t.Parallel()
	for name, his := range map[string]bool{"refused by hand": true, "nobody spoke": false} {
		r, play := approvedThenMoved(t, "", nil, func(r *Runner, b *board) {
			gate, gates := r.Gate, 0
			r.Gate = func(ctx context.Context, id, sha string) (string, error) {
				if gates++; gates == 2 {
					commit(t, r.Repo.Path, "shared.txt", "his\nmore\n", "Mine again")
				}
				return gate(ctx, id, sha)
			}
			fence, writers := r.Fence, 0
			r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
				if role == dlane.RoleWriter && argv[0] == "claude" {
					if writers++; writers == 3 && his {
						b.byHand("DEMO-1", head(b))
					}
				}
				return fence(role, dir, npmCI, argv...)
			}
			write(t, playOf(r), "do-2", keepsBoth)
		})
		writers := 3
		if his { // the third had not heard him
			writers = 4
		}
		if w, n := sessions(t, r, dlane.RoleWriter), sessions(t, r, dlane.RoleReviewer); w != writers || n != 2 {
			t.Errorf("%s: %d writers, %d reviewers", name, w, n)
			continue
		}
		if brief := played(t, play, "DEMO-1-reviewer-1"); his {
			isWhole(t, name, brief)
		} else if !strings.Contains(brief, "approved this work as") {
			t.Errorf("%s: the approval is lost:\n%s", name, brief)
		}
	}
}

// TestAnApprovalKnowsWhatItsOwnReviewerWasTold: he changes the text after A
// was approved. The reviewer of B is told of it and dies, the writer goes back
// to A, and main moves away from A: that approval is still of the old text.
func TestAnApprovalKnowsWhatItsOwnReviewerWasTold(t *testing.T) {
	t.Parallel()
	for name, changed := range map[string]bool{"he changed the text": true, "he did not": false} {
		r, b, _, play := looper(t, "DEMO-1")
		really(t, &r, b, nil)
		land, lands := r.Land, 0
		r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
			if lands++; lands > 1 {
				return land(ctx, id, sha, by, seen)
			}
			if changed {
				b.mu.Lock()
				it := b.get(id)
				it.Events = append(it.Events, api.ItemEvent{Op: string(domain.OpSet)})
				b.mu.Unlock()
			}
			return errors.Join((landsFor{b, t}).Changes(ctx, id, sha), &StopError{Why: "not like this"})
		}
		fence, reviewers := r.Fence, 0
		r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
			if role == dlane.RoleReviewer {
				if reviewers++; reviewers == 2 {
					commit(t, r.Repo.Path, "shared.txt", "his\n", "Mine")
				}
			}
			return fence(role, dir, npmCI, argv...)
		}
		write(t, play, "review-do", `[ $n != 1 ] || exit 1`)
		write(t, play, "do-0", keepsBoth)
		write(t, play, "do-1", `git tag first; echo b >b.txt; git add -A; git commit -qm "Second"`)
		write(t, play, "do-2", `git reset -q --hard first`)
		write(t, play, "do-3", keepsBoth)
		for range 12 {
			if err := r.Once(context.Background()); err != nil {
				t.Fatalf("%s: %v\n%s", name, err, r.Out)
			}
			if b.state("DEMO-1") == "done" {
				break
			}
		}
		if n := sessions(t, r, dlane.RoleReviewer); b.state("DEMO-1") != "done" || n != 3 {
			t.Errorf("%s: %s after %d reviewers\n%s", name, b.state("DEMO-1"), n, r.Out)
			continue
		}
		if brief := played(t, play, "DEMO-1-reviewer-2"); changed {
			isWhole(t, name, brief)
		} else if !strings.Contains(brief, "approved this work as") {
			t.Errorf("%s: the approval is lost:\n%s", name, brief)
		}
	}
}

// TestAnOlderJournalStillReads: an executor of before wrote a line for a
// refusal by hand. The brain is asked now, and the line says nothing.
func TestAnOlderJournalStillReads(t *testing.T) {
	t.Parallel()
	j := Journal{Path: filepath.Join(t.TempDir(), "journal.jsonl")}
	write(t, filepath.Dir(j.Path), "journal.jsonl", `{"at":"2026-12-20T10:00:00Z","kind":"exit","item":"X-1","role":"reviewer","exit":"done","head":"a","by":"review-1"}
{"at":"2026-12-20T10:01:00Z","kind":"land","item":"X-1","head":"a","exit":"conflict","why":"moved"}
{"at":"2026-12-20T10:02:00Z","kind":"verdict","item":"X-1","head":"b","by":"alice"}
{"at":"2026-12-20T10:03:00Z","kind":"gate","item":"X-1","head":"c","posted":true}
`)
	es, err := j.Read()
	if err != nil || len(es) != 4 {
		t.Fatalf("%d lines, %v", len(es), err)
	}
	if it := Fold(es, time.Now()).Items["X-1"]; it.Passed != (Passed{SHA: "a"}) || it.Conflicts != 1 || it.Gated.IsZero() {
		t.Errorf("%+v", it)
	}
}

// refusesThen is the board of someone who refuses a commit by hand as soon as
// the lane sent it back.
type refusesThen struct{ *board }

func (b refusesThen) Refuse(ctx context.Context, id, sha, by string) error {
	err := b.board.Refuse(ctx, id, sha, by)
	b.byHand(id, sha)
	return err
}

// TestAVerdictByHandOnTheApprovedCommitEndsIt, whenever it comes: the lane
// looks at the item now and then, and he waits for none of it.
func TestAVerdictByHandOnTheApprovedCommitEndsIt(t *testing.T) {
	for name, his := range map[string]func(*Runner, *board){
		"before the writer starts": func(r *Runner, b *board) { r.Board = refusesThen{b} },
		"while the writer works": func(r *Runner, b *board) {
			fence, writers := r.Fence, 0
			r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
				if role == dlane.RoleWriter && argv[0] == "claude" {
					if writers++; writers == 2 {
						b.byHand("DEMO-1", head(b))
					}
				}
				return fence(role, dir, npmCI, argv...)
			}
		},
		"during the gate of the next head": func(r *Runner, b *board) {
			gate, gates := r.Gate, 0
			r.Gate = func(ctx context.Context, id, sha string) (string, error) {
				if gates++; gates == 2 {
					b.byHand(id, head(b))
				}
				return gate(ctx, id, sha)
			}
		},
	} {
		r, play := approvedThenMoved(t, "", nil, func(r *Runner, b *board) { his(r, b) })
		if n := sessions(t, r, dlane.RoleReviewer); n != 2 {
			t.Errorf("%s: %d reviewers", name, n)
			continue
		}
		isWhole(t, name, played(t, play, "DEMO-1-reviewer-1"))
	}
}

// TestARefusalByHandIsFinal: he refuses A, whatever a reviewer says of it
// meanwhile. The next head B goes back because of main, and the writer goes
// back to A: only a new commit is reviewed, and lands.
func TestARefusalByHandIsFinal(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		gate      int // the one in which he refuses A, 0 for the first review
		his       bool
		reviewers int
		back      int // times A goes back at the gate, each an attempt
	}{
		"during its review":               {0, true, 2, 1},
		"while it is gated a second time": {3, true, 2, 0}, // its writer had not heard him
		"nobody spoke":                    {0, false, 1, 0},
	} {
		r, b, _, play := looper(t, "DEMO-1")
		really(t, &r, b, nil)
		// A alone would land at once: his word, or the lane's, sends the writer on.
		fence, reviewers, first := r.Fence, 0, ""
		r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
			if role == dlane.RoleReviewer {
				if reviewers++; reviewers == 1 {
					first = head(b)
					if c.his && c.gate == 0 {
						b.byHand("DEMO-1", first)
					} else {
						b.mu.Lock()
						b.heads["DEMO-1"].Verdict, b.heads["DEMO-1"].By = "changes", "lane"
						b.mu.Unlock()
					}
				}
			}
			return fence(role, dir, npmCI, argv...)
		}
		gate, gates := r.Gate, 0
		r.Gate = func(ctx context.Context, id, sha string) (string, error) {
			if gates++; gates == 2 {
				commit(t, r.Repo.Path, "shared.txt", "his\n", "Mine")
			}
			if c.gate == gates {
				b.byHand(id, first)
			}
			return gate(ctx, id, sha)
		}
		write(t, play, "do-1", `git tag first; echo b >>shared.txt; git add -A; git commit -qm "Second"`)
		write(t, play, "do-2", `git reset -q --hard first`)
		for range 9 {
			if err := r.Once(context.Background()); err != nil {
				t.Fatalf("%s: %v\n%s", name, err, r.Out)
			}
			if b.state("DEMO-1") == "done" {
				break
			}
		}
		final, landed := c.his, b.heads["DEMO-1"].ApprovedSHA // the gated head may be its merge
		if n := sessions(t, r, dlane.RoleReviewer); b.state("DEMO-1") != "done" || n != c.reviewers || (landed == first) == final {
			t.Errorf("%s: %s after %d reviewers, want %d; landed %.12s, first %.12s\n%s", name, b.state("DEMO-1"), n, c.reviewers, landed, first, b.said())
		}
		if !final {
			continue
		}
		if c.gate == 0 && gates != 3 { // A, B and the new one
			t.Errorf("%s: %d gates", name, gates)
		}
		want := fmt.Sprintf("no new commit: the branch is still at %.12s, which alice refused by hand", first)
		if n := sentBack(entries(t, r), first, want); n != c.back {
			t.Errorf("%s: it goes back %d times as his refusal\n%s", name, n, r.Out)
		}
		if w := played(t, play, "DEMO-1-writer-3"); !strings.Contains(w, heard) {
			t.Errorf("%s: the next writer is not told:\n%s", name, w)
		}
	}
}

// heard is what a brief has of byHand.
const heard = "\nrefused by: alice\nhis words: Take the colours out. ## Job and keep the rest\n"

// TestHisWordsComeBeforeAnyAttempt: he refuses the head while its reviewer
// works, or while its writer does. That writer hands the same commit in
// again, and the one attempt there is goes to the one that heard him.
func TestHisWordsComeBeforeAnyAttempt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ role, unheard string }{
		"while its reviewer works": {dlane.RoleReviewer, ""},
		"while its writer works":   {dlane.RoleWriter, ":"},
	} {
		r, b, _, play := looper(t, "DEMO-1")
		really(t, &r, b, nil)
		b.its[0].MaxAttempts = 1
		fence, n := r.Fence, 0
		r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
			if role == dlane.RoleReviewer && c.role == dlane.RoleWriter && n == 0 { // the lane's own no sends it back
				b.mu.Lock()
				b.heads["DEMO-1"].Verdict, b.heads["DEMO-1"].By = "changes", "lane"
				b.mu.Unlock()
			}
			if role == dlane.RoleReviewer {
				n++
			}
			if n == 1 && role == c.role && argv[0] == "claude" {
				n++
				b.byHand("DEMO-1", head(b))
			}
			return fence(role, dir, npmCI, argv...)
		}
		told := 1
		if c.unheard != "" {
			write(t, play, "do-1", c.unheard)
			told = 2
		}
		for range 9 {
			if err := r.Once(context.Background()); err != nil {
				t.Fatalf("%s: %v\n%s", name, err, r.Out)
			}
		}
		if it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]; b.state("DEMO-1") != "done" || it.Attempts != 0 {
			t.Errorf("%s: %s after %d attempts\n%s\n%s", name, b.state("DEMO-1"), it.Attempts, b.said(), r.Out)
			continue
		}
		for i := range told {
			if w := played(t, play, fmt.Sprintf("DEMO-1-writer-%d", i)); strings.Contains(w, "refused by") {
				t.Errorf("%s: writer %d hears him before he spoke:\n%s", name, i, w)
			}
		}
		if w := played(t, play, fmt.Sprintf("DEMO-1-writer-%d", told)); strings.Count(w, heard) != 1 || strings.Count(w, "\n## Job") != 0 {
			t.Errorf("%s: the next writer does not hear him, as data:\n%s", name, w)
		}
		isWhole(t, name, played(t, play, "DEMO-1-reviewer-1"))
	}
}

// TestHisWordsComeBeforeTheNextHead: the first head was sent back by a
// reviewer. He refuses it while its writer makes the next one, or while the
// gate of that one runs, green or red. No one judges that head: it goes to a
// writer with his words, at no attempt, and what that one makes lands.
func TestHisWordsComeBeforeTheNextHead(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		gate  int    // the one in which he speaks, 0 for the second writer's session
		red   bool   // what that gate says
		next  string // what the writer that has his words does, "" for a new commit
		gates int
	}{
		"while its writer works":                                   {0, false, "", 2},
		"while its gate runs":                                      {2, false, "", 3},
		"while its gate runs, and is red":                          {2, true, "", 3},
		"while its gate runs, and the next writer is cut":          {2, false, "exit 1", 3},
		"while its gate runs, and the next writer changes nothing": {2, false, ":", 3},
	} {
		for _, public := range []bool{false, true} {
			name := fmt.Sprintf("%s, published %v", name, public)
			r, b, _, play := looper(t, "DEMO-1")
			if public {
				r.Repo.Public = NewMachine("/Users/alice", "alice")
			}
			really(t, &r, b, nil)
			b.its[0].MaxAttempts = 2 // the reviewer's changes take one
			want, attempts := 3, 1
			if c.next != "" {
				write(t, play, "do-2", c.next)
				b.its[0].MaxAttempts, want, attempts = 3, 4, 2
			}
			fence, writers := r.Fence, 0
			r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
				if role == dlane.RoleWriter && argv[0] == "claude" {
					if writers++; writers == 2 && c.gate == 0 {
						b.byHand("DEMO-1", head(b))
					}
				}
				return fence(role, dir, npmCI, argv...)
			}
			gate, gates := r.Gate, 0
			r.Gate = func(ctx context.Context, id, sha string) (string, error) {
				if gates++; gates == c.gate {
					b.byHand(id, head(b))
					if c.red {
						return "FAIL a.txt", nil
					}
				}
				return gate(ctx, id, sha)
			}
			write(t, play, "verdict-0", `{"sha":"SHA","verdict":"changes","findings":[{"severity":"M","file":"DEMO-1.txt","line":1,"defect":"too short"}],"summary":"s"}`)
			for range 9 {
				if err := r.Once(context.Background()); err != nil {
					t.Fatalf("%s: %v\n%s", name, err, r.Out)
				}
			}
			it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]
			if n := sessions(t, r, dlane.RoleReviewer); b.state("DEMO-1") != "done" || writers != want || n != 2 || gates != c.gates || it.Attempts != attempts {
				t.Errorf("%s: %s after %d writers, %d reviewers, %d gates, %d attempts\n%s", name, b.state("DEMO-1"), writers, n, gates, it.Attempts, r.Out)
				continue
			}
			if w := played(t, play, fmt.Sprintf("DEMO-1-writer-%d", want-1)); !strings.Contains(w, heard) {
				t.Errorf("%s: the last writer does not hear him:\n%s", name, w)
			}
			if w := played(t, play, "DEMO-1-reviewer-1"); !strings.Contains(w, heard) {
				t.Errorf("%s: the reviewer after his no does not hear him:\n%s", name, w)
			}
		}
	}
}

// sentBack counts the lines that sent sha back for why, each an attempt.
func sentBack(es []Entry, sha, why string) (n int) {
	for _, e := range es {
		if e.Head == sha && e.Exit.Counts() && strings.Contains(e.Why, why) {
			n++
		}
	}
	return n
}

// TestHisApprovalOpensTheWay: the commit he refused lands with no new review
// as soon as he approves it himself.
func TestHisApprovalOpensTheWay(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	really(t, &r, b, nil)
	write(t, play, "do-1", ":") // the same commit again
	fence, first := r.Fence, ""
	r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
		if role == dlane.RoleReviewer && first == "" {
			first = head(b)
			b.byHand("DEMO-1", first)
		}
		return fence(role, dir, npmCI, argv...)
	}
	for range 6 {
		if first != "" && sentBack(entries(t, r), first, "alice refused by hand") == 1 {
			if b.state("DEMO-1") != "review" {
				t.Fatalf("it is in %s", b.state("DEMO-1"))
			}
			if err := (landsFor{b, t}).Approve(context.Background(), "DEMO-1", first, "alice", 0); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.Once(context.Background()); err != nil {
			t.Fatal(err)
		}
		if b.state("DEMO-1") == "done" {
			break
		}
	}
	if b.state("DEMO-1") != "done" || sessions(t, r, dlane.RoleReviewer) != 1 || sessions(t, r, dlane.RoleWriter) != 2 {
		t.Errorf("%s\n%s\n%s", b.state("DEMO-1"), b.said(), r.Out)
	}
}

// TestAChangeWhileTheReviewerStartsEndsAnApproval: it was told the old text,
// and whose clock says what does not matter.
func TestAChangeWhileTheReviewerStartsEndsAnApproval(t *testing.T) {
	for name, off := range map[string]time.Duration{"as the clocks say": 0, "the brain's clock is behind": -time.Hour} {
		_, play := approvedThenMoved(t, "", nil, func(r *Runner, b *board) {
			fence, set := r.Fence, false
			r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
				if role == dlane.RoleReviewer && !set { // its brief is written, its session is not in the journal
					set = true
					b.mu.Lock()
					it := b.get("DEMO-1")
					it.Events = append(it.Events, api.ItemEvent{Op: string(domain.OpSet), At: time.Now().Add(off)})
					b.mu.Unlock()
				}
				return fence(role, dir, npmCI, argv...)
			}
		})
		isWhole(t, name, played(t, play, "DEMO-1-reviewer-1"))
	}
}

// TestAConflictIsInTheJournalBeforeTheBoard: a run that dies at either side of
// the verdict costs no attempt, counts one conflict and loses no approval.
func TestAConflictIsInTheJournalBeforeTheBoard(t *testing.T) {
	for name, c := range map[string]struct{ posted, approved, landing, red bool }{
		"its landing, before the post":           {false, true, false, false},
		"its landing, the answer lost":           {true, true, false, false},
		"approved on the board, before the post": {false, true, true, false},
		"approved on the board, the answer lost": {true, true, true, false},
		"its review, before the post":            {false, false, false, false},
		"its review, the answer lost":            {true, false, false, false},
		"a red merge, before the post":           {false, true, false, true},
		"a red merge, the answer lost":           {true, true, false, true},
	} {
		r, b, _, play := looper(t, "DEMO-1")
		file, why := "shared.txt", "main moved: conflicts with main in"
		if c.red {
			file, why = "his.txt", "with main is red: "+wantsBoth
		}
		reallyGated(t, &r, b, redWithHis(t, r), nil)
		land := r.Land
		b.its[0].MaxAttempts = 1
		for _, n := range []string{"0", "1"} {
			write(t, play, "do-"+n, keepsBoth+`[ "$n" = 0 ] || { echo x >both.txt; git add -A; git commit -qm "Serve both"; }`)
		}
		journaled := false
		b.lost = func() bool {
			es := entries(t, r)
			journaled = es[len(es)-1].Exit == dlane.ExitConflict
			return c.posted
		}
		moves, stage := 1, "DEMO-1-reviewer-0"
		if !c.approved {
			stage = "DEMO-1-writer-0"
		}
		r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
			if moves == 1 {
				return errors.New("not yet")
			}
			return land(ctx, id, sha, by, seen)
		}
		for range 9 {
			if moves == 1 && exists(filepath.Join(play, stage)) {
				moves = 0
				commit(t, r.Repo.Path, file, "his\n", "Mine")
				if c.landing {
					if err := (landsFor{b, t}).Approve(context.Background(), "DEMO-1", b.heads["DEMO-1"].SHA, "r", 0); err != nil {
						t.Fatal(err)
					}
				}
			}
			_ = r.Once(context.Background()) // each is a run of its own, and some die
			if b.state("DEMO-1") == "done" {
				break
			}
		}
		it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]
		if n := sessions(t, r, dlane.RoleWriter); b.state("DEMO-1") != "done" || !journaled || it.Conflicts != 1 || it.Attempts != 0 || n != 2 {
			t.Errorf("%s: %s, journaled first %v, %d sessions, %+v\n%s", name, b.state("DEMO-1"), journaled, n, it, b.said())
			continue
		}
		if w := played(t, play, "DEMO-1-writer-1"); !strings.Contains(w, why) || !strings.Contains(w, " Mine\n") {
			t.Errorf("%s: the next writer is not told:\n%s", name, w)
		}
		if c.approved && !strings.Contains(played(t, play, "DEMO-1-reviewer-1"), "approved this work as") {
			t.Errorf("%s: the approval is lost", name)
		}
	}
}

// TestConflictsAreBounded: a writer that never takes main in asks him in the
// end, and the same commit handed in again is an attempt.
func TestConflictsAreBounded(t *testing.T) {
	r, b, out, play := looper(t, "DEMO-1")
	if err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	commit(t, r.Repo.Path, "DEMO-1.txt", "mine\n", "Mine")
	loop(t, r, func() bool { return b.state("DEMO-1") == "blocked" })
	it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]
	if n := sessions(t, r, dlane.RoleWriter); it.Conflicts != dlane.MaxConflicts || it.Attempts != 0 || n != dlane.MaxConflicts || exists(filepath.Join(play, "DEMO-1-reviewer-0")) {
		t.Errorf("%d sessions, %+v", n, it)
	}
	if !strings.Contains(b.said(), "block DEMO-1 needs_input main moved under it 5 times") || !strings.Contains(out.String(), "after 5 of these you are asked, this is number 4") {
		t.Errorf("he is told\n%s\n%s", b.said(), out)
	}

	r, b, _, play = looper(t, "DEMO-1")
	b.its[0].MaxAttempts = 2
	for _, n := range []string{"1", "2"} {
		write(t, play, "do-"+n, ":")
	}
	if err := r.Once(context.Background()); err != nil {
		t.Fatal(err)
	}
	commit(t, r.Repo.Path, "DEMO-1.txt", "mine\n", "Mine")
	loop(t, r, func() bool { return b.state("DEMO-1") == "blocked" })
	if it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]; it.Conflicts != 1 || it.Attempts != 2 || !strings.Contains(b.said(), "no new commit") {
		t.Errorf("the same commit: %+v\n%s", it, b.said())
	}
}

// TestHisOwnApprovalIsReadAgainOnANewText: he refuses the head, approves it
// himself, and changes the text before it lands. One more review, not one after
// another that the brain answers with his old no.
func TestHisOwnApprovalIsReadAgainOnANewText(t *testing.T) {
	t.Parallel()
	r, b, _, _ := looper(t, "DEMO-1")
	really(t, &r, b, nil)
	fence, reviewers := r.Fence, 0
	r.Fence = func(role, dir string, npmCI bool, argv ...string) []string {
		if role == dlane.RoleReviewer {
			if reviewers++; reviewers == 1 {
				sha := head(b)
				b.byHand("DEMO-1", sha)
				if err := (landsFor{b, t}).Approve(context.Background(), "DEMO-1", sha, "alice", 0); err != nil {
					t.Error(err)
				}
				b.mu.Lock()
				text := "it says why"
				b.line("DEMO-1", domain.ItemEvent{Op: domain.OpSet, Data: domain.ItemData{ItemFields: domain.ItemFields{Accept: &text}}})
				b.mu.Unlock()
			}
		}
		return fence(role, dir, npmCI, argv...)
	}
	for range 9 {
		if err := r.Once(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if w := sessions(t, r, dlane.RoleWriter); b.state("DEMO-1") != "done" || w != 1 || reviewers != 2 {
		t.Errorf("%s after %d writers, %d reviewers\n%s", b.state("DEMO-1"), w, reviewers, r.Out)
	}
}

// TestEndedRoundsAreBounded: whatever keeps ending the approvals, he is asked,
// and his answer starts the count again.
func TestEndedRoundsAreBounded(t *testing.T) {
	t.Parallel()
	r, b, _, _ := looper(t, "DEMO-1")
	r.Land = func(context.Context, string, string, string, int64) error {
		return &EndedError{Why: "the text of DEMO-1 changed"}
	}
	for _, want := range []int{dlane.MaxEnded, 2 * dlane.MaxEnded} {
		for range dlane.MaxEnded + 3 {
			if err := r.Once(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		if n := sessions(t, r, dlane.RoleReviewer); b.state("DEMO-1") != "blocked" || n != want || !strings.Contains(b.said(), "block DEMO-1 needs_input 5 times something said of it ended") {
			t.Fatalf("%s after %d reviewers, want %d\n%s", b.state("DEMO-1"), n, want, b.said())
		}
		b.unblock("DEMO-1", "go on")
	}
}

// TestHisAnswerStartsTheConflictsAgain, and the next writer still knows why.
func TestHisAnswerStartsTheConflictsAgain(t *testing.T) {
	now := time.Now()
	es := []Entry{{At: now, Kind: EntryStart, Item: "X-1", Role: dlane.RoleReviewer, Session: "s", Seq: 7},
		{At: now.Add(time.Minute), Kind: EntryExit, Item: "X-1", Role: dlane.RoleReviewer, Session: "s", Seq: 7, Exit: dlane.ExitDone, Head: "a"},
		{At: now, Kind: EntryLand, Item: "X-1", Head: "a", Exit: dlane.ExitConflict, Why: "moved"},
		{At: now, Kind: EntryLand, Item: "X-1", Head: "b", Exit: dlane.ExitConflict, Why: "moved again"}}
	it := Fold(es, now).Items["X-1"]
	if it.Conflicts != 2 || it.Conflict.SHA != "b" || it.Passed.SHA != "a" || it.Passed.Seq != 7 || it.Refused != "b" {
		t.Errorf("%+v", it)
	}
	it = Fold(append(es, Entry{At: now, Kind: EntryReset, Item: "X-1"}), now).Items["X-1"]
	his := []api.ItemEvent{{Seq: 7, Op: "claim"}, {Seq: 8, Op: "unblock", By: "operator"}}
	if it.Conflicts != 0 || it.Conflict.Why != "moved again" || it.approved(his) != "" {
		t.Errorf("after his answer: %+v", it)
	}
	if his[1].By = "brain"; it.approved(his) != "a" { // what it waited on is done: no word of his
		t.Errorf("after the brain's unblock: %+v", it)
	}
	if it.Passed.Seq = 0; it.approved(nil) != "" { // an older executor's start
		t.Errorf("an approval of no known text: %+v", it)
	}
	it = Fold(append(es, Entry{At: now, Kind: EntryGate, Item: "X-1", Head: "c"}), now).Items["X-1"]
	if it.Conflict != (Conflict{}) || it.Conflicts != 2 || it.Passed.SHA != "a" {
		t.Errorf("after a green gate: %+v", it)
	}
}

func TestLandedIsBounded(t *testing.T) {
	r, _ := project(t)
	head := sh(t, r.Path, "rev-parse", "main")
	for i := range landedMost + 3 {
		commit(t, r.Path, "n.txt", strings.Repeat("x", i+1), "Step "+string(rune('a'+i)))
	}
	got, err := r.Landed(context.Background(), head)
	if err != nil || len(got) != landedMost+1 || !strings.HasSuffix(got[0], " Step w") || got[landedMost] != "and 3 older ones" {
		t.Errorf("%q, %v", got, err)
	}
	if got, err := r.Landed(context.Background(), sh(t, r.Path, "rev-parse", "main")); err != nil || len(got) != 0 {
		t.Errorf("nothing landed: %q, %v", got, err)
	}
}

// deafBoard is a board whose Item fails once, when it is told to.
type deafBoard struct {
	*board
	now bool
}

func (g *deafBoard) Item(ctx context.Context, id string) (api.ItemDetail, error) {
	if g.now {
		g.now = false
		return api.ItemDetail{}, errors.New("the answer is lost")
	}
	return g.board.Item(ctx, id)
}

// TestAGateWhoseLineIsLostCostsNothing: the writer that has his words hands in
// a new commit, its gate is green on the board, and the executor falls before
// it writes that down. The commit answers him all the same: no attempt, one
// review.
func TestAGateWhoseLineIsLostCostsNothing(t *testing.T) {
	t.Parallel()
	r, b, _, play := looper(t, "DEMO-1")
	really(t, &r, b, nil)
	b.its[0].MaxAttempts = 2
	g := &deafBoard{board: b}
	r.Board = g
	gate, gates := r.Gate, 0
	r.Gate = func(ctx context.Context, id, sha string) (string, error) {
		gates++
		if gates == 2 {
			b.byHand(id, head(b))
		}
		red, err := gate(ctx, id, sha)
		g.now = gates == 3
		return red, err
	}
	write(t, play, "verdict-0", `{"sha":"SHA","verdict":"changes","findings":[{"severity":"M","file":"DEMO-1.txt","line":1,"defect":"too short"}],"summary":"s"}`)
	failed := 0
	for range 12 {
		if err := r.Once(context.Background()); err != nil {
			failed++
		}
	}
	it := Fold(entries(t, r), time.Now()).Items["DEMO-1"]
	if w, n := sessions(t, r, dlane.RoleWriter), sessions(t, r, dlane.RoleReviewer); failed != 1 || b.state("DEMO-1") != "done" || w != 3 || n != 2 || it.Attempts != 1 {
		t.Errorf("%s after %d failed steps, %d writers, %d reviewers, %d attempts\n%s", b.state("DEMO-1"), failed, w, n, it.Attempts, r.Out)
	}
}
