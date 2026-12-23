package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/eval/lexical"
	"github.com/DanielSilva33/ultron/internal/eval/searchleg"
	"github.com/DanielSilva33/ultron/internal/eval/snapshot"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/service/embed"
	"github.com/DanielSilva33/ultron/internal/service/search"
)

const evalUsage = `usage: ultron eval --set fixture|private|FILE [--corpus NAME|live] [--leg NAME]... [--baseline NAME] [--embedder fake]
       ultron eval --set fixture|private|FILE [--corpus NAME|live] --sweep default|GRID.json [--embedder fake] [--reranker fake]
       ultron eval --set fixture|private|FILE [--corpus NAME|live] --misses [--embedder fake]
       ultron eval --set fixture|private|FILE --snapshot NAME   (freeze the set's corpus as ULTRON_HOME/eval/corpus/NAME)
       ultron eval --validate fixture|private|FILE [--corpus NAME|live]
       ultron eval --compare A B   (result files; bare names resolve in ULTRON_HOME/eval/results; FILE@ranker picks one)`

// legEnv is what a leg is built from. The search legs and the sweep share
// one scratch index, made on first use.
type legEnv struct {
	ctx      context.Context
	src      *eval.Source
	c        *eval.Corpus
	home     string
	out      io.Writer
	embedder string // --embedder
	emb      *searchleg.Embedder
	resolved bool
	ix       *searchleg.Index
	cache    *searchleg.Cache
	reranker string // --reranker
	scores   *searchleg.ScoreCache
}

// legs are the registered retrieval legs. A leg's close func runs after the
// run (lexical drops its scratch database).
var legs = map[string]func(*legEnv) (eval.Ranker, func(), error){
	"grep":            func(e *legEnv) (eval.Ranker, func(), error) { return eval.NewGrep(e.c), func() {}, nil },
	"lexical":         lexicalLeg(false),
	"lexical-bm25":    lexicalLeg(true),
	"search":          searchLeg(searchleg.Config{Name: "search"}, false),
	"search-bm25":     searchLeg(searchleg.Config{Name: "search-bm25", Tune: search.Tuning{BM25: true}}, false),
	"search-degraded": searchLeg(searchleg.Config{Name: "search-degraded"}, true),
	"vector":          searchLeg(searchleg.Config{Name: "vector", Vector: true, Tune: search.Tuning{NoLexical: true, NoMemory: true}}, false),
	"hybrid": func(*legEnv) (eval.Ranker, func(), error) {
		return nil, nil, errors.New("eval: the hybrid leg is retired: `search` is the fused ranking, with the vector leg when an embedder is given")
	},
}

// lexicalLeg: bm25 is the lexical-bm25 experiment, ladder step 2.
func lexicalLeg(bm25 bool) func(*legEnv) (eval.Ranker, func(), error) {
	return func(e *legEnv) (eval.Ranker, func(), error) {
		l, err := lexical.New(e.ctx, e.c)
		if err != nil {
			return nil, nil, err
		}
		l.BM25 = bm25
		if l.Skipped > 0 {
			fmt.Fprintf(e.out, "lexical: %d documents too large for the doc route, left out of the index\n", l.Skipped)
		}
		return l, l.Close, nil
	}
}

// searchLeg is a view of the search service. A config that does not ask
// for the vector leg still gets it when the run has an embedder, unless it
// is the degraded view.
func searchLeg(cfg searchleg.Config, degraded bool) func(*legEnv) (eval.Ranker, func(), error) {
	return func(e *legEnv) (eval.Ranker, func(), error) {
		if _, err := e.newEmbedder(cfg.Vector); err != nil {
			return nil, nil, err
		}
		ix, err := e.index()
		if err != nil {
			return nil, nil, err
		}
		cfg := cfg
		if !degraded && ix.HasEmbedder() {
			cfg.Vector = true
		}
		if !cfg.Vector && !degraded {
			fmt.Fprintf(e.out, "%s: no embedder, scored as degraded: no-vector\n", cfg.Name)
		}
		l, err := ix.Ranker(e.ctx, cfg)
		if err != nil {
			return nil, nil, err
		}
		return l, func() {}, nil
	}
}

// newEmbedder resolves --embedder once: fake, or the loopback server of
// the environment; neither is a run without a vector leg. need refuses
// that case before any index is built.
func (e *legEnv) newEmbedder(need bool) (*searchleg.Embedder, error) {
	if !e.resolved {
		emb, err := e.resolveEmbedder()
		if err != nil {
			return nil, err
		}
		e.emb, e.resolved = emb, true
	}
	if need && e.emb == nil {
		return nil, searchleg.ErrNoEmbedder
	}
	return e.emb, nil
}

