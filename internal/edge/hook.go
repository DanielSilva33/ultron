package edge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	itemid "github.com/DanielSilva33/ultron/internal/ident"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
)

// maxPayload bounds what the hook reads; a larger payload is still a valid
// event with sizes only, never a reason to block Claude Code.
const maxPayload = 32 << 20

// Options is everything the hook needs. The caller fills Roots, Policy and
// Host from the compiled config (config.LoadHook).
type Options struct {
	SpoolDir string
	Roots    []string
	Policy   domain.Policy
	Off      bool   // ULTRON_OFF=1
	LostPath string // made on the first event that cannot be written; "" makes nothing
	TurnsDir string // holds the turn pass's wake file; "" touches nothing
	ProcCwd  string
	Host     string
	Backend  domain.Backend // a label from the base URL, never the URL
	Start    time.Time
	Now      func() time.Time
}

// HookOptionsFromEnv reads ULTRON_OFF, the backend label and the process
// cwd. Roots come only from the user's config: with none, every session is
// _other.
func HookOptionsFromEnv(start time.Time, spoolDir string) Options {
	o := Options{SpoolDir: spoolDir, Start: start, Now: time.Now, Off: os.Getenv("ULTRON_OFF") == "1",
		Backend: domain.BackendFromBaseURL(os.Getenv("ANTHROPIC_BASE_URL"))}
	o.ProcCwd, _ = os.Getwd()
	return o
}

