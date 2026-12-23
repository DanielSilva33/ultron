package domain

import (
	"fmt"
	"time"
)

// EventType is the projector's classification of a hook event.
type EventType string

const (
	EventStart     EventType = "start"
	EventStop      EventType = "stop"     // the run ended (SubagentStop, SessionEnd)
	EventTurnEnd   EventType = "turn_end" // main run waits for input (Stop)
	EventStopFail  EventType = "stop_fail"
	EventToolPre   EventType = "tool_pre"
	EventToolPost  EventType = "tool_post"
	EventToolFail  EventType = "tool_fail"
	EventCommit    EventType = "commit"
	EventCompact   EventType = "compact"
	EventHookError EventType = "hook_error"
	// EventMark is an agent checkpoint: `ultron mark '<text>'` chained before a
	// command, split out of its PreToolUse by the hook. The text is in Desc.
	EventMark EventType = "mark"
	// EventToolDenied is synthesized by the projector, never read from the spool:
	// a tool_pre left open when its turn or run ends, or a PermissionDenied.
	EventToolDenied EventType = "tool_denied"
	// EventForkStop is a SubagentStop with an empty agent_type: a Claude Code
	// internal fork (the compaction summariser), not an Agent-tool run. It is
	// recorded on the session's main run and changes no run.
	EventForkStop EventType = "fork_stop"
	// EventBackfillEnd closes a run rebuilt from a transcript that records no
	// end: `ultron backfill` sends it, never a hook. The run reads as killed.
	EventBackfillEnd EventType = "backfill_end"
	EventOther       EventType = "other"
)

// BackfillEndHook is the hook name of EventBackfillEnd.
const BackfillEndHook = "BackfillEnd"

// TypeOf classifies a hook event. Compaction fires SubagentStop with an
// empty agent_type (seen in real captures): a fork stop, which must not end a run.
func TypeOf(hook, agentType, commit string) EventType {
	switch hook {
	case "SessionStart", "SubagentStart":
		return EventStart
	case "SubagentStop":
		if agentType == "" {
			return EventForkStop
		}
		return EventStop
	case "SessionEnd":
		return EventStop
	case "Stop":
		return EventTurnEnd
	case "StopFailure":
		return EventStopFail
	case "PreToolUse":
		return EventToolPre
	case "PostToolUse":
		if commit != "" {
			return EventCommit
		}
		return EventToolPost
	case "PostToolUseFailure":
		return EventToolFail
	case "PreCompact":
		return EventCompact
	case "hook_error":
		return EventHookError
	case "mark":
		return EventMark
	case BackfillEndHook:
		return EventBackfillEnd
	}
	return EventOther
}

// RunStatus is an agent run's state as last observed.
type RunStatus string

const (
	RunRunning  RunStatus = "running"
	RunIdle     RunStatus = "idle"
	RunDone     RunStatus = "done"
	RunLimitHit RunStatus = "limit_hit"
	RunFailed   RunStatus = "failed"
	RunKilled   RunStatus = "killed" // the reaper, or a backfill_end
)

// DefaultReapAfter is how long a running run may go without activity before
// the reaper kills it.
const DefaultReapAfter = 10 * time.Minute

// DefaultReapOpenToolAfter is how long an open tool call (PreToolUse with no
// PostToolUse yet: a long command, a permission prompt) shields a quiet run.
const DefaultReapOpenToolAfter = 60 * time.Minute

// ReapCutoffs drive one reaper pass: a running run with no event and no API
// call since Quiet is killed, unless a tool call it opened at or after
// OpenTool is still open.
type ReapCutoffs struct{ Quiet, OpenTool time.Time }

// StatusAfter is the run's status once event t was observed. The projector
// keeps the status of the latest event by (ts, event id), so replay and
// out-of-order delivery converge.
func StatusAfter(t EventType, errorKind string) RunStatus {
	switch t {
	case EventStop:
		return RunDone
	case EventTurnEnd:
		return RunIdle
	case EventBackfillEnd:
		return RunKilled
	case EventStopFail:
		if errorKind == "rate_limit" {
			return RunLimitHit
		}
		return RunFailed
	}
	return RunRunning
}

// SpoolEvent is one validated spool line, ready to project. Optional fields
// are empty or nil when absent.
type SpoolEvent struct {
	ID         string
	TS         time.Time
	Hook       string
	Type       EventType
	Session    string
	Harness    Harness // empty reads as claude-code
	Backend    Backend // empty when unknown
	Agent      string  // set only for events inside a subagent
	AgentType  string
	Project    string
	Tier       Tier
	Model      string
	Effort     string
	Perm       string
	Source     string
	Reason     string
	ErrorKind  string
	Err        string
	Tool       string
	ToolUse    string
	Subagent   string
	Child      string // the run an Agent call launched
	ChildDone  bool   // that call waited for the child, and it completed
	DurationMS *int64
	InBytes    *int
	OutBytes   *int
	Exit       *int
	Interrupt  bool
	CmdSHA     string
	CmdLen     *int
	CmdHead    string
	Commit     string
	Subject    string
	Target     string
	Desc       string
	Handback   string
	Cwd        string
	Repo       string
	Item       string
	HookUS     *int64
}

// RunID is the agent run an event belongs to: the subagent's id, else the
// session's main run (a fork stop included). Empty when the event has no
// session (hook errors).
func (e SpoolEvent) RunID() string {
	if e.Agent != "" && e.Type != EventForkStop {
		return e.Agent
	}
	return e.Session
}

// SpoolBatch is a contiguous byte range [Offset, End) of one spool file.
type SpoolBatch struct {
	Host     string
	HostKind string
	File     string
	Offset   int64
	End      int64
	Events   []SpoolEvent
	Labels   bool // Events only name the items of runs already stored
}

// IngestResult reports what one batch did.
type IngestResult struct {
	Cursor    int64
	Accepted  int
	Duplicate int
	// NewIDs lists what this call inserted: event ids for a spool batch,
	// message ids for usage rows. Listeners are told about these only.
	NewIDs []string
	// UnknownEnds: Agent calls that told the end of a run this session and
	// project do not have. They end nothing.
	UnknownEnds int
	// Notices are the main-session context crossings these usage rows raised.
	Notices []CtxNotice
}

// CursorGapError means the batch starts past the stored cursor: bytes in
// between were never ingested. The shipper must resend from Cursor.
type CursorGapError struct{ Cursor int64 }

func (e *CursorGapError) Error() string {
	return fmt.Sprintf("cursor gap: brain has %d", e.Cursor)
}

// ReapResult is one reaper pass: the runs it killed, sorted, and why.
type ReapResult struct {
	IDs                    []string
	Inactive, SessionEnded int
	Linked                 []string // runs given the item row they named
}

// CacheSplit is a call's cache writes by TTL: 5-minute and 1-hour.
type CacheSplit struct{ W5m, W1h int64 }

// UsageRow is one API call's token usage, deduplicated on MessageID.
type UsageRow struct {
	MessageID, Model, Session, Agent        string
	Harness                                 Harness // empty reads as claude-code
	Backend                                 Backend
	TS                                      time.Time
	Input, Output, CacheCreation, CacheRead int64
	CacheSplit                              *CacheSplit // nil: the line had no TTL split
	Ctx                                     *Ctx        // nil: not attributed
	HarnessVersion                          string      // the transcript's harness version; empty: unknown
}

// StartNamesItem: a session started this way was opened where it works. A
// /clear and a compaction report only where the shell sat.
func StartNamesItem(source string) bool { return source != "clear" && source != "compact" }
