package scanner

import (
	"fmt"
	"strings"
	"testing"
)

func TestSuspicious(t *testing.T) {
	bad := []string{
		"use sk-live-abc123def456 now",
		"ghp_" + "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789",
		"AKIAIOSFODNN7EXAMPLE",
		"password=hunter22",
		"API_KEY: abcd",
		"Authorization: Bearer abcdefghijklmnop",
		"postgres://u:p4ss@db:5432/x",
		"-----BEGIN OPENSSH PRIVATE KEY-----",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.x",
		"token Xk9fQ2mLp7Rt4Vw8Yz3Bc6Nd",
		"ult_operator_abcdefgh",
		"ult_owner_abcdefgh",
	}
	for _, s := range bad {
		if !Suspicious(s) {
			t.Errorf("missed %q", s)
		}
	}
	good := []string{
		"Fix the task-runner retry loop",
		"[item/ULT-00 eb9d713] Add the module",
		"run the 0123456789abcdef0123456789abcdef01234567 commit",
		"ULT-00 backend-dev done @eb9d713",
		"Review the auth middleware",
	}
	for _, s := range good {
		if Suspicious(s) {
			t.Errorf("false positive %q", s)
		}
	}
}

func TestOneLine(t *testing.T) {
	if got := OneLine("  first\nsecond", 100); got != "first" {
		t.Errorf("got %q", got)
	}
	if got := OneLine("ok\npassword=x123", 100); got != "ok" {
		t.Errorf("got %q", got)
	}
	long := strings.Repeat("prose ", 1<<20)
	if got := OneLine(long[:155]+"DB_PASSWORD=hunter22 "+long, 160); got != Quarantined {
		t.Errorf("key cut at max kept: %q", got)
	}
	if got := OneLine(long[:2048]+"DB_PASSWORD=hunter22", 160); got != long[:160] {
		t.Errorf("text past the kept prefix quarantined: %q", got)
	}
	if got := OneLine("açaí", 2); got != "a" {
		t.Errorf("rune split: %q", got)
	}
}

// hits reports whether the named check alone flags s.
func hits(t *testing.T, name, s string) bool {
	t.Helper()
	if name == "entropy" {
		return randomToken(s)
	}
	for _, r := range rules {
		if r.name == name {
			return r.match(s)
		}
	}
	t.Fatalf("no rule %q", name)
	return false
}

func TestCanariesBlocked(t *testing.T) {
	cs := Canaries()
	if len(cs) != 12 {
		t.Fatalf("%d canaries, want 12", len(cs))
	}
	seen := map[string]bool{}
	for _, c := range cs {
		if seen[c.Value] || c.Needle == "" || !strings.Contains(c.Value, c.Needle) {
			t.Errorf("%s: duplicate value or bad needle", c.Name)
		}
		seen[c.Value] = true
		if !hits(t, c.Rule, c.Value) {
			t.Errorf("%s: rule %s alone misses it", c.Name, c.Rule)
		}
		if got := OneLine(c.Value, 160); got != Quarantined {
			t.Errorf("%s: OneLine kept %q", c.Name, got)
		}
	}
}

// The generic canary must be caught by entropy only, or disabling entropy
// would not show up as a leak.
func TestGenericCanaryNeedsEntropy(t *testing.T) {
	for _, c := range Canaries() {
		if c.Rule != "entropy" {
			continue
		}
		for _, r := range rules {
			if r.match(c.Value) {
				t.Errorf("rule %s also catches the generic canary", r.name)
			}
		}
	}
}

