// Package backfill rebuilds agent runs from Claude Code transcripts that
// predate the hooks. It reads a run's span (first and last line time, cwd,
// model) and its .meta.json, turns them into hook-shaped events through
// edge.Synthesize, and sends them to the ingest API like a spool file; usage
// goes through the usage adapter's reader. Nothing else leaves a transcript.
package backfill

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/usage"
	"github.com/DanielSilva33/ultron/internal/ident"
)

// maxBatchBytes keeps a request under the brain's body cap, as the shipper's.
const maxBatchBytes = 256 << 10

// Client is the part of brainclient a backfill uses: ingest, usage, and the
// read API to find the runs the hooks already captured.
type Client interface {
	Send(ctx context.Context, req api.IngestRequest) (api.IngestResponse, error)
	SendUsage(ctx context.Context, rows []api.UsageRow) (api.UsageResponse, error)
	SessionRuns(ctx context.Context, session string) ([]api.AgentRun, error)
}

type Options struct {
	Root     string   // ~/.claude/projects
	Sessions []string // empty: every session under Root
	Roots    []string
	Policy   domain.Policy
	Host     string
	HostKind string
	Client   Client // unused on a dry run
	DryRun   bool
	MaxLine  int // zero: the usage reader's default
	Log      *slog.Logger
	// Items only labels the runs the brain already holds without an item: no
	// usage, no end events, and a dry run still reads the brain.
	Items bool
}

// Stats sums one backfill.
type Stats struct {
	Sessions, Runs, Off, Live                int
	Events, Accepted, Duplicate, Rejected    int
	UsageRows, UsageAccepted, UnreadableRuns int
	Labels                                   Labels
}

// Labels counts what Items made of each run, by the source of its item.
type Labels struct {
	Description, Worktree int // sent
	None                  int // neither names one
	Orchestrator          int // a main run that launched an agent for another item
	Held                  int // the brain has its item: never sent
	Unlinked              int // of those held, the ones on no board: their item has no row yet
	Unknown               int // no such run in the brain
}

// Meta is the allowlist read from agent-<id>.meta.json. Its description is
// free text: only the "| <ITEM> <round>" it ends with leaves the host.
type Meta struct {
	AgentType   string `json:"agentType"`
	Model       string `json:"model"`
	Finished    bool   `json:"finished"`
	Description string `json:"description"`
}

// Run is one transcript: a session's main run (Agent empty) or a subagent.
type Run struct {
	Session, Agent, Path string
	Meta                 *Meta // subagents only; nil when absent or unreadable
}

// Find lists the runs under root as <dir>/<session>.jsonl and
// <dir>/<session>/subagents/agent-<id>.jsonl, subagents before their main
// run (see Backfill), sessions sorted. want filters by session id.
func Find(root string, want []string) ([]Run, error) {
	keep := func(s string) bool { return len(want) == 0 || slices.Contains(want, s) }
	mains, err := filepath.Glob(filepath.Join(root, "*", "*.jsonl"))
	if err != nil {
		return nil, err
	}
	subs, err := filepath.Glob(filepath.Join(root, "*", "*", "subagents", "agent-*.jsonl"))
	if err != nil {
		return nil, err
	}
	var runs []Run
	for _, p := range subs {
		s := filepath.Base(filepath.Dir(filepath.Dir(p)))
		if !keep(s) {
			continue
		}
		r := Run{Session: s, Agent: strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "agent-"), ".jsonl"), Path: p}
		r.Meta = readMeta(strings.TrimSuffix(p, ".jsonl") + ".meta.json")
		runs = append(runs, r)
	}
	for _, p := range mains {
		if s := strings.TrimSuffix(filepath.Base(p), ".jsonl"); keep(s) {
			runs = append(runs, Run{Session: s, Path: p})
		}
	}
	slices.SortStableFunc(runs, func(a, b Run) int {
		if c := strings.Compare(a.Session, b.Session); c != 0 {
			return c
		}
		if (a.Agent == "") != (b.Agent == "") {
			if a.Agent == "" {
				return 1
			}
			return -1
		}
		return strings.Compare(a.Agent, b.Agent)
	})
	return runs, nil
}

func readMeta(path string) *Meta {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var m Meta
	if json.Unmarshal(b, &m) != nil {
		return nil
	}
	return &m
}

