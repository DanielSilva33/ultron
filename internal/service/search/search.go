// Package search fuses the retrieval legs into one ranked list of index
// lines and reads one result back whole. Three legs: doc lexical, doc
// vector, memory lexical. Without the vector leg (no embedder configured,
// down, timed out, or a store of another model) the lexical legs still
// answer and the response says degraded: no-vector.
package search

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

// ErrInvalid: the request is a 400.
var ErrInvalid = errors.New("invalid search request")

// ErrNotFound: no such id among the scopes the caller may read. An id in
// another project's scope answers the same, so get is no existence oracle.
var ErrNotFound = errors.New("not found")

// DocLeg is the doc index's lexical leg (docs.Service).
type DocLeg interface {
	Query(ctx context.Context, q domain.LexicalQuery) ([]domain.LexicalHit, error)
	Allowed() domain.DocRoots // the allowlist now; read once per request
}

type Store interface {
	SearchMemory(ctx context.Context, q domain.MemoryQuery) ([]domain.SearchHit, error)
	DocSnippets(ctx context.Context, ids []int64, max int) (map[int64]domain.DocSnippet, error)
	DocSection(ctx context.Context, path string, slug *string, max int) (domain.DocSection, bool, error)
	MemoryStale(ctx context.Context, id string) (bool, error)
	MemoryContradicted(ctx context.Context, id string, scopes []string) ([]domain.Contradiction, error)
}

type MemoryGetter interface {
	Get(ctx context.Context, id string) (domain.Memory, bool, error)
}

// VectorLeg ranks doc sections by embedding distance (embed.Service). It
// reads Text, Scopes, Shared, Superseded, Roots and Limit of the query.
type VectorLeg interface {
	Query(ctx context.Context, q domain.LexicalQuery) ([]domain.LexicalHit, error)
}

// Reranker is the second stage: a model that reads the query and each
// passage together. Rerank returns one score per passage, higher is
// better. It must honour ctx; the service stops waiting at the budget
// either way.
type Reranker interface {
	Rerank(ctx context.Context, query string, passages []string) ([]float64, error)
}

// Second-stage defaults: how many first-stage candidates the reranker
// reads, and how long the answer waits for it.
const (
	RerankPool   = 50
	RerankBudget = 400 * time.Millisecond
)

type Service struct {
	Docs   DocLeg
	Store  Store
	Memory MemoryGetter
	Vector VectorLeg // nil: no embedder configured
	Rerank Reranker  // nil: no second stage (the default)
	Front  *Now      // nil: no block in front of a project's results
	Items  ItemStore // nil: no item leg
	Tune   Tuning
	Log    *slog.Logger // nil: a degraded answer is not logged
	Now    func() time.Time
	Aside  time.Duration // for a part beside the results; 0: asideWait
}

// Tuning is the eval sweep's handle on the ranking; the zero value is live.
// Fuse.Weights are in leg order: doc lexical, doc vector, memory.
type Tuning struct {
	Fuse                          domain.FuseConfig
	NoLexical, NoVector, NoMemory bool
	BM25                          bool // rescore the doc lexical leg (ladder step 2)
	// Strict returns a failed vector leg or reranker as an error: an eval
	// must not score a degraded answer as the hybrid.
	Strict bool
	// RerankN and RerankWait override RerankPool and RerankBudget.
	RerankN    int
	RerankWait time.Duration
	// RerankRunes caps a passage, its heading included; 0 is no cap past
	// snippetSource.
	RerankRunes int
	// DropClass leaves every root of this class out of both doc legs: the
	// eval's control ("the answer cannot come from there").
	DropClass string
}

// Query is a ranked search over explicit scopes; Search derives them from a
// project. The eval leg calls Rank with a golden query's own scope list.
type Query struct {
	Text   string
	Scopes []string
	Shared bool // add every shared:* scope
	Stale  bool // keep superseded, quarantined and retired results
	K      int
	Place  int // tokens a memory moved up may take; 0: of the default budget
}

// snippetSource is how much of a body is read to cut a snippet from.
const snippetSource = 1200

// shownRows is how many lines and titles an answer holds at most, unless k
// asks for as many lines: so a larger k never shows fewer results.
const shownRows = api.SearchDefaultK + api.SearchIndexLines

