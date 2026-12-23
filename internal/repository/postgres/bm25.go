package postgres

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Step 2 of the lexical ladder: step 1's top RescoreDepth
// sections, rescored with BM25F over the english fields plus an IDF-weighted
// identifier match.
const (
	RescoreDepth = 200
	// BM25K1 and BM25B are the textbook values (Robertson; Lucene's
	// defaults), kept untuned: the golden set is too small to tune on.
	BM25K1 = 1.2
	BM25B  = 0.75
	// IdentBM25Weight scales the IDF of each matched identifier lexeme. The
	// identifier vector has no positions, so a match is tf 1 with no length
	// norm, which BM25 scores as its IDF: the score of one english body hit
	// of the same rarity in an average-length piece.
	IdentBM25Weight = 1.0
)

// FieldWeights are tsv_en's A (title, summary), B (heading path) and D
// (body): ts_rank_cd's default {1.0, 0.4, 0.1}, scaled so the body is 1 and
// k1 keeps its textbook meaning on it.
var FieldWeights = [3]float64{10, 4, 1}

// corpus is the snapshot BM25 reads: the chunk count and the per-field
// length totals.
type corpus struct {
	n     float64
	total [3]float64
}

func (c corpus) idf(df int) float64 {
	return math.Log(1 + (c.n-float64(df)+0.5)/(float64(df)+0.5))
}

// bm25f is the english score of a piece: per query lexeme it holds (df its
// chunk count, tf its positions per field), a weighted, per-field
// length-normalised tf, saturated once.
func (c corpus) bm25f(length [3]int, df []int, tf [3][]int) float64 {
	var norm [3]float64
	for f := range norm {
		norm[f] = 1
		if c.n > 0 && c.total[f] > 0 {
			norm[f] = 1 - BM25B + BM25B*float64(length[f])*c.n/c.total[f]
		}
	}
	s := 0.0
	for t, d := range df {
		x := 0.0
		for f := range norm {
			x += FieldWeights[f] * float64(tf[f][t]) / norm[f]
		}
		s += c.idf(d) * x * (BM25K1 + 1) / (BM25K1 + x)
	}
	return s
}

func (c corpus) ident(df []int) float64 {
	s := 0.0
	for _, d := range df {
		s += c.idf(d)
	}
	return IdentBM25Weight * s
}

// scoredPiece is one candidate piece after BM25.
type scoredPiece struct {
	hit     domain.LexicalHit
	docID   int64
	ord     int
	en, id  float64
	slugNil bool
}

// rankSections folds pieces into sections as step 1 does: the best piece's
// english score plus SiblingWeight of the others', plus the best identifier
// score; the hit is the best piece (en + id, then the lowest ord). Ties
// order by path, then the section's first ord.
func rankSections(pieces []scoredPiece, limit int) []domain.LexicalHit {
	type key struct {
		doc  int64
		slug string
		bare bool
	}
	type section struct {
		best              scoredPiece
		maxEn, sumEn, max float64
		ord               int
	}
	secs := map[key]*section{}
	var order []key
	for _, p := range pieces {
		k := key{p.docID, p.hit.Slug, p.slugNil}
		s, ok := secs[k]
		if !ok {
			s = &section{best: p, maxEn: p.en, max: p.id, ord: p.ord}
			secs[k] = s
			order = append(order, k)
		} else {
			if v, b := p.en+p.id, s.best.en+s.best.id; v > b || v == b && p.ord < s.best.ord {
				s.best = p
			}
			s.maxEn, s.max, s.ord = max(s.maxEn, p.en), max(s.max, p.id), min(s.ord, p.ord)
		}
		s.sumEn += p.en
	}
	out := make([]*section, 0, len(order))
	for _, k := range order {
		s := secs[k]
		s.best.hit.Score = s.maxEn + SiblingWeight*(s.sumEn-s.maxEn) + s.max
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b *section) int {
		return cmp.Or(cmp.Compare(b.best.hit.Score, a.best.hit.Score), cmp.Compare(a.best.hit.Path, b.best.hit.Path),
			cmp.Compare(a.ord, b.ord))
	})
	hits := make([]domain.LexicalHit, 0, min(limit, len(out)))
	for _, s := range out[:min(limit, len(out))] {
		hits = append(hits, s.best.hit)
	}
	return hits
}

func (r Reader) rescore(ctx context.Context, q domain.LexicalQuery, idents []string) ([]domain.LexicalHit, error) {
	rows, err := r.Pool.Query(ctx, rescoreSQL, q.Text, idents, q.Scopes, RescoreDepth, FrequentShare, IdentWeight,
		SiblingWeight, q.Shared, q.Superseded, rootKeys(q.Roots))
	if err != nil {
		return nil, fmt.Errorf("lexical: %w", err)
	}
	defer rows.Close()
	var pieces []scoredPiece
	for rows.Next() {
		var (
			p          scoredPiece
			slug       *string
			length     [3]int
			c          corpus
			enDF, idDF []int
			tf         [3][]int
		)
		if err := rows.Scan(&p.hit.ChunkID, &p.docID, &p.hit.Path, &slug, &p.hit.Scope, &p.ord, &p.hit.Part, &p.hit.Tokens,
			&p.hit.Status, &length[0], &length[1], &length[2], &c.n, &c.total[0], &c.total[1], &c.total[2],
			&enDF, &tf[0], &tf[1], &tf[2], &idDF, &p.hit.Title); err != nil {
			return nil, fmt.Errorf("lexical: %w", err)
		}
		if slug != nil {
			p.hit.Heading, p.hit.Slug = true, *slug
		} else {
			p.slugNil = true
		}
		p.en, p.id = c.bm25f(length, enDF, tf), c.ident(idDF)
		pieces = append(pieces, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("lexical: %w", err)
	}
	return rankSections(pieces, q.Limit), nil
}
