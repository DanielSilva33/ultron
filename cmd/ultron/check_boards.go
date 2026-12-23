package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/discover"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// checksBoard is the project that the agent's own checks are told to when
// --signal names no other.
const checksBoard = "ultron"

// checkBoards finds the project whose board hears of a check of this Mac
// that fails: Named, or on a home that has no such project a lane's, else the
// last one seen, and never one the person excluded. It keeps who was told, so
// that a failure stays on one board and its end reaches the same one.
type checkBoards struct {
	Home, Brain, Named string
	Log                *slog.Logger
	Now                func() time.Time

	kept *toldBoards
}

type toldBoards struct {
	Open    map[string][]string `json:"open,omitempty"`    // by check: the projects that may hold its item
	Refused map[string]string   `json:"refused,omitempty"` // by check: the UTC day and why no board took it
}

func toldBoardsPath(home string) string { return filepath.Join(home, "state", "check-boards.json") }

// told reads the file once: after that this process knows better, also when
// the file cannot be written.
func (b *checkBoards) told() *toldBoards {
	if b.kept == nil {
		b.kept = &toldBoards{}
		if text, err := config.ReadSecret(toldBoardsPath(b.Home)); err == nil && json.Unmarshal([]byte(text), b.kept) != nil {
			b.kept = &toldBoards{}
		}
		if b.kept.Open == nil {
			b.kept.Open = map[string][]string{}
		}
		if b.kept.Refused == nil {
			b.kept.Refused = map[string]string{}
		}
	}
	return b.kept
}

func (b *checkBoards) save() {
	text, err := json.Marshal(b.told())
	if err == nil {
		err = config.WriteSecret(toldBoardsPath(b.Home), text)
	}
	if err != nil {
		b.Log.Warn("check_boards_not_kept", "error", scanner.OneLine(err.Error(), 300))
	}
}

// waits: a board may hold an item of check, or nobody took its failure.
func (b *checkBoards) waits(check string) bool {
	return len(b.told().Open[check]) > 0 || b.told().Refused[check] != ""
}

// refused keeps why no board took check, "" when one did, and says whether
// that is new today.
func (b *checkBoards) refused(check, why string) bool {
	all := b.told().Refused
	if why != "" {
		why = b.Now().UTC().Format(time.DateOnly) + " " + why
	}
	if all[check] == why {
		return false
	}
	if all[check] = why; why == "" {
		delete(all, check)
	}
	b.save()
	return true
}

// mark notes that project may hold the item of check, or holds none.
func (b *checkBoards) mark(check, project string, holds bool) {
	open := b.told().Open
	if slices.Contains(open[check], project) == holds {
		return
	}
	if holds {
		open[check] = append(open[check], project)
	} else if open[check] = slices.DeleteFunc(open[check], func(p string) bool { return p == project }); len(open[check]) == 0 {
		delete(open, check)
	}
	b.save()
}

// Signal is nil when nobody needs to be told any more.
func (b *checkBoards) Signal(ctx context.Context, req api.SignalRequest) error {
	c, err := agentClient(b.Home, b.Brain)
	if err != nil {
		return err
	}
	if req.Over {
		return b.over(ctx, c, req)
	}
	mine, unread := b.mine()
	var last error
	if done, err := b.offer(ctx, c, req, append(slices.Clone(b.told().Open[req.Fingerprint]), b.Named), mine, &last); done {
		return err
	}
	seen, err := c.ListProjects(ctx)
	if err != nil {
		return err
	}
	if done, err := b.offer(ctx, c, req, b.others(seen), mine, &last); done {
		return err
	}
	err = fmt.Errorf("no project can take it: %w", cmp.Or(unread, errNoBoard))
	if last != nil {
		err = fmt.Errorf("%w; the last one asked: %w", err, last)
	}
	return err
}

// over tells every board that was told, one the operator excluded since as well: it
// files nothing and takes the item away.
func (b *checkBoards) over(ctx context.Context, c *brainclient.Client, req api.SignalRequest) (failed error) {
	for _, p := range slices.Clone(b.told().Open[req.Fingerprint]) {
		req.Project = p
		if _, err := tellBoard(ctx, c, req); err != nil && !unprocessable(err) {
			failed = err
			continue
		}
		b.mark(req.Fingerprint, p, false)
	}
	return failed
}

// offer is done when a project knows the signal, or the brain cannot say.
// A project is marked before the call, whose answer may be lost.
func (b *checkBoards) offer(ctx context.Context, c *brainclient.Client, req api.SignalRequest, projects []string, mine func(string) bool, last *error) (bool, error) {
	for _, p := range projects {
		if !mine(p) {
			continue
		}
		b.mark(req.Fingerprint, p, true)
		req.Project = p
		res, err := tellBoard(ctx, c, req)
		if unprocessable(err) {
			b.mark(req.Fingerprint, p, false)
			*last = err
			continue
		}
		if err == nil && (res.Held == domain.HeldCap || res.Held == domain.HeldQuota || res.Held == domain.HeldRuleOff) {
			err = fmt.Errorf("the board of %s has no room for it: %s", p, res.Held)
		}
		return true, err
	}
	return false, nil
}

