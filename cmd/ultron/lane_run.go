package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/domain"
	dlane "github.com/DanielSilva33/ultron/internal/domain/lane"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/edge/research"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

// landLane is lane.json, empty without it: then no project may be landed.
func landLane(home string) (config.Lane, error) {
	l, err := config.LoadLane(config.LanePath(home))
	if errors.Is(err, fs.ErrNotExist) {
		return config.Lane{}, nil
	}
	return l, err
}

const gateLogMax = 8 << 20

// laneGate gates a commit that is in no work tree: self's own gate verb, a
// process of its own because a gate takes signals and prints. What the check
// prints is a worker's text: it goes to a file in dir's log, never to this
// terminal, whose reader may obey it.
func laneGate(self, brain, dir string) lane.Gate {
	return func(ctx context.Context, item, sha string) (string, error) {
		path := filepath.Join(dir, "log", fmt.Sprintf("%s-%.12s.gate.log", item, sha))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return "", err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return "", err
		}
		defer f.Close()
		cmd := exec.CommandContext(ctx, self, "gate", item, "--sha", sha, "--brain", brain)
		var said, check lane.Tail
		kept := &lane.Log{W: f, Left: gateLogMax}
		cmd.Stdout, cmd.Stderr = &said, io.MultiWriter(kept, &check)
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) } // it posts "did not run"
		cmd.WaitDelay = 30 * time.Second
		err = cmd.Run()
		fmt.Fprintf(kept, "\n%s\n", said.String())
		switch code := cmd.ProcessState.ExitCode(); {
		case err == nil:
			return "", nil
		case code == gateExitRed:
			return or(gaterun.Line(check.String()), "nothing that can be shown"), nil
		case code == gateExitNotRun && ctx.Err() == nil:
			return "", &lane.NotRunError{SHA: sha, Why: said.String()}
		case code > gateExitRed:
			return "", fmt.Errorf("the gate of %.12s gave no result (exit %d), see %s", sha, code, path)
		}
		return "", fmt.Errorf("the gate of %.12s: %w", sha, err)
	}
}