// Span is what a backfill reads from a transcript.
type Span struct {
	First, Last time.Time
	// Launched is the newest line before the first answer. A subagent's file
	// opens with context copied from its session, each line under the time it
	// had there; the agent's own prompt is written at launch, after them.
	Launched time.Time
	Cwd      string // the first line's
	Model    string // the first API call's
	Source   string // how the session began: the first SessionStart's matcher
	Off      bool   // some line's cwd is in an off project

	answered bool
}

// start is when r began. A main run keeps its oldest line.
func (s Span) start(r Run) time.Time {
	if r.Agent != "" && !s.Launched.IsZero() {
		return s.Launched
	}
	return s.First
}

type spanLine struct {
	Type       string `json:"type"`
	Timestamp  string `json:"timestamp"`
	Cwd        string `json:"cwd"`
	Attachment struct {
		HookName string `json:"hookName"`
	} `json:"attachment"`
	Message *struct {
		Model string          `json:"model"`
		Usage json.RawMessage `json:"usage"`
	} `json:"message"`
}

// ReadSpan scans a transcript; tier judges every cwd it carries. A line that
// does not parse is skipped, as the usage reader does.
func ReadSpan(path string, tier func(cwd string) domain.Tier) (Span, error) {
	var s Span
	f, err := os.Open(path)
	if err != nil {
		return s, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		b, err := r.ReadBytes('\n')
		if len(b) > 0 {
			var l spanLine
			if json.Unmarshal(b, &l) == nil {
				s.add(l, tier)
			}
		}
		if errors.Is(err, io.EOF) {
			return s, nil
		}
		if err != nil {
			return s, err
		}
	}
}

func (s *Span) add(l spanLine, tier func(string) domain.Tier) {
	if l.Cwd != "" {
		if s.Cwd == "" {
			s.Cwd = l.Cwd
		}
		if tier(l.Cwd) == domain.TierOff {
			s.Off = true
		}
	}
	if m := l.Message; m != nil && s.Model == "" && len(m.Usage) > 0 && m.Model != "" && !strings.HasPrefix(m.Model, "<") {
		s.Model = m.Model
	}
	if src, ok := strings.CutPrefix(l.Attachment.HookName, "SessionStart:"); ok && s.Source == "" {
		s.Source = src
	}
	s.answered = s.answered || l.Type == "assistant"
	ts, err := time.Parse(time.RFC3339Nano, l.Timestamp)
	if err != nil {
		return
	}
	if !s.answered && ts.After(s.Launched) {
		s.Launched = ts
	}
	if s.First.IsZero() || ts.Before(s.First) {
		s.First = ts
	}
	if ts.After(s.Last) {
		s.Last = ts
	}
}

// EndHook is the hook that closes a historical run: SessionEnd (done) for a
// main run, whose transcript ended; SubagentStop (done) for a subagent its
// meta marks finished; else BackfillEnd (killed). An untyped SubagentStop is
// a fork stop, so a subagent needs its agent type to end as done.
func EndHook(r Run) string {
	if r.Agent == "" {
		return "SessionEnd"
	}
	if r.Meta != nil && r.Meta.Finished && r.Meta.AgentType != "" {
		return "SubagentStop"
	}
	return domain.BackfillEndHook
}

// fullModelID rejects the aliases and "inherit" a meta may carry.
func fullModelID(m string) bool { return strings.HasPrefix(m, "claude-") }

type event struct {
	hook string
	ts   time.Time
	p    map[string]json.RawMessage
}