func TestUUIDAndHexShapes(t *testing.T) {
	secret := []string{
		"railway token 0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90",
		"0B7C2A1E-5D3F-4C1A-9E8B-2F6A7D1C3E90",
		"dd key 9f2c4e6a8b0d1f3e5a7c9b1d3f5e7a9c",          // 32
		"9f2c4e6a8b0d1f3e5a7c9b1d3f5e7a9c1b3d5f7e9a0c2e4f", // 48
		"secret 6d1f0a9e8c7b6a5f4e3d2c1b0a9f8e7d6c5b4a3f2e1d0c9b8a7f6e5d4c3b2a1f",
		"9F2C4E6A8B0D1F3E5A7C9B1D3F5E7A9C1B3D5F7E", // 40, uppercase: not a git sha
		"cookie=5b707226b9563e1bc69084d07a107c98",
	}
	for _, s := range secret {
		if !Suspicious(s) {
			t.Errorf("missed %q", s)
		}
	}
	ours := []string{
		"b7121f7",
		"merged b7121f7e5d3f4c1a9e8b2f6a7d1c3e90ab12cd34 into main", // 40: git sha-1
		"agent a1b2c3d4e5f6a7b8c finished",
		"[item/ULT-14-scanner b7121f7] Add the canary",
		"ULT-14 backend-dev done @b7121f7",
		"DEMO-050d and ULT-00..03",
		"toolu_01COMMIT",
		"v0.0.0-20240606120523-5a60cdf6a761",
	}
	for _, s := range ours {
		if Suspicious(s) {
			t.Errorf("false positive %q (rule %s)", s, Scan(s))
		}
	}
}

// RE2's \b counts "_" as a word character, so a prefixed name hid the value.
// A lowercase 40-hex is a git sha only when nothing names it as a key.
func TestUnderscorePrefixAndKeyedSHA(t *testing.T) {
	const h40 = "0123456789abcdef0123456789abcdef01234567"
	secret := []string{
		"DB_PASSWORD=hunter22",
		"DD_APP_KEY=" + h40,
		"shp" + "at_" + "0123456789abcdef0123456789abcdef",
		"x_0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90",
		"SESSION_SECRET=" + h40,
		"export GITHUB_TOKEN=" + h40,
		"token " + h40,
		"api key: " + h40,
		`secret: "` + h40 + `"`,
		"token => " + h40,
		"token, " + h40,
		`"api_key", "` + h40 + `"`,
		h40 + "@github.com",
		"0123456789abcdef0123456789abcdef_old",
		// Vendor rules behind an UPPER_SNAKE or x_ prefix (short tails, below entropy).
		"X_" + "gh" + "p_" + "abcd1234",
		"FOO_" + "AK" + "IA" + "ABCD1234",
		"Z_" + "glp" + "at-" + "abcd1234",
		"Y_" + "xo" + "xb-" + "1234abcd",
		"Q_" + "AI" + "za" + "abcd1234",
		"K_" + "sk-" + "ant-" + "abcdef12",
		"J_" + "ey" + "J" + "abcdefgh12.",
	}
	for _, s := range secret {
		if !Suspicious(s) {
			t.Errorf("missed %q", s)
		}
	}
	for _, s := range []string{"Revert " + h40, "[item/ULT-14 " + h40 + "] Add it", "cherry-pick " + h40 + " onto main"} {
		if Suspicious(s) {
			t.Errorf("false positive %q (rule %s)", s, Scan(s))
		}
	}
}

// Text that is ours and is not a secret must be stored as is.
func TestFalsePositivesPassUnchanged(t *testing.T) {
	keep := []string{
		// git shas
		"0123456789abcdef0123456789abcdef01234567",
		"fix applied in eb9d713 and 2179012",
		// ISO dates
		"2026-12-17",
		"2026-12-17T13:45:00Z",
		"ran at 2026-12-17T13:45:00.123456789-03:00",
		"20261217T134500Z",
		// file paths
		".worktrees/ultron/ULT-14/internal/infra/scanner/scanner_test.go",
		"/Users/alice/code/demo-app/docs/analysis/03-plan-v2.md",
		"~/go/pkg/mod/github.com/jackc/pgx/v5@v5.7.6/pgconn/pgconn.go",
		"cmd/ultron/doctor.go:42",
		"internal/edge/testdata/hooks/PostToolUse.BashCommit.json",
		// Go identifiers
		"TestHookSecretNeverReachesSpool",
		"http2noCachedConnError",
		"TestServeHTTP10Close",
		"TestTLSServerWithHTTP2",
		"TestDumpRequestOutIssue38352",
		"encoding/base64.RawURLEncoding",
		"hookP95Budget and maxPayload",
		"aarch64-apple-darwin23-arm64",
		// prose
		"ULT-14 backend-dev done: scanner rule table + entropy, 12/12 canaries",
		"Fix the task-runner retry loop",
	}
	for _, s := range keep {
		if got := OneLine(s, 160); got != s {
			t.Errorf("%q became %q (rule %s)", s, got, Scan(s))
		}
	}
}

