package embedder

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"time"
	"unicode/utf8"
)

// Reranker scores passages against a query on llama-server's /v1/rerank,
// on the Client's terms: one model, no redirect, no proxy, loopback or the
// embed network only.
type Reranker struct{ c *Client }

// minPassage is the runes below which a refused passage is not cut again:
// the refusal is then about something else.
const minPassage = 64

// NewReranker checks the URL like NewOnNet. timeout bounds one request.
func NewReranker(raw, model string, timeout time.Duration, subnet string) (*Reranker, error) {
	c, err := NewOnNet(raw, model, 1, timeout, subnet)
	if err != nil {
		return nil, err
	}
	return &Reranker{c: c}, nil
}

// Reranking is an answer with what it took: the text each passage was
// scored on, and the requests the server refused as too large.
type Reranking struct {
	Scores  []float64
	Sent    []string
	Refused int
}

// Rerank returns one score per passage, in order; higher is nearer.
func (r *Reranker) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	out, err := r.Score(ctx, query, passages)
	return out.Scores, err
}

// Score is Rerank with its account. The server refuses a whole request for
// one passage past the model's window and does not say which, so a refused
// list is halved until the passage stands alone, and only that one is cut,
// to 3/4 until it fits. What is sent of a passage then depends on the query
// and the passage, never on the rest of the list. The longest go first: the
// server scores in order until it meets the oversize one.
func (r *Reranker) Score(ctx context.Context, query string, passages []string) (Reranking, error) {
	out := Reranking{Sent: slices.Clone(passages)}
	if len(passages) == 0 {
		return out, nil
	}
	size, order := make([]int, len(passages)), make([]int, len(passages))
	for i, p := range passages {
		size[i], order[i] = utf8.RuneCountInString(p), i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(size[b], size[a]) })
	scores := make([]float64, len(passages))
	var send func(part []int) error
	send = func(part []int) error {
		docs := make([]string, len(part))
		for i, n := range part {
			docs[i] = out.Sent[n]
		}
		got, status, err := r.post(ctx, query, docs)
		if err == nil {
			for i, n := range part {
				scores[n] = got[i]
			}
			return nil
		}
		if status != http.StatusBadRequest && status != http.StatusRequestEntityTooLarge {
			return err
		}
		out.Refused++
		if half := len(part) / 2; half > 0 {
			if err := send(part[:half]); err != nil {
				return err
			}
			return send(part[half:])
		}
		t := []rune(docs[0])
		if len(t) < minPassage {
			return err
		}
		out.Sent[part[0]] = string(t[:len(t)*3/4])
		return send(part)
	}
	if err := send(order); err != nil {
		return Reranking{Refused: out.Refused}, err
	}
	out.Scores = scores
	return out, nil
}

// No model in the request: the response then carries the server's alias.
type rerankRequest struct {
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
}

type rerankResponse struct {
	Model   string `json:"model"`
	Results []struct {
		Index int      `json:"index"`
		Score *float64 `json:"relevance_score"`
	} `json:"results"`
}

func (r *Reranker) post(ctx context.Context, query string, docs []string) ([]float64, int, error) {
	body, _ := json.Marshal(rerankRequest{Query: query, Documents: docs})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.c.url, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("reranker: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("reranker: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, fmt.Errorf("reranker: HTTP %d", resp.StatusCode)
	}
	var out rerankResponse
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("%w: %w", ErrResponse, err)
	}
	if out.Model != r.c.model {
		return nil, resp.StatusCode, fmt.Errorf("%w: model %.80q, want %q", ErrResponse, out.Model, r.c.model)
	}
	if len(out.Results) != len(docs) {
		return nil, resp.StatusCode, fmt.Errorf("%w: %d scores for %d passages", ErrResponse, len(out.Results), len(docs))
	}
	scores, seen := make([]float64, len(docs)), make([]bool, len(docs))
	for _, d := range out.Results {
		if d.Index < 0 || d.Index >= len(docs) || seen[d.Index] {
			return nil, resp.StatusCode, fmt.Errorf("%w: bad index", ErrResponse)
		}
		if d.Score == nil || math.IsNaN(*d.Score) || math.IsInf(*d.Score, 0) {
			return nil, resp.StatusCode, fmt.Errorf("%w: a missing or non-finite score", ErrResponse)
		}
		scores[d.Index], seen[d.Index] = *d.Score, true
	}
	return scores, resp.StatusCode, nil
}
