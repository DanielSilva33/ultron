package backfill

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
)

const (
	// birthSlack: the harness creates an agent's transcript as it launches it,
	// under a second from the prompt's own time in 978 of 990 files measured.
	birthSlack = 5 * time.Second
	// birthToCall: a first API call is stamped when it answers.
	birthToCall = 2 * time.Minute
)

// Why a move may be wrong. The first two are about a hook's start: the hook
// may have seen only a later launch of the run.
const (
	DoubtNotInherited = "not inherited" // nothing shows that the stored start is a copied time
	DoubtNoCall       = "no call"       // no API call backs the new one
	DoubtBirth        = "birth differs" // the transcript was created at neither
)

// StartRow is one start the brain would move, with what speaks against it.
type StartRow struct {
	api.StartFix
	Birth  *time.Time // when its transcript was created; nil: not checked
	Doubts []string
	Kept   string // why it stays, empty on a move
}

// LookRow is a start left to a person.
type LookRow struct {
	api.StartLook
	Birth *time.Time
	Named bool // the caller asked to keep it
}

// StartPlan is what a repair does with the brain's list, in its order.
type StartPlan struct {
	Right         int // the brain's, and Settled
	Kept          []StartRow
	Moves         []StartRow // what a write writes
	Skipped       []StartRow // the doubtful moves, unless they are asked for
	WithDoubtful  bool
	Looks         []LookRow
	Settled       []LookRow // the looks a birth time settles, counted in Right
	Doubtful      int       // of Moves and Skipped, as are the next three
	Agree, Differ int       // by birth time
	NotChecked    int
	Unknown       []string // the runs to keep that are no row of the list
}

// PlanStarts holds the brain's list against the birth times of the runs'
// transcripts. A stored start its birth time agrees with is right, whatever
// the run's calls and events say. A run in keep is never moved, and a move in
// doubt only with doubtful.
func PlanStarts(res api.RunStarts, births map[string]time.Time, keep []string, doubtful bool) StartPlan {
	p := StartPlan{Right: res.Right, WithDoubtful: doubtful}
	listed := map[string]bool{}
	for _, f := range res.Fixes {
		listed[f.Run] = true
		r := StartRow{StartFix: f, Birth: birth(births, f.Run)}
		if r.Birth != nil && near(f.From, *r.Birth) {
			r.Kept = "birth agrees"
		} else if slices.Contains(keep, f.Run) {
			r.Kept = "--keep"
		}
		if r.Kept != "" {
			p.Kept = append(p.Kept, r)
			continue
		}
		if f.By == api.StartByHook { // a usage move has both, or it would be a look
			if !slices.Contains(res.Inherited, f.Run) {
				r.Doubts = append(r.Doubts, DoubtNotInherited)
			}
			if !f.Called {
				r.Doubts = append(r.Doubts, DoubtNoCall)
			}
		}
		switch {
		case r.Birth == nil:
			p.NotChecked++
		case near(f.To, *r.Birth), f.By == api.StartByUsage && !r.Birth.After(f.To) && f.To.Sub(*r.Birth) <= birthToCall:
			p.Agree++
		default:
			p.Differ++
			r.Doubts = append(r.Doubts, DoubtBirth)
		}
		if len(r.Doubts) > 0 {
			p.Doubtful++
			if !doubtful {
				p.Skipped = append(p.Skipped, r)
				continue
			}
		}
		p.Moves = append(p.Moves, r)
	}
	for _, l := range res.Looks {
		listed[l.Run] = true
		r := LookRow{l, birth(births, l.Run), slices.Contains(keep, l.Run)}
		if r.Birth != nil && near(l.From, *r.Birth) {
			p.Right++
			p.Settled = append(p.Settled, r)
			continue
		}
		p.Looks = append(p.Looks, r)
	}
	for _, run := range keep {
		if !listed[run] {
			p.Unknown = append(p.Unknown, run)
		}
	}
	return p
}

// ID names what a write writes, whatever its order: the number of moves and a
// hash of each run, old start, new start and doubts, and of whether doubtful
// moves were asked for.
func (p StartPlan) ID() string {
	lines := make([]string, len(p.Moves))
	for i, m := range p.Moves {
		lines[i] = fmt.Sprintf("%s %d %d %s\n", m.Run, m.From.UnixNano(), m.To.UnixNano(), strings.Join(m.Doubts, ","))
	}
	slices.Sort(lines)
	sum := sha256.Sum256(fmt.Appendf(nil, "%t\n%s", p.WithDoubtful, strings.Join(lines, "")))
	return fmt.Sprintf("%d-%.4x", len(lines), sum)
}

func near(a, b time.Time) bool { return a.Sub(b).Abs() <= birthSlack }

func birth(births map[string]time.Time, run string) *time.Time {
	if b, ok := births[run]; ok {
		return &b
	}
	return nil
}

// Births reads when each subagent's transcript under root was created, by run
// id. A root that is no folder is an error: its runs would all read as not
// checked. A file that is gone, or on a file system that keeps no such time, has
// no entry. Of two copies the older is the agent's own.
func Births(root string) (map[string]time.Time, error) {
	if fi, err := os.Stat(root); err != nil {
		return nil, fmt.Errorf("transcripts root: %w", err)
	} else if !fi.IsDir() {
		return nil, fmt.Errorf("transcripts root: %s is no folder", root)
	}
	paths, err := filepath.Glob(filepath.Join(root, "*", "*", "subagents", "agent-*.jsonl"))
	if err != nil {
		return nil, err
	}
	out := map[string]time.Time{}
	for _, p := range paths {
		fi, err := os.Stat(p)
		if err != nil {
			continue
		}
		run := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "agent-"), ".jsonl")
		if b, ok := birthOf(fi); ok && (out[run].IsZero() || b.Before(out[run])) {
			out[run] = b
		}
	}
	return out, nil
}
