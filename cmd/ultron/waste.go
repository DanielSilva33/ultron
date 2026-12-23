package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/waste"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// wasteMain is `ultron waste`: token-waste findings from the local
// transcripts, ranked by estimated list-price cost. Only --item asks the
// brain, for the ids of the item's runs.
// Exit 0 with or without findings, 2 on bad input, 1 on a read error.
func wasteMain(args []string, now time.Time, out, errOut io.Writer) int {
	fl := flag.NewFlagSet("waste", flag.ContinueOnError)
	fl.SetOutput(errOut)
	session := fl.String("session", "", "a session id: its main thread and every subagent")
	item := fl.String("item", "", "an item id: the runs the brain holds for ITEM; without the brain, the subagents of Agent calls whose description names ITEM first after the last `|`")
	brain := brainFlag(fl)
	tokenFile := fl.String("token-file", "", "read-capable token file, for --item (default: the agent token)")
	since := fl.String("since", "", "every session with a call in the last duration (36h, 7d)")
	transcripts := fl.String("transcripts", "", "transcripts root (default ~/.claude/projects)")
	asJSON := fl.Bool("json", false, "print the whole report as JSON, every finding included")
	top := fl.Int("top", 20, "findings to print; 0 prints all")
	bad := func(format string, a ...any) int {
		fmt.Fprintf(errOut, "ultron waste: "+format+"\n", a...)
		return 2
	}
	if err := fl.Parse(args); err != nil {
		return 2
	}
	set := 0
	for _, v := range []string{*session, *item, *since} {
		if v != "" {
			set++
		}
	}
	switch {
	case fl.NArg() > 0:
		return bad("unexpected argument %q", fl.Arg(0))
	case set != 1:
		return bad("want exactly one of --session, --item, --since")
	case *top < 0:
		return bad("--top %d: want 0 or more", *top)
	}
	root, err := transcriptsRoot(*transcripts)
	if err != nil {
		return bad("%v", err)
	}
	var scope *waste.Scope
	switch {
	case *session != "":
		scope, err = waste.Session(root, *session)
	case *item != "":
		refs, berr := itemRuns(*brain, *tokenFile, *item)
		if berr == nil && len(refs) > 0 {
			scope, err = waste.ItemRuns(root, *item, refs)
			break
		}
		if berr == nil {
			berr = errors.New("it has no run of this item")
		}
		fmt.Fprintf(errOut, "ultron waste: runs taken from the transcripts, not the brain: %v\n", berr)
		scope, err = waste.Item(root, *item)
	default:
		d, perr := parseAge(*since)
		if perr != nil {
			return bad("--since %q: want a positive duration like 7d or 36h", *since)
		}
		scope, err = waste.Since(root, d, now)
	}
	if errors.Is(err, waste.ErrInput) {
		return bad("%v", err)
	}
	if err != nil {
		fmt.Fprintln(errOut, "ultron waste:", err)
		return 1
	}
	rep := waste.Detect(scope)
	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintln(errOut, "ultron waste:", err)
			return 1
		}
		return 0
	}
	rep.Print(out, *top)
	if *since != "" { // the harvest's calls keep no transcript
		home, herr := config.Home()
		d, _ := parseAge(*since)
		if herr == nil {
			if calls, tokens, cost, herr := harvestCost(home, now.Add(-d)); herr != nil {
				fmt.Fprintln(errOut, "ultron waste: what the memory harvest cost cannot be read:", herr)
			} else if calls > 0 {
				fmt.Fprintf(out, "memory harvest: %d calls, %d tokens, $%.4f at list price\n", calls, tokens, cost)
			}
		}
	}
	return 0
}

func itemRuns(brain, tokenFile, item string) ([]waste.RunRef, error) {
	if tokenFile == "" {
		home, err := config.Home()
		if err != nil {
			return nil, err
		}
		tokenFile = agentTokenFile(home)
	}
	tok, err := config.ReadSecret(tokenFile)
	if err != nil {
		return nil, fmt.Errorf("read token: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	runs, err := (&brainclient.Client{BaseURL: brain, Token: tok}).ItemRuns(ctx, item)
	if err != nil {
		return nil, err
	}
	var refs []waste.RunRef
	for _, r := range runs {
		ref := waste.RunRef{Session: r.SessionID}
		if r.Kind != "main" {
			ref.Agent = r.ID
		}
		refs = append(refs, ref)
	}
	return refs, nil
}