// Answer is what a reader is shown of a ranked list: at most k full lines
// within the budget (a memory moved up that does not fit is passed over) and, up to shownRows, the next results as titles, in what is left of it and at most SearchIndexTokens more. The
// eval's search leg cuts its lists here too.
func Answer(hits []domain.SearchHit, query string, k, budget int) (lines []api.SearchResult, tokens int) {
	var passed []domain.SearchHit
	for len(lines) < min(k, len(hits)) {
		at := len(lines)
		line := Result(hits[at], query)
		n := mdchunk.EstimateTokens(line.Line())
		if tokens+n > budget {
			if !line.Placed {
				break
			}
			passed, hits = append(passed, hits[at]), slices.Delete(slices.Clone(hits), at, at+1)
			continue
		}
		lines, tokens = append(lines, line), tokens+n
	}
	hits = slices.Insert(slices.Clone(hits), len(lines), passed...)
	if k >= shownRows {
		return lines, tokens
	}
	head := mdchunk.EstimateTokens(api.SearchIndexHead)
	for _, h := range hits[len(lines):min(len(lines)+api.SearchIndexLines, shownRows, len(hits))] {
		line := Result(h, query)
		line.Brief, line.Snippet = true, ""
		n := head + mdchunk.EstimateTokens(line.Line())
		if tokens+n > budget+api.SearchIndexTokens {
			break
		}
		lines, tokens, head = append(lines, line), tokens+n, 0
	}
	return lines, tokens
}

// Search answers the route: Answer over the ranked list, with what stands
// beside it.
func (s Service) Search(ctx context.Context, req api.SearchRequest) (api.SearchResponse, error) {
	k, budget := req.K, req.MaxTokens
	if k == 0 {
		k = api.SearchDefaultK
	}
	if budget == 0 {
		budget = api.SearchDefaultTokens
	}
	if k < 1 || k > api.SearchMaxK {
		return api.SearchResponse{}, fmt.Errorf("%w: k: want 1-%d", ErrInvalid, api.SearchMaxK)
	}
	if budget < 1 || budget > api.SearchMaxTokens {
		return api.SearchResponse{}, fmt.Errorf("%w: max_tokens: want 1-%d", ErrInvalid, api.SearchMaxTokens)
	}
	scopes, err := domain.SearchScopes(req.Project)
	if err != nil {
		return api.SearchResponse{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	roots := s.Docs.Allowed()
	depth := max(k, min(k+api.SearchIndexLines, shownRows))
	block := beside(ctx, s.Aside, func(ctx context.Context) (*api.SearchNow, error) {
		if req.NoNow {
			return nil, nil
		}
		return s.nowBlock(ctx, req.Project, roots)
	})
	items := beside(ctx, s.Aside, func(ctx context.Context) ([]api.SearchResult, error) { return s.itemLines(ctx, req) })
	hits, total, degraded, err := s.rank(ctx, Query{Text: req.Text, Scopes: scopes, Shared: true, Stale: req.IncludeStale, K: depth, Place: max(1, budget/api.PlacedShare)}, roots)
	if err != nil {
		return api.SearchResponse{}, err
	}
	// The legs read shared:* by flag; the response names it so the JSON and
	// the CLI text agree. A copy keeps the exact scopes out of the response.
	res := api.SearchResponse{Degraded: degraded, Scopes: append(slices.Clone(scopes), domain.SharedScope), Results: []api.SearchResult{}}
	lines, tokens := Answer(hits, req.Text, k, budget)
	res.Results, res.Tokens = append(res.Results, lines...), tokens
	if slices.ContainsFunc(lines, func(r api.SearchResult) bool { return r.Source == domain.SourceHarvested }) {
		res.Frame = api.HarvestFrame
	}
	res.More = total - len(res.Results)
	// The results stand without either.
	if res.Now, err = block(); err != nil && s.Log != nil {
		s.Log.Warn("search without its whole now block", "error", err.Error())
	}
	if res.Items, err = items(); err != nil && s.Log != nil {
		s.Log.Warn("search without its item leg", "error", err.Error())
	}
	if len(res.Items) > 0 {
		res.ItemsFrame = api.ItemFrame
	}
	return res, nil
}

// asideWait is what a part beside the results may take, from the start of the
// search. Its reads get all of it but asideBack, so a block has the time to
// come back with the half it holds.
const (
	asideWait = 150 * time.Millisecond
	asideBack = 50 * time.Millisecond
)

// guarded turns a panic of f into its error. A goroutine of a search is out
// of the reach of the middleware's recover, and would end the brain. The value
// stays out of the error: it may hold a text.
func guarded[T any](f func() (T, error)) (v T, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %T", p)
		}
	}()
	return f()
}

