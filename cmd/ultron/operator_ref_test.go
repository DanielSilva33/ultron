package main

import (
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// operatorGate is where cmd/ultron may name the operator class: the
// default file and the class check of tokens.go. A verb that needs the
// operator token calls operatorToken or operatorTokenFrom instead.
var operatorGate = map[string][]string{"tokens.go": {"operatorTokenFile", "isOperator", "operatorFlag"}}

// operatorFileRefs is where cmd/ultron may name operatorTokenFile: a verb
// that reads it directly skips the class check of operatorTokenFrom.
var operatorFileRefs = map[string][]string{"tokens.go": {"operatorTokenFile", "operatorToken"}, "card.go": {"pruneCmd"}}

// TE-01f's costCheck defaulted to the operator token and only a merge
// review caught it: any other reference fails here.
func TestOperatorClassOnlyInTheGate(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := gotoken.NewFileSet()
	gate, fileRefs := 0, 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn := "(package level)"
			if fd, ok := d.(*ast.FuncDecl); ok {
				fn = fd.Name.Name
			}
			ast.Inspect(d, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == "operatorTokenFile" {
					if slices.Contains(operatorFileRefs[name], fn) {
						fileRefs++
					} else {
						t.Errorf("%s: %s names operatorTokenFile outside %v", fset.Position(n.Pos()), fn, operatorFileRefs)
					}
					return false
				}
				if !namesOperator(n) {
					return true
				}
				if slices.Contains(operatorGate[name], fn) {
					gate++
				} else {
					t.Errorf("%s: %s names the operator class outside the gate (tokens.go)", fset.Position(n.Pos()), fn)
				}
				return false
			})
		}
	}
	if gate < 2 {
		t.Fatalf("found %d references in the gate, want 2: the scan is blind", gate)
	}
	if fileRefs < 3 {
		t.Fatalf("found %d allowed operatorTokenFile references, want 3: the scan is blind", fileRefs)
	}
}

// namesOperator matches domain.ClassOperator (any import name or a dot
// import) and a literal "operator" class.
func namesOperator(n ast.Node) bool {
	switch v := n.(type) {
	case *ast.SelectorExpr:
		return v.Sel.Name == "ClassOperator"
	case *ast.Ident:
		return v.Name == "ClassOperator"
	case *ast.BasicLit:
		s, err := strconv.Unquote(v.Value)
		return v.Kind == gotoken.STRING && err == nil && s == "operator"
	}
	return false
}
