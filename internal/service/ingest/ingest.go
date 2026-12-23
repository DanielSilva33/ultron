// Package ingest validates spool batches and hands them to the projector.
package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// Projector writes a validated batch in one transaction.
type Projector interface {
	Project(ctx context.Context, b domain.SpoolBatch) (domain.IngestResult, error)
}

// ErrInvalid wraps an envelope error; the whole request is a 400.
var ErrInvalid = errors.New("invalid batch")

// Notifier hears about every committed batch: the runs it touched and its
// finished tool events. It must not block.
type Notifier interface {
	Committed(runs, toolEvents []string)
}

type Service struct {
	P      Projector
	U      UsageProjector
	L      LimitsProjector
	Now    func() time.Time
	Notify Notifier     // nil: nobody listens
	Log    *slog.Logger // nil: no warnings

	LimitsNotify LimitsNotifier // nil: nobody listens
	CtxNotify    CtxNotifier    // nil: nobody listens
}

// CtxNotifier hears about main-session context crossings. It must
// not block.
type CtxNotifier interface {
	CtxNotices(ns []domain.CtxNotice)
}

var (
	fileRe    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}\.jsonl$`)
	hex32Re   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	commitRe  = regexp.MustCompile(`^[0-9a-f]{7,40}$`)
	minTS     = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	hostKinds = map[string]bool{"mac": true, "homelab": true, "cloud": true}
)

const maxText = 1024

// Ingest validates the envelope (any error is ErrInvalid), then each line on
// its own: a bad line is reported and skipped, never fatal.
func (s Service) Ingest(ctx context.Context, req api.IngestRequest) (api.IngestResponse, error) {
	if err := checkEnvelope(req); err != nil {
		return api.IngestResponse{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	maxTS := now().Add(24 * time.Hour)
	b := domain.SpoolBatch{Host: req.Host, HostKind: req.HostKind, File: req.File, Offset: req.Offset, End: req.End, Labels: req.File == api.LabelFile}
	rejected := []api.RejectedLine{}
	for i, l := range req.Lines {
		ev, reason := parseLine(l, maxTS)
		if reason != "" {
			rejected = append(rejected, api.RejectedLine{Index: i, Reason: reason})
			continue
		}
		b.Events = append(b.Events, ev)
	}
	res, err := s.P.Project(ctx, b)
	if err != nil {
		return api.IngestResponse{}, err
	}
	if s.Notify != nil && len(res.NewIDs) > 0 && req.File != api.BackfillFile && !b.Labels {
		s.Notify.Committed(touched(b.Events, res.NewIDs))
	}
	return api.IngestResponse{Cursor: res.Cursor, Accepted: res.Accepted, Duplicate: res.Duplicate, Rejected: rejected, UnknownEnds: res.UnknownEnds}, nil
}

// touched lists the runs and finished tool events the batch inserted: a
// replayed event is not news. A subagent event also touches its main run,
// which it keeps live or revives; an Agent call its child, which it labels.
func touched(evs []domain.SpoolEvent, newIDs []string) (runs, tools []string) {
	fresh := make(map[string]bool, len(newIDs))
	for _, id := range newIDs {
		fresh[id] = true
	}
	seen := map[string]bool{}
	for _, e := range evs {
		if !fresh[e.ID] {
			continue
		}
		for _, id := range []string{e.RunID(), mainRun(e), e.Child} {
			if id != "" && !seen[id] {
				seen[id] = true
				runs = append(runs, id)
			}
		}
		if e.Type == domain.EventToolPost || e.Type == domain.EventToolFail || e.Type == domain.EventCommit {
			tools = append(tools, e.ID)
		}
	}
	return runs, tools
}

func mainRun(e domain.SpoolEvent) string {
	if e.Agent == "" {
		return ""
	}
	return e.Session
}

func checkEnvelope(r api.IngestRequest) error {
	switch {
	case !isIdent(r.Host, 64):
		return errors.New("host")
	case !hostKinds[r.HostKind]:
		return errors.New("host_kind")
	case !fileRe.MatchString(r.File) && r.File != api.BackfillFile && r.File != api.LabelFile:
		return errors.New("file")
	case r.Offset < 0 || r.End < r.Offset:
		return errors.New("offset/end")
	case len(r.Lines) > api.MaxIngestLines:
		return errors.New("too many lines")
	}
	var n int64
	for _, l := range r.Lines {
		n += int64(len(l)) + 1
	}
	if r.End-r.Offset < n {
		return errors.New("end does not cover the lines")
	}
	return nil
}

// wireEvent mirrors the spool line; unknown fields are ignored so a newer
// hook never breaks an older brain.
type wireEvent struct {
	V          int    `json:"v"`
	ID         string `json:"id"`
	TS         string `json:"ts"`
	HookUS     *int64 `json:"hook_us"`
	Event      string `json:"event"`
	Err        string `json:"err"`
	Session    string `json:"session"`
	Harness    string `json:"harness"`
	Backend    string `json:"backend"`
	Agent      string `json:"agent"`
	AgentType  string `json:"agent_type"`
	Project    string `json:"project"`
	Tier       string `json:"tier"`
	Model      string `json:"model"`
	Effort     string `json:"effort"`
	Perm       string `json:"perm"`
	Source     string `json:"source"`
	Reason     string `json:"reason"`
	ErrorKind  string `json:"error_kind"`
	Tool       string `json:"tool"`
	ToolUse    string `json:"tool_use"`
	Subagent   string `json:"subagent"`
	Child      string `json:"child"`
	ChildDone  bool   `json:"child_done"`
	DurationMS *int64 `json:"duration_ms"`
	InBytes    *int   `json:"in_bytes"`
	OutBytes   *int   `json:"out_bytes"`
	Exit       *int   `json:"exit"`
	Interrupt  bool   `json:"interrupt"`
	CmdSHA     string `json:"cmd_sha"`
	CmdLen     *int   `json:"cmd_len"`
	Commit     string `json:"commit"`
	Cwd        string `json:"cwd"`
	Repo       string `json:"repo"`
	Item       string `json:"item"`
	Target     string `json:"target"`
	CmdHead    string `json:"cmd_head"`
	Desc       string `json:"desc"`
	Subject    string `json:"subject"`
	Handback   string `json:"handback"`
}

// parseLine returns the event or a short reason code.
func parseLine(line string, maxTS time.Time) (domain.SpoolEvent, string) {
	var w wireEvent
	if err := json.Unmarshal([]byte(line), &w); err != nil {
		return domain.SpoolEvent{}, "json"
	}
	if w.V != 1 {
		return domain.SpoolEvent{}, "version"
	}
	if !hex32Re.MatchString(w.ID) {
		return domain.SpoolEvent{}, "id"
	}
	ts, err := time.Parse(time.RFC3339Nano, w.TS)
	if err != nil || ts.Before(minTS) || ts.After(maxTS) {
		return domain.SpoolEvent{}, "ts"
	}
	idents := []struct {
		name, v string
		max     int
	}{
		{"event", w.Event, 40}, {"err", w.Err, 40}, {"session", w.Session, 128}, {"agent", w.Agent, 128},
		{"agent_type", w.AgentType, 64}, {"model", w.Model, 64}, {"effort", w.Effort, 16},
		{"perm", w.Perm, 32}, {"source", w.Source, 32}, {"reason", w.Reason, 32},
		{"error_kind", w.ErrorKind, 40}, {"tool", w.Tool, 128}, {"tool_use", w.ToolUse, 128},
		{"subagent", w.Subagent, 64}, {"child", w.Child, 128},
	}
	for _, f := range idents {
		if f.v != "" && !isIdent(f.v, f.max) {
			return domain.SpoolEvent{}, f.name
		}
	}
	if w.Event == "" {
		return domain.SpoolEvent{}, "event"
	}
	if w.Harness != "" && !domain.Harness(w.Harness).Valid() {
		return domain.SpoolEvent{}, "harness"
	}
	if w.Backend != "" && !domain.Backend(w.Backend).Valid() {
		return domain.SpoolEvent{}, "backend"
	}
	if w.Agent != "" && w.Session == "" {
		return domain.SpoolEvent{}, "agent"
	}
	if w.Project != "" && (!isText(w.Project, 128) || strings.ContainsRune(w.Project, '/')) {
		return domain.SpoolEvent{}, "project"
	}
	tier := domain.Tier(w.Tier)
	switch tier {
	case "", domain.TierTelemetry, domain.TierStandard, domain.TierFull:
	default:
		return domain.SpoolEvent{}, "tier"
	}
	if w.CmdSHA != "" && !hex32Re.MatchString(w.CmdSHA) {
		return domain.SpoolEvent{}, "cmd_sha"
	}
	if w.Commit != "" && !commitRe.MatchString(w.Commit) {
		return domain.SpoolEvent{}, "commit"
	}
	if !inRange64(w.DurationMS, 1e12) || !inRange64(w.HookUS, 1e12) ||
		!inRange(w.InBytes, 1<<31-1) || !inRange(w.OutBytes, 1<<31-1) || !inRange(w.CmdLen, 1<<31-1) || !inRange(w.Exit, 255) {
		return domain.SpoolEvent{}, "number"
	}
	for _, t := range []string{w.Cwd, w.Repo, w.Item, w.Target, w.CmdHead, w.Desc, w.Subject, w.Handback} {
		if t != "" && !isText(t, maxText) {
			return domain.SpoolEvent{}, "text"
		}
	}
	// Lines spooled before the edge scanned these fields replay as written.
	for _, f := range []*string{&w.Cwd, &w.Repo, &w.Item, &w.Target, &w.CmdHead, &w.Desc, &w.Subject, &w.Handback, &w.ErrorKind, &w.Subagent, &w.Err} {
		*f = scanner.Field(*f)
	}
	project := w.Project
	if project == "" && w.Session != "" {
		project = domain.OtherProject
	}
	if tier == "" && project != "" {
		tier = domain.TierTelemetry // the brain has no user config; assume the least
	}
	return domain.SpoolEvent{
		ID: w.ID, TS: ts.UTC(), Hook: w.Event, Type: domain.TypeOf(w.Event, w.AgentType, w.Commit),
		Session: w.Session, Harness: domain.Harness(w.Harness), Backend: domain.Backend(w.Backend), Agent: w.Agent, AgentType: w.AgentType, Project: project, Tier: tier,
		Model: w.Model, Effort: w.Effort, Perm: w.Perm, Source: w.Source, Reason: w.Reason,
		ErrorKind: w.ErrorKind, Err: w.Err, Tool: w.Tool, ToolUse: w.ToolUse, Subagent: w.Subagent, Child: w.Child, ChildDone: w.ChildDone,
		DurationMS: w.DurationMS, InBytes: w.InBytes, OutBytes: w.OutBytes, Exit: w.Exit, Interrupt: w.Interrupt,
		CmdSHA: w.CmdSHA, CmdLen: w.CmdLen, CmdHead: w.CmdHead, Commit: w.Commit, Subject: w.Subject,
		Target: w.Target, Desc: w.Desc, Handback: w.Handback, Cwd: w.Cwd, Repo: w.Repo, Item: w.Item,
		HookUS: w.HookUS,
	}, ""
}

// isIdent matches the edge's ident charset.
func isIdent(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-:[]@/", r)) {
			return false
		}
	}
	return true
}

// isText is valid UTF-8, one line, no C0 or C1 control characters (a C1
// CSI, U+009B, starts a terminal escape like ESC [).
func isText(s string, max int) bool {
	if len(s) > max || !utf8.ValidString(s) {
		return false
	}
	return !scanner.HasControl(s)
}

func inRange(p *int, max int) bool       { return p == nil || (*p >= 0 && *p <= max) }
func inRange64(p *int64, max int64) bool { return p == nil || (*p >= 0 && *p <= max) }
