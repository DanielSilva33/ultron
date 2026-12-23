package scanner

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// Made up, in two halves so no scanner of this repo sees a whole one.
var (
	videoID  = "Zq8XvR2mN4" + "pL7tK9wY3bC6"
	checksum = strings.Repeat("9f86d081", 4) + strings.Repeat("884c7d65", 4)
	commit   = "3f2a9c1be07d" + "44a1b6c8e5f09d2b7a631c8e4f50"
)

func TestMaskDocHidesTheValueAndKeepsTheNote(t *testing.T) {
	for name, c := range map[string]struct {
		in, out string
		rules   []string
	}{
		"a link":        {"Posted today: https://video.example/w?v=" + videoID + "&t=3 at noon.", "Posted today: [hidden by entropy] at noon.", []string{"entropy"}},
		"a checksum":    {"The build " + checksum + " is live.", "The build [hidden by hex] is live.", []string{"hex"}},
		"both":          {"a " + checksum + "\n- b " + videoID + "\n- c", "a [hidden by hex]\n- b [hidden by entropy]\n- c", []string{"hex", "entropy"}},
		"glued text":    {"see `cut," + videoID + "§end` now", "see [hidden by entropy] now", []string{"entropy"}},
		"a table":       {"| cut | link | state |\n|---|---|---|\n| one | " + videoID + " | posted |\n| two | " + checksum + " | waiting |", "| cut | link | state |\n|---|---|---|\n| one | [hidden by entropy] | posted |\n| two | [hidden by hex] | waiting |", []string{"entropy", "hex"}},
		"a list":        {"- " + checksum + "\n- " + checksum + "\n- next: DEMO-12", "- [hidden by hex]\n- [hidden by hex]\n- next: DEMO-12", []string{"hex"}},
		"prose around":  {"The commit\n" + checksum + "\nis the last one of the day.", "The commit\n[hidden by hex]\nis the last one of the day.", []string{"hex"}},
		"a plan's id":   {"done at " + checksum + " ULT-21c | next: DEMO-050d", "done at [hidden by hex] ULT-21c | next: DEMO-050d", []string{"hex"}},
		"in brackets":   {"cut " + videoID + " (42s, posted)", "cut [hidden by entropy] (42s, posted)", []string{"entropy"}},
		"a blank line":  {checksum + "\n\nab12cd34 stays", "[hidden by hex]\n\nab12cd34 stays", []string{"hex"}},
		"a git commit":  {"merged as " + commit + " today", "merged as " + commit + " today", nil},
		"nothing there": {"Nothing\nto | hide `here`", "Nothing\nto | hide `here`", nil},
	} {
		out, rules, whole := MaskDoc(c.in)
		if out != c.out || !slices.Equal(rules, c.rules) || whole != "" {
			t.Errorf("%s: %q %v %q\nwant %q %v", name, out, rules, whole, c.out, c.rules)
		}
	}
}

// A sure rule hides the whole, also beside a guess.
func TestMaskDocLeavesASureRuleItsSection(t *testing.T) {
	for _, c := range Canaries() {
		if c.Rule == "entropy" || c.Rule == "hex" {
			continue
		}
		if out, _, whole := MaskDoc("token " + c.Value + " and " + checksum); whole != c.Rule || out != "" {
			t.Errorf("%s: %q %q", c.Name, whole, out)
		}
	}
	for s, want := range map[string]string{
		"password: hunter22\n\nbuild " + checksum: "assignment",
		// Only without its markup does it read as a key.
		"we deploy to AK**IA" + "ABCDEFGH** first": "aws",
	} {
		if _, _, whole := MaskDoc(s); whole != want {
			t.Errorf("%q: %q, want %q", s, whole, want)
		}
	}
}

