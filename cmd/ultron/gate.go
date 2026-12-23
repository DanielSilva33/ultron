package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

const gateUsage = `usage: ultron gate <item> [--check NAME] [--worktree DIR | --sha SHA] [--brain URL] [--token-file F]
  runs the item's check, the command config.json's gate block gives that name, in a fresh checkout of the work
  tree's head, one gate at a time, and posts the result (edge token); the work tree belongs to the project's
  repository (gate.repos) and its main branch does not hold the head yet
  --sha gates that commit (40 hex digits) as the project's repository holds it, with no work tree
       ultron gate --main PROJECT [--check NAME] [--brain URL] [--token-file F]
  runs a check of the project on the tip of its main branch (gate.repos says where that is read), whatever the
  main work tree has checked out; a red one is counted once a commit and files one proposed item
  exit: 0 green, 1 red, 2 the gate did not run (dirty tree, main moved, lock, timeout, interrupt), 3 nothing was posted`

var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Exit codes of `ultron gate`.
const (
	gateExitGreen = iota
	gateExitRed
	gateExitNotRun
	gateExitError
)

func gateMain(args []string) int {
	home, err := config.Home()
	if err != nil {
		fmt.Fprintln(os.Stderr, "ultron gate:", err)
		return gateExitError
	}
	cwd, _ := os.Getwd()
	// A reader that went away (`ultron gate X | head`) costs the echo, not
	// the verdict; a terminal that closed stops the check like Ctrl-C.
	// Notify, not Ignore: an ignored signal stays ignored in the check.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	code, err := gateCmd(ctx, home, cwd, args, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ultron gate:", err)
	}
	return code
}

