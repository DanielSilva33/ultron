package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// The ok is a window with an end: grant sets it, revoke clears it, nothing
// else touches it, and it moves neither the state nor the claim.
func TestItemGrant(t *testing.T) {
	at := itemEv(20, "ULT-C1", OpGrant, PrincipalOperator, ItemData{}).At
	grant := func(d time.Duration) ItemEvent {
		until := at.Add(d)
		return itemEv(20, "ULT-C1", OpGrant, PrincipalOperator, ItemData{LaneUntil: &until})
	}
	items, err := ReplayItems(itemJourney()[:6])
	if err != nil {
		t.Fatal(err)
	}
	it := items["ULT-C1"]
	if it.LaneLive(at) {
		t.Error("an item nobody granted has a live ok")
	}
	for name, ev := range map[string]ItemEvent{"no end": itemEv(20, "ULT-C1", OpGrant, PrincipalOperator, ItemData{}),
		"an end that is now": grant(0), "a past end": grant(-time.Second), "past the maximum": grant(MaxLaneGrant + time.Second)} {
		if _, err := it.Apply(ev, ItemFacts{DepsDone: true}); !errors.Is(err, ErrItemInvalid) || !strings.Contains(err.Error(), "lane_until: want a time in the next 14 days") {
			t.Errorf("%s: %v", name, err)
		}
	}
	got, err := it.Apply(grant(time.Hour), ItemFacts{DepsDone: true})
	if err != nil || got.State != it.State || got.ClaimGen != it.ClaimGen || got.LaneBy != "operator" {
		t.Fatalf("grant: %s gen %d by %q, %v", got.State, got.ClaimGen, got.LaneBy, err)
	}
	if !got.LaneLive(at.Add(time.Hour-time.Microsecond)) || got.LaneLive(at.Add(time.Hour)) {
		t.Error("the ok does not end at lane_until")
	}
	got, err = got.Apply(itemEv(21, "ULT-C1", OpRevoke, PrincipalOperator, ItemData{}), ItemFacts{DepsDone: true})
	if err != nil || got.LaneUntil != nil || got.LaneBy != "" || got.State != it.State {
		t.Fatalf("revoke: %+v, %v", got, err)
	}
}
