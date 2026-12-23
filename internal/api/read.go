package api

import "time"

// Read API wire types. Field names follow web/src/api/types.ts; a
// field the brain has no source for yet is null, never invented.

type Tokens struct {
	Input      int64      `json:"input"`
	Output     int64      `json:"output"`
	CacheRead  int64      `json:"cache_read"`
	CacheWrite int64      `json:"cache_write"`
	Ctx        *CtxTotals `json:"ctx,omitempty"` // absent when the run has no call
}

// CtxTotals sums the attributed calls (ctx_method = chain) of a run: their
// total input and its estimated split per class (domain.CtxClassNames).
// TotalCalls counts every call of the run, attributed or not.
type CtxTotals struct {
	Calls      int64            `json:"calls"`
	TotalCalls int64            `json:"total_calls"`
	Input      int64            `json:"input"`             // input + cache read + cache write
	Classes    map[string]int64 `json:"classes,omitempty"` // absent when no call is attributed
	// Provenance, absent on rows shipped before it: calls per
	// harness version, and chain calls per percent of their hashes resolved.
	Versions map[string]int64 `json:"harness_versions,omitempty"`
	Resolved map[int]int64    `json:"resolved_pct,omitempty"`
}

func (t Tokens) Total() int64 { return t.Input + t.Output + t.CacheRead + t.CacheWrite }

// ProjectSummary is a superset of api.Project (slug, tier, host,
// first_seen, last_seen) with the panel counters, so its CLI decodes it.
// A project that only has items (no session seen yet) has a null tier,
// first_seen, last_seen and root_path, and no host.
type ProjectSummary struct {
	Slug       string     `json:"slug"`
	Tier       *string    `json:"tier"`
	Host       string     `json:"host,omitempty"`
	FirstSeen  *time.Time `json:"first_seen"`
	LastSeen   *time.Time `json:"last_seen"`
	RootPath   *string    `json:"root_path"`
	LiveAgents int        `json:"live_agents"`
	RunsToday  int        `json:"runs_today"`
	// No price table yet: spend is null until one exists.
	SpendTodayUSD *float64 `json:"spend_today_usd"`
	SpendWeekUSD  *float64 `json:"spend_week_usd"`
	TokensWeek    int64    `json:"tokens_week"`
}

// ProjectSummaries is the /v1/projects body, enveloped like
// api.ProjectList.
type ProjectSummaries struct {
	Projects []ProjectSummary `json:"projects"`
}

type Session struct {
	ID          string     `json:"id"`
	ProjectSlug string     `json:"project_slug"`
	HostID      string     `json:"host_id"`
	Channel     *string    `json:"channel"`
	Model       *string    `json:"model"`
	Harness     string     `json:"harness"`
	Backend     *string    `json:"backend"`
	StartedAt   time.Time  `json:"started_at"`
	EndedAt     *time.Time `json:"ended_at"`
}

type AgentRun struct {
	ID          string  `json:"id"`
	SessionID   string  `json:"session_id"`
	ProjectSlug string  `json:"project_slug"`
	HostID      string  `json:"host_id"`
	Item        *string `json:"item"`
	// ItemUnlinked: the run names an item that has no row, or is not linked
	// to it yet, so no board counts the run.
	ItemUnlinked bool       `json:"item_unlinked,omitempty"`
	Agent        string     `json:"agent"`
	Kind         string     `json:"kind"`
	Model        *string    `json:"model"`
	Effort       *string    `json:"effort"`
	Harness      string     `json:"harness"`
	Backend      *string    `json:"backend"`
	Status       string     `json:"status"`
	StartedAt    time.Time  `json:"started_at"`
	LastSeen     time.Time  `json:"last_seen"`
	EndedAt      *time.Time `json:"ended_at"`
	Tokens       Tokens     `json:"tokens"`
	CostUSD      *float64   `json:"cost_usd"`
	ToolCalls    int        `json:"tool_calls"`
	ToolDenied   int        `json:"tool_denied"`
	// CtxNotice is a live main run's latest context crossing while its
	// gauge is still disarmed; omitted otherwise.
	CtxNotice *CtxNotice `json:"ctx_notice,omitempty"`
}

type CtxNotice struct {
	At        time.Time `json:"at"`
	CtxTokens int64     `json:"ctx_tokens"`
	Threshold int64     `json:"threshold"`
}

// RunDetail is GET /v1/runs/{id}: what `ultron card` needs from the brain.
// RunCwd is the run's, Cwd its session's: both relative to the project
// folder, null when unknown.
// WriteTarget is the target of the run's latest successful file write, as
// the hook recorded it (relative to the project folder when inside it).
// BashCwd is the folder the run's latest Bash command that ran cd'd into
// (`cd <abs>` or `git -C <abs>`, in the run's project), relative to the
// project folder; the hook records it only for an event with no cwd.
type RunDetail struct {
	Run         AgentRun   `json:"run"`
	RunCwd      *string    `json:"run_cwd"`
	Cwd         *string    `json:"cwd"`
	WriteTarget *string    `json:"write_target"`
	BashCwd     *string    `json:"bash_cwd"`
	LastMark    *RunMark   `json:"last_mark"`
	Events      []RunEvent `json:"events"` // the last tool events, oldest first
}

type RunMark struct {
	TS   time.Time `json:"ts"`
	Text string    `json:"text"`
}

