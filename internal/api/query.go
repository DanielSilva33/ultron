package api

import "time"

// RunsPath lists agent runs (read capability).
const RunsPath = "/v1/runs"

// NextCursorHeader carries the cursor of the next /v1/runs page.
const NextCursorHeader = "X-Next-Cursor"

// RunFilter is a validated /v1/runs query. Nil or empty fields do not filter.
type RunFilter struct {
	Project, Status, Model string
	Session                string     // one session's runs, main and subagents
	Q                      string     // substring of id, item, agent type or project
	LiveSince              *time.Time // only open runs seen at or after it
	Stale                  *StaleCutoffs
	Limit                  int
	After                  *RunCursor // keyset: runs strictly older than it
}

// StaleCutoffs select the runs the reaper killed with ended_at at or after
// KilledSince, and the running runs a pass with the Quiet and OpenTool
// cutoffs would kill.
type StaleCutoffs struct{ Quiet, OpenTool, KilledSince time.Time }

// RunCursor is the position of the last run of a page, (started_at, id).
type RunCursor struct {
	StartedAt time.Time
	ID        string
}

// ProjectWindow carries the time bounds of the project counters.
type ProjectWindow struct {
	LiveSince, DayStart, WeekStart time.Time
}