// The prose skip of "pass:" wants a word before it, and here the mask took it.
func TestMaskDocReadsWhatItLeavesAgain(t *testing.T) {
	s := videoID + "x pass: marketing, app and docs"
	if rule := ScanDoc(s); rule != "entropy" {
		t.Fatalf("the fixture is flagged by %q", rule)
	}
	if _, _, whole := MaskDoc(s); whole != "assignment" {
		t.Errorf("whole = %q, want assignment", whole)
	}
}

// longest is the longest part of secret that s holds.
func longest(s, secret string) (n int) {
	for a := range secret {
		for a+n < len(secret) && strings.Contains(s, secret[a:a+n+1]) {
			n++
		}
	}
	return n
}

// cuts are the ways a value is written in two.
var cuts = map[string]func(a, b string) string{
	"line":       func(a, b string) string { return "It is the token " + a + "\n" + b + "\nand we use it." },
	"line, text": func(a, b string) string { return "It is the token " + a + "\n" + b + " and we use it." },
	"indent":     func(a, b string) string { return "- the token " + a + "\n  " + b + "\n- next" },
	"quote":      func(a, b string) string { return "> token " + a + "\n> " + b },
	"shell":      func(a, b string) string { return "```sh\nlogin token " + a + "\\\n  " + b + "\n```" },
	"zero width": func(a, b string) string { return "the token " + a + "\u200b\n" + b },
	"cell":       func(a, b string) string { return "| k | v | w |\n|---|---|---|\n| token | " + a + " | " + b + " |" },
	"tight cell": func(a, b string) string { return "|k|v|w|\n|---|---|---|\n|token|" + a + "|" + b + "|" },
	"bold":       func(a, b string) string { return "the token **" + a + "**" + b + " is it" },
	"code":       func(a, b string) string { return "the token `" + a + "``" + b + "` is it" },
	"item":       func(a, b string) string { return "Its token\n- " + a + "\n- " + b + "\n\nand we use it." },
	"blank":      func(a, b string) string { return "Its token\n\n" + a + "\n\n" + b + "\n\nand we use it." },
	"diff":       func(a, b string) string { return "```diff\n token\n+ " + a + "\n+ " + b + "\n```" },
	"break":      func(a, b string) string { return "the token " + a + "<br>" + b + " is it" },
}

// leftMax is what may stay of a value that was cut in two: the public head of
// a key's form ("sk_live_"), or a tail that reads as a word.
const leftMax = 8

func TestACanaryCutInTwoLeavesNoHalf(t *testing.T) {
	for _, c := range Canaries() {
		for name, write := range cuts {
			for i := 1; i < len(c.Value); i++ {
				s := write(c.Value[:i], c.Value[i:])
				out, _, whole := MaskDoc(s)
				if whole != "" {
					continue
				}
				if n := longest(out, c.Needle); n > leftMax {
					t.Errorf("%s cut at %d of %d, %s: %d characters stay", c.Name, i, len(c.Value), name, n)
				}
			}
		}
	}
}

// Rows and lines of short ids are no secret in pieces.
func TestShortIdsSideBySideStay(t *testing.T) {
	for _, s := range []string{
		"| DEMO-050d | ULT-21c | 2026-12-22 | a1b2c3d |\n| DEMO-051 | ULT-22 | 2026-12-23 | d4e5f6a |",
		"```\na1b2c3d\nd4e5f6a\n```",
		"see internal/edge/docindex2\ninternal/infra/scanner3 for more",
		"- a1b2c3d\n- d4e5f6a\n- b7c8d9e\n- f0a1b2c\n- d3e4f5a\n- b6c7d8e",
		"20261222\n\n20261223\n\n20261224\n\n20261225\n\n20261226",
		"- internal/edge\n- docindex2\n- scanner3",
		"- aB3xK9q\n- Zq8XvR2mN4pL7",
		"| aB3xK9q | Zq8XvR2mN4pL7 |",
		"video https://video.example/abc123DEF\nhttps://video.example/xyz789GHI",
	} {
		if out, rules, whole := MaskDoc(s); out != s || len(rules) > 0 || whole != "" {
			t.Errorf("%q: %q %v %q", s, out, rules, whole)
		}
	}
}

