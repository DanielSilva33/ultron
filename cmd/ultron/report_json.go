package main

import (
	"encoding/json"
	"io"
	"time"
)

// weekJSON is what --json prints. It names each field it takes from an answer
// of the brain, so one added there stays out until it is added here. A query
// and an opened id may be the name of a note: of both only counts go out.
type weekJSON struct {
	Project             string       `json:"project,omitempty"`
	Since               time.Time    `json:"since"`
	Docs                int          `json:"docs"`
	NoRoots             bool         `json:"no_roots,omitempty"`
	DocsChanged         int          `json:"docs_changed"`
	Turns               int          `json:"turns"`
	QuarantinedSections int          `json:"quarantined_sections"`
	QuarantinedTurns    int          `json:"quarantined_turns"`
	SearchLog           bool         `json:"search_log"`
	Tokens              []tokensJSON `json:"tokens"`
	Harvest             harvestJSON  `json:"harvest"`
	Rescanned           int          `json:"rescanned"`
	Secrets             int          `json:"secrets"`
	SecretIDs           []string     `json:"secret_ids,omitempty"` // memory ids, never their text
	Window              string       `json:"window"`               // --since as given
	Search              searchJSON   `json:"search"`
	SearchOn            bool         `json:"search_on"`
	TurnsOn             bool         `json:"turns_on"`
	QuarantinedFiles    int          `json:"quarantined_files"`
	Probes              []probeDay   `json:"probes"`
	Mirror              mirrorSum    `json:"mirror"`
	Rules               []rule       `json:"rules"`
	Line                string       `json:"line"`
}

// tokensJSON and harvestJSON are converted from the api types: a field added
// there does not compile until it is judged here.
type tokensJSON struct {
	Class  string `json:"class"`
	NoItem bool   `json:"no_item,omitempty"`
	Tokens int64  `json:"tokens"`
}

type harvestJSON struct {
	Rows        int  `json:"rows"`
	Week        int  `json:"week"`
	Proven      int  `json:"proven"`
	OverDays    int  `json:"over_days"`
	Retracted   int  `json:"retracted"`
	Aged        int  `json:"aged"`
	Unlogged    int  `json:"unlogged"`
	Used        int  `json:"used"`
	LintRefused *int `json:"lint_refused"`
	LintPast    *int `json:"lint_past"`
}

type searchJSON struct {
	Searches    int          `json:"searches"`
	Opened      int          `json:"opened"`
	Missed      int          `json:"missed"`
	Waiting     int          `json:"waiting"`
	Aside       int          `json:"aside"`
	OpenedShare *float64     `json:"opened_share"`
	MedianRank  *float64     `json:"median_rank"`
	TopMissed   []missedJSON `json:"top_missed"`
	Dropped     int64        `json:"dropped"`
	Failed      int64        `json:"failed"`
}

type missedJSON struct {
	Project  string `json:"project"`
	Searches int    `json:"searches"`
	Missed   int    `json:"missed"`
	Opened   int    `json:"opened"` // how many ids
}

func (w week) printJSON(out io.Writer) error {
	s := w.Search
	j := weekJSON{
		Project: w.Project, Since: w.Since, Docs: w.Docs, NoRoots: w.NoRoots, DocsChanged: w.DocsChanged, Turns: w.Turns,
		QuarantinedSections: w.QuarantinedSections, QuarantinedTurns: w.QuarantinedTurns, SearchLog: w.SearchLog,
		Tokens: []tokensJSON{}, Harvest: harvestJSON(w.Harvest), Rescanned: w.Rescanned, Secrets: w.Secrets, SecretIDs: w.SecretIDs,
		Window: w.Window, SearchOn: w.SearchOn, TurnsOn: w.TurnsOn, QuarantinedFiles: w.QuarantinedFiles,
		Probes: w.Probes, Mirror: w.Mirror, Rules: w.Rules, Line: w.Line,
		Search: searchJSON{Searches: s.Searches, Opened: s.Opened, Missed: s.Missed, Waiting: s.Waiting, Aside: s.Aside, OpenedShare: s.OpenedShare,
			MedianRank: s.MedianRank, TopMissed: []missedJSON{}, Dropped: s.Dropped, Failed: s.Failed},
	}
	for _, t := range w.Tokens {
		j.Tokens = append(j.Tokens, tokensJSON(t))
	}
	for _, g := range s.TopMissed {
		j.Search.TopMissed = append(j.Search.TopMissed, missedJSON{Project: g.Project, Searches: g.Searches, Missed: g.Missed, Opened: len(g.Opened)})
	}
	return json.NewEncoder(out).Encode(j)
}
