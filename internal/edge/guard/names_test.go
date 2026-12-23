package guard

import (
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// notRefusals are the calls whose text no caller is ever told as a refusal
// of its own: an error is told behind the head of the sentence it breaks.
var notRefusals = set("errors.New", "fmt.Errorf", "regexp.MustCompile", "strings.NewReplacer")

// notSentences are the functions that put a refusal together from others,
// and the lists that hold no refusal, each with the reason.
var notSentences = map[string]string{
	"broken":    "adds the way out behind a sentence; TestEveryRefusalHasAName breaks a guard for it",
	"sentences": "the names themselves",
}

// pieces are the texts that are only a part of a sentence, word for word.
var pieces = set(changed, gone, never, missing, unread, // of lockedReason and editedNote
	editedNote,                      // said beside a verdict
	"guard approve", "what X reads", // of approvalsReason
	"@@ line %d\n", // of a diff
	"git X", "git -C <repo> push [-u] X X<name>", "BLOCKED by X: X", "BLOCKED by ", brokenTail, OtherRule,
	"path\tX\n", "X X", "nothing (read-only role)", "ref: refs/heads/", "-s X", "-g X", // the names of shortcuts
	"', '")

var verbs = regexp.MustCompile(`%[a-z]`)

// TestNoRefusalInTheSourceIsWithoutAName walks the code instead of calling
// it: every text of two words or more in the package either has a name, or
// stands where no refusal can.
func TestNoRefusalInTheSourceIsWithoutAName(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset, consts, parsed := gotoken.NewFileSet(), map[string]ast.Expr{}, []*ast.File{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, f)
		for _, d := range f.Decls {
			if g, ok := d.(*ast.GenDecl); ok && g.Tok == gotoken.CONST {
				for _, s := range g.Specs {
					v := s.(*ast.ValueSpec)
					for i := range v.Values {
						consts[v.Names[i].Name] = v.Values[i]
					}
				}
			}
		}
	}
	names, found := NewNames(newGuard(t, exampleRules(t), t.TempDir()).Rules), 0
	var text func(e ast.Expr) string // what an expression spells, X for what only a run knows
	text = func(e ast.Expr) string {
		switch e := e.(type) {
		case *ast.BasicLit:
			if e.Kind == gotoken.STRING {
				s, _ := strconv.Unquote(e.Value)
				return s
			}
		case *ast.ParenExpr:
			return text(e.X)
		case *ast.BinaryExpr:
			if e.Op == gotoken.ADD {
				return text(e.X) + text(e.Y)
			}
		case *ast.Ident:
			if c, ok := consts[e.Name]; ok && (e.Obj == nil || e.Obj.Kind == ast.Con) { // not a variable of that name
				return text(c)
			}
		case *ast.CallExpr:
			switch called(e) {
			case "fmt.Sprintf":
				return verbs.ReplaceAllString(text(e.Args[0]), "X")
			case "fill", "strings.ReplaceAll", "strings.TrimSpace":
				return text(e.Args[0])
			}
		}
		return "X"
	}
	for _, f := range parsed {
		var look func(n ast.Node) bool
		look = func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ImportSpec, *ast.StructType:
				return false
			case *ast.FuncDecl:
				if notSentences[n.Name.Name] != "" {
					return false
				}
			case *ast.GenDecl:
				if n.Tok == gotoken.CONST {
					return false // asked where it is used
				}
			case *ast.ValueSpec:
				if notSentences[n.Names[0].Name] != "" {
					return false
				}
			case *ast.CallExpr:
				if notRefusals[called(n)] {
					return false
				}
			}
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			s := text(e)
			if pieces[s] {
				return false
			}
			if len(strings.Fields(s)) < 2 {
				return true
			}
			found++
			if names.Of(s) == OtherRule {
				t.Errorf("%s: no name for %q", fset.Position(n.Pos()), s)
			}
			if call, ok := n.(*ast.CallExpr); ok { // what is filled in may be worded here, too
				for _, a := range call.Args[1:] {
					ast.Inspect(a, look)
				}
			}
			return false
		}
		ast.Inspect(f, look)
	}
	if found < 55 {
		t.Errorf("only %d sentences were found: the walk lost its way", found)
	}
}

func called(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		if x, ok := f.X.(*ast.Ident); ok {
			return x.Name + "." + f.Sel.Name
		}
	}
	return ""
}
