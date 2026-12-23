package turns

import (
	"maps"
	"strings"
	"testing"
	"time"
)

// Lines a subagent or another session wrote into the main file are nobody's
// typing, and a dry run counts them by name alone.
func TestSidechainLinesAndMessagesAreNotTyped(t *testing.T) {
	side := map[string]any{"isSidechain": true}
	f := newFixture(t)
	lines := []string{
		f.line("user", "demo-app", "start the work", nil),
		f.line("assistant", "demo-app", text("The main answer."), nil),
		f.line("user", "demo-app", "SIDE-PROMPT for a subagent", side),
		f.line("assistant", "demo-app", text("SIDE-ANSWER of a subagent"), side),
		f.line("user", "demo-app", "Another session says:\n<cross-session-message from=\"x\">PEER-TEXT</cross-session-message>\nPEER-NOTE", nil),
		f.line("user", "demo-app", "<teammate-message id=1>PEER-TEXT</teammate-message> PEER-NOTE", nil),
		f.line("user", "demo-app", "<channel source=\"chat\">PEER-TEXT PEER-NOTE", nil),
		f.line("user", "demo-app", "<new-harness-tag>shape nobody listed", nil),
		f.line("user", "demo-app", "<Odd1$name>words", nil),
	}
	f.write("s-1.jsonl", lines...)
	st := f.run()
	got := f.brain.texts()
	for _, bad := range []string{"SIDE-", "PEER-"} {
		if strings.Contains(got, bad) {
			t.Errorf("%s was stored:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, "The main answer.") || st.Dropped["message"] != 3 || len(st.Leading) != 0 || st.Sidechain != 0 {
		t.Fatalf("stats %+v\n%s", st, got)
	}
	f.pass.Dry, f.pass.Dir = true, t.TempDir()
	st = f.run()
	want := map[string]TagCount{"teammate-message": {Dropped: 1}, "channel": {Dropped: 1}, "new-harness-tag": {Kept: 1}, "other": {Kept: 1}}
	if st.Sidechain != 2 || len(st.Leading) != len(want) {
		t.Fatalf("dry run = %+v, want 2 sidechain lines and %v", st, want)
	}
	for k, n := range want {
		if st.Leading[k] != n {
			t.Errorf("leading %s = %+v, want %+v", k, st.Leading[k], n)
		}
	}
}

// The shapes a dry run over real transcripts found, each with words after
// its block, which are the harness's too. A paste and a reminder may stand
// before a person's words.
func TestALineAHarnessOpensIsDroppedWhole(t *testing.T) {
	f := newFixture(t)
	f.pass.Dry = true
	want := map[string]TagCount{}
	var lines []string
	for _, tag := range []string{"task-notification", "command-name", "local-command-stdout", "bash-input", "bash-stdout"} {
		want[tag] = TagCount{Dropped: 3}
		lines = append(lines, f.line("user", "demo-app", "<"+tag+">BODY</"+tag+">", nil),
			f.line("user", "demo-app", "\n<"+tag+" id=\"1\">BODY</"+tag+">\nRead the output file to retrieve the result.", nil),
			f.line("user", "demo-app", "<"+tag+">BODY with no close", nil))
	}
	for _, tag := range []string{"pasted_content", "system-reminder"} {
		want[tag] = TagCount{Kept: 1}
		lines = append(lines, f.line("user", "demo-app", "<"+tag+">BODY</"+tag+">\nplease fix the login", nil))
	}
	f.write("s-1.jsonl", lines...)
	st := f.run()
	if !maps.Equal(st.Leading, want) || st.Dropped["notice"] != 15 || st.Projects["demo-app"] != 2 {
		t.Fatalf("leading %+v, dropped %v, kept %v\nwant %+v", st.Leading, st.Dropped, st.Projects, want)
	}
}

// A sidechain line still says where the session was.
func TestASidechainLineInADeniedFolderEndsTheSession(t *testing.T) {
	f := newFixture(t)
	f.write("s-1.jsonl",
		f.line("user", "lab", "side", map[string]any{"isSidechain": true}),
		f.line("user", "demo-app", "AFTER-TEXT", nil))
	if st := f.run(); len(f.brain.rows) != 0 || st.Dropped["denied"] != 1 {
		t.Fatalf("rows %d, stats %+v", len(f.brain.rows), st)
	}
}

// One huge prompt must not hold up the pass, nor the files after it.
func TestAHugePromptIsDroppedInBoundedTime(t *testing.T) {
	const pair = "<system-reminder>x</system-reminder>"
	f := newFixture(t)
	f.write("a.jsonl", f.line("user", "demo-app", "HUGE-TEXT "+strings.Repeat(pair, 100_000), nil),
		f.line("assistant", "demo-app", text("HUGE-TEXT "+strings.Repeat(pair, 100_000)), nil))
	f.write("b.jsonl", f.line("user", "demo-app", "LARGE-TEXT that is under the cap "+strings.Repeat(pair, maxRawText/len(pair)-2), nil),
		f.line("assistant", "demo-app", text("the next answer"), nil))
	start := time.Now()
	st := f.run()
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the pass took %s", d)
	}
	got := f.brain.texts()
	if st.Dropped["too-long"] != 2 || len(f.brain.rows) != 2 || strings.Contains(got, "HUGE-TEXT") || !strings.Contains(got, "LARGE-TEXT") {
		t.Fatalf("rows %d, dropped %v", len(f.brain.rows), st.Dropped)
	}
}
