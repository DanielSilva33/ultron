package lane

import (
	"fmt"
	"time"
)

// Sources is what an item that may link to the web waits for before its next
// writer: that session has no web, so it gets links code has opened. The zero
// value is an item that asks for none.
type Sources struct {
	Need     bool   // no list yet, one too old, or a reviewer asked for more
	Answered bool   // a research session named links nobody has opened yet
	Fails    int    // research sessions in a row that gave no link
	Why      string // the newest one's reason
	// Offline is how long every try to open the links found no network.
	Offline time.Duration
}

// offlineMost is how long links wait for a network before the operator is asked. They
// are tried again until then, at most an hour apart, and his answer starts it
// anew.
const offlineMost = 24 * time.Hour

// first is what comes before any session: links to open, or a question once
// limit sessions gave none. No writer's attempt counts them.
func (s Sources) first(limit int, a *Action) bool {
	switch {
	case s.Answered && s.Offline >= offlineMost:
		a.Kind, a.BlockKind = Block, BlockNeedsInput
		a.Why = fmt.Sprintf("this Mac has had no network for %.0f hours, so the links its research named could not be opened: ultron lane status shows what waits. Answer once it is back, and they are opened again", s.Offline.Hours())
	case s.Answered:
		a.Kind = Links
	case s.Need && s.Fails >= limit:
		a.Kind, a.BlockKind = Block, BlockCapability
		a.Why = fmt.Sprintf("%d research sessions gave no link, the last: %s", s.Fails, s.Why)
	default:
		return false
	}
	return true
}
