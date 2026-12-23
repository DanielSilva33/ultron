package guard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The words of a call are a command where the body of the function or a -- says
// so, and data everywhere else.
func TestWhereTheWordsOfACallBegin(t *testing.T) {
	root := t.TempDir()
	api := filepath.Join(root, "demo-api")
	if err := os.MkdirAll(filepath.Join(root, ".worktrees", "demo-api", "A"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(api, 0o755); err != nil {
		t.Fatal(err)
	}
	g := newGuard(t, exampleRules(t), root)
	for command, refused := range map[string]bool{
		`step() { echo "$1"; shift; "$@"; }; step deploy railway up`: true, `f() { "$@"; }; f codex`: true, `f() { "$@"; }; f git commit -m x`: true,
		`f() { "$@"; }; f mytool make run`: true, `f() { shift; "$@"; }; f a make run`: true, `f() { shift 2; "$@"; }; f a b codex`: true, `f() { "${@:2}"; }; f a make run`: true,
		`f() { [ -n "$1" ] && shift; "$@"; }; f codex`: true, `f() { [ -n "$1" ] && shift; "$@"; }; f x codex`: true, `f() { if true; then shift; fi; "$@"; }; f codex`: true,
		`f() { while [ $# -gt 0 ]; do "$1"; shift; done; }; f ls codex`: true, `f() { for c in "$@"; do $c; done; }; f ls codex`: true, `f() { for c; do $c; done; }; f ls codex`: true,
		`f() { local n=$1; shift; if "$@"; then true; fi; }; f label make run`: true, `f() { out=$("$@" 2>&1); }; f codex`: true, `f() { timeout 5 "$@"; }; f codex`: true,
		`f() { flock /tmp/l "$@"; }; f codex`: true, `f() { find . -exec "$@" {} +; }; f codex`: true, `f() { a=(timeout "$@"); "${a[@]}"; }; f codex`: true, `f() { c=$1; $c; }; f codex`: true,
		`f() { set -- time "$@"; "$@"; }; f codex`: true, `f() { eval "$1"; }; f 'make run'`: true, `f() { eval "true && $1"; }; f 'make run'`: true, `f() { sh -c "$*"; }; f codex`: true, `f() { trap "$1" EXIT; }; f 'make run'`: true,
		`f() { "$1"; }; f codex`: true, `f() { ${1:-ls}; }; f codex`: true, `f() { watch "$1"; }; f 'make run'`: true,
		`f() ("$@"); f codex`: true, `f() "$@"; f codex`: true, `function f { "$@"; }; f codex`: true, `function f() { "$@"; }; f codex`: true, `f g() { "$@"; }; g codex`: true, `f() { "$@" }; f codex`: true,
		`a() { "$@"; }; b() { a "$@"; }; b codex`: true, `b() { a "$@"; }; a() { "$@"; }; b codex`: true, `b() { a x "$@"; }; a() { shift; "$@"; }; b codex`: true,
		`true() { "$@"; }; true codex`: true, `ls() { "$@"; }; ls make run`: true, `f() { ls "$@"; }; f() { "$@"; }; f codex`: true, `eval 'f() { "$@"; }'; f codex`: true, `f() { "$@"; }; x=$(f codex)`: true,

		`f() { ls "$@"; }; f codex`: false, `f() { python3 nc.py "$@"; }; f internal/lane.go 'a = 6' ultron docs`: false, `f() { echo "$1"; shift; "$@"; }; f codex`: false,
		`f() { echo "$1"; shift; "$@"; }; f 'make run' ls`: false, `f() { shift 2; "$@"; }; f a 'make run' ls codex`: false, `f() { grep -c "$1" x; }; f 'make run'`: false,
		`f() { "$@"; }; f echo codex`: false, `f() { "$@"; }; f python3 x.py make run`: false, `f() { local d=$1; cd "$d" && ls; }; f codex`: false, `f() { awk '{print $1}' x; }; f codex`: false,
		`f() { ls "$1"; }; h() { "$@"; }; f codex`: false, `sh -c 'f() { "$@"; }'; f codex`: false, `f() { local a=("$@"); echo "${a[@]}"; }; f codex`: false,
		`f() { "$@"; }; API_DIR={tree} f serve-demo-api.sh`: false, `f() { "$@"; }; API_DIR=/tmp f serve-demo-api.sh`: true,

		`d() { c x "$@"; }; c() { shift; b x "$@"; }; b() { shift; a x "$@"; }; a() { shift; "$@"; }; d codex`: true, `run() { ls x > /tmp/$1.txt; }; f() { run $1; }; f codex`: false,
		// a function that runs none of its words, and a name that holds another word
		`run() { ls x > /tmp/$1.txt; }; nc() { label=$1; expr=$2; perl -0pi -e "$expr" x; run $label; }; nc one "s/(make run|x)/\$1/"`: false,
		`f() { a=$1; c=$2; echo "$a"; $c; }; f 'make run' ls`:                                                                          false, `f() { a=$1; c=$2; echo "$a"; $c; }; f ls codex`: true, `f() { mytool "$1"; }; f 's/(a|b)/make run/'`: false,
		`f() { shift; c=$1; $c; }; f a codex`: true, `f() { a=$1; b=$a; $b; }; f codex`: true, `f() { c="$1 x"; $c; }; f codex`: true, `f() { if true; then c=$1; else c=$2; fi; $c; }; f codex ls`: true,

		`mise exec -- railway up`: true, `doppler run -- vercel deploy`: true, `doppler run -- codex`: true, `mytool a b -- make run`: true, `npm exec -- railway up`: true, `pnpm exec -- vercel deploy`: true,
		`trash -- codex`: false, `cargo test -- codex`: false, `npm run x -- make run`: false, `mytool a b make run`: false, `go vet -- make run`: false,
	} {
		v, err := g.Check(bashCall(strings.ReplaceAll(command, "{tree}", filepath.Join(root, ".worktrees", "demo-api", "A")), "backend-dev", api))
		if err != nil || v.Denied() != refused {
			t.Errorf("%q: refused %v, want %v: %s %v", command, v.Denied(), refused, v.Reason, err)
		}
	}
}

// A call of many words through a function that calls itself is still answered.
func TestAFunctionOfManyWordsIsRead(t *testing.T) {
	g := newGuard(t, exampleRules(t), t.TempDir())
	for _, body := range []string{`"$@"`, `shift; "$@"`, `f "$@"`, `for c in "$@"; do $c; done`} {
		v, err := g.Check(bashCall("f() { "+body+"; }; f "+strings.Repeat("f ", 400)+"codex", "", g.Root))
		if err != nil || body == `"$@"` && !v.Denied() {
			t.Errorf("%s: refused %v %v", body, v.Denied(), err)
		}
	}
}