// An Ultron memory id is a name; the exemption is its exact shape, and it
// covers nothing that stands beside or inside a longer token.
func TestMemoryIDsPass(t *testing.T) {
	const id, key = "mem_01JFA7Q2X9KD4M8WZ3RT6VBN5C", "J7Q2X9KD4M8WZ3RT6VBN5C1H"
	for _, s := range []string{id, "## Replaces " + id + " and `" + id + "`", "memories/" + id + ".md", "id=" + id, id + "/" + id} {
		if rule := ScanDoc(s) + Scan(s); rule != "" {
			t.Errorf("%q: %s", s, rule)
		}
	}
	for _, s := range []string{
		key, id + " " + key, id + "/" + key, key + "=" + id, id + "-" + key, id + "4", "x" + id, id[:29],
		"mem_" + key + "2X", "mem_8" + id[5:], strings.Replace(id, "7Q", "7U", 1), "mem_" + strings.ToLower(id[4:]),
	} {
		if ScanDoc(s) != "entropy" || Scan(s) != "entropy" {
			t.Errorf("%q passed: %q %q", s, ScanDoc(s), Scan(s))
		}
	}
	if s := "token: " + id; ScanDoc(s) != "assignment" {
		t.Errorf("%q: %q", s, ScanDoc(s))
	}
}

// filepath.Clean turns "postgres://" into "postgres:/" when a URL lands in
// a cwd; the rule must still see the password.
func TestURLPasswordAfterPathClean(t *testing.T) {
	for _, s := range []string{"postgres://u:p4ss@db/x", "work/postgres:/u:p4ss@db:5432/x",
		"redis://:p4ss@cache:6379", "HTTPS://u:p4ss@h/x", "work/redis:/:p4ss@h"} {
		if !hits(t, "url-password", s) {
			t.Errorf("missed %q", s)
		}
	}
}

// A handback's first line can be megabytes long; only the kept prefix
// matters.
func BenchmarkOneLineHuge(b *testing.B) {
	for _, mb := range []int{4, 32} {
		s := strings.Repeat("the handback reads like prose 2026 ", mb<<20/35)
		b.Run(fmt.Sprintf("%dMB", mb), func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				OneLine(s, 160)
			}
		})
	}
}

