package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// laneLive is one more look at what was sent last. It only reads the site,
// so it needs no token; what it finds holds or frees the next send.
func laneLive(ctx context.Context, home string, args []string, out io.Writer) error {
	atOnce := false
	if i := slices.Index(args, "--now"); i >= 0 {
		args, atOnce = slices.Concat(args[:i], args[i+1:]), true
	}
	if len(args) != 1 || args[0] == "" || args[0][0] == '-' {
		return errors.New("usage: ultron lane live P [--now]")
	}
	slug := args[0]
	fail := func(err error) error { return fmt.Errorf("lane live: %w", err) }
	self, err := os.Executable()
	if err != nil {
		return err
	}
	l, err := config.LoadLane(config.LanePath(home))
	if err != nil {
		return fail(err)
	}
	_, repo, err := laneRepo(ctx, home, l, slug)
	if err != nil {
		return fail(err)
	}
	p, err := publisher(home, l, slug, repo)
	switch {
	case err != nil:
		return fail(err)
	case p != nil && p.LiveErr != nil:
		return fail(p.LiveErr)
	case p == nil || p.Live == nil:
		return fail(fmt.Errorf("%s has no live block in lane.json: nothing of it is looked at", slug))
	}
	said, err := lane.Runner{Project: slug, Dir: filepath.Join(l.Root, slug), Repo: repo, Publish: p, Fence: laneFence(self, slug), Env: laneEnv(home),
		Awake: []string{"/usr/bin/caffeinate", "-i", "-w"}, Now: time.Now, Out: out}.LookAgain(ctx, atOnce)
	if err != nil {
		return fail(err)
	}
	fmt.Fprintln(out, said)
	return nil
}
