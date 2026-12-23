package searchleg

import (
	"context"
	"math"
	"math/rand/v2"
	"os"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/eval/lexical"
)

func names(cs []Config) []string {
	var out []string
	for _, c := range cs {
		out = append(out, c.Name)
	}
	return out
}

func TestDefaultGridMovesOneAxisAtATime(t *testing.T) {
	cs, err := DefaultGrid.Configs()
	if err != nil {
		t.Fatal(err)
	}
	want := "degraded vector-only live k=20 k=100 depth=20 depth=100 perdoc=1 perdoc=3 w=1/0.5/1 w=1/2/1 w=1/3/1 " +
		"w=1/1/0.5 w=1/1/2 hdr=title hdr=heading hdr=none mem=off bm25=on"
	if got := strings.Join(names(cs), " "); got != want {
		t.Fatalf("configs\n got %s\nwant %s", got, want)
	}
	by := map[string]Config{}
	for _, c := range cs {
		by[c.Name] = c
	}
	if c := by["degraded"]; c.Vector {
		t.Error("degraded has a vector leg")
	}
	if c := by["vector-only"]; !c.Vector || !c.Tune.NoLexical || !c.Tune.NoMemory {
		t.Errorf("vector-only %+v", c)
	}
	if c := by["live"]; !c.Vector || c.Tune.Fuse.K != domain.RRFK || c.Tune.Fuse.Depth != domain.LegDepth ||
		c.Tune.Fuse.PerDoc != domain.MaxPerDoc || c.Tune.NoMemory || c.Tune.BM25 || c.Header != domain.HeaderFull {
		t.Errorf("live %+v", c)
	}
	if c := by["k=20"]; c.Tune.Fuse.K != 20 || c.Tune.Fuse.Depth != domain.LegDepth {
		t.Errorf("k=20 %+v", c.Tune.Fuse)
	}
	if c := by["depth=100"]; c.Tune.Fuse.Depth != 100 {
		t.Errorf("depth=100 %+v", c.Tune.Fuse)
	}
	if c := by["perdoc=3"]; c.Tune.Fuse.PerDoc != 3 {
		t.Errorf("perdoc=3 %+v", c.Tune.Fuse)
	}
	if c := by["w=1/3/1"]; len(c.Tune.Fuse.Weights) != 3 || c.Tune.Fuse.Weights[1] != 3 || c.Tune.Fuse.Weights[0] != 1 {
		t.Errorf("w=1/3/1 %+v", c.Tune.Fuse)
	}
	if c := by["w=1/1/2"]; c.Tune.Fuse.Weights[2] != 2 {
		t.Errorf("w=1/1/2 %+v", c.Tune.Fuse)
	}
	if c := by["hdr=none"]; c.Header != domain.HeaderNone {
		t.Errorf("hdr=none %+v", c)
	}
	if c := by["mem=off"]; !c.Tune.NoMemory || c.Tune.BM25 {
		t.Errorf("mem=off %+v", c.Tune)
	}
	if c := by["bm25=on"]; !c.Tune.BM25 || c.Tune.NoMemory {
		t.Errorf("bm25=on %+v", c.Tune)
	}
}

func TestGridCrossIsTheProductAndBadAxesAreRefused(t *testing.T) {
	g, err := ParseGrid([]byte(`{"k":[20,60],"w_vector":[1,2],"header":["full","none"],"cross":true}`))
	if err != nil {
		t.Fatal(err)
	}
	cs, err := g.Configs()
	if err != nil {
		t.Fatal(err)
	}
	// 2 reference rows + the 8 products (live is one of them, listed first).
	if got := names(cs); len(got) != 10 || got[2] != "live" || got[len(got)-1] != "w=1/2/1,hdr=none" || got[3] != "k=20" {
		t.Fatalf("cross %v", got)
	}
	for _, bad := range []string{`{"w_vector":[0]}`, `{"w_memory":[-1]}`, `{"k":[0]}`, `{"depth":[201]}`, `{"per_doc":[0]}`,
		`{"header":["body"]}`, `{"rrf":[1]}`, `{"k":[1,2,3,4,5],"depth":[1,2,3,4,5],"per_doc":[1,2,3,4,5],"w_vector":[1,2,3,4],"cross":true}`} {
		g, err := ParseGrid([]byte(bad))
		if err == nil {
			_, err = g.Configs()
		}
		if err == nil {
			t.Errorf("%s: accepted", bad)
		}
	}
}

