package guard

import (
	"encoding/json"
	"path/filepath"
	"testing"
)

// reviewCases hold one rule of the guard each, under a short name that the
// comment above it explains, with a twin that must stay allowed. main: "" asks as
// the main session.
var reviewCases = []struct {
	rule, cwd, agent, command string
	refused                   bool
}{
	// L6: a folder named by a glob is one only the shell knows.
	{"L6", "", "", "cd demo-ap* && make run", true},
	{"L6", "", "", "make -C demo-ap* run", true},
	{"L6", "", "", "cd demo-ap? && go run ./cmd/api", true},
	{"L6", "", "backend-dev", "cd demo-ap* && git commit -m x", true},
	{"L6", "web/[slug]", "", "make run", false},
	{"L6", "web/[slug]", "backend-dev", "git status", false},
	{"L6", "", "", "cd demo-ap* && ls", false},
	// M2: a substitution runs in the folder before the cd it is a word of.
	{"M2", "demo-api", "", "cd /tmp $(git reset --hard)", true},
	{"M2", "demo-api", "", "cd /tmp < <(git reset --hard)", true},
	{"M2", "demo-api", "", "arch cd /tmp `git checkout -- .`", true},
	{"M2", "demo-api", "", "cd /tmp; echo $(git reset --hard)", true},
	{"M2", "", "", "cd /tmp $(git -C /tmp/w reset --hard)", false},
	// Replay: what comes before a cd is not in doubt when it only sets a name or makes a folder.
	{"replay", "demo-api", "", "mkdir -p /tmp/w && cd /tmp/w && ls\ngit reset --hard", true},
	{"replay", "demo-api", "", "D=/tmp/w && cd $D; git reset --hard", true},
	{"replay", "demo-api", "", "mkdir -p /tmp/w && ls x && cd /tmp/w; git reset --hard", true},
	{"replay", "demo-api", "", "mkdir /tmp/w && cd /tmp/w; git reset --hard", true},
	{"replay", "demo-api", "", "D=$(false) && cd /tmp/w; git reset --hard", true},
	{"replay", "demo-api", "", "! mkdir -p /tmp/w && cd /tmp/w; git reset --hard", true},
	{"replay", "demo-api", "", "mkdir -p /tmp/w >/no/x && cd /tmp/w; git reset --hard", true},
	{"replay", "demo-api", "", "mkdir -p /tmp/w || cd /tmp/w; git reset --hard", true},
	{"replay", "", "", "cd /tmp/w && R=$PWD/old; git -C $R reset --hard", false},
	{"replay", "demo-api", "", "R=$PWD; cd /tmp/w; git -C $R reset --hard", true},
	{"replay", "", "", "for w in a b; do git -C /tmp/$w reset --hard; done", false},
	{"replay", "", "", "for w in a demo-api; do git -C $w reset --hard; done", true},
	{"replay", "", "", "for w in a $X; do git -C $w reset --hard; done", true},
	{"replay", "", "", "for w in {demo-api,b}; do git -C $w reset --hard; done", true},
	{"replay", "", "", "for w in a b; do :; done; w=demo-api; git -C $w reset --hard", true},
	// M4: an arithmetic holds no heredoc, and a delimiter two shells read
	// differently hides what follows it.
	{"M4", "", "", "echo $[1<<2]\ncat demo-api/.env\n2]", true},
	{"M4", "", "", "for ((i=1<<2;i<5;i++)); do\ncat demo-api/.env\n2\ndone", true},
	{"M4", "", "", "cat <<$'E'\nx\nE\ncat demo-api/.env\n$E", true},
	{"M4", "", "", "cat <<E\"O\"F\nx\nEOF", true},
	{"M4", "", "", "for ((i=1<<3;i<9;i++)); do\necho $i\ndone", false},
	{"M4", "", "", "echo $[1<<2]\nls src", false},
	{"M4", "", "", "cat <<'EOF'\nx\nEOF\nls src", false},
	{"M4", "", "", "cat <<-\\EOF\n\tx\n\tEOF\nls src", false},
	{"M4", "", "", "cat << \"END OF IT\"\nx\nEND OF IT\nls src", false},
	// M3: a quote inside an arithmetic hides its end, and a text whose
	// quotes do not end is not read word by word.
	{"M3", "", "", "echo $(( $(echo ')))'; cat demo-api/.env) ))", true},
	{"M3", "", "", "echo $(( $(echo ')))'; git -C demo-api reset --hard) ))", true},
	{"M3", "", "", "echo $(( `echo ')))'; cat demo-api/.env` ))", true},
	{"M3", "", "", "echo \"$(case x { a) true } )\"; cat demo-api/.env; echo \"\"", true},
	{"M3", "", "", "echo \"$(case x { a) true } )\"; git -C demo-api reset --hard; echo \"\"", true},
	{"M3", "", "", "echo $(( 2 * (3 + 4) ))", false},
	{"M3", "", "", "echo $(( $(echo ')') + 1 )); ls src", false},
	{"M3", "", "", "x=$(( ${#a} + 1 )); echo \"$x\"", false},
	// M5: a word leaves a file out only as an option of a program that has
	// such an option.
	{"M5", "", "", "grep -v -- --exclude demo-api/.env", true},
	{"M5", "", "", "grep -ve --exclude demo-api/.env", true},
	{"M5", "", "", "for f in '!demo-api/.env'; do cat \"${f#!}\"; done", true},
	{"M5", "", "", "for f in ':!demo-api/.env'; do cat \"${f#:!}\"; done", true},
	{"M5", "", "", "diff --label --exclude demo-api/.env /dev/null", true},
	{"M5", "", "", "tar -cf --exclude demo-api/.env", true},
	{"M5", "demo-api", "", "grep -rn -- --exclude=.env .", true},
	{"M5", "", "", "grep -rn TODO --exclude .env src", false},
	{"M5", "", "", "grep -rn --exclude=.env TODO src", false},
	{"M5", "demo-api", "", "grep -rn --exclude=.env TODO .", false},
	{"M5", "", "", "rg TODO -g '!.env' src", false},
	{"M5", "", "", "rg TODO --glob='!.env' src", false},
	{"M5", "", "", "tar -czf /tmp/x.tgz --exclude .env --exclude node_modules src", false},
	{"M5", "", "", "rsync -a --exclude=.env src /tmp/x", false},
	{"M5", "", "", "git diff -- . ':!demo-api/.env'", false},
	{"M5", "", "", "git status -- ':(exclude).env'", false},
	// M1: a name set behind a test, in a block or in a subshell may hold
	// its other value, or none.
	{"M1", "demo-api", "", "[ -d /tmp/w ] && D=/tmp/w; git -C \"$D\" reset --hard", true},
	{"M1", "demo-api", "", "D=.; false && D=/tmp; cd $D && make run", true},
	{"M1", "demo-api", "", "D=.; false && D=/tmp; cd $D && go run ./cmd/api", true},
	{"M1", "demo-api", "", "D=.; false && D=/tmp; arch cd $D; make run", true},
	{"M1", "demo-api", "backend-dev", "D=.; false && D=/tmp; git -C $D commit -m x", true},
	{"M1", "", "", "X=demo-api; false && X=.worktrees/demo-api/A; API_DIR=$X ./bin/serve-demo-api.sh", true},
	{"M1", "demo-api", "", "if false; then D=/tmp; fi; git -C \"$D\" reset --hard", true},
	{"M1", "demo-api", "", "(D=/tmp); git -C \"$D\" reset --hard", true},
	{"M1", "demo-api", "", "true || D=/tmp && git -C \"$D\" reset --hard", true},
	{"M1", "demo-api", "", "false && D=/tmp || git -C \"$D\" reset --hard", true},
	{"M1", "demo-api", "", "D=/tmp/w; git -C \"$D\" reset --hard", false},
	{"M1", "demo-api", "", "[ -d /tmp/w ] && D=/tmp/w && git -C \"$D\" reset --hard", false},
	{"M1", "demo-api", "", "if true; then D=/tmp/w; git -C \"$D\" reset --hard; fi", false},
	{"M1", "demo-api", "", "(D=/tmp/w; git -C \"$D\" reset --hard)", false},
	{"M1", "demo-api", "", "if true; then true; fi; D=/tmp/w; git -C \"$D\" reset --hard", false},
	{"M1", "demo-api", "", "D=/tmp; cd $D && make run", false},
	{"M1", "", "", "X=.worktrees/demo-api/A; API_DIR=$X ./bin/serve-demo-api.sh", false},
	{"M1", "", "", "true && D=/tmp/w; ls $D", false},
	// Same round: make reads -C its own way, a continued line keeps its
	// place, and code passes through every pipe.
	{"same", "demo-api", "", "make -WC run build", true},
	{"same", "demo-api", "", "make -C /tmp/w build", false},
	{"same", "", "", "echo x \\\n# <<EOF\ncat demo-api/.env\nEOF", true},
	{"same", "", "", "echo x \\\n  y\nls src", false},
	{"same", "", "", "echo 'cat demo-api/.env' | cat | sh", true},
	{"same", "demo-api", "", "echo 'git reset --hard' | cat | tee /dev/null | sh", true},
	{"same", "", "", "echo 'ls src' | cat | sh", false},
	// Row 9: a cd that may not have run, or ran in a subshell, leaves the
	// folder the command began in among the possible ones.
	{"R9", "demo-api", "", "[ -d /tmp/w ] && cd /tmp/w; git reset --hard", true},
	{"R9", "demo-api", "", "cd /tmp | cat; git reset --hard", true},
	{"R9", "demo-api", "", "cd /tmp & git reset --hard", true},
	{"R9", "demo-api", "", "true | cd /tmp; git reset --hard", true},
	{"R9", "demo-api", "", "(cd /tmp/w); git reset --hard", true},
	{"R9", "demo-api", "", "if true; then cd /tmp/w; fi; git reset --hard", true},
	{"R9", "demo-api", "", "if true; then cd /tmp/w; else git reset --hard; fi", true},
	{"R9", "demo-api", "", "case x in a) cd /tmp/w ;; b) git reset --hard ;; esac", true},
	{"R9", "demo-api", "", "true || cd /tmp/w && git reset --hard", true},
	{"R9", "demo-api", "", "cd /tmp/w; for i in 1 2; do git reset --hard; cd \"$CLAUDE_PROJECT_DIR/demo-api\"; done", true},
	{"R9", "demo-api", "", "[ -d /tmp/w ] && cd /tmp/w; make run", true},
	{"R9", "demo-api", "", "cd /tmp/w && git reset --hard", false},
	{"R9", "demo-api", "", "cd /tmp/w; git reset --hard", true},
	{"R9", "demo-api", "", "(cd /tmp/w && git reset --hard)", false},
	{"R9", "demo-api", "", "cd /tmp/w && { git status; git reset --hard; }", false},
	{"R9", "demo-api", "", "cd /tmp/w && make build; git reset --hard", true},
	{"R9", "demo-api", "", "if cd /tmp/w; then git reset --hard; fi", false},
	{"R9", "demo-api", "", "[ -d /tmp/w ] && cd /tmp/w; git status", false},
	// D1: nothing says that a cd worked, so what destroys or writes counts as
	// run in the main checkout the shell stood in. Looking stays free.
	{"D1", "demo-api", "", "cd /tmp/w\ngit reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w || git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w || true; git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w || true && git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w || echo no; git clean -fd", true},
	{"D1", "demo-api", "", "cd /tmp/w && ls; git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w; cd sub && git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w; cd ../demo-api && git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w; git -C . reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w; bash -c 'git reset --hard'", true},
	{"D1", "demo-api", "", "cd /tmp/w; eval 'git reset --hard'", true},
	{"D1", "demo-api", "", "eval 'cd /tmp/w'; git reset --hard", true},
	{"D1", "demo-api", "", "if cd /tmp/w; then ls; fi; git reset --hard", true},
	{"D1", "demo-api", "", "if cd /tmp/w; then ls; else git reset --hard; fi", true},
	{"D1", "demo-api", "", "(cd /tmp/w; git reset --hard)", true},
	{"D1", "", "", "cd demo-api; cd /tmp/w; git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w; (true) && git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w || (true) && git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w || { true; } && git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w && (true) && git reset --hard", false},
	{"D1", "demo-api", "", "(cd /tmp/w || exit 1); git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w || (exit 1); git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w || exit 1 | cat; git reset --hard", true},
	{"D1", "demo-api", "", "cd /tmp/w || { false && exit 1; }; git reset --hard", true},
	{"D1", "demo-api", "backend-dev", "cd /tmp/w; git commit -m x", true},
	{"D1", "demo-api", "backend-dev", "cd /tmp/w; echo x > notes.txt", true},
	{"D1", "demo-api", "backend-dev", "cd /tmp/w; rm -rf src", true},
	{"D1", "demo-api", "", "cd /tmp/w; git -C /tmp/w reset --hard", false},
	{"D1", "demo-api", "", "cd /tmp/w; cd /tmp/v && git reset --hard", false},
	{"D1", "demo-api", "", "cd /tmp/w || exit 1; git reset --hard", false},
	{"D1", "demo-api", "", "cd /tmp/w || exit; git reset --hard", false},
	{"D1", "demo-api", "", "cd /tmp/w || { echo no; exit 1; }; git reset --hard", false},
	// A run that reads the owner's secrets follows the same rule.
	{"D1", "demo-api", "", "cd /tmp/w; make run", true},
	{"D1", "demo-api", "", "cd /tmp/w\ngo run ./cmd/api", true},
	{"D1", "", "", "cd /tmp/w; make -C demo-api run", true},
	{"D1", "", "", "cd /tmp/w; go -C demo-api run ./cmd/api", true},
	{"D1", "demo-api", "", "cd /tmp/w && make run", false},
	{"D1", "demo-api", "", "cd /tmp/w || exit 1; go run ./cmd/api", false},
	{"D1", "", "", "cd /tmp/w; make run", false},
	// zsh ignores set -e in an eval that stands before &&, which is how
	// Claude Code runs a command: it proves nothing there.
	{"D1", "demo-api", "", "set -e; cd /tmp/w; git reset --hard", true},
	{"D1", "demo-api", "", "! cd /tmp/w && git reset --hard", true},
	{"D1", "demo-api", "", "set -euo pipefail\ncd /tmp/w && git reset --hard", false},
	{"D1", "demo-api", "", "cd /tmp/w && git fetch && git reset --hard", false},
	{"D1", "demo-api", "", "if cd /tmp/w; then ls; git reset --hard; fi", false},
	{"D1", "demo-api", "", "cd /tmp/w; git status; git log -1; ls", false},
	{"D1", "", "", "cd /tmp/w; git reset --hard", false},
	{"D1", "demo-api", "backend-dev", "cd /tmp/w; git status; cat x > /tmp/y", false},
	{"D1", "demo-api", "backend-dev", "cd /tmp/w && git commit -m x", false},
	// T: the folder of a mktemp -d is outside every checkout. It may not have
	// been made: then a cd to it stays, also before &&.
	{"T", "", "backend-dev", "D=$(mktemp -d); cd $D && git init -q && git commit -qm x", false},
	{"T", "", "backend-dev", "D=$(mktemp -d /tmp/x/g.XXXX) && cd \"$D\" && git commit -qm x", false},
	{"T", "", "backend-dev", "cd \"$(mktemp -d -t g)\" && git commit -qm x", false},
	{"T", "", "", "D=`mktemp -d`; mkdir $D/r; git -C $D/r reset --hard", false},
	{"T", "", "", "D=$(mktemp -d)/r; git -C $D reset --hard", false},
	{"T", "demo-api", "", "D=$(mktemp -d); cd $D && git status", false},
	{"T", ".worktrees/demo-api/A", "backend-dev", "D=$(mktemp -d); cd \"$D\" && git config user.name a", true},
	{"D1", ".worktrees/demo-api/A", "backend-dev", "cd /tmp/w; git config user.name a", true},
	{"D1", ".worktrees/demo-api/A", "backend-dev", "cd /tmp/w && git config user.name a", false},
	{"D1", ".worktrees/demo-api/A", "backend-dev", "cd /tmp/w; git config --get user.name", false},
	{"T", "demo-api", "", "D=$(mktemp -d); cd \"$D\" && git reset --hard", true},
	{"T", "demo-api", "", "D=$(mktemp -d); git -C \"$D\" reset --hard", true},
	{"T", "demo-api", "backend-dev", "D=$(mktemp -d); cd \"$D\" && git commit -m x", true},
	{"T", "", "", "TMPDIR=$PWD/demo-api; D=$(mktemp -d); git -C $D reset --hard", true},
	{"T", "", "", "D=$(mktemp -d $PWD/demo-api/x.XXXX); git -C $D reset --hard", true},
	{"T", "", "", "D=$(mktemp -d demo-api/x.XXXX); git -C $D reset --hard", true},
	{"T", "", "", "D=$(mktemp -d /tmp/../x.XXXX); git -C $D reset --hard", true},
	{"T", "", "", "D=$(mktemp -d; echo demo-api); git -C $D reset --hard", true},
	{"T", "", "", "D=$(mktemp -d -p demo-api); git -C $D reset --hard", true},
	{"T", "", "", "D=$(mktemp -d); D=demo-api; git -C $D reset --hard", true},
	// Row 10: either side of a pipe and the left of & run in a subshell.
	{"R10", "demo-api", "", "D=/tmp/w | true; git -C \"$D\" reset --hard", true},
	{"R10", "demo-api", "", "D=/tmp/w & git -C \"$D\" reset --hard", true},
	{"R10", "demo-api", "", "true | D=/tmp/w; git -C \"$D\" reset --hard", true},
	{"R10", "demo-api", "", "D=/tmp/w; true | git -C \"$D\" reset --hard", false},
	// Row 11: a value nobody can read stays one of the values of its name.
	{"R11", "demo-api", "", "D=$(pwd); false && D=/tmp; cd $D && make run", true},
	{"R11", "demo-api", "backend-dev", "D=$(pwd); false && D=/tmp; git -C $D commit -m x", true},
	{"R11", "", "", "X=$(pwd)/demo-api; false && X=.worktrees/demo-api/A; API_DIR=$X ./bin/serve-demo-api.sh", true},
	{"R11", "demo-api", "", "cd /tmp | echo $(git reset --hard)", true},
	{"R11", "", "", "cd $(pwd)/demo-api && go run ./cmd/api", true},
	{"R11", "demo-api", "", "D=$(pwd); git -C $D status", false},
	{"R11", "", "", "D=$(mktemp -d); cd $D && ls", false},
	{"R11", "", "backend-dev", "D=$(pwd)/demo-api; false && D=/tmp; git -C $D commit -m x", true},
	// Row 12: a case inside brackets that the two shells end differently.
	{"R12", "", "", "echo \"$(case x { a) true } )\"; cat demo-api/.env; echo \"; esac)\"", true},
	{"R12", "", "", "echo \"$(case x { a) true } )\"; git -C demo-api reset --hard; echo \"; esac)\"", true},
	{"R12", "", "", "echo $(case x in esac); ls src", true},
	{"R12", "", "", "echo $(case $x in a) echo 1 ;; esac); ls src", false},
	{"R12", "", "", "case x in a) ls src ;; esac", false},
	// Row 13: an arithmetic behind a wrapper word, and a << inside an open [.
	{"R13", "", "", "time ((i=1<<2))\ncat demo-api/.env\n2", true},
	{"R13", "", "", "a[1<<2 ]=5\ncat demo-api/.env\n2", true},
	{"R13", "", "", "time ((i=1<<3)); ls src", false},
	{"R13", "", "", "a[1]=5; cat <<EOF\nx\nEOF", false},
	// Row 14: --exclude as the value of the word before it, and an include
	// glob that takes the secret files in.
	{"R14", "", "", "tar cf --exclude demo-api/.env", true},
	{"R14", "", "", "gtar -cf /tmp/x -V --exclude demo-api/.env", true},
	{"R14", "", "", "grep -rh . demo-api --include='*.env'", true},
	{"R14", "", "", "grep -rn TODO demo-api --include='*.go'", false},
	{"R14", "", "", "tar cf /tmp/x.tar --exclude .env src", false},
	{"R14", "", "", "tar -czf /tmp/x.tgz --exclude=.env src", false},
	// A >( ) that feeds a shell makes code of what the command prints.
	{"tee", "demo-api", "", "echo 'git reset --hard' | tee >(sh)", true},
	{"tee", "", "", "echo 'cat demo-api/.env' | tee >(bash)", true},
	{"tee", "", "", "echo 'ls src' | tee >(cat)", false},
	// The loop of the false refusals: inside its body a name holds what the
	// body gave it.
	{"loop", "", "", "for w in a b; do p=x/$w; b=$(git -C $p status --short); done", false},
	{"loop", "demo-api", "", "for w in a b; do p=/tmp/$w; git -C $p log -1; done", false},
	{"loop", "demo-api", "", "while read w; do p=/tmp/w; git -C $p reset --hard; done", false},
	// Row 5: behind a word no list knows the rules for programs are asked.
	{"behind", "demo-api", "", "arch -arm64 make run", true},
	{"behind", "demo-api", "", "arch -arm64 ./bin/api", true},
	{"behind", "demo-api", "", "arch -arm64 go run ./cmd/api", true},
	{"behind", "demo-api", "", "find . -name x -exec make run ;", true},
	{"behind", "", "", "script -q /dev/null railway up", true},
	{"behind", "", "backend-dev", "script -q /dev/null ultron halt", true},
	{"behind", "", "backend-dev", "arch -arm64 go run ./cmd/ultron halt", true},
	{"behind", "", "backend-dev", "unbuffer docker compose up", true},
	{"behind", "demo-api", "", "watch 'make run'", true},
	{"behind", "demo-api", "", "hyperfine -N 'git reset --hard'", true},
	{"behind", "", "backend-dev", "arch -arm64 ultron card x", false},
	{"behind", ".worktrees/demo-api/A", "", "arch -arm64 make run", false},
	{"behind", "demo-api", "", "watch 'ls src'", false},
	// L3: uv, fd and any tool with a verb that runs something; a name set through another.
	{"L3", "demo-api", "", "uv run make run", true},
	{"L3", "demo-api", "", "uv run --with x make run", true},
	{"L3", "demo-api", "", "poetry run make run", true},
	{"L3", "demo-api", "", "mytool -q exec -v make run", true},
	{"L3", "demo-api", "", "pnpm dlx vercel deploy", true},
	{"L3", "demo-api", "", "fd -x make run", true},
	{"L3", "demo-api", "", "fd -Hx make run", true},
	{"L3", "demo-api", "", "fd . src -X make run", true},
	{"L3", "demo-api", "", "fd . --exec make run", true},
	{"L3", "demo-api", "", "fd . --exec=make run", true},
	{"L3", "demo-api", "", "fd . -xmake run", true},
	{"L3", "demo-api", "", "f() { fd . -x \"$@\"; }; f codex", true},
	{"L3", "demo-api", "", "uv sync", false},
	{"L3", "demo-api", "", "uv add goose", false},
	{"L3", "demo-api", "", "uv pip install aider", false},
	{"L3", "demo-api", "", "uv run python3 x.py make run", false},
	{"L3", "demo-api", "", "poetry run pytest make run", false},
	{"L3", "demo-api", "", "npm run security make run", false},
	{"L3", "demo-api", "", "fd make run", false},
	{"L3", "demo-api", "", "fd -tx make run", false},
	{"L3", "demo-api", "", "fd -ex make run", false},
	{"L3", "demo-api", "", "fd . -x", false},
	{"L3", "", "", "D=/tmp/w; N=D; : ${(P)N::=demo-api}; git -C $D reset --hard", true},
	{"L3", "", "", "D=/tmp/w; N=D; : ${(P)${N}::=demo-api}; git -C $D reset --hard", true},
	{"L3", "", "", "D=/tmp/w; : ${(L)D::=demo-api}; git -C $D reset --hard", true},
	{"L3", "", "", "D=/tmp/w; N=D; : ${(L)N::=demo-api}; git -C $D reset --hard", false},
	{"L3", "", "", "D=/tmp/w; N=D; echo ${(P)N}; git -C $D reset --hard", false},
	// The words of a program that starts none of them are data.
	{"data", "demo-api", "", "brew install make", false},
	{"data", "demo-api", "", "golangci-lint run ./...", false},
	{"data", "demo-api", "", "gotestsum ./...", false},
	{"data", "demo-api", "", "python3 tools/x.py make run", false},
	{"data", "demo-api", "", "find . -name make -type f", false},
	{"data", "", "", "find . -name goose -type d", false},
	{"data", "", "backend-dev", "chmod +x bin/ultron /tmp/x", false},
	{"data", "", "backend-dev", "mkdir -p security docs", false},
	{"data", "", "backend-dev", "for x in ultron halt; do echo $x; done", false},
	{"data", "", "backend-dev", "grep -rn ultron halt", false},
	{"data", "", "backend-dev", "pgrep -fl ultron halt", false},
}

func TestReviewCases(t *testing.T) {
	_, root := loadCases(t)
	g := newGuard(t, exampleRules(t), root)
	for _, c := range reviewCases {
		p := map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": c.command}, "cwd": filepath.Join(root, c.cwd), "hook_event_name": "PreToolUse"}
		if c.agent != "" {
			p["agent_type"], p["agent_id"] = c.agent, "a1"
		}
		b, _ := json.Marshal(p)
		v, err := g.Check(b)
		if err != nil {
			t.Fatal(c.command, err)
		}
		if v.Denied() != c.refused {
			t.Errorf("%s in %q as %q: refused %v, want %v (%s)\n\t%q", c.rule, c.cwd, c.agent, v.Denied(), c.refused, v.Reason, c.command)
		}
	}
}