// gateCmd runs one gate. The check's output goes to errw, the one result
// line to out. Cancelling ctx stops the check and posts "did not run".
func gateCmd(ctx context.Context, home, cwd string, args []string, out, errw io.Writer) (int, error) {
	fl := flag.NewFlagSet("gate", flag.ContinueOnError)
	brain := brainFlag(fl)
	tokenFile := fl.String("token-file", config.TokenPath(home, domain.ClassEdge), "edge token file")
	name := fl.String("check", "", "one of the item's checks (default: its only one)")
	dir := fl.String("worktree", cwd, "the item's work tree")
	head := fl.String("sha", "", "gate this commit of the project's repository instead of a work tree's head")
	project := fl.String("main", "", "gate this project's main branch instead of an item")
	var pos []string
	for rest := args; ; {
		if err := fl.Parse(rest); err != nil {
			return gateExitError, err
		}
		if fl.NArg() == 0 {
			break
		}
		pos = append(pos, fl.Arg(0))
		rest = fl.Args()[1:]
	}
	set := map[string]bool{}
	fl.Visit(func(f *flag.Flag) { set[f.Name] = true })
	onMain, bySHA := set["main"], set["sha"]
	switch {
	case bySHA && (onMain || set["worktree"]):
		return gateExitError, errors.New("--sha names the commit: it goes with neither --worktree nor --main")
	case bySHA && !fullSHA.MatchString(*head):
		return gateExitError, fmt.Errorf("--sha: %q is not a full commit id (40 lowercase hex digits)", *head)
	}
	if onMain {
		return gateMainCmd(ctx, home, *brain, *tokenFile, *project, *name, len(pos) > 0 || *dir != cwd, out, errw)
	}
	if len(pos) != 1 || !ident.IsItemID(pos[0]) {
		return gateExitError, errors.New(gateUsage)
	}
	id := pos[0]
	if err := brainclient.CheckURL(*brain); err != nil {
		return gateExitError, fmt.Errorf("ULTRON_BRAIN_URL: %w", err)
	}
	u, err := userConfig(home)
	if err != nil {
		return gateExitError, err
	}
	g, err := u.GateConfig(home)
	if err != nil {
		return gateExitError, err
	}
	top, sha, dirty := "", *head, false
	if !bySHA {
		if top, sha, dirty, err = card.TreeHead(ctx, *dir); err != nil {
			return gateExitError, fmt.Errorf("--worktree: %w", err)
		}
	}
	tok, err := config.ReadSecret(*tokenFile)
	if err != nil {
		return gateExitError, fmt.Errorf("edge token (run `ultron token init`): %w", err)
	}
	c := &brainclient.Client{BaseURL: *brain, Token: tok}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gatePostLimit)
	st, err := c.GateStatus(sctx, id, sha)
	cancel()
	if err != nil {
		return gateExitError, err
	}
	switch {
	case *name == "" && len(st.Checks) == 1:
		*name = st.Checks[0]
	case *name == "":
		return gateExitError, fmt.Errorf("%s has %d checks: pass --check", id, len(st.Checks))
	case !slices.Contains(st.Checks, *name):
		return gateExitError, fmt.Errorf("%q is not one of %s's checks", *name, id)
	}
	chk, ok := g.Checks[st.Project][*name]
	if !ok {
		return gateExitError, fmt.Errorf("config.json's gate block has no check %q for project %s", *name, st.Project)
	}
	if err := fencedCheck(home, st.Project, chk.Argv); err != nil {
		return gateExitError, err
	}

	// The brain takes a verdict for whatever sha it is given: that the head
	// is the item's to gate is proved here, before anything is posted.
	r, err := g.Repo(st.Project)
	if err != nil {
		return gateExitError, err
	}
	repo := card.Repo(r)
	if bySHA {
		if top, err = repo.Commit(ctx, sha); err != nil {
			return gateExitError, fmt.Errorf("--sha: %w", err)
		}
	} else if held, err := repo.Holds(ctx, top); err != nil {
		return gateExitError, err
	} else if !held {
		return gateExitError, fmt.Errorf("--worktree: not a work tree of %s's repository, %s", st.Project, repo.Path)
	}
	if on, err := repo.OnMain(ctx, sha); err != nil {
		return gateExitError, err
	} else if on {
		return gateExitError, fmt.Errorf("%s %s already holds %.12s: gate a head before it is merged", repo.Proof(), repo.Main, sha)
	}

	kept, wasKept := gateKeptPath(home, id, *name), false
	post := func(r gaterun.Result) (int, error) {
		req := api.GateRequest{SHA: sha, Check: *name, Outcome: string(r.Outcome), ExitCode: r.Exit, DurationMS: r.Duration.Milliseconds(), Tail: r.Tail,
			Argv: chk.Argv, ConfigDigest: chk.Digest()}
		if r.Outcome == domain.GateNotRun {
			req.Tail = append(slices.Clone(r.Tail), gaterun.Line("gate did not run: "+r.Why))
			req.Tail = req.Tail[max(0, len(req.Tail)-domain.GateTailMax):]
		}
		resp, err := gatePost(ctx, func(ctx context.Context) (api.GateResponse, error) { return c.Gate(ctx, id, req) }, errw)
		if err != nil {
			err = fmt.Errorf("the result (%s) was not posted: %w", r.Outcome, err)
			if gateRefused(err) {
				_ = os.Remove(kept) // or it is refused at every gate from here on
				return gateExitError, err
			}
			if r.Outcome == domain.GateNotRun {
				return gateExitError, err
			}
			if kerr := gateKeep(kept, req); kerr != nil {
				return gateExitError, fmt.Errorf("%w; it could not be kept either: %w", err, kerr)
			}
			return gateExitError, fmt.Errorf("%w; it is kept: the next `ultron gate` at this commit posts it without a run", err)
		}
		if r.Outcome != domain.GateNotRun {
			_ = os.Remove(kept)
		}
		note := ""
		switch {
		case r.Outcome == domain.GateNotRun:
			note = ": " + r.Why
		case !resp.Fresh:
			note = " (the verdict this head already had)"
		case wasKept:
			note = " (an earlier run, whose post had failed)"
		}
		if resp.Moved {
			note += ", item moved to " + resp.State
		}
		if resp.Outcome == string(domain.GateRed) {
			note += "; final for this commit, commit again to gate again"
		}
		// Such a verdict is stored and moves nothing: the claim ran out, or
		// was never made.
		if r.Outcome != domain.GateNotRun && slices.Contains([]string{string(domain.ItemProposed), string(domain.ItemBacklog), string(domain.ItemReady), string(domain.ItemBlocked)}, resp.State) {
			note += "; the item is " + resp.State + ", not running: claim it, then gate again"
			if resp.Outcome == string(domain.GateGreen) {
				note += " (this verdict stands, no new run)"
			}
		}
		fmt.Fprintf(out, "gate %s %s @%s: %s%s\n", id, *name, sha, resp.Outcome, note)
		switch domain.GateOutcome(resp.Outcome) {
		case domain.GateGreen:
			return gateExitGreen, nil
		case domain.GateRed:
			return gateExitRed, nil
		}
		return gateExitNotRun, nil
	}
	notRun := func(why string) (int, error) { return post(gaterun.Result{Outcome: domain.GateNotRun, Why: why}) }

	// A check keeps its first verdict at a head. Posting it again costs no run, and
	// moves an item that was claimed after its head went green.
	switch domain.GateOutcome(st.Outcomes[*name]) {
	case domain.GateGreen:
		return post(gaterun.Result{Outcome: domain.GateGreen})
	case domain.GateRed:
		return post(gaterun.Result{Outcome: domain.GateRed, Exit: 1})
	}
	if r, ok := gateKept(kept, sha, *name, chk.Digest()); ok {
		wasKept = true
		return post(r)
	}
	if dirty {
		return notRun("the work tree has uncommitted changes")
	}
	res, err := gateRun(ctx, g, judged(ctx, chk, top, repo.Main, sha), filepath.Join(g.Work, st.Project), *name, top, sha, errw, func() string {
		if bySHA {
			return "" // a commit does not move
		}
		if _, now, dirty, err := card.TreeHead(ctx, top); err != nil || now != sha || dirty {
			return "the work tree changed while waiting for the lock"
		}
		return ""
	})
	if err != nil {
		return gateExitError, err
	}
	return post(res)
}