// beside runs f while the legs run; the func it returns waits for the result,
// or for the end of f's time.
func beside[T any](ctx context.Context, wait time.Duration, f func(context.Context) (T, error)) func() (T, error) {
	if wait == 0 {
		wait = asideWait
	}
	type result struct {
		v   T
		err error
	}
	done := make(chan result, 1)
	ctx, cancel := context.WithTimeout(ctx, wait-asideBack)
	go func() {
		defer cancel()
		v, err := guarded(func() (T, error) { return f(ctx) })
		done <- result{v, err}
	}()
	return func() (T, error) {
		select {
		case r := <-done:
			return r.v, r.err
		case <-ctx.Done():
		}
		// Counted from the end of f's time: two timers a few milliseconds apart
		// may fire together, and what f had ready was then lost.
		select {
		case r := <-done:
			return r.v, r.err
		case <-time.After(asideBack):
			var none T
			return none, context.DeadlineExceeded
		}
	}
}

// Rank returns the K best fused hits, ready to render.
func (s Service) Rank(ctx context.Context, q Query) ([]domain.SearchHit, error) {
	hits, _, _, err := s.rank(ctx, q, s.Docs.Allowed())
	return hits, err
}

func (s Service) docHits(sections []domain.LexicalHit, scopes []string, roots domain.DocRoots) []domain.SearchHit {
	out := make([]domain.SearchHit, 0, len(sections))
	for _, h := range sections {
		var prior float64
		if s.Tune.Fuse.RootStrength > 0 { // off live
			prior = domain.RootPrior(roots.Of(h.Path).Class, h.Scope, scopes)
		}
		out = append(out, domain.SearchHit{ID: h.Anchor(), Kind: domain.KindDoc, Scope: h.Scope, Title: h.Title, Tier: domain.TierCurated,
			Status: h.Status, Doc: h.Path, ChunkID: h.ChunkID, RootPrior: prior})
	}
	return out
}

// Legs is what each leg returned for a query, best first, before fusion.
// Degraded names what the ranking went without.
type Legs struct {
	Lexical, Vector, Memory []domain.SearchHit
	Degraded                string
}

// Ranked is the legs in fusion order.
func (l Legs) Ranked() [][]domain.SearchHit {
	return [][]domain.SearchHit{l.Lexical, l.Vector, l.Memory}
}

// Pool is the union of the legs' top depth, one entry per section or
// memory, in rank order (every leg's rank 1, then every rank 2): the
// candidates a reranker would be handed, before any fusion.
func (l Legs) Pool(depth int) []domain.SearchHit {
	var out []domain.SearchHit
	seen := map[string]bool{}
	for r := range depth {
		for _, leg := range l.Ranked() {
			if r < len(leg) && !seen[leg[r].ID] {
				seen[leg[r].ID] = true
				out = append(out, leg[r])
			}
		}
	}
	return out
}

// Legs runs the legs to depth and does not fuse them: the eval's miss
// analysis ranks an answer in each leg on its own.
func (s Service) Legs(ctx context.Context, q Query, depth int) (Legs, error) {
	text, err := queryText(q)
	if err != nil {
		return Legs{}, err
	}
	return s.legs(ctx, text, q, depth, s.Docs.Allowed())
}

func queryText(q Query) (string, error) {
	text := strings.TrimSpace(q.Text)
	switch {
	case text == "" || len(text) > api.SearchMaxText || !utf8.ValidString(text) || strings.ContainsFunc(text, scanner.Control):
		return "", fmt.Errorf("%w: text: 1-%d bytes of UTF-8, no control characters", ErrInvalid, api.SearchMaxText)
	case q.K < 1 || q.K > api.SearchMaxK:
		return "", fmt.Errorf("%w: k: want 1-%d", ErrInvalid, api.SearchMaxK)
	}
	return text, nil
}

