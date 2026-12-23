#!/usr/bin/env bash
# The whole Ultron gate in one command. Prints each step's exit code and
# exits non-zero if any step failed.
#
#   ULTRON_TEST_DATABASE_URL=... ULTRON_TEST_DATABASE_PASSWORD_FILE=... scripts/check.sh
#
# The database tests run on the test server utest-pg (scripts/test-pg.sh up);
# the gate refuses to start while it is down and never starts it itself.
# --skip-npm-ci  reuse web/node_modules instead of a clean `npm ci`
# --release      fail without the list of private words (ULTRON_PRIVATE_MARKERS,
#   else private-markers in the Ultron home); without the flag the last line says so.
#   It also asks vuln.go.dev and the npm registry for known faults of what we import
# ULTRON_PLAYWRIGHT=<path to playwright>  also runs the web smoke test and
#   the real-brain e2e (embedded UI over a throwaway utest-pg database)
set -uo pipefail

skip_ci=0
release=0
for a in "$@"; do
	case "$a" in
	--skip-npm-ci) skip_ci=1 ;;
	--release) release=1 ;;
	-h | --help)
		sed -n '2,14p' "$0"
		exit 0
		;;
	*)
		echo "check: unknown flag $a" >&2
		exit 2
		;;
	esac
done

if [[ -z "${ULTRON_TEST_DATABASE_URL:-}" || -z "${ULTRON_TEST_DATABASE_PASSWORD_FILE:-}" ]]; then
	echo "check: set ULTRON_TEST_DATABASE_URL and ULTRON_TEST_DATABASE_PASSWORD_FILE; without them the postgres and e2e tests skip" >&2
	exit 2
fi

root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root" || exit 2
if ! scripts/test-pg.sh status; then
	echo "check: the test server utest-pg is down; start it with scripts/test-pg.sh up" >&2
	exit 2
fi
export GOTOOLCHAIN="${GOTOOLCHAIN:-auto}"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

failed=()
step() {
	local name=$1
	shift
	echo "== $name"
	"$@"
	local rc=$?
	echo "== $name exit=$rc"
	((rc == 0)) || failed+=("$name")
}

# Tracked and untracked files; a parse error fails through gofmt's exit code.
gofmt_empty() {
	local files=() f out
	while IFS= read -r -d '' f; do
		[[ -e "$f" ]] && files+=("$f")
	done < <(git ls-files -z --cached --others --exclude-standard -- '*.go')
	out=$(gofmt -l "${files[@]}" 2>&1) && [[ -z "$out" ]] || {
		echo "$out"
		return 1
	}
}

go_test() {
	# -v because go test prints skips only in verbose mode.
	# internal/edge/lane alone needs over 9 minutes under -race; go stops a package at 10.
	go test -race -count=1 -timeout 25m -v ./... >"$tmp/test.log" 2>&1
	local rc=$?
	# Under -race the guard asks a quarter of the commands its grammar builds and
	# of the kept answers of its judge: all of them once without it (about 20 s).
	go test -count=1 -run 'TestGrammar|TestShellsJudgeTheGuard' ./internal/edge/guard >>"$tmp/test.log" 2>&1 || rc=1
	grep -E '^(ok|FAIL|panic)' "$tmp/test.log"
	# The judge of the guard is weaker on a Mac with other shells: say so.
	grep -h -E 'judge_test.go.*(is left aside|holds no answers)' "$tmp/test.log" | head -20
	# With -v a test's reason stands above its FAIL line.
	grep -E -B8 -A2 '^[[:space:]]*--- FAIL' "$tmp/test.log" | head -80
	if grep -q -E '^[[:space:]]*--- SKIP' "$tmp/test.log"; then
		grep -E -A2 '^[[:space:]]*--- SKIP' "$tmp/test.log" | head -20
		echo "skipped tests count as a failure"
		return 1
	fi
	return "$rc"
}

# Whether TestTrackedFilesArePublic had the list of private words. Anything
# but its own "checked" line counts as no.
private_words() {
	grep -q 'private words: checked' "$1" && return 0
	words_note=" (private words NOT CHECKED: no list)"
	echo "private words NOT CHECKED: no list (ULTRON_PRIVATE_MARKERS)"
	((release == 0))
}

# How many lines a person let pass the guard of what is private.
rows_note() {
	printf ' (%d lines passed by public-lines.txt)' "$(grep -cv -e '^#' -e '^$' "$1")"
}

# Built with the Go of go.mod: one built with an older Go cannot read this code.
known_faults() {
	GOTOOLCHAIN="go$(go list -m -f '{{.GoVersion}}')" go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./... &&
		(cd web && npm audit --package-lock-only)
}

npm_run() { (cd web && npm run --silent "$@"); }

# The UI build served by the real brain over a replayed session, and the
# harness timeout leaving no Chrome behind; needs the web-build step's
# web/dist. A skip here (no DB or no Playwright) fails.
e2e_real() {
	go test -tags ui -count=1 -v -run '^TestRealBrainUI' ./internal/e2e/ >"$tmp/e2e-real.log" 2>&1
	local rc=$?
	grep -E 'e2e-real:|^(ok|FAIL|panic)|--- (FAIL|SKIP)' "$tmp/e2e-real.log" | head -20
	if grep -q -E '^[[:space:]]*--- SKIP' "$tmp/e2e-real.log"; then
		echo "skipped tests count as a failure"
		return 1
	fi
	return "$rc"
}

hook_bench() {
	"$tmp/ultron" doctor --hook-bench 500
}

# The retrieval gate on the embedded fixture set; results go to a temp home.
# search runs the vector path on the fake embedder's vectors (no server);
# search-degraded is the answer with no embedder.
eval_fixture() {
	ULTRON_HOME="$tmp/home" "$tmp/ultron" eval --set fixture --embedder fake \
		--leg grep --leg lexical --leg search --leg search-degraded
}

# Scratch databases a killed run left behind, then the vector operators the
# store runs, on the test server, before any test leans on them.
step test-pg-reap scripts/test-pg.sh reap
step pg-canary scripts/test-pg.sh canary
step gofmt gofmt_empty
step vet go vet ./...
step test go_test
step private-words private_words "$tmp/test.log"
((release == 0)) || step known-faults known_faults
step build go build ./...
if ((skip_ci)); then
	echo "== npm-ci skipped"
else
	step npm-ci bash -c 'cd web && npm ci --no-audit --no-fund --loglevel=error'
fi
step typecheck npm_run typecheck
step lint npm_run lint
step web-test npm_run test
step web-build npm_run build
# The -tags ui files (embedded UI, real-brain e2e) need web/dist to compile.
step vet-ui go vet -tags ui ./...
step check-bundle npm_run check:bundle
step build-ui go build -tags ui -o "$tmp/ultron" ./cmd/ultron
step canary "$tmp/ultron" doctor --canary
step hook-bench hook_bench
step eval-fixture eval_fixture
if [[ -n "${ULTRON_PLAYWRIGHT:-}" ]]; then
	step build-mock npm_run build:mock
	step smoke npm_run smoke
	step e2e-real e2e_real
else
	smoke_note=" (build-mock, smoke and e2e-real skipped)"
	echo "== build-mock, smoke and e2e-real skipped (ULTRON_PLAYWRIGHT unset)"
fi

if ((${#failed[@]})); then
	echo "check: FAILED ${failed[*]}${words_note:-}$(rows_note cmd/ultron/testdata/public-lines.txt)"
	exit 1
fi
echo "check: ok${smoke_note:-}${words_note:-}$(rows_note cmd/ultron/testdata/public-lines.txt)"
