package waste

import (
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/attr"
	"github.com/DanielSilva33/ultron/internal/edge/cost"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// Kinds, in the order the summary prints them.
const (
	CacheMiss    = "cache_miss"
	MainOver     = "main_over_120k"
	RunOver      = "run_over_150k"
	SmallRead    = "small_read_turn"
	RepeatRead   = "repeat_read"
	BashInput    = "bash_input"
	BigResult    = "big_result"
	GateLoop     = "gate_loop"
	ResumedAgent = "resumed_agent"
)

var Kinds = []string{CacheMiss, MainOver, RunOver, SmallRead, RepeatRead, BashInput, BigResult, GateLoop, ResumedAgent}

// Thresholds.
const (
	MainCtx      = 120_000 // tokens of context per main-thread call
	RunCtx       = 150_000 // tokens of context per subagent call
	ResumeCtx    = 100_000 // context of an agent a SendMessage wakes
	SmallBytes   = 2 << 10 // a read result under this could have been batched
	BashBytes    = 2 << 10 // Bash command text
	ResultBytes  = 8 << 10 // a non-reader tool result (the output-net trigger)
	RepeatReads  = 3
	GateRuns     = 3
	P3Threshold  = 0.02 // big results' share of a project's context that re-opens the output net
	agentTTL     = 5 * time.Minute
	mainTTL      = time.Hour
	maxPathBytes = 200
)

var (
	readTPB = attr.TokensPerByte(domain.CtxFileRead)
	outTPB  = attr.TokensPerByte(domain.CtxToolOutput)
	asstTPB = attr.TokensPerByte(domain.CtxAssistant)
)

// Finding is one detected waste. USD is an estimate at list price; Units is
// the same amount in the model's uncached input tokens.
type Finding struct {
	Kind     string         `json:"kind"`
	Project  string         `json:"project"`
	Session  string         `json:"session"`
	Run      string         `json:"run"`
	Turn     int            `json:"turn"` // 1-based call in the run
	Model    string         `json:"model"`
	USD      float64        `json:"usd"`
	Units    float64        `json:"units"`
	Unpriced bool           `json:"unpriced,omitempty"`
	Evidence map[string]any `json:"evidence"`
}

func priceOf(c *Call) (cost.Price, bool) {
	return cost.PriceOf(c.Model, cost.IsLong(c.Input, c.Read, c.Write))
}

// split is the call's usage in billed categories. A write the transcript
// did not split by TTL has no price, as in doctor --cost (see unsplit).
func split(c *Call) cost.Split {
	return cost.Split{Uncached: float64(c.Input), Read: float64(c.Read),
		W5m: float64(c.W5m), W1h: float64(c.W1h), Out: float64(c.Output)}
}

// unsplit is the call's cache write the transcript gave no TTL for.
func unsplit(c *Call) int64 { return max(c.Write-c.W5m-c.W1h, 0) }

// inputUSD is what the call's prompt cost.
func inputUSD(c *Call, p cost.Price) float64 {
	s := split(c)
	s.Out = 0
	return p.USD(s).Total()
}

// rereadUSD is what the call paid to read its context again: the part a
// batched call would not have paid.
func rereadUSD(c *Call, p cost.Price) float64 {
	return p.USD(cost.Split{Uncached: float64(c.Input), Read: float64(c.Read)}).Total()
}

type detector struct {
	scope *Scope
	out   []Finding
	// big and ctx sum, per project, the context tokens big results held
	// and the context of every call.
	big, ctx map[string]float64
}

// Detect runs every detector over the scope.
func Detect(s *Scope) *Report {
	d := &detector{scope: s, big: map[string]float64{}, ctx: map[string]float64{}}
	for _, r := range s.Runs {
		if r.Orchestrator { // its messages may wake an agent of the item
			d.resumed(r)
			continue
		}
		d.cacheMiss(r)
		d.over(r)
		d.smallRead(r)
		d.repeatRead(r)
		d.bashInput(r)
		d.bigResult(r)
		d.gateLoop(r)
		d.resumed(r)
	}
	return d.report()
}

// amount accumulates a finding's cost over calls of possibly different models.
type amount struct {
	usd, units float64
	unpriced   bool
}

func (a *amount) add(c *Call, usd func(p cost.Price) float64) {
	p, ok := priceOf(c)
	if !ok {
		a.unpriced = true
		return
	}
	v := usd(p)
	a.usd += v
	a.units += p.Units(v)
}

func (d *detector) find(kind string, r *Run, i int, a amount, ev map[string]any) {
	d.out = append(d.out, Finding{Kind: kind, Project: r.Project, Session: r.Session, Run: r.Label(), Turn: i + 1,
		Model: r.Calls[i].Model, USD: a.usd, Units: a.units, Unpriced: a.unpriced, Evidence: ev})
}

// carried prices n tokens that enter the context after call i: written by
// the next call, read by each call after it that still holds them. 0 when
// no later call holds them.
func carried(r *Run, i int, n float64) (a amount) {
	if end := r.last(i); end > i {
		a.add(r.Calls[i+1], func(p cost.Price) float64 { return p.Carried(n, r.w1h(), end-i-1) })
	}
	return a
}

// cacheMiss flags a call that wrote again most of the prefix the previous
// call had cached. The cost is the write over the read it replaced.
func (d *detector) cacheMiss(r *Run) {
	ttl := agentTTL
	if r.w1h() {
		ttl = mainTTL
	}
	for i := 1; i < len(r.Calls); i++ {
		c, prev := r.Calls[i], r.Calls[i-1]
		prefix := prev.Ctx()
		rewritten := min(prefix-c.Read, c.Write)
		if c.Skip || prefix == 0 || 2*rewritten <= prefix {
			continue
		}
		var a amount
		a.add(c, func(p cost.Price) float64 {
			w := p.W5m
			if c.W1h > 0 {
				w = p.W1h
			}
			return float64(rewritten) * (w - p.Hit) / 1e6
		})
		if unsplit(c) > 0 {
			a = amount{unpriced: true}
		}
		gap := c.TS.Sub(prev.TS)
		cause := "other"
		switch {
		case c.Model != prev.Model:
			cause = "model"
		case gap > ttl:
			cause = "idle"
		}
		d.find(CacheMiss, r, i, a, map[string]any{"prefix": prefix, "read": c.Read, "rewritten": rewritten,
			"gap_s": int64(gap.Seconds()), "ttl_s": int64(ttl.Seconds()), "cause": cause})
	}
}

// over flags a run whose calls exceed the context budget: 120k on the main
// thread, 150k in a subagent. The cost is the excess share of each prompt.
func (d *detector) over(r *Run) {
	kind, limit := RunOver, int64(RunCtx)
	if r.Agent == "" {
		kind, limit = MainOver, MainCtx
	}
	var a amount
	first, peak, n, calls := -1, -1, 0, 0
	for i, c := range r.Calls {
		if c.Skip {
			continue
		}
		calls++
		ctx := c.Ctx()
		if ctx <= limit {
			continue
		}
		n++
		if first < 0 {
			first = i
		}
		if peak < 0 || ctx > r.Calls[peak].Ctx() {
			peak = i
		}
		a.add(c, func(p cost.Price) float64 { return inputUSD(c, p) * float64(ctx-limit) / float64(ctx) })
	}
	if n == 0 {
		return
	}
	d.find(kind, r, first, a, map[string]any{"calls_over": n, "calls": calls, "peak": r.Calls[peak].Ctx(), "limit": limit})
}

// isReader reports a tool call that only reads.
func isReader(t *Tool) bool {
	switch t.Name {
	case "Read", "Grep", "Glob", "LS":
		return true
	case "Bash":
		return readOnly(t.Cmd)
	}
	return false
}

// what names a tool call without its content: the file or the command head.
func what(t *Tool, ev map[string]any) map[string]any {
	ev["tool"] = t.Name
	switch {
	case t.Name == "Bash":
		ev["head"] = edge.CmdHead(t.Cmd)
	case t.Path != "":
		ev["path"] = safePath(t.Path)
	}
	return ev
}

func safePath(p string) string {
	if len(p) > maxPathBytes {
		return "?"
	}
	return scanner.Field(p)
}

// smallRead flags a turn that made one read-only call with a small result
// and then went on: the read could have ridden the turn before or after.
// The cost is that call's re-read of its context.
func (d *detector) smallRead(r *Run) {
	for i, c := range r.Calls[:max(len(r.Calls)-1, 0)] {
		if c.Skip || len(c.Tools) != 1 {
			continue
		}
		t := c.Tools[0]
		if !t.Done || t.Result >= SmallBytes || !isReader(t) {
			continue
		}
		var a amount
		a.add(c, func(p cost.Price) float64 { return rereadUSD(c, p) })
		d.find(SmallRead, r, i, a, what(t, map[string]any{"result_bytes": t.Result, "ctx": c.Ctx()}))
	}
}

type fileRead struct {
	turn   int
	bytes  float64
	lo, hi int // the lines read
}

func (x fileRead) overlaps(y fileRead) bool { return x.lo <= y.hi && y.lo <= x.hi }

// repeatRead flags a file whose lines were read again in a run: three reads
// of the same lines, counting a read that overlaps an earlier one, through
// Read or a read-only cat, head, tail, sed or nl. Disjoint windows (paging
// through a file) are not repeats. The cost is each repeating read, whole,
// carried to the end of the run.
func (d *detector) repeatRead(r *Run) {
	reads := map[string][]fileRead{}
	var order []string
	for i, c := range r.Calls {
		if c.Skip {
			continue
		}
		for _, t := range c.Tools {
			spans := []span{{t.Path, t.Lo, t.Hi}}
			switch {
			case t.Name == "Bash":
				spans = readSpans(t.Cmd)
			case t.Name != "Read" || t.Path == "":
				continue
			}
			for _, s := range spans {
				if reads[s.path] == nil {
					order = append(order, s.path)
				}
				reads[s.path] = append(reads[s.path], fileRead{i, float64(t.Result) / float64(len(spans)), s.lo, s.hi})
			}
		}
	}
	for _, p := range order {
		rs := reads[p]
		if len(rs) < RepeatReads {
			continue
		}
		var a amount
		var total, repeat float64
		identical, repeats, turn := 0, 0, 0
		type win struct{ lo, hi int }
		seen := map[win]bool{}
		for n, x := range rs {
			total += x.bytes
			if seen[win{x.lo, x.hi}] {
				identical++
			}
			seen[win{x.lo, x.hi}] = true
			if !slices.ContainsFunc(rs[:n], x.overlaps) {
				continue
			}
			if repeats++; repeats == RepeatReads-1 {
				turn = x.turn
			}
			repeat += x.bytes
			k := carried(r, x.turn, x.bytes*readTPB)
			a.usd, a.units, a.unpriced = a.usd+k.usd, a.units+k.units, a.unpriced || k.unpriced
		}
		if repeats < RepeatReads-1 {
			continue
		}
		d.find(RepeatRead, r, turn, a, map[string]any{"path": safePath(p), "reads": len(rs),
			"bytes": int64(total), "repeat_bytes": int64(repeat), "identical": identical, "overlapping": repeats})
	}
}

// bashInput flags a Bash command over 2 KB. The cost is the whole command
// as generated tokens: output price, then carried.
func (d *detector) bashInput(r *Run) {
	for i, c := range r.Calls {
		if c.Skip {
			continue
		}
		for _, t := range c.Tools {
			if t.Name != "Bash" || len(t.Cmd) <= BashBytes {
				continue
			}
			n := float64(len(t.Cmd)) * asstTPB
			a := carried(r, i, n)
			a.add(c, func(p cost.Price) float64 { return n * p.Out / 1e6 })
			d.find(BashInput, r, i, a, what(t, map[string]any{"bytes": len(t.Cmd)}))
		}
	}
}

// nonReader reports a tool whose result is raw output: not a file read
// (Read, or a read-only Bash command that prints a file), a subagent
// handback or a skill body.
func nonReader(t *Tool) bool {
	switch t.Name {
	case "Read", "Agent", "Task", "Skill":
		return false
	case "Bash":
		return len(readPaths(t.Cmd)) == 0
	}
	return true
}

// bigResult flags a non-reader tool result over 8 KB. The cost is the
// result carried to the end of the run. It also sums, per project, the
// context those results held, for the output-net trigger.
func (d *detector) bigResult(r *Run) {
	for i, c := range r.Calls {
		if c.Skip {
			continue
		}
		d.ctx[r.Project] += float64(c.Ctx())
		for _, t := range c.Tools {
			if t.Result <= ResultBytes || !nonReader(t) {
				continue
			}
			n := float64(t.Result) * outTPB
			d.big[r.Project] += n * float64(r.last(i)-i)
			d.find(BigResult, r, i, carried(r, i, n), what(t, map[string]any{"result_bytes": t.Result}))
		}
	}
}

// gateLoop flags a gate command run three times or more with an edit
// before each re-run. The cost is every run from the third: its call's
// re-read and its result carried.
func (d *detector) gateLoop(r *Run) {
	type gate struct {
		turns []int
		tools []*Tool
		seq   int // the edit count at the last run
		gaps  int // re-runs that followed an edit
	}
	gates := map[string]*gate{}
	var order []string
	editSeq := 0
	for i, c := range r.Calls {
		for _, t := range c.Tools {
			key := ""
			if t.Name == "Bash" {
				key = gateKey(t.Cmd)
			}
			switch {
			case key != "" && !c.Skip:
				g := gates[key]
				if g == nil {
					g = &gate{seq: editSeq}
					gates[key] = g
					order = append(order, key)
				}
				if g.seq != editSeq {
					g.gaps++
				}
				g.seq = editSeq
				g.turns, g.tools = append(g.turns, i), append(g.tools, t)
			case key != "":
			case t.Name == "Edit" || t.Name == "Write" || t.Name == "MultiEdit" || t.Name == "NotebookEdit",
				t.Name == "Bash" && edits(t.Cmd):
				editSeq++
			}
		}
	}
	for _, key := range order {
		g := gates[key]
		if g.gaps < GateRuns-1 {
			continue
		}
		var a amount
		var bytes int64
		for n, i := range g.turns {
			bytes += g.tools[n].Result
			if n < GateRuns-1 {
				continue
			}
			a.add(r.Calls[i], func(p cost.Price) float64 { return rereadUSD(r.Calls[i], p) })
			k := carried(r, i, float64(g.tools[n].Result)*outTPB)
			a.usd, a.units, a.unpriced = a.usd+k.usd, a.units+k.units, a.unpriced || k.unpriced
		}
		d.find(GateLoop, r, g.turns[GateRuns-1], a, map[string]any{"head": edge.CmdHead(key), "runs": len(g.turns),
			"edit_gaps": g.gaps, "result_bytes": bytes})
	}
}

// resumed flags a SendMessage to a finished agent (its last call ran no
// tool) whose context was over 100k: its next call loads that context
// again. A running agent pays that prompt anyway. The cost is that call's
// prompt.
func (d *detector) resumed(r *Run) {
	woken := map[*Call]bool{}
	for _, c := range r.Calls {
		if c.Skip {
			continue
		}
		for _, t := range c.Tools {
			if t.Name != "SendMessage" || t.To == "" {
				continue
			}
			agent := d.scope.run(r.Session, t.To)
			if agent == nil || agent == r {
				continue
			}
			next := -1
			for j, k := range agent.Calls {
				if k.TS.After(c.TS) {
					next = j
					break
				}
			}
			if next < 1 {
				continue
			}
			wake, last := agent.Calls[next], agent.Calls[next-1]
			if last.Ctx() <= ResumeCtx || len(last.Tools) > 0 || woken[wake] {
				continue
			}
			woken[wake] = true
			var a amount
			a.add(wake, func(p cost.Price) float64 { return inputUSD(wake, p) })
			a.unpriced = a.unpriced || unsplit(wake) > 0
			d.find(ResumedAgent, agent, next, a, map[string]any{"ctx_before": last.Ctx(), "read": wake.Read,
				"write": wake.Write, "gap_s": int64(wake.TS.Sub(last.TS).Seconds()), "cold": 2*wake.Read < last.Ctx()})
		}
	}
}
