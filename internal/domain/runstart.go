package domain

import "time"

// RunStart is a subagent run's stored start beside what its events say.
type RunStart struct {
	Run        string
	Stored     time.Time
	LiveStart  *time.Time // the oldest SubagentStart a hook saw
	FirstEvent *time.Time // the oldest event of any kind but a backfill's
	FirstCall  *time.Time // the oldest usage row
	// Inherited: a backfill started another run of the session at the stored
	// time, so it is the time of a line both files copied.
	Inherited bool
}

// Predated counts the rows whose first time is older than their own first
// event. An agent's backfilled start is no event of its session or project.
type Predated struct {
	Sessions, MainRuns, Projects int
}

// StartMove sets a run's start to To, only while it is still From.
type StartMove struct {
	Run      string
	From, To time.Time
}