// Two ids alone in list items join to what reads like one token. They go, and
// what stands around them stays.
func TestIdsInAListTakeNothingElseWithThem(t *testing.T) {
	const list = "- dQw4w9WgXcQ\n- 9bZkp7q19f0\n- kJQP7kiw5Fk"
	out, rules, whole := MaskDoc("look at these:\n" + list + "\n\nwhich one stays?")
	if whole != "" || len(rules) == 0 || !strings.Contains(out, "look at these:") || !strings.Contains(out, "which one stays?") {
		t.Errorf("%q %v %q", out, rules, whole)
	}
	for _, id := range []string{"dQw4w9WgXcQ", "9bZkp7q19f0", "kJQP7kiw5Fk"} {
		if strings.Contains(out, id) {
			t.Errorf("%s stays: %q", id, out)
		}
	}
	rule, lines := Torn("look at these:\n" + list + "\nwhich one stays?")
	if want := map[int]string{1: "entropy", 2: "entropy", 3: "entropy"}; rule != "" || !maps.Equal(lines, want) {
		t.Errorf("%q %v, want %v", rule, lines, want)
	}
}

func TestMaskLine(t *testing.T) {
	for l, want := range map[string]string{
		"look at " + videoID + " and tell me":   "look at [hidden by entropy] and tell me",
		"build " + checksum + " is red":         "build [hidden by hex] is red",
		"a senha é gato22 e o hash " + checksum: "", // said beside it
		"nothing here":                          "",
		"key " + Canaries()[0].Value:            "",
		"session " + Canaries()[10].Value:       "", // a bare UUID is no guess in talk
	} {
		if out, ok := MaskLine(l); out != want && ok || ok != (want != "") {
			t.Errorf("%q: %q %v", l, out, ok)
		}
	}
	if m := Mark("entropy"); MarkRunes("a "+m+" b "+Mark("hex")) != len(m)+len(Mark("hex")) {
		t.Error("MarkRunes miscounts")
	}
}

func TestTornNamesWhatNoLineShows(t *testing.T) {
	c := Canaries()
	generic, uuid := c[9].Value, c[10].Value
	for s, want := range map[string]string{
		"it is\n" + generic[:16] + "\n" + generic[16:]: "entropy",
		"it is " + uuid[:18] + "\n" + uuid[18:]:        "uuid",
		"one " + checksum + " two\nand three":          "",
		"we use AK**IA" + "ABCDEFGH** here":            "aws", // only a reader sees it whole
		"first line\nsecond line":                      "",
	} {
		if got, lines := Torn(s); got != want || len(lines) > 0 {
			t.Errorf("%q: %q %v, want %q", s, got, lines, want)
		}
	}
	for s, want := range map[string]map[int]string{
		"so\n\nab12Cd\n" + generic + "\n" + checksum: {2: "entropy", 3: "entropy"},
		"ok\n" + checksum + "\nand three":            {0: "hex", 1: "hex"},
	} {
		if got, lines := Torn(s); got != "" || !maps.Equal(lines, want) {
			t.Errorf("%q: %q %v, want %v", s, got, lines, want)
		}
	}
}

func FuzzMaskDoc(f *testing.F) {
	f.Add("a " + videoID + "\nb|c `d`")
	f.Add("\u200b*|\n>\n" + checksum + "\xff")
	f.Fuzz(func(t *testing.T, s string) {
		out, rules, whole := MaskDoc(s)
		if whole == "" && ScanDoc(out) != "" {
			t.Fatalf("%q leaves %q, flagged by %q", s, out, ScanDoc(out))
		}
		if whole == "" && len(rules) == 0 && out != s {
			t.Fatalf("%q changed to %q", s, out)
		}
	})
}

