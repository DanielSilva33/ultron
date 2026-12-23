package lane

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
)

// claimed is a landing fixture whose lane keeps a journal, for a project
// that is published or not, and the kinds of what that journal holds.
func claimed(t *testing.T, published bool, name string) (Lander, *fakeBrain, string, string, func() []string) {
	t.Helper()
	l, b, head, tip := landing(t, name, "theirs\n")
	l.Dir, l.Needs = filepath.Join(t.TempDir(), "lane", "demo-app"), "v9" // not made yet, as on a first landing by hand
	if published {
		l.Repo.Public = NewMachine("/Users/alice", "alice")
	}
	return l, b, head, tip, func() (kinds []string) {
		es, err := journalOf(l.Dir).Read()
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range es {
			kinds = append(kinds, e.Kind+" "+e.Head)
		}
		return kinds
	}
}

// busy makes the next Advance of a head that brings local/notes.txt fail,
// and returns what takes that away.
func busy(t *testing.T, r Repo) (free func()) {
	t.Helper()
	write(t, r.Path, ".git/info/exclude", "local/\n")
	write(t, r.Path, "local/notes.txt", "his\n")
	return func() {
		if err := os.RemoveAll(filepath.Join(r.Path, "local")); err != nil {
			t.Fatal(err)
		}
	}
}

func each(t *testing.T, f func(t *testing.T, published bool)) {
	for name, published := range map[string]bool{"plain": false, "published": true} {
		t.Run(name, func(t *testing.T) { t.Parallel(); f(t, published) })
	}
}

var hisNo = &EndedError{Why: "alice asked for changes (line 7), and that ends every approval of DEMO-1 from before it"}

// M1: the approved head could not land (his checkout was busy), he asked for
// changes, and every read still names it approved, as a brain or a lane that
// works it out by commit would. The claim is what decides: main stays.
func TestRefusedAfterBusyDoesNotLand(t *testing.T) {
	t.Parallel()
	each(t, func(t *testing.T, published bool) {
		ctx := context.Background()
		l, b, head, tip, journal := claimed(t, published, "local/notes.txt")
		free := busy(t, l.Repo)
		if _, err := l.Land(ctx, item, head, "run-9"); !errors.Is(err, ErrBusy) {
			t.Fatalf("land: %v", err)
		}
		if got := journal(); !slices.Equal(got, []string{"claimed " + head}) {
			t.Fatalf("the claim is in the journal before main moves: %v", got)
		}
		free()
		b.no = hisNo
		_, err := l.Land(ctx, item, "", "")
		if ended := (*EndedError)(nil); !errors.As(err, &ended) || ended.Why != hisNo.Why {
			t.Errorf("land after his no: %v", err)
		}
		mainAt(t, l.Repo, tip)
		if want := []string{"approve run-9"}; !slices.Equal(b.posts, want) || b.claims != 2 {
			t.Errorf("posts %v, %d claims; want %v and 2", b.posts, b.claims, want)
		}
	})
}

// M2: he asks for changes after the landing's last read of the item. No
// verdict of the lane overrules that, and main does not move.
func TestRefusedAfterTheLastReadDoesNotLand(t *testing.T) {
	t.Parallel()
	each(t, func(t *testing.T, published bool) {
		ctx := context.Background()
		l, b, head, tip, journal := claimed(t, published, "b.txt")
		b.read = func(reads int) {
			if reads == 2 { // the last one: answered as approved, refused right after
				b.no = hisNo
			}
		}
		_, err := l.Land(ctx, item, head, "run-9")
		if ended := (*EndedError)(nil); !errors.As(err, &ended) || ended.Why != hisNo.Why {
			t.Errorf("land: %v", err)
		}
		if b.reads != 2 {
			t.Fatalf("%d reads of the head: the refusal did not come where the test puts it", b.reads)
		}
		mainAt(t, l.Repo, tip)
		if got := journal(); len(got) != 0 {
			t.Errorf("a claim the brain refused is in the journal: %v", got)
		}
	})
}