func (s Service) legs(ctx context.Context, text string, q Query, depth int, roots domain.DocRoots) (l Legs, _ error) {
	l.Degraded = api.DegradedNoVector
	lq := domain.LexicalQuery{Text: text, Scopes: q.Scopes, Shared: q.Shared, Superseded: q.Stale, Limit: depth, Roots: roots,
		BM25: s.Tune.BM25}
	if s.Tune.DropClass != "" { // off live; render still reads the full roots
		lq.Roots = maps.Clone(roots)
		maps.DeleteFunc(lq.Roots, func(_ string, r domain.DocRoot) bool { return r.Class == s.Tune.DropClass })
	}
	// The vector leg runs beside the lexical ones: its embed is a network call.
	type vecResult struct {
		hits []domain.LexicalHit
		err  error
	}
	var vec chan vecResult
	if s.Vector != nil && !s.Tune.NoVector {
		vec = make(chan vecResult, 1)
		go func() {
			hits, err := guarded(func() ([]domain.LexicalHit, error) { return s.Vector.Query(ctx, lq) })
			vec <- vecResult{hits, err}
		}()
	}
	if !s.Tune.NoLexical {
		sections, err := s.Docs.Query(ctx, lq)
		if err != nil {
			return Legs{}, err
		}
		l.Lexical = s.docHits(sections, q.Scopes, roots)
	}
	if !s.Tune.NoMemory {
		var err error
		l.Memory, err = s.Store.SearchMemory(ctx, domain.MemoryQuery{Text: text, Scopes: q.Scopes, Shared: q.Shared,
			Stale: q.Stale, Limit: depth})
		if err != nil {
			return Legs{}, err
		}
	}
	if vec != nil {
		switch r := <-vec; {
		case r.err == nil:
			l.Degraded = ""
			// The allowlist rule of the lexical leg: a root since removed stays unreadable.
			l.Vector = s.docHits(slices.DeleteFunc(r.hits, func(h domain.LexicalHit) bool { return !lq.Roots.Readable(h.Path, h.Scope) }), q.Scopes, roots)
		case s.Tune.Strict:
			return Legs{}, fmt.Errorf("vector leg: %w", r.err)
		default:
			if errors.Is(r.err, domain.ErrIndexing) {
				l.Degraded = api.DegradedIndexing
			}
			if s.Log != nil {
				s.Log.Warn("search degraded: "+l.Degraded, "error", r.err.Error())
			}
		}
	}
	return l, nil
}

// rank also returns how many results the fused list held before the cut,
// and what the ranking went without.
func (s Service) rank(ctx context.Context, q Query, roots domain.DocRoots) (_ []domain.SearchHit, _ int, degraded string, _ error) {
	text, err := queryText(q)
	if err != nil {
		return nil, 0, "", err
	}
	legs, err := s.legs(ctx, text, q, cmp.Or(s.Tune.Fuse.Depth, domain.LegDepth), roots)
	if err != nil {
		return nil, 0, "", err
	}
	degraded = legs.Degraded
	raw := domain.FuseRaw(s.Tune.Fuse, legs.Ranked(), text, s.now())
	fused := domain.Finish(s.Tune.Fuse, raw, text)
	if s.Rerank != nil {
		// The candidates are rows the legs returned, so scope, status and
		// stale filters hold; Finish puts the exact ids first again.
		switch scores, err := s.rerank(ctx, text, raw[:min(len(raw), cmp.Or(s.Tune.RerankN, RerankPool))]); {
		case err == nil:
			fused = domain.Finish(s.Tune.Fuse, domain.Reranked(raw, scores, text), text)
		case s.Tune.Strict:
			return nil, 0, "", fmt.Errorf("reranker: %w", err)
		default:
			degraded = strings.TrimPrefix(degraded+","+api.DegradedNoRerank, ",")
			if s.Log != nil {
				s.Log.Warn("search degraded: no-rerank", "error", err.Error())
			}
		}
	}
	share := cmp.Or(q.Place, api.SearchDefaultTokens/api.PlacedShare)
	fused = domain.Place(fused, func(h domain.SearchHit) bool {
		h.Placed = true
		return mdchunk.EstimateTokens(Result(h, text).Line()) <= share
	})
	total := len(fused)
	fused = fused[:min(q.K, total)]
	var ids []int64
	for _, h := range fused {
		if h.Doc != "" {
			ids = append(ids, h.ChunkID)
		}
	}
	if len(ids) == 0 {
		return fused, total, degraded, nil
	}
	snips, err := s.Store.DocSnippets(ctx, ids, snippetSource)
	if err != nil {
		return nil, 0, "", err
	}
	for i, h := range fused {
		if sn, ok := snips[h.ChunkID]; ok && h.Doc != "" {
			h.Title, h.Body, h.Source, h.Date = sn.Title, sn.Body, short(sn.GitSHA), sn.IndexedAt
			if sn.Heading != "" {
				h.Title = sn.Heading
			}
			// The lint runs again at render, for a rule newer than the index.
			h.Status = lintStatus(roots.Of(h.Doc), h.Status, h.Title+"\n"+h.Body)
			fused[i] = h
		}
	}
	if !q.Stale {
		n := len(fused)
		fused = slices.DeleteFunc(fused, func(h domain.SearchHit) bool { return h.Status == domain.DocQuarantined })
		total -= n - len(fused)
	}
	return fused, total, degraded, nil
}

