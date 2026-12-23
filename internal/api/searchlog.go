package api

import "time"

// Search log routes. A read of one project takes the search capability, as
// a search of it does; a read across projects, and the purge, take curate.
const (
	SearchLogPath        = "/v1/searches"
	SearchLogGroupsPath  = "/v1/searches/groups"
	SearchLogSummaryPath = "/v1/searches/summary"
	SearchLogPurgePath   = "/v1/searches/purge"
)

const (
	SearchLogDefaultLimit = 50
	SearchLogMaxLimit     = 200
	SearchLogDefaultSince = 7 * 24 * time.Hour
	SearchLogTopMissed    = 5
)

// State of a logged search: opened when a get followed it, missed when none
// did within 30 minutes, waiting until then. Aside: only what stood beside its
// results was opened, which is no verdict on the ranking.
const (
	SearchOpened  = "opened"
	SearchMissed  = "missed"
	SearchWaiting = "waiting"
	SearchAside   = "aside"
)

// LoggedSearch is one search. Query is a scanner rule's name when Flagged.
type LoggedSearch struct {
	At        time.Time      `json:"at"`
	Project   string         `json:"project"`
	Caller    string         `json:"caller"`
	Session   string         `json:"session,omitempty"`
	Degraded  string         `json:"degraded,omitempty"`
	Query     string         `json:"query"`
	Flagged   bool           `json:"flagged,omitempty"`
	K         int            `json:"k"`
	LatencyMS float64        `json:"latency_ms"`
	Results   []LoggedResult `json:"results"` // in rank order
	Opened    []LoggedGet    `json:"opened"`
	State     string         `json:"state"`
}

type LoggedResult struct {
	ID    string `json:"id"`
	Class string `json:"class"` // doc, memory or turn
}

// LoggedGet is a get that followed the search. Rank is 0 when the search
// did not list the id.
type LoggedGet struct {
	ID   string    `json:"id"`
	Rank int       `json:"rank"`
	At   time.Time `json:"at"`
}

type LoggedSearches struct {
	Searches []LoggedSearch `json:"searches"` // newest first
}

// SearchGroup is the searches of one project whose query differs only in
// case and punctuation.
type SearchGroup struct {
	Project  string    `json:"project"`
	Query    string    `json:"query"` // as last typed
	Flagged  bool      `json:"flagged,omitempty"`
	Searches int       `json:"searches"`
	Missed   int       `json:"missed"`
	Last     time.Time `json:"last"`
	Opened   []string  `json:"opened"` // every id a get took after one of them
}

type SearchGroups struct {
	Groups []SearchGroup `json:"groups"` // most missed first
}

// SearchSummary is the weekly line's numbers. OpenedShare is Opened over
// Opened + Missed: a search still waiting, or aside, counts in neither.
type SearchSummary struct {
	Project     string        `json:"project,omitempty"`
	Since       time.Time     `json:"since"`
	Searches    int           `json:"searches"`
	Opened      int           `json:"opened"`
	Missed      int           `json:"missed"`
	Waiting     int           `json:"waiting"`
	Aside       int           `json:"aside"`
	OpenedShare *float64      `json:"opened_share"` // 0 to 1; null with nothing settled
	MedianRank  *float64      `json:"median_rank"`  // of the gets a search had listed
	TopMissed   []SearchGroup `json:"top_missed"`   // at most 5
	// What the brain lost since it started: the numbers above lack them.
	Dropped int64 `json:"dropped"`
	Failed  int64 `json:"failed"`
}

type SearchLogPurgeRequest struct {
	Project string `json:"project"`
}

type SearchLogPurged struct {
	Searches int64 `json:"searches"`
	Gets     int64 `json:"gets"`
}
