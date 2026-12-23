# Contributing

How to test a change before you send it, for contributors.

Open an issue before a larger change, so nobody works in vain. A pull request does one thing, has a test that fails without it, and says what you ran. One person reads them, so an answer can take a while. A security problem goes [in private](../SECURITY.md), not in an issue.

## Test

```sh
go test ./... -race -timeout 20m
```

Integration, against the test server utest-pg (each test uses a throwaway database):

```sh
scripts/test-pg.sh up
ULTRON_TEST_DATABASE_URL='postgres://ultron@127.0.0.1:5441/ultron?sslmode=disable' \
ULTRON_TEST_DATABASE_PASSWORD_FILE=~/.config/utest-pg/password go test ./internal/repository/postgres
```

`TestShellsJudgeTheGuard` holds the guard against what zsh and bash really do; `internal/edge/guard/testdata/judged.txt` keeps the answers of the maintainer's shells, and on a Mac with other versions the harm they name still counts, a sample runs live beside them, and the gate prints a line that says so: you need nothing more. The gate looks at every kept answer once, without the race detector (about 10 seconds), and is red when the file holds none. Record them again (`GUARD_JUDGE_RECORD=1 go test ./internal/edge/guard -run TestShellsJudgeTheGuard -timeout 60m`, about 15 minutes) only when you change the commands or the stubs of that test, which it tells you, or when the Mac that runs the gate gets a new zsh or bash.

### Test server

`deploy/test-pg.compose.yaml` (compose project `utest`) runs `utest-pg`: the live server's
pinned pgvector image on `127.0.0.1:5441`, volume `utest-pgdata`, `mem_limit` 256m,
`shared_buffers` 32MB, durability off (`fsync`, `synchronous_commit`, `full_page_writes`),
`cluster_name=utest-pg`, and its own password (`UTEST_PG_PASSWORD_FILE`, default
`~/.config/utest-pg/password`, made once by `up`). Every test, e2e and eval scratch database
goes through `internal/infra/scratchdb`, which refuses the live ultron-pg three ways: a URL
on any port but 5441 (port 5440 is named as the live server), a password file inside a live
Ultron home or linked to a live password, and a server whose `cluster_name` is not
`utest-pg`. `scripts/test-pg.sh up|down|reset|status|reap [H]|canary`: `reset` drops the
volume (test data only); `reap` drops `ultron_(test|eval|canary)_<hex>` databases older than
H hours (6) with no session; `canary` runs the store's vector operators (halfvec input, the
`::vector` cast, `vector <=>`).

### Gate

`scripts/check.sh` runs the whole gate and prints each step's exit code: `test-pg-reap` and
`pg-canary` (`scripts/test-pg.sh reap` and `canary`), gofmt, vet,
`go test -race` (it refuses to start without the two `ULTRON_TEST_DATABASE_*` variables
or while utest-pg is down, and fails on any skipped test), `go build`, the web `npm ci`, typecheck, lint, tests,
build and bundle check, `go vet -tags ui`, `go build -tags ui`, `doctor --canary` and
`doctor --hook-bench 500` (p95 at most 3 ms inside the hook; the wall time only warns) and `eval --set fixture --embedder fake --leg grep --leg lexical --leg search --leg search-degraded`. On a Mac it needs `ULTRON_FENCE_BROWSERS`, the folder that holds Playwright's headless shell (see [Fence](guards.md#fence)): without it the browser row of the escape suite is skipped, and a skipped test fails the gate. With `ULTRON_PLAYWRIGHT` set it also runs
the mock build, the web smoke test and the real-brain e2e (`e2e-real`). `--skip-npm-ci` reuses `web/node_modules`. Needs Node 24. `--release` also looks for known holes in the packages, with `govulncheck` and `npm audit`.

### Nothing private in a tracked file

`TestTrackedFilesArePublic` reads the name and the text of every file of `git ls-files` and is red on a home folder that is not a sample's, an e-mail address outside `example.com`, `.org` and `.net` (and a short list of samples), a private or tailnet address, a hit of the secret scanner, and each word of a list you keep outside the repository: your name, your company, your projects. The list has one word per line (`#` starts a comment), at `ULTRON_PRIVATE_MARKERS`, else `private-markers` in the Ultron home. A word is found inside longer ones too, in any case and with or without accents. The test says the file, the line and the kind, never what it found. Without the list the last line of the gate says `private words NOT CHECKED`, and `scripts/check.sh --release` fails. A line the scanner flags and that opens nothing gets a row in `cmd/ultron/testdata/public-lines.txt`, which the failing test prints.