func (e *legEnv) resolveEmbedder() (*searchleg.Embedder, error) {
	u, model := os.Getenv(searchleg.EnvURL), os.Getenv(searchleg.EnvModel)
	switch {
	case e.embedder == "fake":
		return &searchleg.Embedder{Model: searchleg.FakeModel, E: searchleg.Fake{}}, nil
	case e.embedder != "":
		return nil, fmt.Errorf("eval: --embedder %q: want fake, or unset to use %s", e.embedder, searchleg.EnvURL)
	case u == "" && model == "":
		return nil, nil
	}
	emb, cache, err := searchleg.Remote(u, model, filepath.Join(e.home, "eval", "cache"))
	if err != nil {
		return nil, err
	}
	e.cache = cache
	return emb, nil
}

// newReranker resolves --reranker: fake, or the loopback server of
// ULTRON_RERANK_URL. nil without either: only the first stage can run.
func (e *legEnv) newReranker() (*searchleg.Reranker, error) {
	u, model := os.Getenv(searchleg.EnvRerankURL), os.Getenv(searchleg.EnvRerankModel)
	dir := filepath.Join(e.home, "eval", "cache")
	var rr *searchleg.Reranker
	var err error
	switch {
	case e.reranker == "fake":
		rr, err = searchleg.NewReranker(dir, searchleg.FakeRerankModel, searchleg.FakeReranker{})
	case e.reranker != "":
		return nil, fmt.Errorf("eval: --reranker %q: want fake, or unset to use %s", e.reranker, searchleg.EnvRerankURL)
	case u == "" && model == "":
		return nil, nil
	default:
		rr, err = searchleg.RemoteReranker(u, model, dir)
	}
	if err != nil {
		return nil, err
	}
	e.scores = rr.Cache
	return rr, nil
}

func (e *legEnv) index() (*searchleg.Index, error) {
	if e.ix != nil {
		return e.ix, nil
	}
	emb, err := e.newEmbedder(false)
	if err != nil {
		return nil, err
	}
	ix, err := searchleg.NewIndex(e.ctx, e.c, emb)
	if err != nil {
		return nil, err
	}
	ix.Classes = map[string]string{}
	for _, r := range e.src.Set.Corpus {
		ix.Classes[r.Name] = r.Class
	}
	e.ix = ix
	if emb == nil {
		return ix, nil
	}
	fmt.Fprintf(e.out, "embedder: model %s\n", emb.Model)
	ix.Embedded = func(header string, st embed.Stats, took time.Duration) {
		fmt.Fprintf(e.out, "embedded: header %s: %d pieces in %.1fs, %d flagged and left out", header, st.Embedded, took.Seconds(), st.Flagged)
		if e.cache != nil {
			fmt.Fprintf(e.out, " (cache so far: %d hits, %d sent to the server)", e.cache.Hits, e.cache.Misses)
			if err := e.cache.Save(); err != nil {
				fmt.Fprintf(e.out, "\nembedded: cache not saved: %v", err)
			}
		}
		fmt.Fprintln(e.out)
	}
	if e.cache != nil {
		if err := e.warmQueries(emb); err != nil {
			return nil, err
		}
	}
	return ix, nil
}

// warmQueries embeds every query once, so each config ranks from the cache:
// the MS columns then hold no embed time, the same for every row.
func (e *legEnv) warmQueries(emb *searchleg.Embedder) error {
	var ms []float64
	for _, q := range e.src.Set.Queries {
		before, t0 := e.cache.Misses, time.Now()
		if _, err := emb.E.Embed(e.ctx, []string{searchleg.QueryText(q.Query)}); err != nil {
			return fmt.Errorf("eval: embed query %s: %w", q.ID, err)
		}
		if e.cache.Misses > before {
			ms = append(ms, float64(time.Since(t0).Microseconds())/1000)
		}
	}
	slices.Sort(ms)
	if len(ms) > 0 {
		fmt.Fprintf(e.out, "query embed: %d queries sent, p50 %.1f ms, max %.1f ms; ", len(ms), ms[len(ms)/2], ms[len(ms)-1])
	}
	fmt.Fprintf(e.out, "query vectors come from the cache: the MS columns hold no embed time\n")
	return e.cache.Save()
}

