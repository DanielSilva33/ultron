package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/edge/harvest"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

// harvestEngine is a variable so a test can put a fake in its place.
var harvestEngine = newHarvestEngine

// newHarvestEngine is the engine of the config's block, behind the fence. It
// asks nothing of the machine: harvestReady says what is missing.
func newHarvestEngine(home, userHome string, c config.Harvest, spend func(harvest.Usage)) (harvest.Extractor, error) {
	if err := harvestReady(home, c); err != nil {
		return nil, err
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return &harvest.Claude{Env: laneEnv(home), Model: c.Model, Dir: config.HarvestDir(home), Work: filepath.Join(config.HarvestHome(userHome), "work"),
		Cap: c.CallsPerDay, Used: spend, Hold: func() error { return harvestHold(home, time.Now()) },
		Fence: func(dir string, argv ...string) []string {
			return append([]string{self, "fence", "run", "--role", "harvest", "--dir", dir, "--"}, argv...)
		}}, nil
}

// callMost is longer than a call can run: its wall is two minutes.
const callMost = 5 * time.Minute

// sweepCalls deletes what a killed call left in the engine's folders, where a
// turn may stand in the clear. A call removes its own when it ends. The
// folder's name holds the pid of who made it: a young one of a live process
// may be a try beside the loop.
func sweepCalls(userHome string, now time.Time) (err error) {
	for _, dir := range []string{"run", "work"} {
		dir = filepath.Join(config.HarvestHome(userHome), dir)
		left, rerr := os.ReadDir(dir)
		if rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
		for _, e := range left {
			_, rest, _ := strings.Cut(e.Name(), "-")
			id, _, _ := strings.Cut(rest, "-")
			pid, perr := strconv.Atoi(id)
			fi, serr := e.Info()
			if errors.Is(serr, fs.ErrNotExist) || perr == nil && serr == nil && pid > 1 &&
				!errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) && now.Sub(fi.ModTime()) < callMost {
				continue
			}
			err = errors.Join(err, gaterun.Remove(filepath.Join(dir, e.Name())))
		}
	}
	return err
}

// harvestReady says what a start would fail on.
func harvestReady(home string, c config.Harvest) error {
	if c.Engine != config.EngineClaude {
		return fmt.Errorf("%w: harvest.engine names none", harvest.ErrNoEngine)
	}
	if c.Model == "" || c.CallsPerDay == 0 {
		return errors.New("harvest: the block needs a model and calls_per_day")
	}
	_, path, err := harvestTools(c)
	if err != nil {
		return err
	}
	found := false
	for _, dir := range path {
		fi, err := os.Stat(filepath.Join(dir, "claude"))
		found = found || err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0
	}
	if !found {
		return errors.New("harvest: no claude in harvest.tools")
	}
	if _, err := os.Stat(config.LaneLoginPath(home)); err != nil {
		return errors.New("harvest: no login (run `ultron lane login`)")
	}
	return nil
}

// harvestHold says why no call may start now. Unlike a spawn, which a missing
// reading lets through, a call nobody waits for is held by it.
func harvestHold(home string, now time.Time) error {
	if governor.ReadHalt(home) != nil {
		return errors.New("ultron is halted")
	}
	u, err := config.LoadUser(home)
	if err != nil {
		return errors.New("config.json cannot be read")
	}
	rules := governorRules(u.Governor)
	if rules.Hold7d <= 0 {
		return errNoHold7d
	}
	st, fail := governor.Load(governor.StatePath(home), now)
	if fail != "" {
		return fmt.Errorf("the governor's state is not readable (%s)", fail)
	}
	d := governor.Decide(governor.Event{Tool: "Agent", SubagentType: harvestAgent}, st, rules, now)
	for _, f := range d.Findings { // in observe mode too: the numbers are the owner's
		if f.Rule == governor.RuleFiveHour || f.Rule == governor.RuleSevenDay {
			return errors.New(f.Message)
		}
	}
	if d.NoMeter {
		return errors.New("the plan meter has no fresh reading")
	}
	return nil
}