func tellBoard(ctx context.Context, c *brainclient.Client, req api.SignalRequest) (api.SignalResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.Signal(ctx, req)
}

func unprocessable(err error) bool {
	var se *brainclient.StatusError
	return errors.As(err, &se) && se.Status == http.StatusUnprocessableEntity
}

var errNoBoard = errors.New("the brain has seen no project of config.json's roots that is not excluded")

// others are the projects of the lane, then those with a session, the last
// one seen first.
func (b *checkBoards) others(seen []api.Project) []string {
	var all []string
	if l, err := config.LoadLane(config.LanePath(b.Home)); err == nil {
		all = l.Slugs()
	}
	seen = slices.DeleteFunc(slices.Clone(seen), func(p api.Project) bool {
		return p.LastSeen.IsZero() || p.Tier == string(domain.TierOff)
	})
	slices.SortStableFunc(seen, func(x, y api.Project) int {
		return cmp.Or(y.LastSeen.Compare(x.LastSeen), cmp.Compare(x.Slug, y.Slug))
	})
	for _, p := range seen {
		all = append(all, strings.ToLower(p.Slug))
	}
	return all
}

// mine says which project may hear of this Mac's checks: one with a folder
// under a root that the operator did not exclude, in any way discovery knows. Named
// needs no folder, and is still told when the rules cannot be read: that may
// be what fails. Of any other nobody can then tell, so none is taken.
func (b *checkBoards) mine() (func(project string) bool, error) {
	named := func(p string) bool { return p != "" && p == b.Named }
	u, err := userConfig(b.Home)
	if err != nil {
		return named, err
	}
	var x config.Index // without a block no name is denied
	if len(u.Index) > 0 {
		if x, err = u.IndexConfig(); err != nil {
			return named, err
		}
	}
	in := discover.Input{Deny: x.Deny, Roots: u.Roots, Policy: u.Policy()}
	if in.Deny == nil {
		in.Deny = []string{}
	}
	if x.Discover != nil { // opt-outs live in the vault too; Claude's folder holds none
		in.Conf.Vault = x.Discover.Vault
	}
	excluded, err := discover.Excluder(in)
	if err != nil {
		return named, err
	}
	roots := edge.ExpandRoots(in.Roots)
	return func(project string) bool {
		if p, ok := edge.FindProject(project, roots, in.Policy); ok {
			return domain.IsItemProject(project) && p.Tier.AtLeast(domain.TierTelemetry) && !excluded(p.Dir)
		}
		return named(project) && (len(roots) == 0 || !excluded(filepath.Join(roots[0], project)))
	}, nil
}

// deaf is why a check that fails now would reach no board, "" when one hears.
func (b *checkBoards) deaf(seen []api.Project) string {
	mine, err := b.mine()
	if slices.ContainsFunc(b.others(seen), mine) ||
		slices.ContainsFunc(seen, func(p api.Project) bool { return strings.EqualFold(p.Slug, b.Named) }) && mine(b.Named) {
		return ""
	}
	return "no project can take it: " + cmp.Or(err, errNoBoard).Error()
}

// alarms says that nobody would hear, or did hear, of a check that fails.
func (h *health) alarms(context.Context) (string, *fault) {
	b := &checkBoards{Home: h.home, Brain: h.brain, Named: checksBoard, Now: time.Now, Log: slog.New(slog.DiscardHandler)}
	why := b.deaf(h.seen)
	refused := b.told().Refused
	if len(h.seen) == 0 && len(refused) == 0 {
		h.waiting = true
		return "no board yet for an index, probe or backup check that fails: the first session gives one", nil
	}
	var says []string
	for _, check := range slices.Sorted(maps.Keys(refused)) {
		says = append(says, "no board took the news of the "+check+" check: "+refused[check])
	}
	if why != "" && len(says) == 0 {
		says = []string{"an index, probe or backup check that fails reaches no board: " + why}
	}
	if len(says) == 0 {
		return "", nil
	}
	mend := "make room on the board: " + h.brain
	if slices.ContainsFunc(says, func(s string) bool { return strings.Contains(s, "no rule for kind") }) {
		mend = "renew the brain, it is older than this command: " + brainAgain(h.command())
	}
	if why != "" {
		mend = "open Claude Code in a project under " + strings.Join(h.u.Roots, ", ") + " that is not excluded (`" + h.command() + " project ls` shows the tiers)"
	}
	h.warning = true
	return strings.Join(says, "; ") + "\n                -> " + mend, nil
}