func (e *legEnv) close() {
	if e.scores != nil {
		if err := e.scores.Save(); err != nil {
			fmt.Fprintln(e.out, "eval: score cache not saved:", err)
		}
	}
	if e.cache != nil {
		if err := e.cache.Save(); err != nil {
			fmt.Fprintln(e.out, "eval: cache not saved:", err)
		}
	}
	if e.ix != nil {
		e.ix.Close()
	}
}

// evalSweep scores every config of a grid on one index: a row and a result
// file per config, no gate.
func evalSweep(e *legEnv, spec string) error {
	grid := searchleg.DefaultGrid
	if spec != "default" {
		b, err := os.ReadFile(spec)
		if err != nil {
			return fmt.Errorf("eval: --sweep: want default or a grid file: %w", err)
		}
		if grid, err = searchleg.ParseGrid(b); err != nil {
			return err
		}
	}
	cfgs, err := grid.Configs()
	if err != nil {
		return err
	}
	if _, err := e.newEmbedder(true); err != nil {
		return err
	}
	ix, err := e.index()
	if err != nil {
		return err
	}
	if ix.Reranker, err = e.newReranker(); err != nil {
		return err
	}
	if ix.Reranker != nil {
		fmt.Fprintf(e.out, "reranker: model %s\n", ix.Reranker.Model)
	}
	// Every header variant is embedded before the first row.
	rankers := make([]*searchleg.Leg, 0, len(cfgs))
	for _, cfg := range cfgs {
		l, err := ix.Ranker(e.ctx, cfg)
		if err != nil {
			return err
		}
		rankers = append(rankers, l)
	}
	fmt.Fprintf(e.out, "sweep: set %s, %d configs; the scratch index holds no memories, so mem=off and the memory weight change nothing here\n", e.src.Set.Name, len(cfgs))
	eval.SweepHeader(e.out)
	rows := make([]eval.RankerResult, 0, len(rankers))
	for _, r := range rankers {
		res, err := eval.Run(e.ctx, e.src, e.c, []eval.Entry{{Ranker: r, Role: eval.RoleSweep}})
		if err != nil {
			return err
		}
		p, err := eval.Write(resultsDir(e.home), res)
		if err != nil {
			return err
		}
		eval.SweepRow(e.out, res.Rankers[0], filepath.Base(p))
		if e.scores != nil {
			if err := e.scores.Save(); err != nil {
				return err
			}
		}
		rows = append(rows, res.Rankers[0])
	}
	// The rows above cannot separate close configs on a small set: the
	// flips say which queries a config moved.
	if i := slices.IndexFunc(rows, func(r eval.RankerResult) bool { return r.Name == searchleg.LiveName }); i >= 0 {
		fmt.Fprintf(e.out, "flips vs %s at R@5 (labeled queries gained and lost, by id):\n", searchleg.LiveName)
		for _, r := range rows {
			if r.Name != searchleg.LiveName {
				gained, lost := eval.Flips(rows[i], r)
				eval.FlipRow(e.out, r.Name, gained, lost)
			}
		}
		fmt.Fprintf(e.out, "by subset vs %s at R@5 (hits/labeled, gained and lost; lost ids with their subset):\n", searchleg.LiveName)
		for _, r := range rows {
			if r.Name != searchleg.LiveName {
				eval.SubsetRow(e.out, e.src.Set.Subsets, rows[i], r)
			}
		}
	}
	block, err := ix.NowBlocks(e.ctx, e.src.Set, e.c.Documents)
	if err != nil {
		return err
	}
	for _, r := range rows {
		eval.NowRow(e.out, r.Name, r.NowHits(), block)
	}
	if e.scores != nil {
		fmt.Fprintln(e.out, "rerank latency (the model request per query, ms; the stage's 400 ms budget also covers the passage read):")
		for _, r := range rankers {
			if lat, ok := r.RerankLatency(); ok && lat.Timed > 0 {
				fmt.Fprintf(e.out, "  %s: p50 %.0f, p95 %.0f, max %.0f over %d queries, %d requests refused as too large, %d more queries from cached scores without a time\n",
					r.Name(), lat.P50, lat.P95, lat.Max, lat.Timed, lat.Refused, lat.Untimed)
			} else if ok {
				fmt.Fprintf(e.out, "  %s: no time, %d queries from cached scores\n", r.Name(), lat.Untimed)
			}
		}
		fmt.Fprintf(e.out, "score cache: %d passages cached, %d scored in %d requests\n", e.scores.Hits, e.scores.Misses, e.scores.Calls)
	}
	fmt.Fprintln(e.out, "results:", resultsDir(e.home))
	return nil
}

