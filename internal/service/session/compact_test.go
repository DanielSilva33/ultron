package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const goodSummary = `## Decision in progress
Choosing the lease shape; insert-then-lock is ahead.

## Pending asks
- Is a 30 minute window right?

## Exact identifiers
- X-8, branch item/X-8-lease, 3ccf5a0

## Unverified
- that compaction keeps the session id
`

func TestCompactInstructionsAreFixedAndSmall(t *testing.T) {
	if n := strings.Count(CompactInstructions, "\n"); n > MaxSummaryLines {
		t.Errorf("the instructions are %d lines", n)
	}
	for _, want := range append([]string{"at most 40 lines", "Carry no permission", "Keep every prohibition", "quoted word for word", "It stays in force; only grants are left out", "The state of record is the Ultron brief"}, SummaryHeadings...) {
		if !strings.Contains(CompactInstructions, want) {
			t.Errorf("instructions lack %q", want)
		}
	}
	for _, h := range SummaryHeadings {
		if !strings.Contains(CompactInstructions, "\n## "+h+"\n") {
			t.Errorf("heading %q is not given as a heading", h)
		}
	}
}

func TestCheckSummary(t *testing.T) {
	long := goodSummary + strings.Repeat("- one more line\n", 40)
	for name, tc := range map[string]struct{ summary, want string }{
		"good":                 {goodSummary, ""},
		"bold, numbered heads": {"**1. Decision in progress**\nx\n2) PENDING ASKS:\ny\n### Exact identifiers\nz\nUnverified\n- w\n", ""},
		"a heading missing":    {strings.Replace(goodSummary, "## Unverified", "## Other", 1), "missing heading: Unverified"},
		"two missing":          {"## Decision in progress\nx\n## Exact identifiers\ny\n", "missing heading: Pending asks; missing heading: Unverified"},
		"too long":             {long, "48 lines, asked for at most 40"},
		"empty":                {" \n\n", "empty summary"},
		"prose only":           {"The user asked for a lease table.", "missing heading: Decision in progress; missing heading: Pending asks; missing heading: Exact identifiers; missing heading: Unverified"},
	} {
		if got := CheckSummary(tc.summary); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	// The boundary: 40 lines pass, 41 do not.
	at := goodSummary + strings.Repeat("- pad\n", MaxSummaryLines-strings.Count(strings.ReplaceAll(goodSummary, "\n\n", "\n"), "\n"))
	if got := CheckSummary(at); got != "" {
		t.Errorf("40 lines: %q", got)
	}
	if got := CheckSummary(at + "- pad\n"); got != "41 lines, asked for at most 40" {
		t.Errorf("41 lines: %q", got)
	}
}

// Only the session that holds the role gets the instructions and has its
// summary checked.
func TestCompactHooksOnlyForTheHolder(t *testing.T) {
	s, brain, p := fixture(t)
	if out := s.PreCompact(p, "sess-A"); out != "" {
		t.Errorf("no holder yet, PreCompact printed:\n%s", out)
	}
	wantBrief(t, "anchor", start(s, p, "sess-A", "startup"), "1", "sess-A")
	brain.set("sess-A", true)
	if out := s.PreCompact(p, "sess-A"); out != CompactInstructions {
		t.Errorf("the holder's PreCompact printed:\n%s", out)
	}
	for _, sess := range []string{"sess-B", ""} {
		if out := s.PreCompact(p, sess); out != "" {
			t.Errorf("session %q got the instructions:\n%s", sess, out)
		}
	}

	const canary = "CANARY-SUMMARY-TEXT"
	s.PostCompact(p, "sess-B", canary)
	if out := start(s, p, "sess-A", "compact"); strings.Contains(out, "Compaction summary") {
		t.Fatalf("another session's summary flagged the holder's brief:\n%s", out)
	}
	s.PostCompact(p, "sess-A", canary+"\n## Decision in progress\nx\n")
	out := start(s, p, "sess-A", "compact")
	if want := "HALT: off\nCompaction summary: degraded (missing heading: Pending asks; missing heading: Exact identifiers; missing heading: Unverified). Trust this brief and the files over it.\n"; !strings.Contains(out, want) {
		t.Fatalf("the brief does not say the summary is degraded:\n%s", out)
	}
	// Another session's summary, good or bad, is not the holder's verdict.
	s.PostCompact(p, "sess-B", goodSummary)
	if out := start(s, p, "sess-A", "compact"); !strings.Contains(out, "Compaction summary: degraded (missing heading: Pending asks;") {
		t.Fatalf("another session's summary cleared the holder's flag:\n%s", out)
	}
	// Only the verdict is kept.
	es, _ := os.ReadDir(filepath.Dir(s.Store.BriefPath(p.Slug)))
	for _, e := range es {
		if b, _ := os.ReadFile(filepath.Join(filepath.Dir(s.Store.BriefPath(p.Slug)), e.Name())); strings.Contains(string(b), canary) {
			t.Errorf("%s holds the summary text", e.Name())
		}
	}
	if len(es) == 0 || strings.Contains(out, canary) {
		t.Errorf("anchor: %d state files; canary in the brief: %v", len(es), strings.Contains(out, canary))
	}

	// The flag is the session's: a new session after /clear has no summary.
	s.SessionEnd(p, "sess-A")
	if out := start(s, p, "sess-C", "clear"); strings.Contains(out, "Compaction summary") {
		t.Errorf("a new session inherited the flag:\n%s", out)
	}
	// And a good summary clears it.
	s.PostCompact(p, "sess-C", "nothing useful")
	if out := start(s, p, "sess-C", "compact"); !strings.Contains(out, "Compaction summary: degraded (") {
		t.Fatalf("anchor: the flag is not set:\n%s", out)
	}
	s.PostCompact(p, "sess-C", goodSummary)
	if out := start(s, p, "sess-C", "compact"); strings.Contains(out, "Compaction summary") {
		t.Errorf("a good summary left the flag:\n%s", out)
	}
}
