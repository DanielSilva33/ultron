package mdchunk

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func para(i, words int) string {
	return strings.TrimSpace(strings.Repeat(fmt.Sprintf("word%d ", i), words))
}

func TestPiecesKeepsAShortSectionWhole(t *testing.T) {
	s := "## Short\n" + para(1, 100)
	if got := Pieces(s); len(got) != 1 || got[0] != s {
		t.Fatalf("pieces %q", got)
	}
}

// Every piece is within the cap, no word is lost or repeated, and the parts
// are about even (two of ~200 for a ~420-token section, not 380 and 40).
func TestPiecesCapsAndBalances(t *testing.T) {
	var ps []string
	for i := range 14 {
		ps = append(ps, para(i, 20)) // ~30 tokens each
	}
	s := "## Long\n" + strings.Join(ps, "\n\n")
	got := Pieces(s)
	if len(got) != 2 {
		t.Fatalf("%d pieces, want 2", len(got))
	}
	for _, p := range got {
		if n := EstimateTokens(p); n > MaxPieceTokens || n < 150 {
			t.Fatalf("piece of %d tokens: %q", n, p)
		}
	}
	if a, b := strings.Fields(s), strings.Fields(strings.Join(got, "\n")); strings.Join(a, " ") != strings.Join(b, " ") {
		t.Fatal("pieces do not concatenate back to the section's words")
	}
}

// A code block or a table that fits the cap stays in one piece, even where
// a blank line inside it or the balance target would cut it.
func TestPiecesKeepsFencesAndTablesWhole(t *testing.T) {
	code := "```go\n" + strings.Repeat("x := 1\n\n", 60) + "```"
	table := "| a | b |\n|---|---|\n" + strings.Repeat("| cell value | other value |\n", 25)
	s := "## Mixed\n" + para(1, 150) + "\n\n" + code + "\n\n" + para(2, 150) + "\n\n" + table + "\n\n" + para(3, 150)
	got := Pieces(s)
	var whole [2]bool
	for _, p := range got {
		if EstimateTokens(p) > MaxPieceTokens {
			t.Fatalf("piece over the cap: %d", EstimateTokens(p))
		}
		whole[0] = whole[0] || strings.Contains(p, code)
		whole[1] = whole[1] || strings.Contains(p, strings.TrimRight(table, "\n"))
	}
	if !whole[0] || !whole[1] {
		t.Fatalf("code whole %v, table whole %v in %d pieces", whole[0], whole[1], len(got))
	}
}

// A block over the cap is cut at line ends, and a line over the cap on a
// rune boundary.
func TestPiecesCutsOversizeBlocks(t *testing.T) {
	code := "```\n" + strings.Repeat("line of code here\n", 200) + "```"
	long := strings.Repeat("é", 2000)
	for _, s := range []string{"## Code\n" + code, "## Line\n" + long} {
		got := Pieces(s)
		if len(got) < 2 {
			t.Fatalf("%d pieces for %d bytes", len(got), len(s))
		}
		for _, p := range got {
			if EstimateTokens(p) > MaxPieceTokens {
				t.Fatalf("piece of %d tokens", EstimateTokens(p))
			}
			if !utf8.ValidString(p) {
				t.Fatal("piece cut inside a rune")
			}
		}
	}
}