// The brain refuses a C0 or C1 control in a text field and drops the whole
// event: OneLine spaces them, Field ships none rather than another path.
func TestControlsAreSpacedOrDropped(t *testing.T) {
	for in, want := range map[string]string{
		"Fix\t\tthe\u0085loop\x1b[31m\u009b": "Fix the loop [31m",
		"\t\u0085\x7f":                       "",
		"DB_PASSWORD=hunter22\x01":           Quarantined,
		"açaí\u00a0ok":                       "açaí\u00a0ok",
	} {
		if got := OneLine(in, 100); got != want {
			t.Errorf("OneLine(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"src/a\tb.go": "", "src/a\u0085.go": "", "src/a.go": "src/a.go", "": ""} {
		if got := Field(in); got != want {
			t.Errorf("Field(%q) = %q, want %q", in, got, want)
		}
	}
}

// ScanDoc (ULT-19c): a bare UUID in a curated doc is an id, not a secret;
// one a credential keyword names still is, and every other rule holds.
func TestScanDocUUIDOnlyWhenNamed(t *testing.T) {
	u := "0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90"
	ids := []string{
		"originSessionId: " + u,
		"---\nname: x\noriginSessionId: " + u + "\n---\n",
		"session " + u + " ended",
		"see run " + u + ", then " + u,
	}
	for _, s := range ids {
		if Scan(s) != "uuid" {
			t.Fatalf("%q: Scan = %q, want the uuid rule (telemetry keeps it)", s, Scan(s))
		}
		if got := ScanDoc(s); got != "" {
			t.Errorf("%q: ScanDoc = %q", s, got)
		}
	}
	named := map[string]string{
		"railway token " + u:                 "uuid",
		"the api key is " + u:                "uuid",
		`"password": "` + u + `"`:            "uuid",
		"run " + u + " then token " + u:      "uuid",
		"RAILWAY_TOKEN=" + u:                 "assignment",
		"postgres://u:" + u + "@db.invalid/": "url-password",
	}
	for s, want := range named {
		if got := ScanDoc(s); got != want {
			t.Errorf("%q: ScanDoc = %q, want %q", s, got, want)
		}
	}
	for _, c := range Canaries() {
		want := c.Rule
		if c.Rule == "uuid" {
			want = ""
		}
		if got := ScanDoc(c.Value); got != want {
			t.Errorf("%s canary: ScanDoc = %q, want %q", c.Name, got, want)
		}
	}
}

// ScanDoc skips "pass: <word>, ..." prose, the one assignment shape the
// private corpus flagged in plan titles (ULT-19c); every other shape holds.
func TestScanDocPassListIsProse(t *testing.T) {
	prose := []string{
		"PLAN-1 — Truth pass: marketing, app and docs",
		"Second Pass: copy, links and tone",
	}
	for _, s := range prose {
		if Scan(s) != "assignment" {
			t.Fatalf("%q: Scan = %q, want assignment (telemetry keeps it)", s, Scan(s))
		}
		if got := ScanDoc(s); got != "" {
			t.Errorf("%q: ScanDoc = %q", s, got)
		}
	}
	for _, s := range []string{
		"pass: hunter2",
		"pass: correct horse battery staple",
		"pass: hunter2, then rotate",
		"password: marketing, app",
		"passwd: marketing, app",
		"token: marketing, app",
		"pass=marketing, app",
		"Truth pass: marketing, app; db pass: s3cret",
	} {
		if got := ScanDoc(s); got != "assignment" {
			t.Errorf("%q: ScanDoc = %q, want assignment", s, got)
		}
	}
}

// named() reads the whole key token before a UUID, not only its last 16
// bytes.
func TestScanDocUUIDNamedByLongKeyToken(t *testing.T) {
	u := "0b7c2a1e-5d3f-4c1a-9e8b-2f6a7d1c3e90"
	for _, s := range []string{
		"HEROKU_API_KEY_PRODUCTION_APP: " + u,
		"Railway token (project prod): " + u,
	} {
		if got := ScanDoc(s); got != "uuid" {
			t.Errorf("%q: ScanDoc = %q, want uuid", s, got)
		}
	}
}

// The pass-list skip needs a word before "pass" and no later key: pair on
// the line.
func TestScanDocInlineCredsPassIsAssignment(t *testing.T) {
	for _, s := range []string{
		"user: admin, pass: letmein, port: 5432",
		"user: admin, pass: letmein, then rotate",
		"pass: marketing, copy",
		"user admin pass: letmein, port: 5432",
		"| x | user admin pass: letmein, port: 5432 |",
		"Truth pass: marketing, copy\npass: letmein, port: 5432",
	} {
		if got := ScanDoc(s); got != "assignment" {
			t.Errorf("%q: ScanDoc = %q, want assignment", s, got)
		}
	}
	for _, s := range []string{
		"PLAN-1 Truth pass: marketing, copy",
		"| PLAN-1 | Truth pass: marketing, app and docs | DONE (app: demo-app#27) |",
	} {
		if got := ScanDoc(s); got != "" {
			t.Errorf("%q: ScanDoc = %q", s, got)
		}
	}
}