// lintStatus marks an injection-lint hit. Under a root that quarantines it is
// quarantined, as the next index run would store it; under a listed root the
// mark is added, so a superseded section still says so.
func lintStatus(root domain.DocRoot, status, text string) string {
	switch {
	case !domain.InjectionLint(text):
		return status
	case root.Quarantine:
		return domain.DocQuarantined
	}
	return status + "," + domain.DocSuspicious
}

// rerank scores the candidates within the budget. A passage is what the
// index line shows: the heading path and the best piece's text.
func (s Service) rerank(ctx context.Context, query string, cands []domain.SearchHit) ([]float64, error) {
	if len(cands) == 0 {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(s.Tune.RerankWait, RerankBudget))
	defer cancel()
	var ids []int64
	for _, h := range cands {
		if h.Doc != "" {
			ids = append(ids, h.ChunkID)
		}
	}
	snips, err := s.Store.DocSnippets(ctx, ids, snippetSource)
	if err != nil {
		return nil, err
	}
	passages := make([]string, len(cands))
	for i, h := range cands {
		title, body := h.Title, firstRunes(h.Body, snippetSource) // a memory's body comes whole
		if sn, ok := snips[h.ChunkID]; ok && h.Doc != "" {
			title, body = cmp.Or(sn.Heading, sn.Title, h.Title), sn.Body
		}
		passages[i] = strings.TrimSpace(title + "\n" + body)
		if s.Tune.RerankRunes > 0 {
			passages[i] = strings.TrimSpace(firstRunes(passages[i], s.Tune.RerankRunes))
		}
	}
	type result struct {
		scores []float64
		err    error
	}
	done := make(chan result, 1)
	go func() {
		scores, err := guarded(func() ([]float64, error) { return s.Rerank.Rerank(ctx, query, passages) })
		done <- result{scores, err}
	}()
	select {
	case r := <-done:
		if r.err == nil && len(r.scores) != len(cands) {
			return nil, fmt.Errorf("%d scores for %d passages", len(r.scores), len(cands))
		}
		// A NaN sorts last without a word; the client's own check is one implementation's.
		if slices.ContainsFunc(r.scores, func(v float64) bool { return math.IsNaN(v) || math.IsInf(v, 0) }) {
			return nil, errors.New("a score that is not a finite number")
		}
		return r.scores, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func firstRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func (s Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func short(sha string) string { return sha[:min(len(sha), 7)] }

const titleMax = 80

// Result renders a hit as an index line; the snippet is cut around the
// first query word the body holds.
func Result(h domain.SearchHit, query string) api.SearchResult {
	status := h.Status
	if h.Suspect {
		status += ",stale_suspect"
	}
	return api.SearchResult{ID: h.ID, Kind: h.Kind, Title: clean(h.Title, titleMax), Snippet: Snippet(h.Body, query, api.SnippetMax),
		Scope: h.Scope, Tier: h.Tier, Source: clean(h.Source, 64), Date: h.Date.UTC().Format(time.DateOnly), Status: status, Placed: h.Placed}
}

// clean makes s one line without control characters, at most max runes.
func clean(s string, max int) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return r == ' ' || r == '\u2028' || r == '\u2029' || scanner.Control(r) || scanner.Bidi(r)
	}), " ")
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max-1]) + "…"
	}
	return s
}

// printable keeps line breaks and tabs and spaces every other control
// character and bidi control: a body goes to a terminal and to an agent's
// context.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && scanner.Control(r) || scanner.Bidi(r) {
			return ' '
		}
		return r
	}, s)
}

// Snippet is at most max characters of body on one line, starting at the
// line of the first query word of four letters or more found in it.
func Snippet(body, query string, max int) string {
	at := firstWord(body, query)
	// ToLower can change byte lengths; then the offset is not the body's.
	if at < 0 || len(strings.ToLower(body)) != len(body) {
		at = 0
	}
	start := strings.LastIndexByte(body[:at], '\n') + 1
	if at-start > max/2 {
		start = at - max/2
		for start < at && !utf8.RuneStart(body[start]) {
			start++
		}
	}
	return clean(body[start:], max)
}

