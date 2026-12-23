package domain

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The live ranking, down to the last bit of each score, over hits that carry
// all a leg can send. A change here is a change of what every search answers:
// it goes through the eval first.
func TestLiveFusionIsPinned(t *testing.T) {
	now := time.Unix(1700000000, 0)
	legs := make([][]SearchHit, 3)
	for i := range 60 {
		at := now.AddDate(0, 0, -i)
		legs[0] = append(legs[0], SearchHit{ID: fmt.Sprintf("work/%02d.md#s", i), Kind: KindDoc, Doc: fmt.Sprintf("work/%02d.md", i), Title: "Queue", ChunkID: int64(i), RootPrior: 1.1})
		legs[1] = append(legs[1], SearchHit{ID: fmt.Sprintf("work/%02d.md#s", i*7%90), Kind: KindDoc, Doc: fmt.Sprintf("work/%02d.md", i*7%90), Title: "Queue", ChunkID: int64(i * 7 % 90), RootPrior: 0.9})
		legs[2] = append(legs[2], SearchHit{ID: fmt.Sprintf("mem_%02d", i), Kind: "decision", Title: fmt.Sprintf("DEMO-%d", i), Tier: TierCurated, Date: at, Suspect: i%5 == 0})
	}
	var out strings.Builder
	for _, q := range []string{"how does the queue work", "what does DEMO-13 say", "where is work/07.md"} {
		for _, h := range Fuse(legs, q, now) {
			fmt.Fprintf(&out, "%s %x\n", h.ID, h.Score)
		}
	}
	if got := fmt.Sprintf("%x", sha256.Sum256([]byte(out.String())))[:16]; got != "d119b3f86542837d" {
		t.Errorf("the live ranking moved: %s", got)
	}
}
