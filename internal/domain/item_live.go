package domain

import (
	"slices"
	"time"
)

// LiveResults are the verdicts of the executor on a send
// (internal/domain/lane/live.go), as they reach an item.
var LiveResults = []string{"pass", "fail", "never", "unchecked"}

// LiveVerdict is what was found on the site of the send that carried an item.
// SHA is the commit that was looked for: main after the send, so not always
// the item's own landing.
type LiveVerdict struct {
	ItemID, SHA, Result string
	At                  time.Time
}

func (v LiveVerdict) Valid() error {
	switch {
	case !IsSHA(v.SHA):
		return itemInvalid("sha: want 40 hex digits")
	case !slices.Contains(LiveResults, v.Result):
		return itemInvalid("result: want one of %v", LiveResults)
	}
	return nil
}

// TakesLive refuses a verdict for an item no send can have carried. It moves
// nothing, so any state after the landing will do.
func (it Item) TakesLive() error {
	if it.LandedSHA == "" {
		return itemConflict("%s has not landed, so nothing of it is live", it.ID)
	}
	return nil
}

// Same says whether w tells nothing new after v.
func (v LiveVerdict) Same(w LiveVerdict) bool { return v.SHA == w.SHA && v.Result == w.Result }
