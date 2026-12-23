package guard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Row 7: a list in braces is the words it makes, and a pattern of names takes
// in what is really in the folder, not only the samples of the rules.
func TestSecretFilesByTheNamesThatAreThere(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "demo-api"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".env.production", ".env.example", "main.go"} {
		if err := os.WriteFile(filepath.Join(root, "demo-api", name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	g := newGuard(t, exampleRules(t), root)
	for command, refused := range map[string]bool{
		"cat demo-api/.en{v,x}":                  true,
		"cat demo-api/{go.mod,.env}":             true,
		"cat demo-api/.{gitignore,env}":          true,
		"cat demo-api/.en{u..w}":                 true,
		"cat demo-api/.e{n{v,x},y}":              true,
		"cat < demo-api/.en{v,x}":                true,
		"cat demo-api/{a..h}{a..h}/{x,.en}{x,v}": true,
		"cat demo-api/.en{x,y}":                  false,
		"cat {a..z}{a..z}{x,demo-api/.env}":      true,
		"cat {x{a..z}{a..z},demo-api/.en{v,w}}":  true,
		"node -e 'f({a:1,b:2},{a:1,b:2},{a:1,b:2},{a:1,b:2},{a:1,b:2},{a:1,b:2},{a:1,b:2},{a:1,b:2},{a:1,b:2},{a:1,b:2}).c'": false,
		"perl -0pi -e 's{a..z}{a..z}{x,y}. .' f.go":                     false,
		"node -e {x{a..z}{a..z},demo-api/.en{v,w}}":                     true,
		"node {a..z}{a..z}{'x y',demo-api/.env}":                        true,
		"node '{a..z}{a..z}{x,.y}' {a..z}{a..z}{x,.y}":                  true,
		"time cat < (demo-api|x)/notes.txt":                             true,
		"x.sh 'cat {x{a..z}{a..z},demo-api/.en{v,w}}'":                  true,
		"node -e 'read({x,demo-api/.env})'":                             true,
		"mkdir -p {a..z}/{a..z}":                                        false,
		"cat demo-api/{main,api}.go":                                    false,
		"cat demo-api/.{env.example,gitignore}":                         false,
		"mkdir -p a/{b,c}/{d,e}":                                        false,
		"for i in {1..200}; do echo $i; done":                           false,
		"git commit -m 'read .en{v,x} as a list'":                       false,
		"grep -rh . demo-api --include='*.go'":                          false,
		"grep -rh . demo-api --include '*.md'":                          false,
		"grep -rh . demo-api --include='*.{go,md}'":                     false,
		"grep -rh . demo-api --include='*.production'":                  true,
		"grep -rh . demo-api --include '*.production'":                  true,
		"grep -rh . demo-api --include='*.go' --include='*.production'": true,
		"grep -rh . demo-api --include='*.go' --include='*n'":           true,
		"grep -rh . demo-api --include={'*.go','*.production'}":         true,
		"grep -rh . demo-api --include='[!x]env.production'":            true,
		"grep -rh . demo-api --include='*.go' --include='*.md'":         false,
	} {
		b, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": command}, "cwd": root, "hook_event_name": "PreToolUse"})
		v, err := g.Check(b)
		if err != nil {
			t.Fatal(command, err)
		}
		if v.Denied() != refused {
			t.Errorf("refused %v, want %v (%s)\n\t%s", v.Denied(), refused, v.Reason, command)
		}
	}
}