// evalMisses explains every top-5 miss of the search leg, live config. It
// prints ids, ranks and codes only, so the output of a private set can
// leave the machine that holds it.
func evalMisses(e *legEnv) error {
	if _, err := e.newEmbedder(false); err != nil {
		return err
	}
	ix, err := e.index()
	if err != nil {
		return err
	}
	fmt.Fprintf(e.out, "index: %d documents too large for the doc route, left out\n", ix.Skipped)
	rep, err := ix.Misses(e.ctx, e.src.Set, searchleg.Config{Name: "search", Vector: ix.HasEmbedder()})
	if err != nil {
		return err
	}
	rep.Print(e.out)
	block, err := ix.NowBlocks(e.ctx, e.src.Set, e.c.Documents)
	if err != nil {
		return err
	}
	eval.NowRow(e.out, rep.Config, rep.NowHits(e.src.Set), block)
	return nil
}

// defaultLegs run when no --leg is given: the ones that need no server.
// lexical needs the scratch Postgres, so the gate names it explicitly.
var defaultLegs = []string{"grep"}

func evalMain(args []string) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	return evalCmd(home, args, os.Stdout)
}

func evalCmd(home string, args []string, out io.Writer) error {
	fl := flag.NewFlagSet("eval", flag.ContinueOnError)
	set := fl.String("set", "", "fixture, private (ULTRON_HOME/eval/private.json) or a set file")
	validate := fl.String("validate", "", "check a set and its corpus, then exit")
	compare := fl.Bool("compare", false, "compare two result files: --compare A B")
	baseline := fl.String("baseline", "", "a leg scored as the ungated baseline")
	embedder := fl.String("embedder", "", "fake: deterministic vectors in process; unset: the server of ULTRON_EMBED_URL, if any")
	sweep := fl.String("sweep", "", "score a config grid: default, or a grid file")
	reranker := fl.String("reranker", "", "with --sweep, fake: word overlap in process; unset: the server of ULTRON_RERANK_URL, if any")
	misses := fl.Bool("misses", false, "explain each top-5 miss of the search leg: ranks per leg and a reason code, no text")
	corpus := fl.String("corpus", snapshot.Live, "the files to score on: live (the set's roots now) or a snapshot name")
	snap := fl.String("snapshot", "", "freeze the set's live corpus under this name, then exit")
	var legNames []string
	fl.Func("leg", "a leg to score and gate (repeatable; default grep)", func(v string) error {
		legNames = append(legNames, v)
		return nil
	})
	if err := fl.Parse(args); err != nil {
		return err
	}
	switch {
	case *compare:
		if fl.NArg() != 2 || *set != "" || *validate != "" {
			return errors.New(evalUsage)
		}
		return evalCompare(home, fl.Arg(0), fl.Arg(1), out)
	case *validate != "":
		if fl.NArg() > 0 || *set != "" {
			return errors.New(evalUsage)
		}
		return evalValidate(home, *validate, *corpus, out)
	case *set == "" || fl.NArg() > 0:
		return errors.New(evalUsage)
	case *reranker != "" && *sweep == "":
		return errors.New("eval: --reranker needs --sweep: the second stage is scored as a grid axis")
	}

	if (*sweep != "" || *misses || *snap != "") && (len(legNames) > 0 || *baseline != "") || *sweep != "" && *misses {
		return errors.New(evalUsage)
	}
	if *snap != "" {
		if *sweep != "" || *misses || *corpus != snapshot.Live {
			return errors.New(evalUsage)
		}
		return evalSnapshot(home, *set, *snap, out)
	}
	if *baseline != "" && slices.Contains(legNames, *baseline) {
		return fmt.Errorf("eval: %q is both --leg and --baseline", *baseline)
	}
	src, c, err := loadSet(home, *set, *corpus)
	if err != nil {
		return err
	}
	corpusLines(home, src, c, out)
	if len(legNames) == 0 {
		for _, n := range defaultLegs {
			if n != *baseline {
				legNames = append(legNames, n)
			}
		}
	}
	ctx := context.Background()
	env := &legEnv{ctx: ctx, src: src, c: c, home: home, out: out, embedder: *embedder, reranker: *reranker}
	var entries []eval.Entry
	closers := []func(){env.close}
	defer func() {
		for _, f := range closers {
			f()
		}
	}()
	if *sweep != "" {
		return evalSweep(env, *sweep)
	}
	if *misses {
		return evalMisses(env)
	}
	add := func(n, role string) error {
		mk, ok := legs[n]
		if !ok {
			return fmt.Errorf("eval: unknown %s %q (have %s)", role, n, legList())
		}
		r, closeLeg, err := mk(env)
		if err != nil {
			return err
		}
		closers = append(closers, closeLeg)
		entries = append(entries, eval.Entry{Ranker: r, Role: role})
		return nil
	}
	for _, n := range legNames {
		if err := add(n, eval.RoleLeg); err != nil {
			return err
		}
	}
	if *baseline != "" {
		if err := add(*baseline, eval.RoleBaseline); err != nil {
			return err
		}
	}
	res, err := eval.Run(ctx, src, c, entries)
	if err != nil {
		return err
	}
	eval.Table(out, res, src.Set.Subsets)
	p, err := eval.Write(resultsDir(home), res)
	if err != nil {
		return err
	}
	fmt.Fprintln(out, "results:", p)
	if !res.Pass() {
		return errors.New("eval: gate failed")
	}
	return nil
}