func laneRun(ctx context.Context, home string, args []string, out io.Writer) error {
	fl := flag.NewFlagSet("lane run", flag.ContinueOnError)
	brain := brainFlag(fl)
	project := fl.String("project", "", "a project of lane.json")
	once := fl.Bool("once", false, "stop after one session")
	service := fl.Bool("service", false, "as launchd runs it: a log of its own, and it ends for a new binary or config between two steps")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if *project == "" || fl.NArg() > 0 || *once && *service {
		return errors.New("usage: ultron lane run --project P [--once]")
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	var from *startedFrom
	if *service { // before the files are read
		var end func()
		if from, out, end, err = asService(self, home, *project, out); err != nil {
			return fmt.Errorf("lane run: %w", err)
		}
		defer end()
	}
	if err := brainclient.CheckURL(*brain); err != nil {
		return err
	}
	l, err := config.LoadLane(config.LanePath(home))
	if err != nil {
		return fmt.Errorf("lane run: %w", err)
	}
	p, repo, err := laneRepo(ctx, home, l, *project)
	if err != nil {
		return fmt.Errorf("lane run: %w", err)
	}
	pub, err := publisher(home, l, *project, repo)
	if err != nil {
		return fmt.Errorf("lane run: %w", err)
	}
	b := laneBrain{edge: &brainclient.Client{BaseURL: *brain}, agent: &brainclient.Client{BaseURL: *brain}}
	if b.edge.Token, err = config.ReadSecret(config.TokenPath(home, domain.ClassEdge)); err != nil {
		return fmt.Errorf("edge token (run `ultron token init`): %w", err)
	}
	if b.agent.Token, err = config.ReadSecret(agentTokenFile(home)); err != nil {
		return fmt.Errorf("agent token (run `ultron token init`): %w", err)
	}
	u, err := userConfig(home)
	if err != nil {
		return err
	}
	rules := governorRules(u.Governor)
	if rules.Hold7d <= 0 {
		return errNoHold7d
	}
	dir := filepath.Join(l.Root, *project)
	if err := noteLaneDir(home, *project, dir); err != nil {
		return fmt.Errorf("lane run: %w", err)
	}
	if !*once {
		b.here = func() bool {
			stopped, err := lane.Stopped(dir)
			return err == nil && stopped == "" && governor.ReadHalt(home) == nil
		}
		go b.stay(ctx, *project, hereEvery)
	}
	r := lane.Runner{Project: *project, Dir: dir, Repo: repo, Board: b, Model: p.Models.Writer, Reviewer: p.Models.Reviewer,
		Research: laneResearch(p), Planner: lane.Planner{Check: planCheck(home, *project), File: b.PlanIdea},
		Awake: []string{"/usr/bin/caffeinate", "-i", "-w"}, OnPower: []string{"/usr/bin/caffeinate", "-s", "-w"},
		Plan:  func(now time.Time) lane.Plan { return lanePlan(home, rules, now) },
		Gate:  laneGate(self, *brain, dir),
		Land:  executorLand(home, *brain, out),
		Fence: laneFence(self, *project),
		Env:   laneEnv(home), Publish: pub, FirstPort: p.Ports.First, Ports: p.Ports.Count, Wall: laneWall, ReviewWall: 30 * time.Minute, Idle: 15 * time.Minute,
		Grace: 5 * time.Second, Now: time.Now, Out: out}
	if from != nil {
		r.Stale = from.stale
	}
	if *once {
		return r.Once(ctx)
	}
	return r.Loop(ctx, laneTick)
}

// laneFence is the command line that runs argv behind the project's fence.
func laneFence(self, project string) func(role, dir string, npmCI bool, argv ...string) []string {
	return func(role, dir string, npmCI bool, argv ...string) []string {
		line := []string{self, "fence", "run", "--project", project, "--role", role, "--dir", dir}
		if npmCI {
			line = append(line, "--npm-ci")
		}
		return slices.Concat(line, []string{"--"}, argv)
	}
}

func laneEnv(home string) []string {
	env := []string{"ULTRON_HOME=" + home}
	for _, k := range []string{"HOME", "PATH", "TMPDIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// laneResearch opens links from this process, not from behind the fence: what
// it reads goes through the research package's own rules.
func laneResearch(p config.LaneProject) lane.Research {
	return lane.Research{Paths: p.Research, Model: p.Models.Research, Online: laneOnline,
		Check: func(ctx context.Context, item string, a research.Answer) (research.File, error) {
			return research.Build(ctx, &research.Checker{}, item, a)
		}}
}

// laneOnline asks the one host every session needs. Any answer will do.
func laneOnline(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, laneCall)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, "https://api.anthropic.com/", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	return resp.Body.Close() == nil
}

// laneRepo is slug's entry and its open repository. The worker reads the path
// of lane.json, the gate and the landing the one of config.json: they are one.
func laneRepo(ctx context.Context, home string, l config.Lane, slug string) (p config.LaneProject, repo lane.Repo, err error) {
	if p, err = l.Project(ctx, slug, card.Remotes); err != nil {
		return p, repo, err
	}
	at, err := gateRepoOf(home, slug)
	if err != nil {
		return p, repo, err
	}
	if repo, err = lane.Open(ctx, at.Path, at.Main); err != nil {
		return p, repo, err
	}
	if real, err := filepath.EvalSymlinks(p.Repo); err != nil || real != repo.Path {
		return p, repo, errors.Join(fmt.Errorf("lane.json has %s at %s, config.json's gate.repos at %s", slug, p.Repo, at.Path), err)
	}
	repo.Login = func() (string, error) {
		tok, err := config.ReadSecret(config.LaneLoginPath(home))
		if errors.Is(err, fs.ErrNotExist) {
			return "", nil
		}
		return tok, err
	}
	if repo.Coauthor, err = l.Coauthor(slug); err != nil {
		return p, repo, err
	}
	address, err := l.Publish(slug)
	if address != "" {
		repo.Public = lane.NewMachine(me())
	}
	return p, repo, err
}

const (
	laneTick = 30 * time.Second
	// laneWall ends a writer before the shortest lease a brain has by itself:
	// the session gets less when the brain's lease has less left.
	laneWall = domain.DefaultItemLease - 5*time.Minute
)

// lanePlan is the governor's reading for one decision. It asks Decide, never
// Check, which would note a spawn. A rule that is off holds at the plan's end.
func lanePlan(home string, rules governor.Rules, now time.Time) lane.Plan {
	p := lane.Plan{Halt: governor.ReadHalt(home) != nil, Hold5h: rules.Hold5h, Hold7d: rules.Hold7d, Cap: rules.MaxAgents}
	if p.Hold5h <= 0 {
		p.Hold5h = 100
	}
	if p.Hold7d <= 0 {
		p.Hold7d = 100
	}
	if p.Cap <= 0 {
		p.Cap = math.MaxInt
	}
	st, fail := governor.Load(governor.StatePath(home), now)
	switch {
	case fail != "": // a stale one is returned too
		p.Missing = "the governor's state is not readable (" + fail + "): is the edge agent up?"
		return p
	case st.Board == nil:
		p.Missing = "the governor does not know which agents are live"
		return p
	}
	p.Agents = len(st.Board.Agents)
	st.Recent = governor.RecentSpawns(home, now)
	for _, f := range governor.Decide(governor.Event{Tool: "Agent", SubagentType: rules.ItemExempt[0]}, st, rules, now).Findings {
		if f.Rule == governor.RuleAgents { // it counts the agents that are starting too
			p.Agents = max(p.Agents, p.Cap)
		}
	}
	if st.Meter == nil {
		return p
	}
	m, read := dlane.Meter{At: st.Meter.SampledAt}, 0
	for _, w := range st.Meter.Windows {
		switch st.Meter.Unused(w, now) {
		case "":
		case governor.UnusedReset: // nothing is known to be used, and the other window may hold
			w.Utilization, w.ResetsAt = 0, nil
		default:
			continue
		}
		switch w.Minutes {
		case governor.FiveHours:
			m.FiveHour = w.Utilization
			if read++; w.ResetsAt != nil {
				m.Resets = *w.ResetsAt
			}
		case governor.SevenDays:
			m.SevenDay = w.Utilization
			if read++; w.ResetsAt != nil {
				m.Resets7d = *w.ResetsAt
			}
		}
	}
	if read == 2 {
		p.Meter = m
	}
	return p
}

func (b laneBrain) Items(ctx context.Context, project string) ([]api.Item, error) {
	ctx, cancel := context.WithTimeout(ctx, laneCall)
	defer cancel()
	c := *b.agent
	if b.here != nil && b.here() {
		c.As = api.ClientLane
	}
	its, _, err := c.Items(ctx, brainclient.ItemsQuery{Project: project})
	return its, err
}

// hereEvery is well inside domain.NextWindow.
const hereEvery = 3 * time.Minute

// stay reads the board beside a session: the loop reads it only between two
// steps, and one step can last an hour.
func (b laneBrain) stay(ctx context.Context, project string, every time.Duration) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
			_, _ = b.Items(ctx, project)
		}
	}
}

