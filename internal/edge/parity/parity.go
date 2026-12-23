// Package parity checks the brain's token totals for one session against an
// independent tally of its transcripts. The tally must not share code with
// the usage adapter: a shared reader would agree with itself.
package parity

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/DanielSilva33/ultron/internal/api"
)

// Totals are the four usage fields summed over distinct API calls.
type Totals struct {
	Input, Output, CacheRead, CacheCreation int64
	Calls                                   int
}

func (t *Totals) add(o Totals) {
	t.Input += o.Input
	t.Output += o.Output
	t.CacheRead += o.CacheRead
	t.CacheCreation += o.CacheCreation
	t.Calls += o.Calls
}

type tallyLine struct {
	RequestID string `json:"requestId"`
	UUID      string `json:"uuid"`
	Message   *struct {
		ID    string `json:"id"`
		Usage *struct {
			Input         int64 `json:"input_tokens"`
			Output        int64 `json:"output_tokens"`
			CacheRead     int64 `json:"cache_read_input_tokens"`
			CacheCreation int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// Tally sums one transcript: every line with message.usage counts once per
// key (message.id, else requestId, else uuid), its first occurrence winning.
func Tally(path string) (Totals, error) {
	return tally(path, map[string]bool{}, &Totals{})
}

// tally is Tally that also adds the keys session has not seen to sum, so one
// API call logged in two transcripts counts once for the session, as in the
// brain (message_id is its key).
func tally(path string, session map[string]bool, sum *Totals) (Totals, error) {
	var t Totals
	f, err := os.Open(path)
	if err != nil {
		return t, err
	}
	defer f.Close()
	seen := map[string]bool{}
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		b, err := r.ReadBytes('\n')
		var l tallyLine
		if len(b) > 0 && json.Unmarshal(b, &l) == nil && l.Message != nil && l.Message.Usage != nil {
			key := l.Message.ID
			if key == "" {
				key = l.RequestID
			}
			if key == "" {
				key = l.UUID
			}
			u := l.Message.Usage
			call := Totals{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheCreation: u.CacheCreation, Calls: 1}
			if !seen[key] {
				seen[key] = true
				t.add(call)
			}
			if !session[key] {
				session[key] = true
				sum.add(call)
			}
		}
		if errors.Is(err, io.EOF) {
			return t, nil
		}
		if err != nil {
			return t, err
		}
	}
}

// Agent is one run's transcript tally; ID is the session id for the main run.
type Agent struct {
	ID, Kind string
	Totals   Totals
}

// Session is a session's tally. Total, the gated figure, counts each API
// call once across all its transcripts. Agents are informational: each
// transcript deduped on its own, summed per agent ID (the same session file
// can sit under two project dirs).
type Session struct {
	Agents []Agent
	Total  Totals
}

// TallySession tallies <root>/*/<session>.jsonl and its subagent transcripts.
func TallySession(root, session string) (Session, error) {
	var s Session
	mains, err := filepath.Glob(filepath.Join(root, "*", session+".jsonl"))
	if err != nil {
		return s, err
	}
	subs, err := filepath.Glob(filepath.Join(root, "*", session, "subagents", "agent-*.jsonl"))
	if err != nil {
		return s, err
	}
	if len(mains)+len(subs) == 0 {
		return s, fmt.Errorf("no transcript for session %s", session)
	}
	seen := map[string]bool{}
	for _, p := range append(mains, subs...) {
		t, err := tally(p, seen, &s.Total)
		if err != nil {
			return s, err
		}
		a := Agent{ID: session, Kind: "main", Totals: t}
		if base := filepath.Base(p); strings.HasPrefix(base, "agent-") {
			a = Agent{ID: strings.TrimSuffix(strings.TrimPrefix(base, "agent-"), ".jsonl"), Kind: "subagent", Totals: t}
		}
		if i := slices.IndexFunc(s.Agents, func(o Agent) bool { return o.ID == a.ID }); i >= 0 {
			s.Agents[i].Totals.add(t)
			continue
		}
		s.Agents = append(s.Agents, a)
	}
	return s, nil
}

// Tolerance is the largest relative difference a session field total may show.
const Tolerance = 0.01

// Report pairs each agent's tally with its run's brain totals.
type Report struct {
	Rows              []Row
	Transcript, Brain Totals
	Missing           int // agents with no run in the brain
	Extra             int // brain runs of the session with no transcript
	worstField        string
	worstDiff         float64
}

type Row struct {
	Agent
	Brain   Totals
	InBrain bool
}

// Compare builds the report; brain is every run of the session. Only the
// session totals are gated.
func Compare(s Session, brain []api.AgentRun) Report {
	byID := map[string]api.AgentRun{}
	rep := Report{Transcript: s.Total}
	for _, r := range brain {
		byID[r.ID] = r
		rep.Brain.add(brainTotals(r))
	}
	known := map[string]bool{}
	for _, a := range s.Agents {
		row := Row{Agent: a}
		if r, ok := byID[a.ID]; ok {
			row.InBrain = true
			row.Brain = brainTotals(r)
		} else {
			rep.Missing++
		}
		known[a.ID] = true
		rep.Rows = append(rep.Rows, row)
	}
	for _, r := range brain {
		if !known[r.ID] {
			rep.Extra++
		}
	}
	for _, f := range fields {
		if d := RelDiff(f.get(rep.Transcript), f.get(rep.Brain)); d > rep.worstDiff || rep.worstField == "" {
			rep.worstField, rep.worstDiff = f.name, d
		}
	}
	return rep
}

func brainTotals(r api.AgentRun) Totals {
	return Totals{Input: r.Tokens.Input, Output: r.Tokens.Output, CacheRead: r.Tokens.CacheRead, CacheCreation: r.Tokens.CacheWrite}
}

var fields = []struct {
	name string
	get  func(Totals) int64
}{
	{"input", func(t Totals) int64 { return t.Input }},
	{"output", func(t Totals) int64 { return t.Output }},
	{"cache_read", func(t Totals) int64 { return t.CacheRead }},
	{"cache_creation", func(t Totals) int64 { return t.CacheCreation }},
}

// RelDiff is |brain - transcript| / transcript; any brain tokens against an
// empty transcript read as 100%.
func RelDiff(transcript, brain int64) float64 {
	if transcript == brain {
		return 0
	}
	if transcript == 0 {
		return 1
	}
	d := float64(brain - transcript)
	if d < 0 {
		d = -d
	}
	return d / float64(transcript)
}

// OK reports whether every session field total is within Tolerance.
func (r Report) OK() bool { return r.worstDiff <= Tolerance }

// Write prints one line per agent, then the session totals and the verdict.
func (r Report) Write(w io.Writer) error {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "AGENT\tKIND\tIN\tOUT\tCACHE_READ\tCACHE_CREATE\tBRAIN IN\tBRAIN OUT\tBRAIN CACHE_READ\tBRAIN CACHE_CREATE\t")
	line := func(id, kind string, t, b Totals, inBrain bool) {
		if !inBrain {
			kind += " (no run)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t\n", id, kind, t.Input, t.Output, t.CacheRead, t.CacheCreation,
			b.Input, b.Output, b.CacheRead, b.CacheCreation)
	}
	for _, row := range r.Rows {
		line(row.ID, row.Kind, row.Totals, row.Brain, row.InBrain)
	}
	line("TOTAL", "session", r.Transcript, r.Brain, true)
	if err := tw.Flush(); err != nil {
		return err
	}
	verdict := "ok"
	if !r.OK() {
		verdict = "MISMATCH"
	}
	_, err := fmt.Fprintf(w, "parity %s: worst field %s differs %.3f%% (tolerance %.0f%%); agents without a run %d, runs without a transcript %d\n",
		verdict, r.worstField, 100*r.worstDiff, 100*Tolerance, r.Missing, r.Extra)
	return err
}
