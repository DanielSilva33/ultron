package searchleg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/DanielSilva33/ultron/internal/infra/embedder"
)

const (
	EnvRerankURL   = "ULTRON_RERANK_URL"   // the full endpoint, http://127.0.0.1:PORT/v1/rerank
	EnvRerankModel = "ULTRON_RERANK_MODEL" // the id the server answers as (its --alias)
)

// FakeRerankModel is the id of FakeReranker; no real model can answer as it.
const FakeRerankModel = "fake-overlap-v1"

// NoReranker is the reranker axis value of the first stage alone.
const NoReranker = "none"

// ErrNoReranker: the config names a reranker the run does not have.
var ErrNoReranker = errors.New("search leg: no such reranker: pass --reranker fake, or set " + EnvRerankURL + " and " + EnvRerankModel + " to the grid's model id")

// rerankWait replaces the service's 400 ms budget in an eval: a row scores
// the order the model gives, and its latency is reported beside it.
const rerankWait = 10 * time.Minute

// Reranker is the model behind the second stage, with its scores on disk.
type Reranker struct {
	Model string
	Cache *ScoreCache
}

// RemoteReranker is the brain's rerank client on a loopback endpoint,
// behind the score cache of cacheDir.
func RemoteReranker(rawURL, model, cacheDir string) (*Reranker, error) {
	if rawURL == "" || model == "" {
		return nil, ErrNoReranker
	}
	if err := CheckLoopback(rawURL); err != nil {
		return nil, fmt.Errorf("search leg: %s: %w", EnvRerankURL, err)
	}
	if !modelRe.MatchString(model) || model == FakeRerankModel || model == NoReranker {
		return nil, fmt.Errorf("search leg: %s=%q is not a model id", EnvRerankModel, model)
	}
	c, err := embedder.NewReranker(rawURL, model, rerankWait, "")
	if err != nil {
		return nil, err
	}
	return NewReranker(cacheDir, model, c)
}

// NewReranker puts inner behind the score cache of cacheDir.
func NewReranker(cacheDir, model string, inner Scorer) (*Reranker, error) {
	cache, err := OpenScoreCache(cacheDir, model, inner)
	if err != nil {
		return nil, err
	}
	return &Reranker{Model: model, Cache: cache}, nil
}

// Scorer is a reranker that says what it scored: a passage past the
// model's window is scored on a cut text.
type Scorer interface {
	Score(ctx context.Context, query string, passages []string) (embedder.Reranking, error)
}

// FakeReranker scores a passage by the share of the query's words it
// holds. It exercises the stage; it measures no model.
type FakeReranker struct{}

func (FakeReranker) Score(_ context.Context, query string, passages []string) (embedder.Reranking, error) {
	words := func(s string) []string {
		return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	}
	q := words(query)
	out := make([]float64, len(passages))
	for i, p := range passages {
		has := map[string]bool{}
		for _, w := range words(p) {
			has[w] = true
		}
		for _, w := range q {
			if has[w] {
				out[i] += 1 / float64(len(q))
			}
		}
	}
	return embedder.Reranking{Scores: out, Sent: passages}, nil
}

// ScoreCache holds one model's scores on disk, keyed by the sha256 of the
// query and of the text the model read, so a grid reruns without it: a
// passage that was cut is a pointer to its cut text's score. A score once
// stored is kept, so a rerun ranks on what the first run printed. A call
// with one passage it has not seen sends the whole list, timed: the time
// of a list is then that of one real request, and it is kept with the
// scores (keyed by the query and the set of passages).
type ScoreCache struct {
	inner Scorer
	path  string
	model string
	mu    sync.Mutex
	f     scoreFile
	// Hits and Misses count passages since OpenScoreCache; Calls the
	// requests sent to the model.
	Hits, Misses, Calls int
	dirty               bool
	saved               time.Time
}

// scoreFileVersion 2 keys a score by the text sent; before it a cut
// passage's score sat under its uncut text.
const scoreFileVersion = 2

type scoreFile struct {
	Version int                `json:"version"`
	Model   string             `json:"model"`
	Scores  map[string]float64 `json:"scores"`  // query sha:sha of the text sent
	Cut     map[string]string  `json:"cut"`     // query sha:passage sha -> sha of the text sent, when it differs
	MS      map[string]float64 `json:"ms"`      // query sha:sha of the sorted passage shas
	Refused map[string]int     `json:"refused"` // as MS: requests the server refused, when any
}

// OpenScoreCache reads dir/rerank-<model>.json, or starts empty.
func OpenScoreCache(dir, model string, inner Scorer) (*ScoreCache, error) {
	c := &ScoreCache{inner: inner, path: filepath.Join(dir, "rerank-"+model+".json"), model: model, saved: time.Now()}
	b, err := os.ReadFile(c.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, &c.f); err != nil {
			return nil, fmt.Errorf("search leg: cache %s: %w", c.path, err)
		}
		if c.f.Model != model {
			return nil, fmt.Errorf("search leg: cache %s is for model %q", c.path, c.f.Model)
		}
		if c.f.Version != scoreFileVersion {
			return nil, fmt.Errorf("search leg: cache %s is version %d, want %d: remove it", c.path, c.f.Version, scoreFileVersion)
		}
	}
	c.f.Version, c.f.Model = scoreFileVersion, model
	if c.f.Scores == nil {
		c.f.Scores = map[string]float64{}
	}
	if c.f.MS == nil {
		c.f.MS = map[string]float64{}
	}
	if c.f.Cut == nil {
		c.f.Cut = map[string]string{}
	}
	if c.f.Refused == nil {
		c.f.Refused = map[string]int{}
	}
	return c, nil
}

