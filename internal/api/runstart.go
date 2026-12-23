package api

import "time"

// RunStartsPath reads which subagent runs hold a start their own events
// contradict (read capability) and, as a POST, moves starts (curate).
const RunStartsPath = "/v1/runs/starts"

// MaxStartMoves caps one POST.
const MaxStartMoves = 500

// StartFix is one run whose stored start is earlier than the evidence. By
// names it: StartByHook or StartByUsage.
type StartFix struct {
	Run  string    `json:"run"`
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	By   string    `json:"by"`
	// Called: the run has an API call. A brain that does not know the field
	// reads as false, so its start moves come out doubtful.
	Called bool `json:"called"`
}

const (
	StartByHook  = "start" // the SubagentStart a hook saw
	StartByUsage = "usage" // its first API call, or an older event; no hook saw it start
)

// StartLook is one run no evidence settles: it is listed and never written.
// To is the oldest evidence, older than From when Why is LookLate, and nil
// when there is none.
type StartLook struct {
	Run  string     `json:"run"`
	From time.Time  `json:"from"`
	To   *time.Time `json:"to"`
	Why  string     `json:"why"`
}

const (
	// LookUsageOverStart: its first API call is older than its hook's start,
	// and the stored start older still.
	LookUsageOverStart = "usage_over_start"
	// LookEventOverStart: the same with another of its events.
	LookEventOverStart = "event_over_start"
	// LookUsageNotInherited: no hook saw it start, and nothing shows that the
	// stored start is a copied time. It may be right, with a slow first call.
	LookUsageNotInherited = "usage_not_inherited"
	// LookEventsOnly: neither a hook's start nor a call, only later events.
	LookEventsOnly = "events_only"
	LookNoEvidence = "no_evidence"
	// LookLate: the stored start is later than the run's own first event or
	// call, so the launch was missed. No backfill moves it back.
	LookLate = "late"
)

// RunStarts: Runs counts the subagent runs, Early those that start more than
// two minutes before their first API call. Every run is one of Right (its
// evidence agrees), Fixes (its evidence corrects it) or Looks; both lists
// have the widest gap first. Inherited are the runs, of any of the three,
// whose stored start is a line copied from another run of the session; nil
// from a brain that does not list them.
type RunStarts struct {
	Runs      int         `json:"runs"`
	Early     int         `json:"early"`
	Right     int         `json:"right"`
	Fixes     []StartFix  `json:"fixes"`
	Looks     []StartLook `json:"looks"`
	Inherited []string    `json:"inherited"`
	Predated  Predated    `json:"predated"`
}

// Predated counts the sessions, main runs and projects whose first time is
// more than 5 s older than their own first event: an agent's copied start
// moves these too. Nothing corrects them.
type Predated struct {
	Sessions int `json:"sessions"`
	MainRuns int `json:"main_runs"`
	Projects int `json:"projects"`
}

// StartMove sets a run's start to To, only while it is still From.
type StartMove struct {
	Run  string    `json:"run"`
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type StartMovesRequest struct {
	Moves []StartMove `json:"moves"`
}

// StartMovesResponse: a run that is gone, not a subagent's or no longer at
// From is left alone and not counted.
type StartMovesResponse struct {
	Moved int `json:"moved"`
}
