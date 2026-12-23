package edge

import (
	"bytes"
	"embed"
	"io/fs"
	"sort"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
)

//go:embed testdata/hooks/*.json testdata/hooks/real/*.json
var fixtureFS embed.FS

// RealRoot is the root of the real, scrubbed captures.
const RealRoot = "/Users/u/www"

// FixtureRoot is the root the fixtures' cwd lives under.
const FixtureRoot = "/Users/dev/www"

// FixtureProject is the folder under FixtureRoot the fixtures' cwd names.
const FixtureProject = "demo-app"

// FixturePolicy is the config the canary and the bench run under: the
// fixture project at full, anything else at the default.
func FixturePolicy() domain.Policy {
	return domain.Policy{Default: domain.TierTelemetry, Tiers: map[string]domain.Tier{FixtureProject: domain.TierFull}}
}

// Fixtures returns the hook payload fixtures by file name, sorted.
func Fixtures() (names []string, payloads [][]byte) {
	ms, _ := fs.Glob(fixtureFS, "testdata/hooks/*.json")
	sort.Strings(ms)
	for _, m := range ms {
		b, _ := fixtureFS.ReadFile(m)
		names = append(names, m)
		payloads = append(payloads, b)
	}
	return names, payloads
}

// BenchPayloads returns the fixtures plus one 256 KiB payload: what a hook
// bench cycles through.
func BenchPayloads() [][]byte {
	_, ps := Fixtures()
	return append(ps, bytes.Replace(ps[0], []byte(`"hook_event_name":`), []byte(`"pad":"`+strings.Repeat("x", 256<<10)+`","hook_event_name":`), 1))
}

// RealFixtures returns the scrubbed captures from a real Claude Code run.
func RealFixtures() (names []string, payloads [][]byte) {
	ms, _ := fs.Glob(fixtureFS, "testdata/hooks/real/*.json")
	sort.Strings(ms)
	for _, m := range ms {
		b, _ := fixtureFS.ReadFile(m)
		names = append(names, m)
		payloads = append(payloads, b)
	}
	return names, payloads
}
