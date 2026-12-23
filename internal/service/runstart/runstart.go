// Package runstart finds the subagent runs whose stored start their own
// events contradict, and moves starts for an operator.
package runstart

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

const (
	// startSlack: a transcript and a hook time the same launch apart.
	startSlack = 5 * time.Second
	// callSlack: a first API call ends long after the launch, so it proves a
	// start wrong only from this far.
	callSlack = 2 * time.Minute
)

// ErrInvalid wraps a refused request.
var ErrInvalid = errors.New("invalid start moves")

type Reader interface {
	RunStarts(ctx context.Context) ([]domain.RunStart, error)
	Predated(ctx context.Context, slack time.Duration) (domain.Predated, error)
}

type Writer interface {
	MoveStarts(ctx context.Context, moves []domain.StartMove) (int, error)
}

type Service struct {
	Read  Reader
	Write Writer
}

func (s Service) Starts(ctx context.Context) (api.RunStarts, error) {
	runs, err := s.Read.RunStarts(ctx)
	if err != nil {
		return api.RunStarts{}, err
	}
	pre, err := s.Read.Predated(ctx, startSlack)
	if err != nil {
		return api.RunStarts{}, err
	}
	out := api.RunStarts{Runs: len(runs), Predated: api.Predated(pre), Fixes: []api.StartFix{}, Looks: []api.StartLook{}, Inherited: []string{}}
	for _, r := range runs {
		if r.FirstCall != nil && r.FirstCall.Sub(r.Stored) > callSlack {
			out.Early++
		}
		if r.Inherited {
			out.Inherited = append(out.Inherited, r.Run)
		}
		switch to, by, why := judge(r); {
		case by != "":
			out.Fixes = append(out.Fixes, api.StartFix{Run: r.Run, From: r.Stored, To: *to, By: by, Called: r.FirstCall != nil})
		case why != "":
			out.Looks = append(out.Looks, api.StartLook{Run: r.Run, From: r.Stored, To: to, Why: why})
		default:
			out.Right++
		}
	}
	slices.SortFunc(out.Fixes, func(a, b api.StartFix) int {
		return cmp.Or(cmp.Compare(b.To.Sub(b.From), a.To.Sub(a.From)), strings.Compare(a.Run, b.Run))
	})
	gap := func(l api.StartLook) time.Duration {
		if l.To == nil {
			return 0
		}
		return l.To.Sub(l.From).Abs()
	}
	slices.SortFunc(out.Looks, func(a, b api.StartLook) int {
		return cmp.Or(cmp.Compare(gap(b), gap(a)), strings.Compare(a.Run, b.Run))
	})
	return out, nil
}

// judge compares a stored start with the run's own events: by names what
// corrects it, why what leaves it to a person, and neither means it is right.
// Proof older than the live start contradicts that start (a resumed agent
// whose launch no hook saw, or a copied call), so it moves nothing. A first
// call alone moves only a start known to be copied, and never past an event
// of the run.
func judge(r domain.RunStart) (to *time.Time, by, why string) {
	live, own := r.LiveStart, r.FirstCall
	if own == nil || r.FirstEvent != nil && r.FirstEvent.Before(*own) {
		own = r.FirstEvent
	}
	first := own
	if first == nil || live != nil && live.Before(*first) {
		first = live
	}
	switch {
	case first == nil:
		return nil, "", api.LookNoEvidence
	case r.Stored.Sub(*first) > startSlack:
		return first, "", api.LookLate
	case live != nil && (own == nil || live.Sub(*own) <= startSlack):
		if live.Sub(r.Stored) > startSlack {
			return live, api.StartByHook, ""
		}
		return nil, "", ""
	case own.Sub(r.Stored) <= callSlack:
		return nil, "", ""
	case live != nil && r.FirstCall != nil && live.Sub(*r.FirstCall) > startSlack:
		return own, "", api.LookUsageOverStart
	case live != nil:
		return own, "", api.LookEventOverStart
	case r.FirstCall == nil:
		return own, "", api.LookEventsOnly
	case !r.Inherited:
		return own, "", api.LookUsageNotInherited
	}
	return own, api.StartByUsage, ""
}

func (s Service) Move(ctx context.Context, req api.StartMovesRequest) (api.StartMovesResponse, error) {
	if n := len(req.Moves); n == 0 || n > api.MaxStartMoves {
		return api.StartMovesResponse{}, fmt.Errorf("%w: %d moves, want 1 to %d", ErrInvalid, n, api.MaxStartMoves)
	}
	seen := map[string]bool{}
	moves := make([]domain.StartMove, len(req.Moves))
	for i, m := range req.Moves {
		if m.Run == "" || len(m.Run) > 128 || strings.ContainsRune(m.Run, 0) || seen[m.Run] || m.From.IsZero() || m.To.IsZero() {
			return api.StartMovesResponse{}, fmt.Errorf("%w: move %d", ErrInvalid, i)
		}
		seen[m.Run] = true
		moves[i] = domain.StartMove(m)
	}
	n, err := s.Write.MoveStarts(ctx, moves)
	return api.StartMovesResponse{Moved: n}, err
}
