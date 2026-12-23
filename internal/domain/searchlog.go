package domain

import (
	"regexp"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const (
	// SearchLogDays is how long a logged search is kept by default.
	SearchLogDays = 180
	// SearchFollow is how long after a search a get still belongs to it. A
	// search with no get by then is a miss.
	SearchFollow = 30 * time.Minute
)

// Who ran a search is its token's class (agent, operator) unless the caller
// says it is a hook or the UI.
const (
	CallerHook = "hook"
	CallerUI   = "ui"
)

// Classes of a logged result. ClassTurn is reserved for the turns search.
const (
	ResultDoc    = "doc"
	ResultMemory = "memory"
	ResultTurn   = "turn"
	ResultItem   = "item" // of a get only: an item is never ranked
)

// ResultClass is the class of a result by its kind: every kind that is not a
// doc's or a turn's is a memory kind.
func ResultClass(kind string) string {
	switch kind {
	case KindDoc:
		return ResultDoc
	case ResultTurn:
		return ResultTurn
	case KindItem:
		return ResultItem
	}
	return ResultMemory
}

// SearchCaller is who asked, for the log only.
type SearchCaller struct {
	Project string // a slug, or OtherProject
	Caller  string
	Session string // "" when unknown
}

// SearchEntry is one answered search. Query is the text until the log's
// service scanned it, and from then on the text or, Flagged, a rule name.
type SearchEntry struct {
	SearchCaller
	At       time.Time
	Degraded string
	Query    string
	Flagged  bool
	Key      string // QueryKey of Query
	K        int
	IDs      []string // in rank order
	Classes  []string // of IDs
	Aside    []string // ids shown beside the results: the block's and the items
	Latency  time.Duration
}

// GetEntry is one answered get.
type GetEntry struct {
	SearchCaller
	At    time.Time
	What  string
	Class string
}

// SearchLogQuery is one read of the log. Project "" reads every project; a
// search at or before Settled that no get followed is a miss.
type SearchLogQuery struct {
	Project        string
	Since, Settled time.Time
	MissedOnly     bool
	Limit          int
}

// QueryKey is what near-equal queries share: lower case, every run of
// anything but letters and digits one space.
func QueryKey(q string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(norm.NFC.String(q)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	}), " ")
}

var sessionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidSessionID reports a session id fit to store.
func ValidSessionID(s string) bool { return sessionRe.MatchString(s) }