func cos(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

func TestFakeIsDeterministicUnitAndWordSensitive(t *testing.T) {
	texts := []string{"restore the database backup", "the backup restore of a database", "quote zsh globs", "", "restore the database backup"}
	vs, err := Fake{}.Embed(context.Background(), texts)
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range vs {
		if len(v) != domain.EmbedDim || math.Abs(cos(v, v)-1) > 1e-5 {
			t.Fatalf("text %d: dim %d, norm^2 %f", i, len(v), cos(v, v))
		}
	}
	if cos(vs[0], vs[4]) < 0.9999 {
		t.Error("the same text gave two vectors")
	}
	if near, far := cos(vs[0], vs[1]), cos(vs[0], vs[2]); near < 0.6 || far > 0.3 {
		t.Errorf("shared words %f, no shared words %f", near, far)
	}
}

type counting struct{ texts []string }

func (c *counting) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	c.texts = append(c.texts, texts...)
	return Fake{}.Embed(ctx, texts)
}

func TestCacheSendsOnlyMissesAndIsBoundToItsModel(t *testing.T) {
	dir, inner := t.TempDir(), &counting{}
	c, err := OpenCache(dir, "m-1", inner)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := c.Embed(ctx, []string{"a b", "c d"}); err != nil {
		t.Fatal(err)
	}
	vs, err := c.Embed(ctx, []string{"c d", "e f", "a b"})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(inner.texts, "|"); got != "a b|c d|e f" {
		t.Fatalf("sent %q", got)
	}
	want, _ := Fake{}.Embed(ctx, []string{"c d", "e f", "a b"})
	for i := range want {
		if cos(vs[i], want[i]) < 0.9999 {
			t.Fatalf("text %d came back as another text's vector", i)
		}
	}
	if c.Hits != 2 || c.Misses != 3 {
		t.Fatalf("hits %d misses %d", c.Hits, c.Misses)
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(c.path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("cache file %v %v", fi, err)
	}
	again := &counting{}
	c2, err := OpenCache(dir, "m-1", again)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Embed(ctx, []string{"a b", "e f"}); err != nil || len(again.texts) != 0 {
		t.Fatalf("reopened cache sent %v (%v)", again.texts, err)
	}
	// Another model's vectors under this model's file name are refused.
	if err := os.Rename(c.path, strings.Replace(c.path, "m-1", "m-2", 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenCache(dir, "m-2", again); err == nil || !strings.Contains(err.Error(), `is for model "m-1"`) {
		t.Fatalf("err %v", err)
	}
}

// shuffledEmbedder returns a random direction for every text.
type shuffledEmbedder struct{ r *rand.Rand }

func (s shuffledEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		v := make([]float32, domain.EmbedDim)
		var n float64
		for j := range v {
			v[j] = float32(s.r.NormFloat64())
			n += float64(v[j]) * float64(v[j])
		}
		for j := range v {
			v[j] = float32(float64(v[j]) / math.Sqrt(n))
		}
		out[i] = v
	}
	return out, nil
}

// The negative control of the fixture gate on the vector path: the fake's
// vectors pass the vector leg's bars alone, random ones fail them.
func TestShuffledVectorsFailTheFixtureGate(t *testing.T) {
	if os.Getenv(lexical.EnvURL) == "" {
		t.Skip(lexical.EnvURL + " not set")
	}
	src, err := eval.LoadFixture()
	if err != nil {
		t.Fatal(err)
	}
	c, err := src.Corpus()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	run := func(e *Embedder, cfg Config) eval.RankerResult {
		t.Helper()
		ix, err := NewIndex(ctx, c, e)
		if err != nil {
			t.Fatal(err)
		}
		defer ix.Close()
		r, err := ix.Ranker(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		res, err := eval.Run(ctx, src, c, []eval.Entry{{Ranker: r, Role: eval.RoleLeg}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Rankers[0]
	}
	// The vector leg alone, under the name of the gated leg.
	alone := Config{Name: "search", Vector: true}
	alone.Tune.NoLexical, alone.Tune.NoMemory = true, true
	shuffled := run(&Embedder{Model: "shuffled-1", E: shuffledEmbedder{rand.New(rand.NewPCG(7, 1))}}, alone)
	if shuffled.Gate == nil || shuffled.Gate.Pass || shuffled.Summary.RecallAt5.Value > 0.4 {
		t.Fatalf("shuffled vectors: gate %+v, R@5 %.2f", shuffled.Gate, shuffled.Summary.RecallAt5.Value)
	}
	fused := run(&Embedder{Model: FakeModel, E: Fake{}}, Config{Name: "search", Vector: true})
	if fused.Gate == nil || !fused.Gate.Pass {
		t.Fatalf("fake vectors fused: gate %+v", fused.Gate)
	}
}

type flaky struct{ down bool }

func (f *flaky) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if f.down {
		return nil, context.DeadlineExceeded
	}
	return Fake{}.Embed(ctx, texts)
}

// An embedder that dies mid-run must stop the run: the brain would answer
// degraded, and that answer scored as the fused ranking would be a lie.
func TestAFailedVectorLegIsAnErrorNotADegradedRow(t *testing.T) {
	if os.Getenv(lexical.EnvURL) == "" {
		t.Skip(lexical.EnvURL + " not set")
	}
	src, err := eval.LoadFixture()
	if err != nil {
		t.Fatal(err)
	}
	c, err := src.Corpus()
	if err != nil {
		t.Fatal(err)
	}
	ctx, f := context.Background(), &flaky{}
	ix, err := NewIndex(ctx, c, &Embedder{Model: "flaky-1", E: f})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	r, err := ix.Ranker(ctx, Config{Name: "search", Vector: true})
	if err != nil {
		t.Fatal(err)
	}
	req := src.Set.Queries[0].Request()
	if hits, err := r.Rank(ctx, req, 5); err != nil || len(hits) == 0 {
		t.Fatalf("up: %d hits, %v", len(hits), err)
	}
	f.down = true
	if _, err := r.Rank(ctx, req, 5); err == nil || !strings.Contains(err.Error(), "vector leg") {
		t.Fatalf("down: err %v", err)
	}
	if _, err := ix.Ranker(ctx, Config{Name: "x", Vector: true, Header: domain.HeaderNone}); err == nil || !strings.Contains(err.Error(), "embed header none") {
		t.Fatalf("a header variant embedded while down: err %v", err)
	}
}

// The recall levers that won are live: the live row has the id lift and
// the doc prior at half strength, and a grid file moves each back. Crossed,
// the two give the config before ULT-21b2 next to live, on one build.
func TestGridLeverAxes(t *testing.T) {
	g, err := ParseGrid([]byte(`{"id_heading":[true,false],"doc_prior":[0.5,1],"prior":[1,0.5,0],"root_prior":[0,1]}`))
	if err != nil {
		t.Fatal(err)
	}
	cs, err := g.Configs()
	if err != nil {
		t.Fatal(err)
	}
	want := "degraded vector-only live idhead=off docprior=1 prior=0.5 prior=0 rootprior=1"
	if got := strings.Join(names(cs), " "); got != want {
		t.Fatalf("configs\n got %s\nwant %s", got, want)
	}
	by := map[string]Config{}
	for _, c := range cs {
		by[c.Name] = c
	}
	if f := by["live"].Tune.Fuse; f.NoIDHeading || f.DocPriorStrength != domain.DocPriorStrength || f.NoPriors || f.PriorStrength != 1 || f.RootStrength != 0 {
		t.Errorf("live is not the live fusion: %+v", f)
	}
	if f := by["idhead=off"].Tune.Fuse; !f.NoIDHeading || f.DocPriorStrength != domain.DocPriorStrength {
		t.Errorf("idhead=off %+v", f)
	}
	if f := by["docprior=1"].Tune.Fuse; f.DocPriorStrength != 1 || f.NoIDHeading {
		t.Errorf("docprior=1 %+v", f)
	}
	if f := by["prior=0.5"].Tune.Fuse; f.PriorStrength != 0.5 || f.NoPriors || f.NoIDHeading {
		t.Errorf("prior=0.5 %+v", f)
	}
	if f := by["rootprior=1"].Tune.Fuse; f.RootStrength != 1 || f.PriorStrength != 1 {
		t.Errorf("rootprior=1 %+v", f)
	}
	if f := by["prior=0"].Tune.Fuse; !f.NoPriors {
		t.Errorf("prior=0 %+v", f)
	}
	// With the priors off a class prior changes nothing: one row, not two.
	if g, err = ParseGrid([]byte(`{"prior":[1,0],"root_prior":[0,1],"cross":true}`)); err != nil {
		t.Fatal(err)
	}
	if cs, err = g.Configs(); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(names(cs), " "), "degraded vector-only live rootprior=1 prior=0"; got != want {
		t.Fatalf("no priors, class prior\n got %s\nwant %s", got, want)
	}
	g, err = ParseGrid([]byte(`{"id_heading":[true,false],"doc_prior":[0.5,1],"cross":true}`))
	if err != nil {
		t.Fatal(err)
	}
	if cs, err = g.Configs(); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(names(cs), " "), "degraded vector-only live docprior=1 idhead=off idhead=off,docprior=1"; got != want {
		t.Fatalf("crossed\n got %s\nwant %s", got, want)
	}
	if f := cs[len(cs)-1].Tune.Fuse; !f.NoIDHeading || f.DocPriorStrength != 1 {
		t.Errorf("the config before the levers: %+v", f)
	}
	for _, bad := range []string{`{"prior":[2]}`, `{"doc_prior":[0]}`, `{"doc_prior":[1.5]}`, `{"root_prior":[-1]}`, `{"hub":[1]}`, `{"leg_floor":[1]}`} {
		if g, err := ParseGrid([]byte(bad)); err == nil {
			if _, err = g.Configs(); err == nil {
				t.Errorf("%s: accepted", bad)
			}
		}
	}
}