// An answer that does not come is no yes, and a brain from before the claim
// lands nothing by the old way: it is told which one the lane needs.
func TestNoClaimNoLanding(t *testing.T) {
	t.Parallel()
	each(t, func(t *testing.T, published bool) {
		ctx := context.Background()
		l, b, head, tip, journal := claimed(t, published, "b.txt")
		b.older = true // in review: it would not take the approval's seen, and that error names no version
		if _, err := l.Land(ctx, item, head, "run-9"); !errors.Is(err, ErrOldBrain) || len(b.posts) != 0 {
			t.Errorf("an older brain, before the approval: %v, posts %v", err, b.posts)
		}
		b.older, b.no = false, context.DeadlineExceeded
		if _, err := l.Land(ctx, item, head, "run-9"); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "main stays where it is") {
			t.Errorf("no answer: %v", err)
		}
		mainAt(t, l.Repo, tip)
		b.no, b.older, b.posts, b.claims = nil, true, nil, 0
		if _, err := l.Land(ctx, item, "", ""); !errors.Is(err, ErrOldBrain) || !strings.Contains(err.Error(), "the brain of v9 or newer") {
			t.Errorf("an older brain: %v", err)
		}
		mainAt(t, l.Repo, tip)
		if len(b.posts) != 0 || b.claims != 0 || len(journal()) != 0 {
			t.Errorf("an older brain was asked, or a claim noted: %v, %v", b.posts, journal())
		}
	})
}

// A run cut between the claim and the move, or between the move and the
// proof, ends in one landing or none, also when something was said after
// the claim: then the brain names no approved head any more.
func TestClaimSurvivesARestart(t *testing.T) {
	t.Parallel()
	late := func(b *fakeBrain) {
		b.head = api.GateHead{Project: "demo-app", State: "landing", SHA: b.head.SHA, Late: "too late for it: its landing was claimed before this"}
	}
	each(t, func(t *testing.T, published bool) {
		t.Run("cut before the move", func(t *testing.T) {
			ctx := context.Background()
			l, b, head, tip, _ := claimed(t, published, "local/notes.txt")
			free := busy(t, l.Repo)
			if _, err := l.Land(ctx, item, head, "run-9"); !errors.Is(err, ErrBusy) {
				t.Fatalf("land: %v", err)
			}
			free()
			was := b.head
			late(b)
			_, err := l.Land(ctx, item, "", "")
			if ended := (*EndedError)(nil); !errors.As(err, &ended) || !strings.Contains(ended.Why, "main never moved") {
				t.Errorf("said after the claim, main not moved: %v", err)
			}
			mainAt(t, l.Repo, tip)
			b.head = was // nothing was said: the same landing goes on
			if m, err := l.Land(ctx, item, "", ""); err != nil || m.Done {
				t.Fatalf("again: %+v, %v", m, err)
			}
			mainAt(t, l.Repo, head)
		})
		t.Run("cut before the proof", func(t *testing.T) {
			ctx := context.Background()
			l, b, head, _, _ := claimed(t, published, "b.txt")
			if _, err := l.Land(ctx, item, head, "run-9"); err != nil {
				t.Fatalf("land: %v", err)
			}
			late(b)
			posts, claims := len(b.posts), b.claims
			m, err := l.Land(ctx, item, "", "")
			if err != nil || !m.Done {
				t.Fatalf("main holds it, only the proof is left: %+v, %v", m, err)
			}
			if at, err := l.Claimed(item); err != nil || at != head {
				t.Errorf("the proof is of %q, %v, want %s", at, err, head)
			}
			if len(b.posts) != posts || b.claims != claims {
				t.Errorf("nothing is approved or claimed again: %v", b.posts[posts:])
			}
			l.Dir = "" // a lane that kept no journal cannot know
			if _, err := l.Land(ctx, item, "", ""); err == nil || !strings.Contains(err.Error(), "no approved head") {
				t.Errorf("with no journal: %v", err)
			}
		})
	})
}

// The journal's claim is open until that landing ends, by any way.
func TestFoldClaimed(t *testing.T) {
	t.Parallel()
	late := api.GateHead{State: "landing", Late: "too late"}
	open := []Entry{{Kind: EntryClaimed, Item: item, Head: "x"}}
	for name, c := range map[string]struct {
		after Entry
		want  string
	}{
		"open":     {Entry{Kind: EntryGate, Item: item, Head: "y"}, "x"},
		"landed":   {Entry{Kind: EntryLand, Item: item, Head: "x"}, ""},
		"conflict": {Entry{Kind: EntryLand, Item: item, Head: "x", Exit: "conflict"}, ""},
		"ended":    {Entry{Kind: EntryEnded, Item: item, Head: "x"}, ""},
	} {
		it := Fold(append(slices.Clone(open), c.after), now).Items[item]
		if it.claimed != c.want || it.late(late) != (c.want != "") {
			t.Errorf("%s: claimed %q, late %v", name, it.claimed, it.late(late))
		}
		if approved := (api.GateHead{State: "landing", ApprovedSHA: "x", Late: "too late"}); it.late(approved) {
			t.Errorf("%s: late with an approved head", name)
		}
	}
}

