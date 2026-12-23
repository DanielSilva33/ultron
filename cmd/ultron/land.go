package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// itemProofCmd is `ultron item review` and `ultron item land`: what code on
// this machine tells the brain about an item's head (edge token).
func itemProofCmd(ctx context.Context, home, verb string, args []string, out io.Writer) error {
	fl := flag.NewFlagSet("item "+verb, flag.ContinueOnError)
	brain := brainFlag(fl)
	tokenFile := fl.String("token-file", config.TokenPath(home, domain.ClassEdge), "edge token file")
	var sha, verdict, by *string
	claimed, why, reviewer := new(string), new(string), false
	if verb == "land" {
		claimed = fl.String("claimed", "", "the commit whose landing the lane claimed: its proof is posted though something was said after (the brain checks the claim)")
	}
	if verb == "review" {
		sha = fl.String("sha", "", "the gated head the verdict is about (40 hex digits)")
		verdict = fl.String("verdict", "", domain.ReviewApprove+" or "+domain.ReviewChanges)
		by = fl.String("by", "", "the run or name whose verdict this is, for that commit alone (edge token). Without it the verdict is your own (operator token)")
		why = fl.String("why", "", "with your own --verdict changes: your words, which go to the item's next writer")
	}
	var later, reason string
	if verb == "land" {
		fl.StringVar(&later, "at", "", "the later commit of the branch main holds the approved head under (40 hex digits; owner's token)")
		fl.StringVar(&reason, "reason", "", "why it is closed at --at; the journal keeps it")
	}
	var pos []string
	for rest := args; ; {
		if err := fl.Parse(rest); err != nil {
			return err
		}
		if fl.NArg() == 0 {
			break
		}
		pos = append(pos, fl.Arg(0))
		rest = fl.Args()[1:]
	}
	if len(pos) != 1 {
		return fmt.Errorf("item %s: want 1 argument(s), got %d\n%s", verb, len(pos), itemUsage)
	}
	id := pos[0]
	if !ident.IsItemID(id) {
		return fmt.Errorf("item %s: %q is not an item id (PREFIX-n)", verb, id)
	}
	if err := brainclient.CheckURL(*brain); err != nil {
		return err
	}
	if verb == "review" {
		// The sha is spelled out: a verdict is about the commit that was read.
		if !domain.IsSHA(*sha) {
			return errors.New("item review: --sha: want the 40 hex digits of the gated head")
		}
		if *verdict != domain.ReviewApprove && *verdict != domain.ReviewChanges {
			return fmt.Errorf("item review: --verdict: want %s or %s", domain.ReviewApprove, domain.ReviewChanges)
		}
		if *why != "" && *verdict != domain.ReviewChanges {
			return errors.New("item review: --why goes with --verdict " + domain.ReviewChanges)
		}
		fl.Visit(func(f *flag.Flag) { reviewer = reviewer || f.Name == "by" })
		if reviewer && *by == "" { // an empty variable of a script must not become the operator's word
			return errors.New("item review: --by: want the run or name of the reviewer; leave it out for your own verdict")
		}
		if reviewer && *why != "" {
			return errors.New("item review: --why is for your own verdict, without --by")
		}
	}
	owners := "" // what takes the owner's token
	switch {
	case verb == "review" && !reviewer: // the operator's own word; a reviewer's travels with the edge token
		owners = "item review --verdict " + *verdict
	case (later == "") != (strings.TrimSpace(reason) == ""):
		return errors.New("item land: --at and --reason go together")
	case later != "" && *claimed != "":
		return errors.New("item land: --at and --claimed do not go together")
	case later != "" && !domain.IsSHA(later):
		return errors.New("item land: --at: want the 40 hex digits of the later commit")
	case later != "":
		owners = "item land --at"
	}
	var tok string
	var err error
	if owners != "" {
		// The edge token is every process's of this user, the writer's
		// included: these take the token only the owner holds.
		fl.Visit(func(f *flag.Flag) {
			if f.Name == "token-file" {
				err = errors.New(owners + ": --token-file: it reads the home's token only")
			}
		})
		if err != nil {
			return err
		}
		if tok, err = operatorToken(home, owners); err != nil {
			if verb == "review" {
				return fmt.Errorf("%w. That is your own word; a reviewer's verdict names who gave it: --by RUN", err)
			}
			return err
		}
	} else if tok, err = config.ReadSecret(*tokenFile); err != nil {
		return fmt.Errorf("edge token (run `ultron token init`): %w", err)
	}
	c := &brainclient.Client{BaseURL: *brain, Token: tok}
	limit := 30 * time.Second
	if verb == "land" {
		limit = 3 * time.Minute // it fetches
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	moved := func(res api.MoveResponse) string {
		if res.Moved {
			return "item moved to " + res.State
		}
		return "item stays in " + res.State
	}
	if verb == "review" {
		res, err := c.Verdict(ctx, id, api.VerdictRequest{SHA: *sha, Verdict: *verdict, By: *by, Why: *why})
		if err != nil {
			return err
		}
		whose := "your own word, which ends every approval from before it"
		if reviewer {
			whose = "the verdict of " + *by + ", on this commit alone"
		} else if *verdict == domain.ReviewApprove {
			whose = "your own word, which opens the way for this commit"
		}
		fmt.Fprintf(out, "review %s @%.12s: %s, %s (%s)\n", id, *sha, *verdict, moved(res), whose)
		if !reviewer && *verdict == domain.ReviewChanges {
			tellLate(ctx, c, out, verb, id)
		}
		return nil
	}

	h, err := c.GateHead(ctx, id)
	if err != nil {
		return err
	}
	if h.State == string(domain.ItemDone) && h.LandedSHA != "" {
		fmt.Fprintf(out, "land %s: already done, landed at %.12s\n", id, h.LandedSHA)
		return nil
	}
	if h.SHA == "" {
		return fmt.Errorf("item land: %s has no gated head", id)
	}
	// Before git is asked anything: "not landed" for a head nobody approved
	// would send the reader to the merge, not to the review.
	head := or(h.ApprovedSHA, *claimed)
	if head == "" {
		return fmt.Errorf("item land: %s has no approved head: %.12s is %s, the item in %s", id, h.SHA, or(h.Outcome, "waiting on a check"), h.State)
	}
	if h.State != string(domain.ItemLanding) {
		return fmt.Errorf("item land: %s is in %s, a landing needs it in %s", id, h.State, domain.ItemLanding)
	}
	// Which repository and which branch are the operator's to say: a flag
	// here would let the work name the branch it is measured against.
	repo, err := gateRepoOf(home, h.Project)
	if err != nil {
		return fmt.Errorf("item land: %w", err)
	}
	// The approved head, not the gated one: a head gated after the merge
	// takes nothing from what main already holds.
	landed := later
	if later != "" {
		err = repo.LandedUnder(ctx, head, later)
	} else {
		landed, err = repo.Landed(ctx, head)
	}
	if err != nil {
		return fmt.Errorf("item land: %w", err)
	}
	res, err := c.Landed(ctx, id, api.LandedRequest{HeadSHA: head, LandedSHA: landed, Proof: repo.Proof(), Reason: reason})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "land %s: %s %s holds %.12s at %.12s, %s\n", id, repo.Proof(), repo.Main, head, landed, moved(res))
	return nil
}

// tellLate says whether main may have moved before the operator's word: that is the
// brain's to know.
func tellLate(ctx context.Context, c *brainclient.Client, out io.Writer, verb, id string) {
	switch h, err := c.GateHead(ctx, id); {
	case err != nil:
		fmt.Fprintf(out, "%s %s: whether that came before its landing is not known: %v\n", verb, id, err)
	case h.Late != "":
		fmt.Fprintf(out, "%s %s: late: %s\n", verb, id, h.Late)
	}
}

// gateRepoOf is project's repository in config.json's gate block.
func gateRepoOf(home, project string) (card.Repo, error) {
	u, err := userConfig(home)
	if err != nil {
		return card.Repo{}, err
	}
	g, err := u.GateConfig(home)
	if err != nil {
		return card.Repo{}, err
	}
	r, err := g.Repo(project)
	return card.Repo(r), err
}
