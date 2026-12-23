package guard

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

const example = "../../../deploy/guard.example.json"

// hookCase is one call and what the guards this package replaces answered
// to it (exit code and sentence), with {root}, {tmp} and {home} for the folders.
type hookCase struct {
	Name    string          `json:"name"`
	Payload json.RawMessage `json:"payload"`
	Exit    int             `json:"exit"`
	Stderr  string          `json:"stderr"`
	Copied  bool            `json:"snapshot"`
}

func exampleRules(t testing.TB) []byte {
	t.Helper()
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newGuard(t testing.TB, rules []byte, root string) *Guard {
	t.Helper()
	r, err := Parse(rules)
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(r, root)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// loadCases fills the folders in and puts there the two big binaries the
// cases run: the guarded program under another name, and a stranger.
func loadCases(t testing.TB) (cases []hookCase, root string) {
	t.Helper()
	tmp := t.TempDir()
	root = filepath.Join(tmp, "root")
	for name, mark := range map[string]string{"helper": "path\tgithub.com/DanielSilva33/ultron/cmd/ultron\n", "other": "path\tdemo/cmd/other\n"} {
		if err := os.WriteFile(filepath.Join(tmp, name), append(make([]byte, 2_500_000), mark...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(root, "demo-api"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "demo-api", ".env.fixture"), nil, 0o600); err != nil { // empty: a checkout that holds one
		t.Fatal(err)
	}
	b, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.NewReplacer("{root}", root, "{tmp}", tmp, "{home}", home).Replace(string(b)))
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	return cases, root
}

// answer is c with the guard's own answer.
func answer(t testing.TB, g *Guard, c hookCase) hookCase {
	t.Helper()
	v, err := g.Check(c.Payload)
	if err != nil {
		t.Error(c.Name, err)
	}
	c.Exit, c.Stderr, c.Copied = 0, "", v.Snapshot != ""
	if v.Denied() {
		c.Exit, c.Stderr = 2, v.Sentence()
	}
	return c
}

func same(a, b hookCase) bool {
	return a.Exit == b.Exit && a.Stderr == b.Stderr && a.Copied == b.Copied
}

func TestCasesAnswerAsBefore(t *testing.T) {
	cases, root := loadCases(t)
	g := newGuard(t, exampleRules(t), root)
	refused := 0
	for _, c := range cases {
		if got := answer(t, g, c); !same(got, c) {
			t.Errorf("%s\n got %d %q copied=%v\nwant %d %q copied=%v", c.Name, got.Exit, got.Stderr, got.Copied, c.Exit, c.Stderr, c.Copied)
		}
		refused += c.Exit / 2
	}
	if len(cases) < 400 || refused < 150 || len(cases)-refused < 150 {
		t.Fatalf("%d cases, %d refused: the table lost its cases", len(cases), refused)
	}
}

// Every entry of the rules file is held by a case: without it, some answer
// changes. So a rule that stopped working cannot stay unseen.
func TestEveryRuleIsHeldByACase(t *testing.T) {
	cases, root := loadCases(t)
	var tree any
	if err := json.Unmarshal(exampleRules(t), &tree); err != nil {
		t.Fatal(err)
	}
	type file struct {
		without string
		rules   []byte
	}
	var files []file
	var walk func(at string, node any, set func(any))
	try := func(at string) {
		b, _ := json.Marshal(tree)
		files = append(files, file{at, b})
	}
	walk = func(at string, node any, set func(any)) {
		switch n := node.(type) {
		case map[string]any:
			for k, v := range n {
				delete(n, k)
				try(at + "." + k)
				n[k] = v
				walk(at+"."+k, v, func(x any) { n[k] = x })
			}
		case []any:
			for i, v := range n {
				set(append(append([]any{}, n[:i]...), n[i+1:]...))
				try(fmt.Sprintf("%s[%d] %.60v", at, i, v))
				set(n)
				walk(fmt.Sprintf("%s[%d]", at, i), v, func(x any) { n[i] = x })
			}
		}
	}
	walk("", tree, func(any) {})
	if len(files) < 250 {
		t.Fatalf("only %d entries tried", len(files))
	}
	held := func(f file) bool {
		r, err := Parse(f.rules)
		if err != nil {
			return true // the file is refused without it
		}
		g, _ := New(r, root)
		return slices.ContainsFunc(cases, func(c hookCase) bool { return !same(answer(t, g, c), c) })
	}
	const workers = 4
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := w; i < len(files); i += workers {
				if !held(files[i]) {
					t.Errorf("no case needs %s", files[i].without)
				}
			}
		})
	}
	wg.Wait()
}