// firstWord is where the first of those words stands in the lowered body, or -1.
func firstWord(body, query string) int {
	low := strings.ToLower(body)
	at := -1
	for _, w := range strings.Fields(strings.ToLower(query)) {
		w = strings.Trim(w, "\"'`()[]{}<>,;:?!.")
		if len(w) < 4 {
			continue
		}
		if i := strings.Index(low, w); i >= 0 && (at < 0 || i < at) {
			at = i
		}
	}
	return at
}

// Get reads one result whole: a memory or an item by id, or a doc section by
// anchor.
func (s Service) Get(ctx context.Context, req api.GetRequest) (api.GetResponse, error) {
	scopes, err := domain.SearchScopes(req.Project)
	if err != nil {
		return api.GetResponse{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	id := req.ID
	switch {
	case id == "" || len(id) > 1100 || !utf8.ValidString(id) || strings.ContainsFunc(id, scanner.Control):
		return api.GetResponse{}, fmt.Errorf("%w: id: a memory id, an item id or a doc anchor", ErrInvalid)
	case strings.HasPrefix(id, "mem_"):
		return s.getMemory(ctx, id, scopes)
	case ident.IsItemID(id):
		return s.getItem(ctx, id, req.Project)
	}
	path, slug, heading := strings.Cut(id, "#")
	var slugArg *string
	if heading {
		slugArg = &slug
	}
	sec, ok, err := s.Store.DocSection(ctx, path, slugArg, api.GetMaxChars)
	if err != nil {
		return api.GetResponse{}, err
	}
	roots := s.Docs.Allowed()
	if !ok || !domain.ScopeReadable(sec.Scope, scopes, true) || !roots.Readable(path, sec.Scope) {
		return api.GetResponse{}, ErrNotFound
	}
	title := sec.Title
	if sec.Heading != "" {
		title = sec.Heading
	}
	return api.GetResponse{
		SearchResult: api.SearchResult{ID: id, Kind: domain.KindDoc, Title: clean(title, titleMax), Scope: sec.Scope,
			Tier: domain.TierCurated, Source: short(sec.GitSHA), Date: sec.IndexedAt.UTC().Format(time.DateOnly), Status: lintStatus(roots.Of(path), sec.Status, title+"\n"+sec.Body)},
		Body: printable(sec.Body), Truncated: sec.Truncated,
	}, nil
}

func (s Service) getMemory(ctx context.Context, id string, scopes []string) (api.GetResponse, error) {
	m, ok, err := s.Memory.Get(ctx, id)
	if err != nil {
		return api.GetResponse{}, err
	}
	// The inbox (proposed, rejected, quarantined) is not readable here.
	readable := m.Tier != "quarantined" && (m.Status == domain.MemoryActive || m.Status == domain.MemorySuperseded || m.Status == domain.MemoryRetired)
	if !ok || !readable || !domain.ScopeReadable(m.Scope, scopes, true) {
		return api.GetResponse{}, ErrNotFound
	}
	stale, err := s.Store.MemoryStale(ctx, id)
	if err != nil {
		return api.GetResponse{}, err
	}
	source := m.SourceItem
	if source == "" {
		source = m.SourceRef
	}
	if m.Harvested() {
		source = domain.SourceHarvested
	}
	h := domain.SearchHit{ID: m.ID, Kind: m.Kind, Scope: m.Scope, Title: m.Title, Tier: m.Tier, Status: m.Status,
		Source: source, Date: m.RecordedAt, Suspect: stale}
	res := api.GetResponse{SearchResult: Result(h, ""), Body: printable(m.Body)}
	if m.Harvested() {
		res.Frame, res.Quote = api.HarvestFrame, clean(m.Evidence, domain.MemoryEvidenceMax)
	}
	if m.SupersededBy != "" {
		res.Links = append(res.Links, "superseded_by "+m.SupersededBy)
	}
	for _, l := range m.Links {
		res.Links = append(res.Links, l.Kind+" "+l.To)
	}
	// A correction read out of his words closes nothing: the old row must say
	// that something newer speaks against it.
	by, err := s.Store.MemoryContradicted(ctx, id, scopes)
	if err != nil {
		return api.GetResponse{}, err
	}
	for _, c := range by {
		who := c.Tier
		if c.Harvested {
			who = "harvested, " + who
		}
		res.Links = append(res.Links, "contradicted_by "+c.ID+" ("+who+")")
	}
	return res, nil
}
