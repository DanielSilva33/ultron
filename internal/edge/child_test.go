package edge

import (
	"os"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// The launch result names the child's run, so the brain can give it the
// item in the description.
func TestAgentCallNamesItsChild(t *testing.T) {
	for file, child := range map[string]any{
		"testdata/hooks/real/PostToolUse.Agent.async.json":     "a6a28d0ef66e7e1a7",
		"testdata/hooks/real/PostToolUse.Agent.completed.json": "a671e70fa18dfe20e",
		"testdata/hooks/real/PostToolUse.Bash.json":            nil,
	} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		o := opts(t, "/Users/u/www")
		o.Policy = domain.Policy{Default: domain.TierStandard}
		if m := hookOne(t, o, b); m["child"] != child {
			t.Errorf("%s: child = %v (tier %v), want %v", file, m["child"], m["tier"], child)
		}
	}
}