// RunEvent carries no content: the tool, its outcome, its exit code.
type RunEvent struct {
	TS       time.Time `json:"ts"`
	Type     string    `json:"type"`
	Tool     *string   `json:"tool"`
	ExitCode *int      `json:"exit_code"`
}

// ToolRun is one finished tool call. The raw-output fields belong to the
// tool output store, which does not exist yet.
type ToolRun struct {
	ID          string    `json:"id"`
	RunID       *string   `json:"run_id"`
	ProjectSlug string    `json:"project_slug"`
	Tool        *string   `json:"tool"`
	CmdHead     *string   `json:"cmd_head"`
	ExitCode    *int      `json:"exit_code"`
	DurationMS  *int64    `json:"duration_ms"`
	RawBytes    *int64    `json:"raw_bytes"`
	KeptBytes   *int64    `json:"kept_bytes"`
	Filter      *string   `json:"filter"`
	RawState    *string   `json:"raw_state"`
	StartedAt   time.Time `json:"started_at"`
	FinishedAt  time.Time `json:"finished_at"`
}

type ProjectDetail struct {
	Project  ProjectSummary `json:"project"`
	Sessions []Session      `json:"sessions"`
	ToolRuns []ToolRun      `json:"tool_runs"`
}

// Limits is the latest sample of every (meter, window): meters sorted by id,
// windows by minutes, arrays never null.
type Limits struct {
	Meters []LimitMeter `json:"meters"`
}

// LimitMeter.SampledAt is the newest of its windows.
type LimitMeter struct {
	ID        string        `json:"id"`
	SampledAt time.Time     `json:"sampled_at"`
	Windows   []LimitWindow `json:"windows"`
}

// LimitWindow.Utilization is a percentage (may exceed 100), null once
// ResetsAt has passed: a sample from before a reset says nothing about now.
type LimitWindow struct {
	Minutes     int        `json:"minutes"`
	Utilization *float64   `json:"utilization"`
	ResetsAt    *time.Time `json:"resets_at"`
	SampledAt   time.Time  `json:"sampled_at"`
}

type SpendDay struct {
	Day    string   `json:"day"` // YYYY-MM-DD, UTC
	USD    *float64 `json:"usd"`
	Tokens Tokens   `json:"tokens"`
}

type SpendSummary struct {
	TodayUSD    *float64   `json:"today_usd"`
	WeekUSD     *float64   `json:"week_usd"`
	TodayTokens Tokens     `json:"today_tokens"`
	WeekTokens  Tokens     `json:"week_tokens"`
	Daily       []SpendDay `json:"daily"` // last 7 days, oldest first
}

// Stream events. Only these types are ever sent: the UI drops nothing it
// does not know, so a new type is a contract change.
const (
	EventRunStarted    = "run.started"
	EventRunProgress   = "run.progress"
	EventRunFinished   = "run.finished"
	EventToolFinished  = "tool.finished"
	EventLimitsUpdated = "limits.updated"
	EventItemChanged   = "item.changed"
)

// ItemChangedEvent says that a route moved an item: read it again.
type ItemChangedEvent struct {
	Type        string    `json:"type"`
	At          time.Time `json:"at"`
	ItemID      string    `json:"item_id"`
	ProjectSlug string    `json:"project_slug"`
}

type RunStartedEvent struct {
	Type string    `json:"type"`
	At   time.Time `json:"at"`
	Run  AgentRun  `json:"run"`
}

type RunProgressEvent struct {
	Type       string    `json:"type"`
	At         time.Time `json:"at"`
	RunID      string    `json:"run_id"`
	Status     string    `json:"status"`
	Tokens     Tokens    `json:"tokens"`
	CostUSD    *float64  `json:"cost_usd"`
	ToolCalls  int       `json:"tool_calls"`
	ToolDenied int       `json:"tool_denied"`
	LastSeen   time.Time `json:"last_seen"`
}

type RunFinishedEvent struct {
	Type    string    `json:"type"`
	At      time.Time `json:"at"`
	RunID   string    `json:"run_id"`
	Status  string    `json:"status"`
	EndedAt time.Time `json:"ended_at"`
}

type ToolFinishedEvent struct {
	Type    string    `json:"type"`
	At      time.Time `json:"at"`
	ToolRun ToolRun   `json:"tool_run"`
}

// LimitsUpdatedEvent carries the whole Limits body, as GET /v1/limits does.
type LimitsUpdatedEvent struct {
	Type   string    `json:"type"`
	At     time.Time `json:"at"`
	Limits Limits    `json:"limits"`
}

// SessionsPath + "/{id}/usage" is one session's usage per run and model
// (read capability).
const SessionsPath = "/v1/sessions"

// LongPrompt is the prompt size (input + cache read + cache write) above
// which a model with a long-context price bills the call at it.
const LongPrompt = 100_000

// UsageBucket sums a session's calls by run (Agent; empty is the main
// thread), model and prompt size. W5m and W1h sum the calls that carry a
// TTL split; Unsplit is the cache write of the calls that do not.
type UsageBucket struct {
	Agent      string `json:"agent"`
	Model      string `json:"model"`
	Long       bool   `json:"long"` // prompt over LongPrompt
	Calls      int64  `json:"calls"`
	Input      int64  `json:"input"`
	Output     int64  `json:"output"`
	CacheRead  int64  `json:"cache_read"`
	CacheWrite int64  `json:"cache_write"`
	W5m        int64  `json:"cache_write_5m"`
	W1h        int64  `json:"cache_write_1h"`
	Unsplit    int64  `json:"cache_write_unsplit"`
}