func (b laneBrain) Claim(ctx context.Context, id string, gen int64, holder string) error {
	ctx, cancel := context.WithTimeout(ctx, laneCall)
	defer cancel()
	_, err := b.agent.MoveItem(ctx, id, string(domain.OpClaim), api.ItemRequest{ClaimGen: &gen, Holder: holder})
	return err
}

// PlanIdea is the brain's to do on the operator's behalf: the lane sends the cards alone.
func (b laneBrain) PlanIdea(ctx context.Context, id string, req api.IdeaPlanRequest) (api.IdeaPlanResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, laneCall)
	defer cancel()
	res, err := b.edge.PlanIdea(ctx, id, req)
	if se := (*brainclient.StatusError)(nil); errors.As(err, &se) && se.Status == http.StatusUnprocessableEntity {
		return res, &lane.PlanRefused{Why: or(se.Message, se.Code)}
	}
	return res, err
}

// planCheck is the check a card gets: the project's only one, or the one
// named check. "" when the operator's config does not say which.
func planCheck(home, project string) string {
	u, err := userConfig(home)
	if err != nil {
		return ""
	}
	g, err := u.GateConfig(home)
	if err != nil {
		return ""
	}
	checks := g.Checks[project]
	if _, ok := checks["check"]; ok {
		return "check"
	}
	if len(checks) == 1 {
		for name := range checks {
			return name
		}
	}
	return ""
}

func (b laneBrain) Block(ctx context.Context, id string, gen int64, kind, reason string) error {
	ctx, cancel := context.WithTimeout(ctx, laneCall)
	defer cancel()
	_, err := b.agent.MoveItem(ctx, id, string(domain.OpBlock), api.ItemRequest{BlockKind: kind, Reason: reason, ClaimGen: &gen})
	return err
}

func (b laneBrain) Refuse(ctx context.Context, id, sha, by string) error {
	return b.verdict(ctx, id, api.VerdictRequest{SHA: sha, Verdict: domain.ReviewChanges, By: by})
}
