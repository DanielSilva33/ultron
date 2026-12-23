package domain

import (
	"fmt"
	"time"
)

// ErrItemStale: the answer is to a question that is not the item's newest.
var ErrItemStale = fmt.Errorf("%w: stale question", ErrItemConflict)

// Who takes an item from here.
const (
	NextLane    = "lane"
	NextSession = "session"
	NextNobody  = "nobody"
)

// NextWindow is how long a loop or a session counts as there after it was
// seen.
const NextWindow = 10 * time.Minute

type ItemNext struct{ Who, Text string }

// ToldWindow is how far back what the owner told the board is listed.
const ToldWindow = 24 * time.Hour

// ItemTold is one thing the owner told the board: the answer that lifted a
// block, or an idea. Taken: somebody took the item up since.
type ItemTold struct {
	Seq    int64
	ItemID string
	Kind   string // answer | idea
	Text   string
	At     time.Time
	Taken  bool
}
