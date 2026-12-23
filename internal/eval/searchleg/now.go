package searchleg

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge/docindex"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/search"
)

// NowHits is the top-5 outcome of each labeled question of the now subset.
func (r *MissReport) NowHits(set *eval.Set) map[string]bool {
	out := map[string]bool{}
	for _, q := range set.Queries {
		if q.Subset == eval.SubsetNow && len(q.Expect) > 0 {
			out[q.ID] = !slices.ContainsFunc(r.Rows, func(m Miss) bool { return m.ID == q.ID })
		}
	}
	return out
}

// NowBlocks says, by question of the now subset, whether the block in front
// of a search answers it: it shows the expected section, or that section's
// first lines. The scratch index holds no items, so only the note half is
// measured, chosen by the index run's own rule; the note config.json names
// is not known here.
func (ix *Index) NowBlocks(ctx context.Context, set *eval.Set, files []eval.Document) (map[string]bool, error) {
	out := map[string]bool{}
	if !slices.ContainsFunc(set.Queries, func(q eval.Query) bool { return q.Subset == eval.SubsetNow }) {
		return out, nil
	}
	var notes []domain.StateNote
	for _, d := range files {
		root, _, _ := strings.Cut(d.Path, "/")
		if how := docindex.StateHow(d.Scope, ix.Classes[root], false, d.Text); how != "" {
			notes = append(notes, domain.StateNote{Path: d.Path, Written: d.Written, How: how})
		}
	}
	l, err := ix.Ranker(ctx, Config{Name: "now"})
	if err != nil {
		return nil, err
	}
	l.svc.Front = &search.Now{Store: postgres.Reader{Pool: ix.Pool()}, Notes: func() ([]domain.StateNote, error) { return notes, nil }}
	c, err := eval.NewCorpus(files)
	if err != nil {
		return nil, err
	}
	for _, q := range set.Queries {
		i := slices.IndexFunc(q.Scope, func(s string) bool { return strings.HasPrefix(s, "project:") })
		if q.Subset != eval.SubsetNow || i < 0 {
			continue
		}
		b, err := l.svc.NowBlock(ctx, strings.TrimPrefix(q.Scope[i], "project:"))
		if err != nil {
			return nil, fmt.Errorf("now block: query %s: %w", q.ID, err)
		}
		out[q.ID] = b != nil && slices.ContainsFunc(q.Expect, func(label string) bool { return shows(b.Note, label, c) })
	}
	return out, nil
}

// firstLines is how much of a section's opening the block must show.
const firstLines = 60

// leastLines: a section shorter than this stands in many a text by chance.
const leastLines = 20

func shows(note *api.NowNote, label string, c *eval.Corpus) bool {
	if note == nil || search.IsWithheld(note.Text) || note.Text == "" {
		return false
	}
	if eval.Matches(note.ID, label) {
		return true
	}
	ch, ok := c.Chunk(label)
	if !ok {
		return false
	}
	open := []rune(search.NoteLine(ch.Text))
	return len(open) >= leastLines && strings.Contains(note.Text, string(open[:min(len(open), firstLines)]))
}
