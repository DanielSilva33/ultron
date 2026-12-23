package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/ident"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const laneUsage = `usage: ultron lane <verb>

  login                         stores the lane's Claude token, read from a pipe: pbpaste | ultron lane login
  approve <id>... [--for 72h]   your ok: until then a reviewer's approval lands the item with no tap of yours (operator token)
  revoke  <id>...               takes the ok back (operator token)
  land    <id> [--sha S --by RUN] [--hold PATTERN]...
                                takes the approved head to the project's main branch; for an item in review, or a newer
                                head of one in landing, S is the reviewed commit and RUN its reviewer (edge token, agent
                                token for a question); the project must be one of lane.json
  run     --project P [--once]  takes P's approved items one after the other: a writer's session, the gate, a reviewer's
                                session, the landing; --once ends after one session. An item that touches a research path
                                of lane.json gets a session that looks for sources first, and code opens each link
  stop    P [--reason TEXT]     P's executor ends what runs and starts nothing more (no token)
  resume  P                     lifts a stop, the lane's own included (operator token)
  publish P [--accept HIT]...   sends what landed and is owed to P's publish address now, whatever failed before; without
                                that address in lane.json nothing is ever sent; HIT, as a refused send lists it, lets
                                that one rule pass at that one place of that one commit (operator token)
  live    P [--now]             looks again at what was sent last: is it on P's public site, and is its check there green?
                                A pass lets the next send go; beside a running executor, that one looks (no token).
                                A host that blocks this Mac's checks is left alone as long as it asked, unless --now
  service install|start|stop|restart|remove|status P
                                P's executor as a launchd service of this Mac: it comes back after a crash and a login,
                                and takes a new ultron, lane.json or config.json between two steps; a stop here stands
                                until start (operator token for install and start)
  status  [P]                   what the lane did and does, from its journal: no brain needed`

func laneMain(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	if len(args) > 0 && args[0] == "login" {
		return laneLogin(home, args[1:], os.Stdin, os.Stdout)
	}
	if len(args) > 0 && (args[0] == "run" || args[0] == "publish" || args[0] == "live") {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		switch args[0] {
		case "publish":
			return lanePublish(ctx, home, args[1:], os.Stdout)
		case "live":
			return laneLive(ctx, home, args[1:], os.Stdout)
		}
		return laneRun(ctx, home, args[1:], os.Stdout)
	}
	if len(args) > 0 && args[0] == "service" {
		return laneServiceCmd(home, args[1:], launchctl, time.Sleep, os.Stdout)
	}
	if len(args) > 0 && (args[0] == "stop" || args[0] == "resume" || args[0] == "status") {
		return laneFiles(home, args, time.Now(), launchctl, time.Sleep, os.Stdout)
	}
	return laneCmd(context.Background(), home, args, os.Stdout)
}

func laneCmd(ctx context.Context, home string, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(laneUsage)
	}
	verb := args[0]
	fl := flag.NewFlagSet("lane "+verb, flag.ContinueOnError)
	brain := brainFlag(fl)
	var (
		length  time.Duration
		sha, by string
		hold    []string
	)
	switch verb {
	case "approve":
		fl.DurationVar(&length, "for", 72*time.Hour, "how long the ok holds, at most 336h")
	case "revoke":
	case "land":
		fl.StringVar(&sha, "sha", "", "the reviewed commit (40 hex digits)")
		fl.StringVar(&by, "by", "", "the run that reviewed it")
		fl.Func("hold", "one more path whose change asks you first: dir/**, **/name or file#key", func(s string) error {
			hold = append(hold, s)
			return nil
		})
	default:
		return errors.New(laneUsage)
	}
	var ids []string
	for rest := args[1:]; ; {
		if err := fl.Parse(rest); err != nil {
			return err
		}
		if fl.NArg() == 0 {
			break
		}
		if ids = append(ids, fl.Arg(0)); !ident.IsItemID(fl.Arg(0)) {
			return fmt.Errorf("lane %s: %q is not an item id (PREFIX-n)", verb, fl.Arg(0))
		}
		rest = fl.Args()[1:]
	}
	if len(ids) == 0 || verb == "land" && len(ids) > 1 {
		return errors.New(laneUsage)
	}
	if err := brainclient.CheckURL(*brain); err != nil {
		return err
	}
	if verb == "land" {
		if sha != "" && !domain.IsSHA(sha) {
			return errors.New("lane land: --sha: want 40 hex digits")
		}
		return laneLand(ctx, home, *brain, ids[0], sha, by, hold, out)
	}

	tok, err := operatorToken(home, "lane "+verb)
	if err != nil {
		return err
	}
	c := &brainclient.Client{BaseURL: *brain, Token: tok}
	move, req := string(domain.OpRevoke), api.ItemRequest{}
	if verb == "approve" {
		until := time.Now().Add(length).UTC().Truncate(time.Second)
		move, req.LaneUntil = string(domain.OpGrant), &until
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// One that fails does not hide the others: each id prints its own line.
	var errs []error
	for _, id := range ids {
		it, err := c.MoveItem(ctx, id, move, req)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("lane %s %s: %w", verb, id, err))
		case verb == "revoke":
			fmt.Fprintf(out, "%s %s  no ok\n", it.ID, it.State)
		default:
			fmt.Fprintf(out, "%s %s%s\n", it.ID, it.State, laneNote(it))
		}
	}
	return errors.Join(errs...)
}

// laneNote is the ok as the board shows it, "" once it ended.
func laneNote(it api.Item) string {
	if it.LaneUntil == nil || !time.Now().Before(*it.LaneUntil) {
		return ""
	}
	return "  ok until " + it.LaneUntil.UTC().Format("01-02 15:04Z")
}

func laneLand(ctx context.Context, home, brain, id, sha, by string, hold []string, out io.Writer, set ...func(*lane.Lander)) error {
	b := laneBrain{edge: &brainclient.Client{BaseURL: brain}, agent: &brainclient.Client{BaseURL: brain}}
	var err error
	if b.edge.Token, err = config.ReadSecret(config.TokenPath(home, domain.ClassEdge)); err != nil {
		return fmt.Errorf("edge token (run `ultron token init`): %w", err)
	}
	if b.agent.Token, err = config.ReadSecret(agentTokenFile(home)); err != nil {
		return fmt.Errorf("agent token (run `ultron token init`): %w", err)
	}
	h, err := b.Head(ctx, id)
	if err != nil {
		return err
	}
	at, err := gateRepoOf(home, h.Project)
	if err != nil {
		return fmt.Errorf("lane land: %w", err)
	}
	if at.Remote != "" {
		return fmt.Errorf("lane land: %s is landed on its remote: the lane lands only in a local repository", h.Project)
	}
	repo, err := lane.Open(ctx, at.Path, at.Main)
	if err != nil {
		return fmt.Errorf("lane land: %w", err)
	}
	l, err := landLane(home)
	if err != nil {
		return fmt.Errorf("lane land: %w", err)
	}
	if repo.Coauthor, err = l.Coauthor(h.Project); err != nil {
		return fmt.Errorf("lane land: %w", err)
	}
	address, err := l.Publish(h.Project) // before main moves: what lands is owed there
	if err != nil {
		return fmt.Errorf("lane land: %w", err)
	}
	if address != "" { // then only the head the lane wrote lands
		repo.Public = lane.NewMachine(me())
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	lander := lane.Lander{Repo: repo, Brain: b, Projects: l.Slugs(), Gate: laneGate(self, brain, filepath.Join(l.Root, h.Project)), Hold: hold, Now: time.Now,
		Dir: filepath.Join(l.Root, h.Project), Needs: build().Version,
		Halted: func() bool { return governor.ReadHalt(home) != nil }}
	for _, f := range set {
		f(&lander)
	}
	m, err := lander.Land(ctx, id, sha, by)
	if stop := (*lane.StopError)(nil); errors.As(err, &stop) {
		for _, p := range stop.Held {
			fmt.Fprintln(out, "held:", p)
		}
	}
	if err != nil {
		return fmt.Errorf("lane land: %s: %w", id, err)
	}
	head := or(sha, h.ApprovedSHA)
	if head == "" { // said too late: main holds what was claimed
		if head, err = lander.Claimed(id); err != nil {
			return fmt.Errorf("lane land: %s: %w", id, err)
		}
	}
	if address != "" {
		if err := lane.Owe(ctx, repo, filepath.Join(l.Root, h.Project), id, head, m, time.Now()); err != nil {
			return fmt.Errorf("lane land: %s: main has it, and that it must be published could not be noted, so land it again: %w", id, err)
		}
	}
	if m.Done {
		fmt.Fprintf(out, "lane land %s: %s already holds it\n", id, at.Main)
	} else {
		fmt.Fprintf(out, "lane land %s: %s moved %.12s -> %.12s\n", id, at.Main, m.Tip, m.SHA)
	}
	return itemProofCmd(ctx, home, "land", []string{id, "--brain", brain, "--claimed", head}, out)
}

// laneBrain is the brain with the two tokens a landing uses.
type laneBrain struct {
	edge, agent *brainclient.Client
	here        func() bool // the board is read by a loop that takes work up; nil: by no loop
}

const laneCall = 30 * time.Second

func (b laneBrain) Item(ctx context.Context, id string) (api.ItemDetail, error) {
	ctx, cancel := context.WithTimeout(ctx, laneCall)
	defer cancel()
	return b.agent.Item(ctx, id)
}

func (b laneBrain) Head(ctx context.Context, id string) (api.GateHead, error) {
	ctx, cancel := context.WithTimeout(ctx, laneCall)
	defer cancel()
	return b.edge.GateHead(ctx, id)
}

func (b laneBrain) verdict(ctx context.Context, id string, v api.VerdictRequest) error {
	ctx, cancel := context.WithTimeout(ctx, laneCall)
	defer cancel()
	_, err := b.edge.Verdict(ctx, id, v)
	return err
}

func (b laneBrain) Approve(ctx context.Context, id, sha, by string, seen int64) error {
	return ended(b.verdict(ctx, id, api.VerdictRequest{SHA: sha, Verdict: domain.ReviewApprove, By: by, Seen: seen}))
}

func (b laneBrain) Landing(ctx context.Context, id, sha string) error {
	ctx, cancel := context.WithTimeout(ctx, laneCall)
	defer cancel()
	_, err := b.edge.Landing(ctx, id, sha)
	return ended(err)
}

// ended is the brain's no by the item's journal, as the lane reads it.
func ended(err error) error {
	if se := (*brainclient.StatusError)(nil); errors.As(err, &se) && se.Code == "approval_ended" {
		return &lane.EndedError{Why: se.Message}
	}
	return err
}

// executorLand is a landing by the loop, which posts a conflict itself.
func executorLand(home, brain string, out io.Writer) func(ctx context.Context, id, sha, by string, seen int64) error {
	return func(ctx context.Context, id, sha, by string, seen int64) error {
		return laneLand(ctx, home, brain, id, sha, by, nil, out, func(l *lane.Lander) { l.Executor, l.Seen = true, seen })
	}
}

func (b laneBrain) Changes(ctx context.Context, id, sha string) error {
	return b.verdict(ctx, id, api.VerdictRequest{SHA: sha, Verdict: domain.ReviewChanges, By: "lane"})
}

func (b laneBrain) Ask(ctx context.Context, id string, gen int64, question string) error {
	ctx, cancel := context.WithTimeout(ctx, laneCall)
	defer cancel()
	_, err := b.agent.MoveItem(ctx, id, string(domain.OpBlock), api.ItemRequest{BlockKind: domain.BlockNeedsInput, Reason: question, ClaimGen: &gen})
	return err
}