// Events are the hook-shaped payloads for one run: its start (Span.start)
// and, unless the hooks already captured it, its end at the last line. A
// captured run keeps its live status: a start older than any live event can
// only move started_at earlier, and Backfill keeps a subagent's from that.
func Events(r Run, s Span, captured bool) []event {
	model := s.Model
	if model == "" && r.Meta != nil && fullModelID(r.Meta.Model) {
		model = r.Meta.Model
	}
	base := map[string]string{"session_id": r.Session, "cwd": s.Cwd}
	start := "SessionStart"
	if r.Agent != "" {
		start = "SubagentStart"
		base["agent_id"] = r.Agent
		if r.Meta != nil && r.Meta.AgentType != "" {
			base["agent_type"] = r.Meta.AgentType
		}
	}
	mk := func(hook string, ts time.Time, extra map[string]string) event {
		p := map[string]json.RawMessage{}
		for k, v := range base {
			p[k], _ = json.Marshal(v)
		}
		for k, v := range extra {
			p[k], _ = json.Marshal(v)
		}
		p["hook_event_name"], _ = json.Marshal(hook)
		return event{hook: hook, ts: ts, p: p}
	}
	first := map[string]string{}
	if model != "" {
		first["model"] = model
	}
	if r.Agent == "" && s.Source != "" {
		first["source"] = s.Source
	}
	if r.Meta != nil {
		if item, round := ident.AgentItem(r.Meta.Description); item != "" {
			first["description"] = "| " + item + " " + round
		}
	}
	evs := []event{mk(start, s.start(r), first)}
	if !captured {
		evs = append(evs, mk(EndHook(r), s.Last, nil))
	}
	return evs
}

// Backfill ships each session's usage, then its run events. Neither reaches
// a stream listener: Client must mark usage batches Backfill, and the event
// batches carry api.BackfillFile. Subagents go before their main run: a subagent event revives a
// killed main run whose last_seen it passes, so the main run's end must come
// last. Re-running sends the same ids and the same values.
func Backfill(ctx context.Context, o Options) (Stats, error) {
	var st Stats
	runs, err := Find(o.Root, o.Sessions)
	if err != nil {
		return st, err
	}
	roots := edge.ExpandRoots(o.Roots)
	tiers := map[string]domain.Tier{}
	tier := func(cwd string) domain.Tier {
		t, ok := tiers[cwd]
		if !ok {
			t = edge.ResolveProject(cwd, roots, o.Policy).Tier
			tiers[cwd] = t
		}
		return t
	}
	eo := edge.Options{Roots: roots, Policy: o.Policy, Host: o.Host}
	for i := 0; i < len(runs); {
		j := i
		for j < len(runs) && runs[j].Session == runs[i].Session {
			j++
		}
		one := o.session
		if o.Items {
			one = o.items
		}
		if err := one(ctx, runs[i:j], tier, eo, &st); err != nil {
			return st, fmt.Errorf("session %s: %w", runs[i].Session, err)
		}
		i = j
	}
	return st, nil
}

type read struct {
	Run
	Span
}

// spans reads a session's transcripts, without the runs of an off project.
func spans(runs []Run, tier func(string) domain.Tier, st *Stats) (ok []read, mainRead bool) {
	bad := 0
	for _, r := range runs {
		s, err := ReadSpan(r.Path, tier)
		if err != nil || s.First.IsZero() {
			bad++
			continue
		}
		if r.Agent == "" {
			mainRead = true
			if s.Off {
				// Privacy wins: an off main run hides its subagents too.
				st.UnreadableRuns += bad
				st.Off += len(runs) - bad
				return nil, true
			}
		}
		if !s.Off {
			ok = append(ok, read{r, s})
		}
	}
	st.UnreadableRuns += bad
	st.Off += len(runs) - bad - len(ok)
	return ok, mainRead
}

// items sends the start event of each run the brain holds with no item, when
// that event names one, as a label: the brain takes the item and nothing else.
func (o Options) items(ctx context.Context, runs []Run, tier func(string) domain.Tier, eo edge.Options, st *Stats) error {
	st.Sessions++
	st.Runs += len(runs)
	stored, err := o.Client.SessionRuns(ctx, runs[0].Session)
	if err != nil {
		return err
	}
	item, unlinked := map[string]string{}, map[string]bool{}
	for _, r := range stored {
		unlinked[r.ID] = r.ItemUnlinked
		item[r.ID] = ""
		if r.Item != nil {
			item[r.ID] = *r.Item
		}
	}
	open := false
	for _, r := range runs {
		switch it, held := item[r.id()]; {
		case !held:
			st.Labels.Unknown++
		case it != "":
			st.Labels.Held++
			if unlinked[r.id()] {
				st.Labels.Unlinked++
			}
		default:
			open = true
		}
	}
	if !open {
		return nil
	}
	ok, _ := spans(runs, tier, st)
	var lines []string
	launched := map[string]bool{} // the items its agents' descriptions name
	for _, r := range ok {
		e := Events(r.Run, r.Span, true)[0]
		b, shipped, err := edge.Synthesize(e.p, r.Cwd, e.ts, e.hook, eo)
		if err != nil {
			return err
		}
		if !shipped {
			continue
		}
		var ev edge.Event
		if err := json.Unmarshal(b, &ev); err != nil {
			return err
		}
		described, _ := ident.AgentItem(ev.Desc)
		if described != "" {
			launched[described] = true
		}
		if it, held := item[r.id()]; !held || it != "" {
			continue
		}
		switch {
		case described != "":
			st.Labels.Description++
		case ev.Item == "" || !domain.StartNamesItem(ev.Source):
			st.Labels.None++
			continue
		case r.Agent == "" && (len(launched) > 1 || len(launched) == 1 && !launched[ev.Item]):
			st.Labels.Orchestrator++
			continue
		default:
			st.Labels.Worktree++
		}
		lines = append(lines, string(b))
	}
	return o.send(ctx, api.LabelFile, lines, st)
}

