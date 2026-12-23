package search

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
	turnsvc "github.com/DanielSilva33/ultron/internal/service/turns"
)

// TurnStore is the lexical leg over session turns.
type TurnStore interface {
	SearchTurns(ctx context.Context, q domain.TurnQuery) ([]domain.Turn, error)
}

// Turns answers `ultron search --turns`. It is a leg of its own: turns are
// raw talk, never mixed into the ranking of docs and memories.
type Turns struct{ Store TurnStore }

var turnRoles = []string{domain.TurnHuman, domain.TurnFinal, domain.TurnHandback, domain.TurnWorker}

const turnSnippetMax = 2 * api.SnippetMax

func (s Turns) SearchTurns(ctx context.Context, req api.TurnSearchRequest) (api.TurnSearchResponse, error) {
	res := api.TurnSearchResponse{Frame: api.TurnFrame, Results: []api.TurnResult{}}
	text, err := queryText(Query{Text: req.Text, K: 1})
	if err != nil {
		return res, err
	}
	q := domain.TurnQuery{Text: text, Project: req.Project, Role: req.Role, Session: req.Session, Limit: req.K}
	budget := req.MaxTokens
	if q.Limit == 0 {
		q.Limit = api.SearchDefaultK
	}
	if budget == 0 {
		budget = api.SearchDefaultTokens
	}
	if req.Since != "" {
		if q.Since, err = time.Parse(time.DateOnly, req.Since); err != nil {
			return res, fmt.Errorf("%w: since: want YYYY-MM-DD", ErrInvalid)
		}
	}
	// The scope rule of the other legs: a caller reads its own project, and
	// a turn is never global, so no project reads nothing.
	scopes, err := domain.SearchScopes(req.Project)
	switch {
	case err != nil:
		return res, fmt.Errorf("%w: %w", ErrInvalid, err)
	case len(scopes) < 2:
		return res, fmt.Errorf("%w: turns belong to a project: name one", ErrInvalid)
	case q.Limit < 1 || q.Limit > api.SearchMaxK:
		return res, fmt.Errorf("%w: k: want 1-%d", ErrInvalid, api.SearchMaxK)
	case budget < 1 || budget > api.SearchMaxTokens:
		return res, fmt.Errorf("%w: max_tokens: want 1-%d", ErrInvalid, api.SearchMaxTokens)
	case q.Role != "" && !slices.Contains(turnRoles, q.Role):
		return res, fmt.Errorf("%w: role: want human, final, handback or worker", ErrInvalid)
	}
	hits, err := s.Store.SearchTurns(ctx, q)
	if err != nil {
		return res, err
	}
	found := len(hits)
	hits = slices.DeleteFunc(hits, func(h domain.Turn) bool { return turnsvc.Withheld(h.Text) })
	res.Withheld = found - len(hits)
	for _, h := range hits {
		r := api.TurnResult{Project: h.Project, Date: h.TS.UTC().Format(time.DateOnly), Role: h.Role, Origin: h.Origin, Unattested: h.Role == domain.TurnHuman, Session: h.Session,
			Run: h.Run, Item: h.Item, Snippet: Snippet(h.Text, text, turnSnippetMax)}
		n := mdchunk.EstimateTokens(r.Line())
		if res.Tokens+n > budget {
			res.More = len(hits) - len(res.Results)
			break
		}
		res.Tokens += n
		res.Results = append(res.Results, r)
	}
	return res, nil
}
