package attr

import (
	"fmt"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Past the cap a side map degrades the file like msgs does, frees the state
// and answers every later call none without decoding more.
func TestSideMapCapDegradesAndFrees(t *testing.T) {
	defer func(n int) { maxMessages = n }(maxMessages)
	maxMessages = 8
	f := New(nil)
	var blocks string
	for i := range 9 {
		blocks += fmt.Sprintf(`,{"type":"tool_use","id":"tu-%d","name":"Bash","input":{}}`, i)
	}
	f.Feed([]byte(`{"type":"assistant","requestRef":"r","message":{"id":"m1","content":[` + blocks[1:] + `]}}`))
	if f.Broken() != "state cap" {
		t.Fatalf("broken %q", f.Broken())
	}
	c := f.Feed([]byte(`{"type":"assistant","requestRef":"r","message":{"id":"m2","content":[]}}`))
	if c == nil || c.Method != domain.CtxNone || f.toolClass != nil || f.msgs != nil {
		t.Fatalf("after cap: %+v toolClass=%d", c, len(f.toolClass))
	}
	if again := f.Feed([]byte(`{"type":"assistant","requestRef":"r","message":{"id":"m2","content":[]}}`)); again != c || f.Misses()["broken: state cap"] != 1 {
		t.Fatalf("second block %+v misses %v", again, f.Misses())
	}
}