func (r Run) id() string {
	if r.Agent == "" {
		return r.Session
	}
	return r.Agent
}

func (o Options) session(ctx context.Context, runs []Run, tier func(string) domain.Tier, eo edge.Options, st *Stats) error {
	st.Sessions++
	st.Runs += len(runs)
	ok, mainRead := spans(runs, tier, st)
	if len(ok) == 0 {
		return nil
	}
	if !o.DryRun {
		for _, r := range ok {
			sent, acc, err := usage.ShipTranscript(ctx, o.Client, r.Path, o.MaxLine, tier, o.Log)
			st.UsageRows += sent
			st.UsageAccepted += acc
			if err != nil {
				return err
			}
		}
	}
	captured := map[string]time.Time{} // the stored starts
	if !o.DryRun {
		live, err := o.Client.SessionRuns(ctx, runs[0].Session)
		if err != nil {
			return err
		}
		for _, r := range live {
			captured[r.ID] = r.StartedAt
		}
	}
	var lines []string
	add := func(p map[string]json.RawMessage, cwd string, ts time.Time, hook string) error {
		b, ok, err := edge.Synthesize(p, cwd, ts, hook, eo)
		if ok {
			lines = append(lines, string(b))
		}
		return err
	}
	var last read // the latest-ending subagent that shipped
	for _, r := range ok {
		id := r.id()
		stored, held := captured[id]
		if held {
			st.Live++
		}
		n := len(lines)
		for _, e := range Events(r.Run, r.Span, held) {
			// Its file may copy old answers too, which end Launched early.
			if r.Agent != "" && e.ts.Before(stored) {
				e.ts = stored
			}
			if err := add(e.p, r.Cwd, e.ts, e.hook); err != nil {
				return err
			}
		}
		if r.Agent != "" && len(lines) > n && r.Last.After(last.Last) {
			last = r
		}
	}
	// A subagent event creates its main run as running; with no main
	// transcript to close it, close it at the session's last subagent line.
	if _, held := captured[last.Session]; !mainRead && !last.Last.IsZero() && !held {
		p := map[string]json.RawMessage{}
		p["session_id"], _ = json.Marshal(last.Session)
		p["cwd"], _ = json.Marshal(last.Cwd)
		p["hook_event_name"], _ = json.Marshal(domain.BackfillEndHook)
		if err := add(p, last.Cwd, last.Last, domain.BackfillEndHook); err != nil {
			return err
		}
	}
	return o.send(ctx, api.BackfillFile, lines, st)
}

func (o Options) send(ctx context.Context, file string, lines []string, st *Stats) error {
	st.Events += len(lines)
	if o.DryRun {
		return nil
	}
	for len(lines) > 0 {
		req := api.IngestRequest{Host: o.Host, HostKind: o.HostKind, File: file}
		for n := 0; n < len(lines) && n < api.MaxIngestLines && (n == 0 || req.End+int64(len(lines[n])) < maxBatchBytes); n++ {
			req.Lines = append(req.Lines, lines[n])
			req.End += int64(len(lines[n])) + 1
		}
		res, err := o.Client.Send(ctx, req)
		if err != nil {
			return err
		}
		st.Accepted += res.Accepted
		st.Duplicate += res.Duplicate
		st.Rejected += len(res.Rejected)
		lines = lines[len(req.Lines):]
	}
	return nil
}
