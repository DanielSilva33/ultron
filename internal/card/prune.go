package card

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
)

// PruneOptions drive Prune. Cwd is an absolute path in the work tree whose
// refs/wip/* are pruned.
type PruneOptions struct {
	Cwd       string
	OlderThan time.Duration
	DryRun    bool
	Now       time.Time
	Local     Local
}

// Prune deletes the refs/wip/<run> refs of Cwd's repository whose run, on
// this host and in Cwd's project, ended more than OlderThan ago. Every
// other ref is kept: a run still going, one the brain does not know or
// that belongs elsewhere, a symbolic ref (reported), and anything that is
// not refs/wip/<run>. Cwd is
// confined as the card's --cwd is (resolveDir). It prints one line per ref
// it removes (would remove, with DryRun) and a summary. A brain error
// other than an unknown run stops it.
func Prune(ctx context.Context, c *brainclient.Client, o PruneOptions, out io.Writer) error {
	real, err := filepath.EvalSymlinks(o.Cwd)
	if err != nil {
		return errors.New("cwd gone")
	}
	p := edge.ResolveProject(real, edge.ExpandRoots(o.Local.Roots), o.Local.Policy)
	if p.Dir == "" {
		return fmt.Errorf("refused cwd %s: outside the configured roots", o.Cwd)
	}
	// The card's confinement, for a run of this host in Cwd's own project.
	here := api.RunDetail{Run: api.AgentRun{HostID: o.Local.Host, ProjectSlug: p.Slug}}
	top, refusal := resolveDir(ctx, here, Options{Cwd: o.Cwd, Local: o.Local})
	if refusal != "" {
		return errors.New(refusal)
	}
	list, err := git(ctx, top, nil, "for-each-ref", "--format=%(objectname) %(refname) %(symref)", "refs/wip/")
	if err != nil {
		return errors.New("git for-each-ref failed")
	}
	type wip struct {
		oid, ref string
		age      time.Duration
	}
	var old []wip
	all := lines(list)
	for _, l := range all {
		oid, rest, _ := strings.Cut(l, " ")
		ref, sym, _ := strings.Cut(rest, " ")
		run := strings.TrimPrefix(ref, "refs/wip/")
		if want, err := WIPRef(run); err != nil || want != ref {
			continue
		}
		// Deleting through a symref would delete its target.
		if sym != "" {
			fmt.Fprintf(out, "kept %s (a symbolic ref)\n", ref)
			continue
		}
		d, err := c.GetRun(ctx, run)
		var se *brainclient.StatusError
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			continue
		}
		if err != nil {
			return err
		}
		r := d.Run
		if r.HostID == o.Local.Host && r.ProjectSlug == p.Slug && r.EndedAt != nil && o.Now.Sub(*r.EndedAt) > o.OlderThan {
			old = append(old, wip{oid, ref, o.Now.Sub(*r.EndedAt)})
		}
	}
	if !o.DryRun && len(old) > 0 {
		if err := stillTop(ctx, top, o.Local); err != nil {
			return err
		}
	}
	for _, w := range old {
		verb := "would remove"
		if !o.DryRun {
			verb = "removed"
			// With the listed value: a ref moved since is kept.
			if _, err := git(ctx, top, nil, "update-ref", "-m", "ultron card prune", "--no-deref", "-d", w.ref, w.oid); err != nil {
				return fmt.Errorf("delete %s failed", w.ref)
			}
		}
		fmt.Fprintf(out, "%s %s %.12s (ended %s ago)\n", verb, w.ref, w.oid, dur(w.age))
	}
	fmt.Fprintf(out, "%d of %d refs/wip refs in %s ended over %s ago\n", len(old), len(all), top, dur(o.OlderThan))
	return nil
}