// M3: the task's text changes while the reviewer works, or while the hold
// question waits for him. The approval goes with the line its reviewer read
// the item at, so the brain ends it, and main does not move.
func TestTextChangedUnderAReviewDoesNotLand(t *testing.T) {
	t.Parallel()
	each(t, func(t *testing.T, published bool) {
		t.Run("while the reviewer works", func(t *testing.T) {
			ctx := context.Background()
			l, b, head, tip, _ := claimed(t, published, "b.txt")
			l.Seen, b.text = 5, 6
			_, err := l.Land(ctx, item, head, "run-9")
			if !errors.As(err, new(*EndedError)) || b.seen != 5 || b.claims != 0 {
				t.Errorf("land: %v, seen %d, %d claims", err, b.seen, b.claims)
			}
			mainAt(t, l.Repo, tip)
			l.Seen = 6 // a reviewer that read the text as it is now
			if _, err := l.Land(ctx, item, head, "run-10"); err != nil || b.seen != 6 {
				t.Errorf("read after the change: %v, seen %d", err, b.seen)
			}
			mainAt(t, l.Repo, head)
		})
		t.Run("while the hold question waits", func(t *testing.T) {
			ctx := context.Background()
			l, b, head, tip, _ := claimed(t, published, "package.json")
			l.Seen = 5
			if _, err := l.Land(ctx, item, head, "run-9"); !errors.As(err, new(*StopError)) || !slices.Equal(b.posts, []string{"ask"}) {
				t.Fatalf("held: %v, posts %v", err, b.posts)
			}
			b.text = 6
			b.answer("operator", "yes")
			_, err := l.Land(ctx, item, head, "run-9")
			if !errors.As(err, new(*EndedError)) || b.seen != 5 || b.claims != 0 {
				t.Errorf("after his yes: %v, seen %d, %d claims, posts %v", err, b.seen, b.claims, b.posts)
			}
			mainAt(t, l.Repo, tip)
		})
	})
}

// n6: a verdict carries the line its own reviewer started from, whoever
// started since. What the brain ended is judged anew.
func TestFoldJudgedBySession(t *testing.T) {
	t.Parallel()
	es := []Entry{
		{Kind: EntryStart, Item: item, Role: "reviewer", Session: "s2", Seq: 9},
		{Kind: EntryExit, Item: item, Role: "reviewer", Session: "s1", Seq: 5, Exit: "done", Head: "x", By: "review-s1"},
	}
	if j := Fold(es, now).Items[item].Judged; j.Seq != 5 || j.Verdict != "approve" {
		t.Errorf("its own: %+v", j)
	}
	es = append(es, Entry{Kind: EntryExit, Item: item, Role: "reviewer", Session: "s2", Exit: "done", Head: "x", By: "review-s2"})
	if j := Fold(es, now).Items[item].Judged; j.Seq != 0 {
		t.Errorf("an older executor's exit names no line: %+v", j)
	}
	es = append(es, Entry{Kind: EntryEnded, Item: item, Head: "x", Why: "the text changed"})
	if it := Fold(es, now).Items[item]; it.Judged != (Judged{}) || it.Passed != (Passed{}) || it.Attempts != 0 {
		t.Errorf("ended: %+v, attempts %d", it.Judged, it.Attempts)
	}
	es = append(es, Entry{Kind: EntryStart, Item: item, Role: "reviewer", Session: "s3", Seq: 12},
		Entry{Kind: EntryExit, Item: item, Role: "reviewer", Session: "s3", Seq: 12, Exit: "done", Head: "x", By: "review-s3"})
	if it := Fold(es, now).Items[item]; it.Judged.Seq != 12 {
		t.Errorf("judged anew: %+v", it.Judged)
	}
}