// harvestState is doctor's word: on, off, or on and why nothing runs.
func harvestState(home, userHome string, u config.User, now time.Time) string {
	c, err := u.HarvestConfig()
	if err != nil {
		return "off, the block is wrong: " + err.Error()
	}
	state := "off"
	if c.Enabled {
		state = fmt.Sprintf("on, %s %s, at most %d calls a day", c.Engine, c.Model, c.CallsPerDay)
	} else if c.Engine == "" {
		return state
	}
	if err := harvestReady(home, c); err != nil {
		return state + ", and could not run: " + err.Error()
	}
	if err := harvestHold(home, now); err != nil {
		return state + ", and held: " + err.Error()
	}
	return state
}

// harvestAgent is the run kind of a call, on the board and in the usage; the
// project is one of its own, the name of the folder it works in.
const harvestAgent = "harvest"

func harvestSpendPath(home string) string {
	return filepath.Join(config.HarvestDir(home), "usage.jsonl")
}

// harvestSpent keeps what each call cost: a line in usage.jsonl, and a run
// with its usage at the brain. The line is the record: a brain that is away
// loses the run and not the count.
func harvestSpent(home, userHome string, c *brainclient.Client, log *slog.Logger) func(harvest.Usage) {
	return func(u harvest.Usage) {
		err := harvestNote(home, u)
		if err == nil && c != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			err = harvestRun(ctx, userHome, c, u)
		}
		if err != nil {
			log.Warn("harvest_usage_lost", "error", err.Error())
		}
	}
}

func harvestNote(home string, u harvest.Usage) error {
	b, err := json.Marshal(u)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(config.HarvestDir(home), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(harvestSpendPath(home), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return errors.Join(err, f.Close())
}

// harvestRun posts one ended run of the kind harvest, then its usage row.
func harvestRun(ctx context.Context, userHome string, c *brainclient.Client, u harvest.Usage) error {
	cwd := config.HarvestHome(userHome)
	o := edge.Options{Roots: []string{filepath.Dir(cwd)}, Policy: domain.Policy{Default: domain.TierTelemetry}, Host: c.Host}
	agent := "h" + u.ID
	req := api.IngestRequest{Host: c.Host, HostKind: c.HostKind, File: api.BackfillFile}
	hooks := []string{"SessionStart", "SubagentStart", "SubagentStop", "SessionEnd"}
	for i, hook := range hooks {
		p := map[string]string{"hook_event_name": hook, "session_id": u.ID, "cwd": cwd, "model": u.Model}
		if hook == "SubagentStart" || hook == "SubagentStop" {
			p["agent_id"], p["agent_type"] = agent, harvestAgent
		}
		raw := map[string]json.RawMessage{}
		for k, v := range p {
			raw[k], _ = json.Marshal(v)
		}
		b, ok, err := edge.Synthesize(raw, cwd, u.At.Add(time.Duration(i-len(hooks))*time.Millisecond), hook, o)
		if err != nil || !ok {
			return errors.Join(err, errors.New("no run event"))
		}
		req.Lines = append(req.Lines, string(b))
		req.End += int64(len(b)) + 1
	}
	res, err := c.Send(ctx, req)
	if err != nil {
		return err
	}
	if len(res.Rejected) > 0 {
		return fmt.Errorf("the brain refused %d run events", len(res.Rejected))
	}
	if u.Parts.Input+u.Parts.Output+u.Parts.CacheRead+u.Parts.CacheWrite == 0 {
		u.Parts.Input = u.Tokens // killed: its parts are not known
	}
	out, err := c.SendUsage(ctx, []api.UsageRow{{MessageID: "harvest-" + u.ID, Model: u.Model, Session: u.ID, Agent: agent, TS: u.At.UTC().Format(time.RFC3339Nano),
		Input: u.Parts.Input, Output: u.Parts.Output, CacheCreation: u.Parts.CacheWrite, CacheRead: u.Parts.CacheRead}})
	if err == nil && len(out.Rejected) > 0 {
		err = errors.New("the brain refused the usage row")
	}
	return err
}

// harvestCost sums usage.jsonl since a time; a line it cannot read counts
// for nothing.
func harvestCost(home string, since time.Time) (calls int, tokens int64, cost float64, err error) {
	b, err := os.ReadFile(harvestSpendPath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, 0, 0, nil
	}
	for l := range bytes.SplitSeq(b, []byte("\n")) {
		var u harvest.Usage
		if json.Unmarshal(l, &u) == nil && !u.At.Before(since) {
			calls, tokens, cost = calls+1, tokens+u.Tokens, cost+u.Cost
		}
	}
	return calls, tokens, cost, err
}
