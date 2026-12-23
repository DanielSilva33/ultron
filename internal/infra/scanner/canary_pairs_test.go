package scanner_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
)

// proving lists the (carrier, canary) pairs whose block is the scanner's
// work: with the scanner off they leak. The others never reach it: the
// ident charset and caps on subagent (64) and error_kind (40) drop them,
// and cmd_head keeps only the base name of the first word.
var proving = func() map[string][]string {
	all := []string{"anthropic", "aws", "generic", "github", "hex", "jwt", "openai", "pem", "postgres-url", "slack", "stripe", "uuid"}
	short := []string{"aws", "generic", "github", "stripe", "uuid"}
	return map[string][]string{
		"SubagentHandback.message":            all,
		"SubagentStop.last_assistant_message": all,
		"git commit subject":                  all,
		"Agent.description":                   all,
		"Agent.subagent_type":                 {"aws", "generic", "github", "hex", "openai", "slack", "stripe", "uuid"},
		"Bash.command":                        short,
		"Read.file_path":                      all,
		"cwd":                                 all,
		"StopFailure.error":                   short,
	}
}()

// With the scanner off, exactly the proving pairs must leak, so a block in
// doctor --canary is evidence the scanner ran, not that a cap dropped it.
func TestCanaryPairsReachScanner(t *testing.T) {
	restore := scanner.Disable()
	defer restore()
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	got := map[string][]string{}
	for _, c := range edge.Carriers() {
		for _, k := range scanner.Canaries() {
			o := edge.Options{SpoolDir: filepath.Join(t.TempDir(), "spool"), Roots: []string{edge.FixtureRoot},
				Policy: edge.FixturePolicy(), Host: "mac", Start: time.Now(), Now: func() time.Time { return now }}
			if wrote, err := edge.RunHook(bytes.NewReader(c.Payload(k.Value)), o); err != nil || !wrote {
				t.Fatalf("%s/%s: wrote=%v err=%v", c.Name, k.Name, wrote, err)
			}
			raw, err := os.ReadFile(spool.Path(o.SpoolDir, now))
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				t.Fatal(err)
			}
			if s, _ := m[c.Field].(string); edge.Leaked([]byte(s), k.Needle) {
				got[c.Name] = append(got[c.Name], k.Name)
			}
		}
	}
	for _, c := range edge.Carriers() {
		w, g := proving[c.Name], got[c.Name]
		sort.Strings(w)
		sort.Strings(g)
		if strings.Join(w, ",") != strings.Join(g, ",") {
			t.Errorf("%s: reach the scanner %v, want %v", c.Name, g, w)
		}
	}
}
