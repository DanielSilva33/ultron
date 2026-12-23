package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// newVerifier is a variable for the end-to-end test alone, whose binary has
// the site on this machine (lane_live_e2e.go).
var newVerifier = lane.NewVerifier

// publisher sends slug's landings, nil when lane.json has no address for it.
func publisher(home string, l config.Lane, slug string, repo lane.Repo) (*lane.Publisher, error) {
	address, err := l.Publish(slug)
	if err != nil || address == "" {
		return nil, err
	}
	mine, name := me()
	p := &lane.Publisher{Project: slug, Repo: repo, Dir: filepath.Join(l.Root, slug), Address: address, Home: mine, User: name,
		Helper: func() (string, error) { return lane.GHLogin(mine) },
		Halted: func() bool { return governor.ReadHalt(home) != nil }, Now: time.Now,
		Allowed: func() error { return stillAt(home, slug, address) }}
	live, err := l.Live(slug)
	if err != nil {
		p.LiveErr = err // it holds the sends, and nothing else
	} else if live != nil {
		p.Live = newVerifier(*live)
	}
	return p, nil
}

// stillAt says why slug's landings may not go to address, by the files as
// they are now.
func stillAt(home, slug, address string) error {
	l, err := config.LoadLane(config.LanePath(home))
	if err != nil {
		return err
	}
	if now, err := l.Publish(slug); err != nil {
		return err
	} else if now != address {
		return fmt.Errorf("lane.json: projects.%s.publish is another address than the one this process started with", slug)
	}
	return nil
}

// me is what names this Mac in a path: the operator's home folder and his user name.
func me() (home, name string) {
	home, _ = os.UserHomeDir()
	if u, err := user.Current(); err == nil {
		return home, u.Username
	}
	return home, filepath.Base(home)
}

// lanePublish is one try by hand, by the executor's own way. Only here may the operator
// let a hit of the scan out.
func lanePublish(ctx context.Context, home string, args []string, out io.Writer) error {
	var accept []lane.Accept
	fl := flag.NewFlagSet("lane publish", flag.ContinueOnError)
	fl.Func("accept", "let this one hit out: COMMIT:RULE:PLACE, as a refused send lists it", func(s string) error {
		a, err := lane.ParseAccept(s)
		accept = append(accept, a)
		return err
	})
	var slugs []string
	for rest := args; ; {
		if err := fl.Parse(rest); err != nil {
			return err
		}
		if fl.NArg() == 0 {
			break
		}
		slugs, rest = append(slugs, fl.Arg(0)), fl.Args()[1:]
	}
	if len(slugs) != 1 || slugs[0] == "" {
		return errors.New("usage: ultron lane publish P [--accept COMMIT:RULE:PLACE]...")
	}
	slug := slugs[0]
	if _, err := operatorToken(home, "lane publish"); err != nil {
		return err
	}
	l, err := config.LoadLane(config.LanePath(home))
	if err != nil {
		return fmt.Errorf("lane publish: %w", err)
	}
	_, repo, err := laneRepo(ctx, home, l, slug)
	if err != nil {
		return fmt.Errorf("lane publish: %w", err)
	}
	p, err := publisher(home, l, slug, repo)
	if err != nil {
		return fmt.Errorf("lane publish: %w", err)
	}
	if p == nil {
		return fmt.Errorf("lane publish: %s has no publish address in lane.json: nothing of it is ever sent", slug)
	}
	said, err := p.ByHand(ctx, accept...)
	if no := (*lane.RefusedError)(nil); errors.As(err, &no) {
		for _, l := range no.List {
			fmt.Fprintln(out, "found:", l)
		}
	}
	if err != nil {
		return fmt.Errorf("lane publish: %w", err)
	}
	fmt.Fprintln(out, said)
	return nil
}