// TestTheLoopSeesALateNoThrough: the run is cut after main moved, and he
// refuses the head before the next one: only the proof is left, and no
// session is paid for it.
func TestTheLoopSeesALateNoThrough(t *testing.T) {
	r, b, _, _ := looper(t, "DEMO-1")
	really(t, &r, b, nil)
	land, lands := r.Land, 0
	r.Land = func(ctx context.Context, id, sha, by string, seen int64) error {
		if lands++; lands > 1 {
			return land(ctx, id, sha, by, seen)
		}
		l := Lander{Repo: r.Repo, Brain: landsFor{b, t}, Projects: []string{"demo-app"}, Now: time.Now, Executor: true, Dir: r.Dir, Seen: seen}
		if _, err := l.Land(ctx, id, sha, by); err != nil {
			t.Fatal(err)
		}
		b.byHand(id, sha)
		return context.Canceled
	}
	for range 5 {
		if err := r.Once(context.Background()); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	if w, n := sessions(t, r, dlane.RoleWriter), sessions(t, r, dlane.RoleReviewer); b.state("DEMO-1") != "done" || lands != 2 || w != 1 || n != 1 || len(b.claims) != 1 {
		t.Errorf("%s after %d landings, %d writers, %d reviewers, claims %q\n%s", b.state("DEMO-1"), lands, w, n, b.claims, r.Out)
	}
}

// TestAHeadIsHeardByItsOwnWriter: his no comes at line 7. The head on the
// board was made before it, and stays unheard whatever later writers do: one
// that is cut, one that asks him, one whose work never reaches the board.
func TestAHeadIsHeardByItsOwnWriter(t *testing.T) {
	t.Parallel()
	now := time.Now()
	done := func(session string, seq int64, exit dlane.Exit) Entry {
		return Entry{At: now, Kind: EntryExit, Item: "DEMO-1", Role: dlane.RoleWriter, Session: session, Exit: exit, Seq: seq}
	}
	gate := func(head string, exit dlane.Exit, posted bool) Entry {
		return Entry{At: now, Kind: EntryGate, Item: "DEMO-1", Head: head, Exit: exit, Posted: posted}
	}
	no := &api.GateRefusal{Line: 7}
	before := []Entry{done("a", 5, dlane.ExitDone), gate("yy", "", true)}
	for name, c := range map[string]struct {
		after []Entry
		head  string
		want  bool
	}{
		"nothing since":                          {nil, "yy", true},
		"a writer at its limit":                  {[]Entry{done("b", 9, dlane.ExitLimit)}, "yy", true},
		"a writer that was cut":                  {[]Entry{done("b", 9, dlane.ExitInterrupted)}, "yy", true},
		"a writer that crashed":                  {[]Entry{done("b", 9, dlane.ExitCrash)}, "yy", true},
		"a writer with a question":               {[]Entry{done("b", 9, dlane.ExitBlocked)}, "yy", true},
		"a writer that finished":                 {[]Entry{done("b", 9, dlane.ExitDone)}, "yy", true},
		"its head was refused before the board":  {[]Entry{done("b", 9, dlane.ExitDone), gate("zz", dlane.ExitGateRed, false)}, "yy", true},
		"it had no head":                         {[]Entry{done("b", 9, dlane.ExitDone), gate("", dlane.ExitGateRed, false)}, "yy", true},
		"its own head":                           {[]Entry{done("b", 9, dlane.ExitDone), gate("zz", "", true)}, "zz", false},
		"its head, and then one is cut":          {[]Entry{done("b", 9, dlane.ExitDone), gate("zz", "", true), done("c", 11, dlane.ExitLimit)}, "zz", false},
		"the same head from one who heard":       {[]Entry{done("b", 9, dlane.ExitDone), gate("yy", "", true)}, "yy", false},
		"the same head, sent back as no new one": {[]Entry{done("b", 9, dlane.ExitDone), gate("yy", dlane.ExitGateRed, false)}, "yy", true},
		"a head nobody of ours made":             {nil, "xx", true},
		"its head, whose gate lost its line":     {[]Entry{done("b", 9, dlane.ExitDone)}, "zz", false},
		"its head, after a reset":                {[]Entry{done("b", 9, dlane.ExitDone), gate("zz", "", true), {At: now, Kind: EntryReset, Item: "DEMO-1"}}, "zz", false},
		"its head, after a round that ended":     {[]Entry{done("b", 9, dlane.ExitDone), gate("zz", "", true), {At: now, Kind: EntryEnded, Item: "DEMO-1"}}, "zz", false},
		"a head from before his second no":       {[]Entry{done("b", 6, dlane.ExitDone), gate("zz", "", true)}, "zz", true},
	} {
		it := Fold(append(slices.Clone(before), c.after...), now).Items["DEMO-1"]
		if got := it.unheard(api.GateHead{SHA: c.head, Refused: no}); got != c.want {
			t.Errorf("%s: unheard %v, want %v", name, got, c.want)
		}
		if it.unheard(api.GateHead{SHA: c.head}) {
			t.Errorf("%s: unheard with no refusal", name)
		}
	}
}

// TestHisNoEndsTheBaseOfAReview by itself, with no line of the lane's own.
func TestHisNoEndsTheBaseOfAReview(t *testing.T) {
	t.Parallel()
	it := ItemTally{Passed: Passed{SHA: "aa", Seq: 3}}
	no := api.ItemEvent{Seq: 4, Op: string(domain.OpGit), By: string(domain.PrincipalBrain), Data: map[string]any{"refused_sha": "bb"}}
	if got := it.approved([]api.ItemEvent{no}); got != "" {
		t.Errorf("after his no: %q", got)
	}
	no.Seq = 2
	if got := it.approved([]api.ItemEvent{no}); got != "aa" {
		t.Errorf("a no from before the approval: %q", got)
	}
}