// loadSet reads a set and the corpus it is scored on: its roots as they
// are now, or a snapshot of them, both behind the edge scanner. The labels
// must resolve in that corpus.
func loadSet(home, name, corpus string) (*eval.Source, *eval.Corpus, error) {
	var (
		src *eval.Source
		err error
	)
	switch name {
	case "fixture":
		src, err = eval.LoadFixture()
	case "private":
		src, err = eval.LoadFile(filepath.Join(home, "eval", "private.json"))
	default:
		src, err = eval.LoadFile(name)
	}
	if err != nil {
		return nil, nil, err
	}
	if err := src.Set.Validate(nil); err != nil {
		return nil, nil, err
	}
	var c *eval.Corpus
	if corpus == snapshot.Live {
		if c, err = src.Corpus(); err == nil {
			c, err = snapshot.LiveCorpus(c)
		}
	} else {
		c, _, err = snapshot.Load(corpusDir(home), corpus, src.Set)
	}
	if err != nil {
		return nil, nil, err
	}
	if err := src.Set.Validate(c); err != nil {
		if n := c.Ref.QuarantinedFiles; n > 0 {
			err = fmt.Errorf("%w\n(the scanner left %d files out of the corpus: a label in one of them does not resolve)", err, n)
		}
		return nil, nil, err
	}
	return src, c, nil
}

func corpusDir(home string) string { return filepath.Join(home, "eval", "corpus") }

func refLine(r *eval.CorpusRef) string {
	s := fmt.Sprintf("%s, %d files, digest %s", r.Name, r.Files, r.Digest[:min(12, len(r.Digest))])
	if r.TakenAt != nil {
		s += ", taken " + r.TakenAt.Format(time.RFC3339)
	}
	return s
}

// corpusLines says which files the run reads and, when a snapshot and the
// live roots both exist, how far the live ones moved from it: scores of
// two corpora are not one series.
func corpusLines(home string, src *eval.Source, c *eval.Corpus, out io.Writer) {
	fmt.Fprintf(out, "corpus: %s", refLine(c.Ref))
	if r := c.Ref; r.QuarantinedFiles+r.RedactedSections > 0 {
		fmt.Fprintf(out, "; the scanner left out %d files and the text of %d sections", r.QuarantinedFiles, r.RedactedSections)
	}
	fmt.Fprintln(out)
	if c.Ref.Name == snapshot.Live {
		m, ok := snapshot.Newest(corpusDir(home), src.Set.Name)
		if ok {
			fmt.Fprintf(out, "drift: snapshot %s (taken %s, %d files) against live: %s\n", m.Name, m.TakenAt.Format(time.RFC3339),
				len(m.Files), snapshot.Compare(m.Files, snapshot.Scan(c).Files))
		}
		return
	}
	m, err := snapshot.ReadManifest(corpusDir(home), c.Ref.Name)
	if err != nil {
		return
	}
	live, err := src.Corpus()
	if err != nil {
		fmt.Fprintln(out, "drift: the live roots are not readable, nothing to compare")
		return
	}
	fmt.Fprintf(out, "drift: snapshot %s (taken %s, %d files) against live: %s\n", m.Name, m.TakenAt.Format(time.RFC3339),
		len(m.Files), snapshot.Compare(m.Files, snapshot.Scan(live).Files))
}