// timing is what a list cost the model; ok is false when every score was
// cached and no request of this exact list was ever sent.
type timing struct {
	ms      float64 // the refused requests included
	refused int
	ok      bool
}

func (c *ScoreCache) rerank(ctx context.Context, query string, passages []string) ([]float64, timing, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	q := textKey(query) + ":"
	keys := make([]string, len(passages))
	for i, p := range passages {
		keys[i] = textKey(p)
	}
	sorted := slices.Clone(keys)
	slices.Sort(sorted)
	list := q + textKey(strings.Join(sorted, ""))
	// stored reads the scores of the texts the model read.
	stored := func() (scores []float64, miss int) {
		scores = make([]float64, len(keys))
		for i, k := range keys {
			if cut, ok := c.f.Cut[q+k]; ok {
				k = cut
			}
			s, ok := c.f.Scores[q+k]
			if !ok {
				miss++
			}
			scores[i] = s
		}
		return scores, miss
	}
	scores, miss := stored()
	if miss == 0 {
		c.Hits += len(keys)
		ms, ok := c.f.MS[list]
		return scores, timing{ms, c.f.Refused[list], ok}, nil
	}
	t0 := time.Now()
	got, err := c.inner.Score(ctx, query, passages)
	if err != nil {
		return nil, timing{}, err
	}
	if len(got.Scores) != len(passages) || len(got.Sent) != len(passages) {
		return nil, timing{}, fmt.Errorf("search leg: %d scores of %d texts for %d passages", len(got.Scores), len(got.Sent), len(passages))
	}
	t := timing{float64(time.Since(t0).Microseconds()) / 1000, got.Refused, true}
	c.Calls++
	c.Misses += miss
	c.Hits += len(keys) - miss
	for i, k := range keys {
		sent := textKey(got.Sent[i])
		if sent != k {
			c.f.Cut[q+k] = sent
		}
		if _, ok := c.f.Scores[q+sent]; !ok {
			c.f.Scores[q+sent] = got.Scores[i]
		}
	}
	c.f.MS[list] = t.ms
	if t.refused > 0 {
		c.f.Refused[list] = t.refused
	}
	c.dirty = true
	scores, _ = stored()
	if time.Since(c.saved) >= saveEvery {
		return scores, t, c.save()
	}
	return scores, t, nil
}

// Save writes the file owner-only, atomically.
func (c *ScoreCache) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.save()
}

func (c *ScoreCache) save() error {
	if !c.dirty {
		return nil
	}
	b, err := json.Marshal(c.f)
	if err != nil {
		return err
	}
	if err := writeOwnerOnly(c.path, b); err != nil {
		return err
	}
	c.dirty, c.saved = false, time.Now()
	return nil
}

func writeOwnerOnly(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".rerank-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// legReranker is one config's view of the cache: it keeps the model time
// of each of its queries.
type legReranker struct {
	c       *ScoreCache
	mu      sync.Mutex
	ms      []float64
	untimed int
	refused int // over the timed queries
}

func (l *legReranker) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	scores, t, err := l.c.rerank(ctx, query, passages)
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if t.ok {
		l.ms = append(l.ms, t.ms)
		l.refused += t.refused
	} else {
		l.untimed++
	}
	return scores, nil
}

// RerankLatency is the model's time per reranked query of a leg: the
// request alone, without the passage read the service's budget also
// covers. Untimed counts queries answered from scores of other lists;
// Refused the requests the server called too large, whose time is in the
// query that made them.
type RerankLatency struct {
	P50, P95, Max  float64
	Timed, Untimed int
	Refused        int
}

// RerankLatency reports the calls since the leg was built; ok is false for
// a leg without a reranker.
func (l *Leg) RerankLatency() (RerankLatency, bool) {
	if l.rr == nil {
		return RerankLatency{}, false
	}
	l.rr.mu.Lock()
	defer l.rr.mu.Unlock()
	out := RerankLatency{Timed: len(l.rr.ms), Untimed: l.rr.untimed, Refused: l.rr.refused}
	if out.Timed == 0 {
		return out, true
	}
	ms := slices.Clone(l.rr.ms)
	slices.Sort(ms)
	// Nearest rank: the p95 of 58 queries is the 56th.
	rank := func(p float64) float64 { return ms[max(0, min(len(ms)-1, int(p*float64(len(ms))+0.999999)-1))] }
	out.P50, out.P95, out.Max = rank(0.5), rank(0.95), ms[len(ms)-1]
	return out, true
}
