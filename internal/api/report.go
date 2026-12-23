package api

import "time"

// WeekReportPath reads what the memory held and took in since a time. As the
// search log: one project takes the search capability, every project curate.
const WeekReportPath = "/v1/report/week"

// ProbePath asks whether what was indexed on a day can be found by its title.
// Every project without curate answers with each piece's id and title empty.
// It searches without a line in the search log.
const ProbePath = "/v1/report/probe"

// ProbePieces is both how many pieces a probe looks for and how deep.
const ProbePieces = 5

// WeekReport is counts only. A named project counts its own scope, without
// the shared and global ones.
type WeekReport struct {
	Project             string        `json:"project,omitempty"`
	Since               time.Time     `json:"since"`
	Docs                int           `json:"docs"`               // mirrored now, under a root a search may read
	NoRoots             bool          `json:"no_roots,omitempty"` // no index root is readable, so Docs is 0
	DocsChanged         int           `json:"docs_changed"`       // of Docs: new or changed since
	Turns               int           `json:"turns"`              // said since
	QuarantinedSections int           `json:"quarantined_sections"`
	QuarantinedTurns    int           `json:"quarantined_turns"` // of Turns
	SearchLog           bool          `json:"search_log"`        // the brain records searches
	Tokens              []ClassTokens `json:"tokens"`            // of the item runs started since, most first
	Harvest             Harvest       `json:"harvest"`
	Rescanned           int           `json:"rescanned"`            // live memory rows read again with today's secret rules
	Secrets             int           `json:"secrets"`              // of Rescanned
	SecretIDs           []string      `json:"secret_ids,omitempty"` // of those rows, never their text
}

// Harvest counts the memory rows a harvester wrote; Rows 0 means none runs.
type Harvest struct {
	Rows      int `json:"rows"`      // ever
	Week      int `json:"week"`      // recorded since
	Proven    int `json:"proven"`    // of Week: the quote is the operator's own words, whole
	OverDays  int `json:"over_days"` // of the last 3 whole UTC days, those over HarvestBudget
	Retracted int `json:"retracted"` // of Week: retired by now
	Aged      int `json:"aged"`      // older than 4 weeks, Unlogged aside
	Unlogged  int `json:"unlogged"`  // as old, of a project with no logged search: nobody knows their use
	Used      int `json:"used"`      // of Aged: opened by a logged get
	// What the authority lint refused, and what got past it; null: no writer
	// runs it yet.
	LintRefused *int `json:"lint_refused"`
	LintPast    *int `json:"lint_past"`
}

// HarvestBudget is the most rows a day may add.
const HarvestBudget = 40

// ClassTokens is every token class of the runs of one item class, cache
// reads included.
type ClassTokens struct {
	Class  string `json:"class"`             // empty: the items have none
	NoItem bool   `json:"no_item,omitempty"` // the runs name items that have no row, so no class is known
	Tokens int64  `json:"tokens"`
}

// Probe is one day's answer. The brain keeps none; the CLI keeps the counts.
type Probe struct {
	Project string       `json:"project,omitempty"`
	Day     string       `json:"day"` // YYYY-MM-DD, UTC
	Found   int          `json:"found"`
	Pieces  []ProbePiece `json:"pieces"` // at most ProbePieces
	// Degraded is what a search went without, as in SearchResponse.
	Degraded string `json:"degraded,omitempty"`
	NoRoots  bool   `json:"no_roots,omitempty"` // no index root is readable: every doc is hidden
}

type ProbePiece struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Rank  int    `json:"rank"` // 0: not in the first ProbePieces
}
