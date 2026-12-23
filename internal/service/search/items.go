package search

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
)

// ItemStore is the leg over what the work items of a project say.
type ItemStore interface {
	SearchItems(ctx context.Context, q domain.ItemQuery) ([]domain.ItemText, error)
	ItemText(ctx context.Context, project, id string) (domain.ItemText, bool, error)
}

// itemLines is a leg of its own: item texts are long and repeat the
// project's words, so they never compete with a doc or a memory.
func (s Service) itemLines(ctx context.Context, req api.SearchRequest) ([]api.SearchResult, error) {
	if s.Items == nil || req.Project == "" {
		return nil, nil
	}
	text := strings.TrimSpace(req.Text)
	found, err := s.Items.SearchItems(ctx, domain.ItemQuery{Text: text, IDs: namedItems(text), Project: req.Project,
		Dropped: req.IncludeStale, Limit: api.SearchMaxItems})
	if err != nil {
		return nil, err
	}
	var out []api.SearchResult
	for _, t := range found {
		r := itemResult(t)
		if r.Snippet = withheld; !reads(t.Title + "\n" + itemBody(t)) {
			r.Snippet = itemSnippet(t, text)
		}
		if t.Answer != "" {
			r.Answer = answerOf(t, withheld)
			if !reads(t.Answer) {
				r.Answer.Text = Snippet(t.Answer, text, api.SnippetMax)
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// namedItems is the ids a text names, in lower case too. The prefix of an id
// is in capitals and a letter further on may not be (DEMO-050d), so an id is
// looked up as typed, in capitals, and with its prefix alone in capitals.
func namedItems(text string) (ids []string) {
	for _, typed := range domain.QueryIDs(text) {
		prefix, rest, _ := strings.Cut(typed, "-")
		for _, id := range []string{typed, strings.ToUpper(typed), strings.ToUpper(prefix) + "-" + rest} {
			if ident.IsItemID(id) && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

func answerOf(t domain.ItemText, text string) *api.OwnerAnswer {
	return &api.OwnerAnswer{Date: t.Answered.UTC().Format(time.DateOnly), Text: text}
}

// itemBody is the item's texts, each under its name and behind the bar.
func itemBody(t domain.ItemText) string {
	var out []string
	for _, s := range t.Texts() {
		out = append(out, s.Name+":\n"+api.Barred(printable(s.Text)))
	}
	return strings.Join(out, "\n")
}

// itemSnippet is cut from the first text that holds a word of the query, and
// says which one it is.
func itemSnippet(t domain.ItemText, query string) string {
	texts := t.Texts()
	if len(texts) == 0 {
		return ""
	}
	s := texts[max(slices.IndexFunc(texts, func(s domain.NamedText) bool { return firstWord(s.Text, query) >= 0 }), 0)]
	return s.Name + ": " + api.InQuotes(Snippet(s.Text, query, api.SnippetMax))
}

func itemResult(t domain.ItemText) api.SearchResult {
	return api.SearchResult{ID: t.ID, Kind: domain.KindItem, Title: nowText(t.Title, titleMax), Scope: "project:" + t.Project,
		Tier: t.Trust, Date: t.Updated.UTC().Format(time.DateOnly), Status: string(t.State)}
}

func (s Service) getItem(ctx context.Context, id, project string) (api.GetResponse, error) {
	if s.Items == nil || project == "" {
		return api.GetResponse{}, ErrNotFound
	}
	t, ok, err := s.Items.ItemText(ctx, project, id)
	if err != nil {
		return api.GetResponse{}, fmt.Errorf("get item: %w", err)
	}
	if !ok {
		return api.GetResponse{}, ErrNotFound
	}
	r := itemResult(t)
	body, asked := itemBody(t), ""
	if t.Answer != "" {
		asked = printable(t.Question)
	}
	question := firstRunes(asked, api.GetMaxChars)
	if r.Title = clean(t.Title, titleMax); reads(t.Title + "\n" + body + "\n" + question + "\n" + t.Answer) {
		r.Status += "," + domain.DocSuspicious
	}
	if t.Answer != "" {
		r.Answer = answerOf(t, firstRunes(printable(t.Answer), api.GetMaxChars))
	}
	cut := firstRunes(body, api.GetMaxChars)
	return api.GetResponse{SearchResult: r, Frame: api.ItemFrame, Question: question, Body: cut, Truncated: len(cut) < len(body) || len(question) < len(asked)}, nil
}