// evalSnapshot freezes the set's live corpus. It prints counts and a
// digest, never a path of the corpus.
func evalSnapshot(home, set, name string, out io.Writer) error {
	if err := snapshot.CheckName(name); err != nil {
		return fmt.Errorf("eval: --snapshot: %w", err)
	}
	src, c, err := loadSet(home, set, snapshot.Live)
	if err != nil {
		return err
	}
	m, err := snapshot.Take(corpusDir(home), name, src, c, time.Now())
	if err != nil {
		return fmt.Errorf("eval: --snapshot: %w", err)
	}
	fmt.Fprintf(out, "snapshot %s: set %s, %d files, digest %s, taken %s; the scanner left out %d files and the text of %d sections\n",
		m.Name, m.Set, len(m.Files), m.Digest[:12], m.TakenAt.Format(time.RFC3339), m.QuarantinedFiles, m.RedactedSections)
	fmt.Fprintf(out, "score on it with: ultron eval --set %s --corpus %s ...\n", set, m.Name)
	return nil
}

func evalValidate(home, name, corpus string, out io.Writer) error {
	src, c, err := loadSet(home, name, corpus)
	if err != nil {
		return err
	}
	s := src.Set
	pairs, labeled := 0, 0
	for _, q := range s.Queries {
		if q.Pair != "" {
			pairs++
		}
		if len(q.Expect) > 0 {
			labeled++
		}
	}
	fmt.Fprintf(out, "ok: set %s, %d queries (%d labeled, %d pairs), %d subsets, %d docs, %d chunks",
		s.Name, len(s.Queries), labeled, pairs, len(s.Subsets), len(c.Docs()), len(c.Chunks))
	if n := s.MemoryLabels(); n > 0 {
		fmt.Fprintf(out, ", %d mem_ labels unchecked (no memory store yet)", n)
	}
	fmt.Fprintln(out)
	return nil
}

func evalCompare(home, a, b string, out io.Writer) error {
	ra, na, err := loadResult(home, a)
	if err != nil {
		return err
	}
	rb, nb, err := loadResult(home, b)
	if err != nil {
		return err
	}
	if ra.Set != rb.Set {
		fmt.Fprintf(out, "warning: sets differ (%s vs %s)\n", ra.Set, rb.Set)
	} else if ra.SetDigest != rb.SetDigest {
		fmt.Fprintf(out, "warning: set %s changed between the runs\n", ra.Set)
	}
	switch ca, cb := ra.Corpus, rb.Corpus; {
	case ca == nil || cb == nil:
		fmt.Fprintln(out, "warning: a result older than the corpus record: the two runs may have read different files")
	case ca.Digest != cb.Digest:
		return fmt.Errorf("eval: --compare: the runs read different corpora (A: %s; B: %s): rerun both on one snapshot (--corpus NAME)",
			refLine(ca), refLine(cb))
	}
	pa, err := ra.Pick(na)
	if err != nil {
		return fmt.Errorf("%s: %w", a, err)
	}
	pb, err := rb.Pick(nb)
	if err != nil {
		return fmt.Errorf("%s: %w", b, err)
	}
	c, err := eval.Compare(pa, pb)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "A %s R@5 %.2f vs B %s R@5 %.2f\n", pa.Name, pa.Summary.RecallAt5.Value, pb.Name, pb.Summary.RecallAt5.Value)
	for _, id := range c.AOnly {
		fmt.Fprintf(out, "  A only  %s\n", id)
	}
	for _, id := range c.BOnly {
		fmt.Fprintf(out, "  B only  %s\n", id)
	}
	fmt.Fprintf(out, "%d common queries, A-only %d, B-only %d, sign test p=%.3f: A is %s\n",
		c.Common, len(c.AOnly), len(c.BOnly), c.P, c.Verdict)
	return nil
}

// loadResult reads FILE or FILE@ranker; a name without a separator is
// looked up in the results folder.
func loadResult(home, spec string) (*eval.Result, string, error) {
	file, ranker := spec, ""
	if i := strings.LastIndex(spec, "@"); i > 0 {
		file, ranker = spec[:i], spec[i+1:]
	}
	if !strings.ContainsRune(file, filepath.Separator) {
		file = filepath.Join(resultsDir(home), file)
	}
	r, err := eval.ReadResult(file)
	return r, ranker, err
}

func resultsDir(home string) string { return filepath.Join(home, "eval", "results") }

func legList() string {
	var ns []string
	for n := range legs {
		ns = append(ns, n)
	}
	slices.Sort(ns)
	return strings.Join(ns, ", ")
}
