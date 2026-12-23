// Package report answers whether the memory helps: a week's counts.
package report

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// ErrInvalid: the request is a 400.
var ErrInvalid = errors.New("invalid report request")

type Store interface {
	// WeekReport counts the docs of roots only.
	WeekReport(ctx context.Context, project string, since time.Time, roots domain.DocRoots) (api.WeekReport, error)
	Harvest(ctx context.Context, project string, since, now time.Time) (api.Harvest, error)
	// HarvestLint is what the authority lint refused since, ever is whether a
	// pass was recorded, and the text of every active harvested row.
	HarvestLint(ctx context.Context, project string, since time.Time) (refused int, ever bool, texts []string, err error)
	// MemoryTexts is the title, body and evidence of every active or proposed row.
	MemoryTexts(ctx context.Context, project string) ([]domain.RescanText, error)
	// ProbePicks picks n active pieces recorded in [from, to), the same ones
	// each time while the index stands.
	ProbePicks(ctx context.Context, project string, from, to time.Time, roots domain.DocRoots, n int) ([]domain.ProbePick, error)
}

type Searcher interface {
	Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error)
}

type Service struct {
	Store     Store
	Search    Searcher
	Roots     func() domain.DocRoots // what a search may read
	SearchLog bool                   // the brain records searches
	Now       func() time.Time
}

// Week counts since a time; a zero one is the last seven days.
func (s Service) Week(ctx context.Context, project string, since time.Time) (api.WeekReport, error) {
	if _, err := domain.SearchScopes(project); err != nil {
		return api.WeekReport{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if since.IsZero() {
		since = s.Now().Add(-api.SearchLogDefaultSince)
	}
	roots := s.Roots()
	w, err := s.Store.WeekReport(ctx, project, since, roots)
	if err != nil {
		return w, err
	}
	w.Project, w.Since, w.SearchLog, w.NoRoots = project, since, s.SearchLog, noRoots(roots)
	if w.Harvest, err = s.Store.Harvest(ctx, project, since, s.Now()); err != nil {
		return w, err
	}
	refused, ever, harvested, err := s.Store.HarvestLint(ctx, project, since)
	if err != nil {
		return w, err
	}
	if ever {
		past := 0
		for _, t := range harvested {
			if domain.AuthorityLint(t) {
				past++
			}
		}
		w.Harvest.LintRefused, w.Harvest.LintPast = &refused, &past
	}
	texts, err := s.Store.MemoryTexts(ctx, project)
	w.Rescanned = len(texts)
	for _, t := range texts {
		if scanner.Scan(t.Text) != "" {
			w.Secrets++
			w.SecretIDs = append(w.SecretIDs, t.ID)
		}
	}
	return w, err
}

// Probe searches for pieces recorded on a UTC day by the words of their
// titles; a zero day is yesterday. It calls the search itself, below the
// route that logs.
func (s Service) Probe(ctx context.Context, project string, day time.Time) (api.Probe, error) {
	if _, err := domain.SearchScopes(project); err != nil {
		return api.Probe{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if day.IsZero() {
		day = s.Now().AddDate(0, 0, -1)
	}
	day = day.UTC().Truncate(24 * time.Hour)
	p := api.Probe{Project: project, Day: day.Format(time.DateOnly), Pieces: []api.ProbePiece{}}
	roots := s.Roots()
	p.NoRoots = noRoots(roots)
	picks, err := s.Store.ProbePicks(ctx, project, day, day.AddDate(0, 0, 1), roots, api.ProbePieces)
	if err != nil {
		return p, err
	}
	for _, k := range picks {
		own, _ := strings.CutPrefix(k.Scope, "project:")
		if own == k.Scope { // shared and global are read from anywhere
			own = ""
		}
		res, err := s.Search.Search(ctx, api.SearchRequest{Text: titleWords(k.Title), Project: own, K: api.ProbePieces, MaxTokens: api.SearchMaxTokens, NoNow: true})
		if err != nil {
			return p, err
		}
		if p.Degraded == "" || strings.Contains(res.Degraded, api.DegradedNoVector) && !strings.Contains(p.Degraded, api.DegradedNoVector) {
			p.Degraded = res.Degraded
		}
		piece := api.ProbePiece{ID: k.ID, Title: k.Title}
		for i, r := range res.Results {
			if r.Brief { // behind the first ProbePieces
				break
			}
			if r.ID == k.ID {
				piece.Rank = i + 1
				p.Found++
				break
			}
		}
		p.Pieces = append(p.Pieces, piece)
	}
	return p, nil
}

// noRoots: the allowlist is there and empty, so nothing of a doc is read.
func noRoots(r domain.DocRoots) bool { return r != nil && len(r) == 0 }

func titleWords(title string) string {
	text := strings.Join(strings.FieldsFunc(title, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }), " ")
	for i := range text {
		if i > api.SearchMaxText-4 {
			return text[:i]
		}
	}
	return text
}