// A half of small letters cannot be told from a word, so its place decides:
// alone on the next line it may be the rest of the value.
func TestAHalfThatReadsAsAWordHidesTheWhole(t *testing.T) {
	for s, want := range map[string]string{
		"it is " + videoID + "\nqzktmwab\nand we use it": "entropy",
		"it is\nqzktmwab\n" + videoID:                    "entropy",
		"it is " + videoID + "\nand we use it":           "",
		"it is " + videoID + "\nresult:\nit works":       "",
	} {
		if _, _, whole := MaskDoc(s); whole != want {
			t.Errorf("%q: %q, want %q", s, whole, want)
		}
	}
}

// What a person wrote out has no form a rule knows. Beside a guess the text
// was hidden before there was a mask, and it stays hidden when it names a
// credential.
func TestAGuessBesideTheNameOfACredentialHidesTheWhole(t *testing.T) {
	h := "- hash " + checksum + "\n"
	for _, s := range []string{
		h + "- senha do banco: gato123",
		h + "- as SENHAS: gato e rato",
		"| user | senha | hash |\n|---|---|---|\n| ana | gato123 | " + checksum + " |",
		h + "PIN 4821",
		h + "the card's pin is 4821",
		h + "seed phrase: gato rato pato",
		h + "Seed\n  phrase gato rato pato",
		h + "a frase de recuperação é gato rato pato",
		h + "mnemonic gato rato pato",
		h + "as palavras mnemônicas: gato rato pato",
		h + "recovery codes: ab12-cd34 ef56-gh78",
		h + "backup-code ab12-cd34",
		h + "códigos de recuperação ab12-cd34",
		h + "co\u0301digo de backup ab12-cd34",
		h + "Código de acesso 4821",
		h + "the **pass**word is gato",
		h + "the pass\u200bword is gato",
		h + "passwd gato, passphrase gato",
		h + "DB_PASSWORD gato",
		h + "senha2 gato",
		h + "the credentials are ana and gato",
		h + "o segredo do cofre, gato",
		h + "the client's secret, gato",
		h + "código 2FA 482913",
		h + "API key: hunter2canary",
		h + "chave da API: gato123",
	} {
		if out, rules, whole := MaskDoc(s); whole != "hex" || out != "" || rules != nil {
			t.Errorf("%q: %q %v %q", s, out, rules, whole)
		}
	}
	for _, s := range []string{
		h + "the token count and the key idea", // everywhere in these notes
		h + "opinion, spinning, passwortlos",   // whole words only
		h + "the seed of the test",
		"PIN 4821, no guess here",
	} {
		if _, _, whole := MaskDoc(s); whole != "" {
			t.Errorf("%q: %q", s, whole)
		}
	}
}

// A random piece of eight can be digits or capitals alone.
func TestDigitsOrCapitalsBesideAGuessAreAPieceOfIt(t *testing.T) {
	for s, want := range map[string]string{
		"it is " + videoID + " 48210393 now":        "it is [hidden by entropy] [hidden by entropy] now",
		"it is QZKTMWAB " + videoID + " now":        "it is [hidden by entropy] [hidden by entropy] now",
		"- " + videoID + "\n- 48210393.":            "- [hidden by entropy]\n- [hidden by entropy]",
		"it is " + videoID + " 4821 and UTC":        "it is [hidden by entropy] 4821 and UTC",
		"it is " + videoID + " 2026-12-22 QZKTMWAB": "it is [hidden by entropy] 2026-12-22 QZKTMWAB",
		"48210393\n48210394\n48210395\n48210396":    "48210393\n48210394\n48210395\n48210396",
		"| 20261222 | 20261223 | QZKTMWAB |":        "| 20261222 | 20261223 | QZKTMWAB |",
	} {
		if out, _, whole := MaskDoc(s); out != want || whole != "" {
			t.Errorf("%q: %q %q", s, out, whole)
		}
	}
}