// Event is one spool line. Every field is allowlisted: ids, enums, sizes,
// hashes, and at standard tier paths, command heads and scanned one-liners.
// Tool input and output text never appear.
type Event struct {
	V          int    `json:"v"`
	ID         string `json:"id"`
	TS         string `json:"ts"`
	HookUS     int64  `json:"hook_us,omitempty"`
	Host       string `json:"host,omitempty"`
	Event      string `json:"event"`
	Err        string `json:"err,omitempty"`
	Session    string `json:"session,omitempty"`
	Harness    string `json:"harness,omitempty"`
	Backend    string `json:"backend,omitempty"`
	Agent      string `json:"agent,omitempty"`
	AgentType  string `json:"agent_type,omitempty"`
	PromptID   string `json:"prompt_id,omitempty"`
	Project    string `json:"project,omitempty"`
	Tier       string `json:"tier,omitempty"`
	Model      string `json:"model,omitempty"`
	Effort     string `json:"effort,omitempty"`
	Perm       string `json:"perm,omitempty"`
	Source     string `json:"source,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Trigger    string `json:"trigger,omitempty"`
	ErrorKind  string `json:"error_kind,omitempty"`
	Transcript string `json:"transcript,omitempty"`
	AgentTr    string `json:"agent_transcript,omitempty"`
	Tool       string `json:"tool,omitempty"`
	ToolUse    string `json:"tool_use,omitempty"`
	Subagent   string `json:"subagent,omitempty"`
	Child      string `json:"child,omitempty"` // the run an Agent call launched
	ChildDone  bool   `json:"child_done,omitempty"`
	DurationMS *int64 `json:"duration_ms,omitempty"`
	InBytes    int    `json:"in_bytes,omitempty"`
	OutBytes   int    `json:"out_bytes,omitempty"`
	Exit       *int   `json:"exit,omitempty"`
	Interrupt  bool   `json:"interrupt,omitempty"`
	CmdSHA     string `json:"cmd_sha,omitempty"`
	CmdLen     int    `json:"cmd_len,omitempty"`
	Commit     string `json:"commit,omitempty"`
	// standard and full only
	Cwd     string `json:"cwd,omitempty"`
	Repo    string `json:"repo,omitempty"`
	Item    string `json:"item,omitempty"`
	Target  string `json:"target,omitempty"`
	CmdHead string `json:"cmd_head,omitempty"`
	Desc    string `json:"desc,omitempty"`
	Subject string `json:"subject,omitempty"`
	Handoff string `json:"handback,omitempty"`
}

// Lifecycle is a lifecycle event of a main session in a project folder:
// the one kind of event the caller may answer on stdout. The hook itself
// stays offline and prints nothing.
type Lifecycle struct {
	Event   string // SessionStart, SessionEnd, PreCompact or PostCompact
	Source  string
	Session string
	Mode    string
	Project Project
	Summary string // PostCompact's compact_summary
}

// RunHook never returns an error to its caller and never panics: Claude Code
// must not notice it. It reports what it did for tests and the bench.
func RunHook(stdin io.Reader, o Options) (wrote bool, err error) {
	wrote, _, err = Run(stdin, o)
	return wrote, err
}

// Run is RunHook that also names the lifecycle event it read, if any. The
// event is returned even when the spool write failed.
func Run(stdin io.Reader, o Options) (wrote bool, lc *Lifecycle, err error) {
	wrote, lc, _, err = Handle(stdin, o)
	return wrote, lc, err
}

// Handle is Run that also names the call the governor decides on: a
// PreToolUse of a tool that can start an agent. Like the lifecycle event,
// it is returned even when the spool write failed, and never for a
// project that is off.
func Handle(stdin io.Reader, o Options) (wrote bool, lc *Lifecycle, spawn *governor.Event, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
			wrote = writeError(o, "panic") == nil
		}
	}()
	if o.Off {
		return false, nil, nil, markOff(stdin, o.TurnsDir)
	}
	o.Roots = ExpandRoots(o.Roots)
	// Exit before reading when the process cwd is in an off project.
	if o.ProcCwd != "" && ResolveProject(o.ProcCwd, o.Roots, o.Policy).Tier == domain.TierOff {
		return false, nil, nil, nil
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, maxPayload))
	if err != nil {
		return writeError(o, "read") == nil, nil, nil, err
	}
	var p map[string]json.RawMessage
	if err := json.Unmarshal(raw, &p); err != nil {
		return writeError(o, "decode") == nil, nil, nil, err
	}
	cwd := str(p["cwd"])
	if cwd == "" {
		cwd = o.ProcCwd
	}
	proj := ResolveProject(cwd, o.Roots, o.Policy)
	if proj.Tier == domain.TierOff {
		return false, nil, nil, nil
	}
	ev := project(p, proj, cwd, o)
	lc = lifecycle(p, ev, proj)
	if spawn = spawnEvent(p); spawn != nil {
		spawn.Project = proj.Slug
	}
	line, err := encode(&ev, o.Start)
	if err != nil {
		return writeError(o, "encode") == nil, lc, spawn, err
	}
	if err := o.store(line); err != nil {
		return false, lc, spawn, err
	}
	if o.TurnsDir != "" && turnEvent[ev.Event] {
		// The daemon creates the file while the capture is on; a missing one
		// is the capture being off, and the hook never creates it.
		_ = os.Chtimes(TurnWakePath(o.TurnsDir), o.Now(), o.Now())
	}
	if m, ok := markEvent(p, ev, proj); ok {
		if line, err := encode(&m, o.Start); err == nil {
			_ = o.store(line)
		}
	}
	return true, lc, spawn, nil
}

// ReadSpawn is the governed call alone, for a hook whose config does not
// load. It has no project: the roots are unknown.
func ReadSpawn(stdin io.Reader) *governor.Event {
	raw, err := io.ReadAll(io.LimitReader(stdin, maxPayload))
	var p map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &p) != nil {
		return nil
	}
	return spawnEvent(p)
}

// spawnEvent reads the fields the governor decides on. They stay in
// memory: the description is never spooled below the standard tier.
func spawnEvent(p map[string]json.RawMessage) *governor.Event {
	tool := str(p["tool_name"])
	if str(p["hook_event_name"]) != "PreToolUse" || !governor.Governed(tool) {
		return nil
	}
	var in map[string]json.RawMessage
	_ = json.Unmarshal(p["tool_input"], &in)
	ev := governor.Event{Tool: tool, Description: str(in["description"]), SubagentType: str(in["subagent_type"]), To: str(in["to"])}
	if ev.To == "" {
		ev.To = str(in["recipient"])
	}
	return &ev
}

// HookLoss is what stops working when Claude Code does not call `ultron hook`
// on an event; "" is one that only adds detail. The doctor is red for a loss.
var HookLoss = map[string]string{
	"SessionStart":       "no session gets its brief or shows that it started",
	"SessionEnd":         "no session shows that it ended",
	"SubagentStart":      "no agent shows that it started, and the governor counts them",
	"SubagentStop":       "no agent shows that it ended, and the governor counts them",
	"PreToolUse":         "`ultron halt` and the governor refuse no agent",
	"PostToolUse":        "no tool call and no commit is recorded",
	"PostToolUseFailure": "a call that failed is recorded as refused",
	"Stop":               "no turn shows that it ended",
	"StopFailure":        "a turn that an API error ended looks as if it went on",
	"PreCompact":         "",
	"PostCompact":        "",
	"PermissionDenied":   "", // the end of the turn tells it too
}

// turnEvent: the events after which a transcript holds a new turn.
var turnEvent = map[string]bool{"UserPromptSubmit": true, "Stop": true, "SubagentStop": true, "SessionEnd": true, "PreCompact": true}

// markOff leaves the id of a session that runs with ULTRON_OFF=1, and
// nothing else: its transcript does not say so, and the turn pass and a
// later backfill must know.
func markOff(stdin io.Reader, turnsDir string) error {
	if turnsDir == "" {
		return nil
	}
	var p struct {
		Session string `json:"session_id"`
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, maxPayload))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}
	path, ok := TurnOffPath(turnsDir, p.Session)
	if !ok {
		return errors.New("no session id")
	}
	if _, err := os.Lstat(path); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return f.Close()
}

var sessionName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)

// TurnOffPath is the marker of a session no turn is taken from; ok is false
// for an id that cannot name a file.
func TurnOffPath(dir, session string) (string, bool) {
	return filepath.Join(dir, "off", session), sessionName.MatchString(session)
}

// TurnWakePath is the file a hook touches to wake the turn pass.
func TurnWakePath(dir string) string { return filepath.Join(dir, "wake") }

// lifecycle picks the events of a main session. A subagent's event carries
// an agent_id, and a session started as a named agent an agent_type: the
// raw keys decide, since ident() empties an id it does not like.
func lifecycle(p map[string]json.RawMessage, ev Event, proj Project) *Lifecycle {
	switch ev.Event {
	case "SessionStart", "SessionEnd", "PreCompact", "PostCompact":
	default:
		return nil
	}
	if ev.Session == "" || proj.Dir == "" || present(p["agent_id"]) || present(p["agent_type"]) {
		return nil
	}
	lc := &Lifecycle{Event: ev.Event, Source: ev.Source, Session: ev.Session, Mode: ev.Perm, Project: proj}
	if ev.Event == "PostCompact" {
		lc.Summary = str(p["compact_summary"])
	}
	return lc
}

func present(raw json.RawMessage) bool {
	s := string(bytes.TrimSpace(raw))
	return s != "" && s != "null" && s != `""`
}

// markEvent turns a PreToolUse of `ultron mark '<text>' && …` into a
// separate `mark` event, so the tool call keeps its own tool_pre. Telemetry
// keeps no text, so it gets no mark.
func markEvent(p map[string]json.RawMessage, ev Event, proj Project) (Event, bool) {
	if ev.Event != "PreToolUse" || ev.Tool != "Bash" || !proj.Tier.AtLeast(domain.TierStandard) {
		return Event{}, false
	}
	var in struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(p["tool_input"], &in)
	text, ok := MarkText(in.Command)
	if text = scanner.OneLine(text, maxMark); !ok || text == "" {
		return Event{}, false
	}
	// Derived from the tool_pre's id: a replayed payload yields the same mark.
	return Event{V: 1, ID: eventID(ev.ID, "mark"), TS: ev.TS, Host: ev.Host, Event: "mark", Session: ev.Session, Harness: ev.Harness,
		Backend: ev.Backend, Agent: ev.Agent, AgentType: ev.AgentType, Project: ev.Project, Tier: ev.Tier,
		Model: ev.Model, Effort: ev.Effort, Desc: text}, true
}

// WriteConfigError records an unreadable config without reading the payload.
func WriteConfigError(o Options) error {
	if o.Off {
		return nil
	}
	return writeError(o, "config")
}

func writeError(o Options, kind string) error {
	now := o.Now()
	ev := Event{V: 1, Event: "hook_error", Err: kind, Host: ident(o.Host, 64)}
	ev.TS = now.UTC().Format(time.RFC3339Nano)
	ev.ID = eventID(kind, "", "hook_error", "", strconv.FormatInt(now.UnixNano(), 10), strconv.Itoa(os.Getpid()))
	line, err := encode(&ev, o.Start)
	if err != nil {
		return err
	}
	return o.store(line)
}

// store appends one event. One that cannot be written leaves an empty file,
// which a full disk still takes; a later loss keeps the time of the first.
func (o Options) store(line []byte) error {
	err := spool.Append(o.SpoolDir, o.Now(), line)
	if err != nil && o.LostPath != "" {
		if f, merr := os.OpenFile(o.LostPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); merr == nil {
			_ = f.Close()
		}
	}
	return err
}

var (
	exitCodeRe = regexp.MustCompile(`^Exit code (\d{1,3})\b`)
	commitRe   = regexp.MustCompile(`^\[[^\]\s]+(?: \([a-z -]+\))? ([0-9a-f]{7,40})\] (.*)$`)
)

func project(p map[string]json.RawMessage, proj Project, cwd string, o Options) Event {
	now := o.Now()
	std := proj.Tier.AtLeast(domain.TierStandard)
	ev := Event{
		V:          1,
		TS:         now.UTC().Format(time.RFC3339Nano),
		Host:       ident(o.Host, 64),
		Event:      ident(str(p["hook_event_name"]), 40),
		Session:    ident(str(p["session_id"]), 128),
		Harness:    string(domain.HarnessClaudeCode),
		Backend:    string(o.Backend),
		Agent:      ident(str(p["agent_id"]), 128),
		AgentType:  ident(str(p["agent_type"]), 64),
		PromptID:   ident(str(p["prompt_id"]), 64),
		Project:    proj.Slug,
		Tier:       string(proj.Tier),
		Model:      ident(str(p["model"]), 64),
		Effort:     effort(p["effort"]),
		Perm:       ident(str(p["permission_mode"]), 32),
		Source:     ident(str(p["source"]), 32),
		Reason:     ident(str(p["reason"]), 32),
		Trigger:    ident(str(p["trigger"]), 32),
		Transcript: transcriptPath(str(p["transcript_path"])),
		AgentTr:    transcriptPath(str(p["agent_transcript_path"])),
		Tool:       ident(str(p["tool_name"]), 128),
		ToolUse:    ident(str(p["tool_use_id"]), 128),
		InBytes:    len(p["tool_input"]),
	}
	if ev.Event == "" {
		ev.Event = "unknown"
	}
	if d, ok := number(p["duration_ms"]); ok {
		ev.DurationMS = &d
	}
	if b, ok := boolean(p["is_interrupt"]); ok {
		ev.Interrupt = b
	}
	if ev.ToolUse != "" {
		ev.ID = eventID(ev.Session, ev.Agent, ev.Event, ev.ToolUse)
	} else {
		ev.ID = eventID(ev.Session, ev.Agent, ev.Event, "", strconv.FormatInt(now.UnixNano(), 10), strconv.Itoa(os.Getpid()))
	}

	errText := str(p["error"])
	switch ev.Event {
	case "PostToolUse":
		ev.OutBytes = len(p["tool_response"])
	case "PostToolUseFailure":
		ev.OutBytes = len(p["error"])
	case "StopFailure":
		ev.ErrorKind = scanner.Field(ident(errText, 40))
	}
	if !std {
		// The transcript's directory encodes the cwd; keep the file name.
		ev.Transcript, ev.AgentTr = baseOnly(ev.Transcript), baseOnly(ev.AgentTr)
	}
	if scanner.Suspicious(cwd) {
		// The dash-encoding erases separator-dependent secrets.
		ev.Transcript, ev.AgentTr = quarantine(ev.Transcript), quarantine(ev.AgentTr)
	}
	ev.Transcript = scanTranscript(ev.Transcript, ev.Session, ev.Agent)
	ev.AgentTr = scanTranscript(ev.AgentTr, ev.Session, ev.Agent)
	if std {
		// A cut cwd would name another folder: ship none.
		if c := scanner.Field(proj.Rel); len(c) <= maxCwd {
			ev.Cwd = c
		}
		repo, item := itemid.WorktreeItem(filepath.ToSlash(proj.Rel))
		ev.Repo, ev.Item = scanner.Field(ident(repo, 64)), scanner.Field(item)
		// The compaction summariser also fires SubagentStop, with an empty
		// agent_type and the whole summary as the message: not a handback.
		if ev.Event == "SubagentStop" && ev.AgentType != "" {
			ev.Handoff = scanner.OneLine(str(p["last_assistant_message"]), 160)
		}
	}

	// No live payload has it; a backfill puts the Agent call's item here.
	if std && ev.Event == "SubagentStart" {
		ev.Desc = scanner.OneLine(str(p["description"]), 160)
	}

	var in map[string]json.RawMessage
	_ = json.Unmarshal(p["tool_input"], &in)
	switch tool := str(p["tool_name"]); {
	case tool == "Bash":
		cmd := str(in["command"])
		if cmd != "" {
			sum := sha256.Sum256([]byte(cmd))
			ev.CmdSHA, ev.CmdLen = hex.EncodeToString(sum[:16]), len(cmd)
		}
		head := CmdHead(cmd)
		switch ev.Event {
		case "PostToolUse":
			zero := 0
			ev.Exit = &zero
			var resp struct {
				Stdout      string `json:"stdout"`
				Interrupted bool   `json:"interrupted"`
			}
			_ = json.Unmarshal(p["tool_response"], &resp)
			ev.Interrupt = ev.Interrupt || resp.Interrupted
			if HasCommit(cmd) {
				if m := commitLine(resp.Stdout); m != nil {
					ev.Commit = m[1]
					if std {
						ev.Subject = scanner.OneLine(m[2], 160)
					}
				}
			}
		case "PostToolUseFailure":
			if m := exitCodeRe.FindStringSubmatch(errText); m != nil {
				n, _ := strconv.Atoi(m[1])
				ev.Exit = &n
			}
		}
		if std {
			ev.CmdHead = head
			// A run that never moved its cwd (a subagent working through
			// absolute paths): the folder its command cds into places it.
			if proj.Rel == "" {
				ev.Target = cdTarget(CdDir(cmd), proj, o)
			}
		}
	case tool == "Agent" || tool == "Task":
		ev.Subagent = scanner.Field(ident(str(in["subagent_type"]), 64))
		if std {
			ev.Desc = scanner.OneLine(str(in["description"]), 160)
		}
		if ev.Event == "PostToolUse" {
			var resp struct {
				AgentID string `json:"agentId"`
				Status  string `json:"status"`
			}
			_ = json.Unmarshal(p["tool_response"], &resp)
			// A background call answers at once with "async_launched". The end
			// is sent at every tier: the cap counts the agents of them all.
			child := ident(resp.AgentID, 128)
			ev.ChildDone = child != "" && resp.Status == "completed"
			if std || ev.ChildDone {
				ev.Child = child
			}
		}
	case tool == "SubagentHandback":
		// Real SubagentStop carries no last_assistant_message for Agent-tool
		// subagents; the report is this tool's input.
		if std {
			ev.Handoff = scanner.OneLine(str(in["message"]), 160)
		}
	case tool == "WebFetch":
		if std {
			if u, err := url.Parse(str(in["url"])); err == nil {
				ev.Target = scanner.Field(ident(u.Hostname(), 128))
			}
		}
	case tool == "Read" || tool == "Write" || tool == "Edit" || tool == "MultiEdit" || tool == "NotebookEdit":
		if std {
			fp := str(in["file_path"])
			if fp == "" {
				fp = str(in["notebook_path"])
			}
			ev.Target = targetPath(fp, proj, cwd, o)
		}
	case tool == "Grep" || tool == "Glob":
		if std {
			ev.Target = targetPath(str(in["path"]), proj, cwd, o)
		}
	}
	return ev
}

// encode stamps the hook's own duration and keeps the line under the spool
// cap by dropping the optional text fields first.
func encode(ev *Event, start time.Time) ([]byte, error) {
	ev.HookUS = time.Since(start).Microseconds()
	b, err := json.Marshal(ev)
	if err != nil {
		return nil, err
	}
	if len(b)+1 <= spool.MaxLine {
		return b, nil
	}
	ev.Desc, ev.Subject, ev.Handoff, ev.Target, ev.Cwd, ev.Transcript, ev.AgentTr = "", "", "", "", "", "", ""
	b, err = json.Marshal(ev)
	if err == nil && len(b)+1 > spool.MaxLine {
		return nil, errors.New("event too large")
	}
	return b, err
}

// commitLine finds git commit's summary line; earlier segments may have
// printed first, so the first 64 lines are searched.
func commitLine(stdout string) []string {
	for i := 0; i < 64 && stdout != ""; i++ {
		var line string
		line, stdout, _ = strings.Cut(stdout, "\n")
		if m := commitRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			return m
		}
	}
	return nil
}

func eventID(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func str(raw json.RawMessage) string {
	if len(raw) == 0 || raw[0] != '"' {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

func number(raw json.RawMessage) (int64, bool) {
	var f float64
	if len(raw) == 0 || json.Unmarshal(raw, &f) != nil || f < 0 || f > 1e12 {
		return 0, false
	}
	return int64(f), true
}

func boolean(raw json.RawMessage) (bool, bool) {
	var b bool
	if len(raw) == 0 || json.Unmarshal(raw, &b) != nil {
		return false, false
	}
	return b, true
}

// effort is documented as {"level": "high"}; a bare string is accepted too.
func effort(raw json.RawMessage) string {
	if s := str(raw); s != "" {
		return ident(s, 16)
	}
	var e struct {
		Level string `json:"level"`
	}
	if len(raw) > 0 && raw[0] == '{' && json.Unmarshal(raw, &e) == nil {
		return ident(e.Level, 16)
	}
	return ""
}

// ident keeps s only when it is a short token of id-safe characters, so a
// field that should hold an id can never smuggle free text into the spool.
func ident(s string, max int) string {
	if s == "" || len(s) > max {
		return ""
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-:[]@/", r)) {
			return ""
		}
	}
	return s
}

// transcriptPath keeps only a .jsonl path: the edge needs it to read usage.
func transcriptPath(s string) string {
	if !filepath.IsAbs(s) || !strings.HasSuffix(s, ".jsonl") || len(s) > 512 || bytes.ContainsAny([]byte(s), "\n\r") {
		return ""
	}
	return s
}

// scanTranscript quarantines a transcript path whose directory, the
// dash-encoded cwd, holds a secret. The session and agent ids in it are
// masked first: they are ids, and a session id is a uuid.
func scanTranscript(p, session, agent string) string {
	probe := p
	if session != "" {
		probe = strings.ReplaceAll(probe, session, "session")
	}
	if agent != "" {
		probe = strings.ReplaceAll(probe, agent, "agent")
	}
	if scanner.Field(probe) == scanner.Quarantined {
		return scanner.Quarantined
	}
	return p
}

func quarantine(p string) string {
	if p == "" {
		return ""
	}
	return scanner.Quarantined
}

func baseOnly(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Base(p)
}

// maxCwd is the longest relative cwd an event carries.
const maxCwd = 300

// targetPath is relPath, except that a path landing in a project below the
// standard tier, or a relative one that cannot be placed, is dropped.
func targetPath(p string, proj Project, cwd string, o Options) string {
	abs := p
	if !filepath.IsAbs(abs) {
		if !filepath.IsAbs(cwd) {
			return ""
		}
		abs = filepath.Join(cwd, p)
	}
	if p == "" || !ResolveProject(abs, o.Roots, o.Policy).Tier.AtLeast(domain.TierStandard) {
		return ""
	}
	// Scan both: Clean folds :// into :/ before, and splices /./ after.
	if scanner.Suspicious(p) {
		return scanner.Quarantined
	}
	return scanner.Field(relPath(abs, proj.Dir))
}

// cdTarget is dir relative to its project folder when dir is in proj's own
// project at standard tier or above, as a cwd ships; "" otherwise.
func cdTarget(dir string, proj Project, o Options) string {
	if dir == "" {
		return ""
	}
	q := ResolveProject(dir, o.Roots, o.Policy)
	if q.Dir == "" || q.Slug != proj.Slug || q.Slug == domain.OtherProject || !q.Tier.AtLeast(domain.TierStandard) {
		return ""
	}
	if scanner.Suspicious(dir) {
		return scanner.Quarantined
	}
	if c := scanner.Field(q.Rel); len(c) <= maxCwd {
		return c
	}
	return ""
}

// relPath shows a path relative to the project root, ~ for home, or as is.
func relPath(p, dir string) string {
	if p == "" || strings.ContainsAny(p, "\n\r") {
		return ""
	}
	if dir != "" {
		if rel, err := filepath.Rel(dir, p); err == nil && !strings.HasPrefix(rel, "..") {
			return scanner.Truncate(rel, 300)
		}
	}
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, h+string(filepath.Separator)) {
		p = "~" + p[len(h):]
	}
	return scanner.Truncate(p, 300)
}