// gateRun runs the check on sha in a checkout of its own, made in parent,
// under the gate lock. Both are gone when it returns, so no other gate
// waits on the post. stale says, under the lock, why sha is no longer the
// commit to gate. An error is a machine that cannot gate at all.
func gateRun(ctx context.Context, g config.Gate, chk config.GateCheck, parent, name, top, sha string, errw io.Writer, stale func() string) (gaterun.Result, error) {
	notRun := func(why string) (gaterun.Result, error) {
		return gaterun.Result{Outcome: domain.GateNotRun, Why: why}, nil
	}
	lock, err := gaterun.Hold(ctx, g.Lock, g.Wait)
	switch {
	case errors.Is(err, gaterun.ErrBusy):
		return notRun("another gate held the lock for " + g.Wait.String())
	case ctx.Err() != nil:
		return notRun("interrupted while waiting for the lock")
	case err != nil:
		return gaterun.Result{}, fmt.Errorf("gate lock: %w", err)
	}
	defer lock.Close()
	if why := stale(); why != "" {
		return notRun(why)
	}
	// The check never runs in the writer's tree: git status there is the
	// writer's word. It runs in a checkout made here from the commit alone,
	// at a path no other run has.
	tree, err := gateTree(parent, name, g.Lock, errw)
	if err != nil {
		return gaterun.Result{}, fmt.Errorf("gate checkout: %w", err)
	}
	defer func() {
		if err := gaterun.Remove(tree); err != nil {
			fmt.Fprintf(errw, "ultron gate: the checkout %s is left behind: %v\n", tree, err)
		}
	}()
	if err := card.Checkout(ctx, top, sha, tree); err != nil {
		if ctx.Err() != nil {
			return notRun("interrupted while making the checkout")
		}
		fmt.Fprintln(errw, "ultron gate:", err)
		return notRun("no clean checkout of the head could be made")
	}
	res := gaterun.Check{Argv: chk.Argv, Env: chk.Env, Timeout: chk.Limit, Hold: lock}.Run(ctx, tree, errw)
	if res.Exit == fenceExitError && isFenceRun(chk.Argv) {
		res.Outcome, res.Exit, res.Why = domain.GateNotRun, 0, "the fence did not start the check"
	}
	if res.Outcome != domain.GateNotRun {
		// The verdict is about sha only if the checkout still is that commit.
		switch why, err := card.CheckoutIntact(context.WithoutCancel(ctx), top, tree, sha); {
		case err != nil:
			fmt.Fprintln(errw, "ultron gate:", err)
			res.Outcome, res.Exit, res.Why = domain.GateNotRun, 0, "the checkout could not be read after the run"
		case why != "":
			res.Outcome, res.Exit, res.Why = domain.GateNotRun, 0, why
		}
	}
	return res, nil
}

// gateTree makes the folder of one run's checkout in parent. The caller
// holds the gate lock at lock, and so does every check started under it for
// as long as it lives: a folder an earlier run under the same lock left
// (a gate that was killed) is dead, and is removed here. Folders made under
// another lock are not this run's to judge.
// One that cannot be removed is named on errw and stops nothing.
func gateTree(parent, check, lock string, errw io.Writer) (string, error) {
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", err
	}
	id := sha256.Sum256([]byte(lock))
	prefix := fmt.Sprintf("%s-%x-", check, id[:4])
	old, err := os.ReadDir(parent)
	if err != nil {
		return "", err
	}
	for _, e := range old {
		if strings.HasPrefix(e.Name(), prefix) {
			if err := gaterun.Remove(filepath.Join(parent, e.Name())); err != nil {
				fmt.Fprintf(errw, "ultron gate: an earlier gate's checkout stays, remove it by hand: %s: %v\n", filepath.Join(parent, e.Name()), err)
			}
		}
	}
	return os.MkdirTemp(parent, prefix)
}
