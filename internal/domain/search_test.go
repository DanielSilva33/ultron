package domain

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

var searchNow = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

func ids(hs []SearchHit) []string {
	var out []string
	for _, h := range hs {
		out = append(out, h.ID)
	}
	return out
}

func doc(anchor, file string) SearchHit {
	return SearchHit{ID: anchor, Kind: KindDoc, Doc: file, Tier: TierCurated, Status: DocActive}
}

func mem(id, tier string) SearchHit {
	return SearchHit{ID: id, Kind: KindLesson, Tier: tier, Status: MemoryActive, Date: searchNow}
}

// Reciprocal rank: legs interleave by rank, a hit in two legs sums both,
// and a tie puts the memory first.
func TestFuseIsReciprocalRank(t *testing.T) {
	docs := []SearchHit{doc("a/x.md#one", "a/x.md"), doc("a/y.md#two", "a/y.md"), doc("a/z.md#both", "a/z.md")}
	mems := []SearchHit{mem("mem_1", "curated"), doc("a/z.md#both", "a/z.md")}
	got := Fuse([][]SearchHit{docs, mems}, "plain words", searchNow)
	want := []string{"a/z.md#both", "mem_1", "a/x.md#one", "a/y.md#two"}
	if !slices.Equal(ids(got), want) {
		t.Fatalf("order %v, want %v", ids(got), want)
	}
	if s, w := got[0].Score, 1.0/63+1.0/62; s < w-1e-12 || s > w+1e-12 {
		t.Errorf("two-leg score %v, want %v", s, w)
	}
	if s, w := got[2].Score, 1.0/61; s != w {
		t.Errorf("rank-1 score %v, want 1/(60+1)", s)
	}
}

// Only the top LegDepth of a leg count.
func TestFuseReadsFiftyPerLeg(t *testing.T) {
	var leg []SearchHit
	for i := range LegDepth + 5 {
		leg = append(leg, mem("mem_"+string(rune('A'+i/26))+string(rune('A'+i%26)), "curated"))
	}
	if got := Fuse([][]SearchHit{leg}, "q", searchNow); len(got) != LegDepth {
		t.Fatalf("fused %d, want %d", len(got), LegDepth)
	}
}

func TestFusePriors(t *testing.T) {
	// first is rank 1 with the prior under test; second is rank 2 without.
	order := func(first, second SearchHit, query string) []string {
		return ids(Fuse([][]SearchHit{{first, second}}, query, searchNow))
	}
	plain := mem("mem_plain", "curated")
	record := mem("mem_record", TierRecord)
	if got := order(record, plain, "q"); got[0] != "mem_plain" {
		t.Errorf("record tier 0.85 at rank 1 must fall under a curated rank 2: %v", got)
	}
	op := mem("mem_op", "operator")
	if got := order(op, plain, "q"); got[0] != "mem_op" {
		t.Errorf("operator and curated tiers are both 1.0: %v", got)
	}
	suspect := mem("mem_suspect", "curated")
	suspect.Suspect = true
	if got := order(suspect, plain, "q"); got[0] != "mem_plain" {
		t.Errorf("stale_suspect halves: %v", got)
	}
	proposed := doc("a/p.md#x", "a/p.md")
	proposed.Status = DocProposed
	if got := order(proposed, doc("a/q.md#x", "a/q.md"), "q"); got[0] != "a/q.md#x" {
		t.Errorf("a proposed doc ranks as a suspect: %v", got)
	}
	pinned := mem("mem_pinned", "curated")
	pinned.Pinned = true
	if got := order(plain, pinned, "q"); got[0] != "mem_pinned" {
		t.Errorf("pinned lifts rank 2 over rank 1: %v", got)
	}
	old := mem("mem_old", "curated")
	old.Kind, old.Date = KindEpisode, searchNow.Add(-EpisodeHalfLife)
	got := Fuse([][]SearchHit{{old, plain}}, "q", searchNow)
	if got[0].ID != "mem_plain" || got[1].Score != 0.5/61 {
		t.Errorf("an episode one half-life old scores half: %v %v", ids(got), got[1].Score)
	}
	lesson := mem("mem_lesson", "curated")
	lesson.Date = searchNow.Add(-10 * EpisodeHalfLife)
	if got := order(lesson, plain, "q"); got[0] != "mem_lesson" {
		t.Errorf("only an episode decays: %v", got)
	}
}

// A query that names a memory id or a file lifts it; a plain word that
// happens to be a file's name does not.
func TestFuseExactNames(t *testing.T) {
	plan, other := doc("docs/16-plan-v3.md#status", "docs/16-plan-v3.md"), doc("docs/other.md#x", "docs/other.md")
	for _, q := range []string{"status in 16-plan-v3.md?", "what does 16-plan-v3 say", "see `docs/16-plan-v3.md`", "docs/16-plan-v3.md#status"} {
		if got := ids(Fuse([][]SearchHit{{other, plan}}, q, searchNow)); got[0] != plan.ID {
			t.Errorf("%q: %v", q, got)
		}
	}
	if got := ids(Fuse([][]SearchHit{{other, plan}}, "the other plan", searchNow)); got[0] != other.ID {
		t.Errorf("a plain word boosted a file: %v", got)
	}
	a, b := mem("mem_01JFA0000000000000000000AA", "curated"), mem("mem_01JFA0000000000000000000BB", "curated")
	if got := ids(Fuse([][]SearchHit{{a, b}}, "open mem_01JFA0000000000000000000BB", searchNow)); got[0] != b.ID {
		t.Errorf("a named memory id: %v", got)
	}
}

func TestFuseKeepsTwoSectionsPerFile(t *testing.T) {
	leg := []SearchHit{doc("a/x.md#1", "a/x.md"), doc("a/x.md#2", "a/x.md"), doc("a/x.md#3", "a/x.md"),
		doc("a/y.md#1", "a/y.md"), doc("a/x.md#4", "a/x.md"), mem("mem_1", "curated"), mem("mem_2", "curated"), mem("mem_3", "curated")}
	got := ids(Fuse([][]SearchHit{leg}, "q", searchNow))
	want := []string{"a/x.md#1", "a/x.md#2", "a/y.md#1", "mem_1", "mem_2", "mem_3"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSearchScopes(t *testing.T) {
	for project, want := range map[string][]string{
		"demo-app": {"project:demo-app", "global"}, "": {"global"}, OtherProject: {"global"},
	} {
		got, err := SearchScopes(project)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %v %v, want %v", project, got, err, want)
		}
	}
	for _, bad := range []string{"Demo", "a b", "project:demo-app", "shared:demo", "*", "demo-app,demo-billing", "a/b", "%"} {
		if got, err := SearchScopes(bad); err == nil {
			t.Errorf("%q accepted: %v", bad, got)
		}
	}
	exact, _ := SearchScopes("demo-app")
	for scope, want := range map[string]bool{"project:demo-app": true, "global": true, "shared:demo": true,
		"project:demo-billing": false, "project:demo-app-2": false, "": false} {
		if ScopeReadable(scope, exact, true) != want {
			t.Errorf("readable(%q) != %v", scope, want)
		}
	}
	if ScopeReadable("shared:demo", exact, false) {
		t.Error("shared read without the flag")
	}
}

func TestQueryLang(t *testing.T) {
	for q, want := range map[string]string{
		"where do sessions live": "en", "onde ficam as sessões": "pt", "qual o plano de backup": "pt",
		"DEMO-123": "en", "": "en", "what is the rollback for the cache": "en", "como reverter o deploy": "pt",
	} {
		if got := QueryLang(q); got != want {
			t.Errorf("%q: %s, want %s", q, got, want)
		}
	}
}

func TestItemIDs(t *testing.T) {
	for text, want := range map[string][]string{
		"what did DEMO-130 decide?":                {"DEMO-130"},
		"compare (ULT-22b2) with DEMO-13, DEMO-13": {"ULT-22b2", "DEMO-13"},
		"TE-02: gate keys":                         {"TE-02"},
		"ULT-UI-04":                                {"ULT-UI-04"},
		"ULT-H3b":                                  {"ULT-H3b"},
		"ULT-T2":                                   {"ULT-T2"},
		"ULT-21b-eval":                             {"ULT-21b-eval"},
		"ULT-22b2c":                                {"ULT-22b2c"},
		"TE-01f":                                   {"TE-01f"},
		"DEMO-050a/b":                              {"DEMO-050a", "DEMO-050b"},
		"DEMO-130/DEMO-131 share a limiter":        {"DEMO-130", "DEMO-131"},
		"## ULT-UI-02 + ULT-UI-04: DONE":           {"ULT-UI-02", "ULT-UI-04"},
		"## ULT-H3 seed":                           {"ULT-H3"},
		"see docs/DEMO-130.md":                     {"DEMO-130"},
		// Not ids: the same shapes in lower case, a number first, a date.
		"phase-2":                      nil,
		"utf-8":                        nil,
		"sha-256":                      nil,
		"gpt-5":                        nil,
		"5-hour":                       nil,
		"2026-12-19":                   nil,
		"the utf-8-sig reader and a-1": nil,
		"demo-130 in lower case":       nil,
		"DEMO-130a/B and a/b":          {"DEMO-130a"},
		"plain words":                  nil,
	} {
		if got := ItemIDs(text); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

func titled(anchor, file, title string) SearchHit {
	h := doc(anchor, file)
	h.Title = title
	return h
}

func liftOrder(leg []SearchHit, query string) []string {
	return ids(FuseWith(FuseConfig{NoPriors: true, PerDoc: -1}, [][]SearchHit{leg}, query, searchNow))
}

// An item id in the query puts its section first: a token match, so DEMO-13
// never lifts DEMO-130, a heading that starts with the id beats one that only
// mentions it, and every id of the query gets its own section. A section
// is named by its own heading, the last of the path, not by its parent's.
func TestFuseIDHeadingLiftsTheSectionNamedByTheQuery(t *testing.T) {
	leg := []SearchHit{
		titled("a/log.md#session-log", "a/log.md", "Session log"),
		titled("a/plan.md#demo-130-rate-limits", "a/plan.md", "Plan > DEMO-130: rate limits"),
		titled("a/plan.md#accept", "a/plan.md", "Plan > DEMO-13: banner > Accept"),
		titled("a/notes.md#notes-on-demo-13", "a/notes.md", "Notes on DEMO-13"),
		titled("a/plan.md#demo-13-banner", "a/plan.md", "Plan > DEMO-13: banner"),
		titled("b/core.md#ult-22b2-journal", "b/core.md", "ULT-22b2 journal"),
		doc("a/demo-13.md", "a/demo-13.md"),
	}
	query := "what did ULT-22b2 change after DEMO-13?"
	off := FuseWith(FuseConfig{NoPriors: true, PerDoc: -1, NoIDHeading: true}, [][]SearchHit{leg}, query, searchNow)
	if !slices.Equal(ids(off), ids(leg)) {
		t.Fatalf("off: %v, want the leg's order", ids(off))
	}
	want := []string{"b/core.md#ult-22b2-journal", "a/plan.md#demo-13-banner", "a/log.md#session-log",
		"a/plan.md#demo-130-rate-limits", "a/plan.md#accept", "a/notes.md#notes-on-demo-13", "a/demo-13.md"}
	if got := liftOrder(leg, query); !slices.Equal(got, want) {
		t.Fatalf("on:\n got %v\nwant %v", got, want)
	}
	// No heading starts with the id: the best section that holds it.
	if got := liftOrder(leg[:4], "DEMO-13"); got[0] != "a/notes.md#notes-on-demo-13" {
		t.Fatalf("mention only: first %s", got[0])
	}
	// A memory is named by its title.
	m := mem("mem_1", "curated")
	m.Title = "DEMO-13: banner copy"
	got := FuseWith(FuseConfig{NoPriors: true}, [][]SearchHit{leg[:2], {m}}, "DEMO-13", searchNow)
	if got[0].ID != "mem_1" {
		t.Fatalf("memory title: first %s", got[0].ID)
	}
	// The lift is live: the zero config has it, priors and the cap included.
	if got := Fuse([][]SearchHit{leg}, "DEMO-13 banner", searchNow); got[0].ID != "a/plan.md#demo-13-banner" {
		t.Fatalf("live: first %s, want the DEMO-13 section", got[0].ID)
	}
	// A query without an id is untouched.
	if got := liftOrder(leg, "session notes"); !slices.Equal(got, ids(leg)) {
		t.Fatalf("no id: %v", got)
	}
}

// The heading text names the section, never its slug: a slug folds case,
// drops the slash between two ids and ends in a de-duplication counter.
func TestFuseIDHeadingReadsTheHeadingTextNotTheSlug(t *testing.T) {
	first := titled("a/log.md#session-log", "a/log.md", "Session log")
	for name, c := range map[string]struct {
		query string
		hit   SearchHit
		lift  bool
	}{
		"slug counter":        {"TE-2 budget", titled("a/te.md#te-2", "a/te.md", "TE"), false},
		"two ids, one slug":   {"DEMO-131", titled("a/plan.md#demo-130demo-131-limiter", "a/plan.md", "DEMO-130/DEMO-131: limiter"), true},
		"letter shorthand":    {"DEMO-050b", titled("a/plan.md#demo-050ab-copy", "a/plan.md", "Plan > DEMO-050a/b: copy"), true},
		"second of two":       {"ULT-UI-04", titled("a/ui.md#ult-ui-02--ult-ui-04-done", "a/ui.md", "ULT-UI-02 + ULT-UI-04: DONE"), true},
		"letter before digit": {"ULT-H3", titled("a/h.md#ult-h3-seed", "a/h.md", "ULT-H3 seed"), true},
		"suffix word":         {"ULT-21b-eval", titled("a/e.md#ult-21b-eval-gate", "a/e.md", "ULT-21b-eval: gate"), true},
		"not its sibling":     {"ULT-21b", titled("a/e.md#ult-21b-eval-gate", "a/e.md", "ULT-21b-eval: gate"), false},
		"lower-case word":     {"utf-8 reader", titled("a/u.md#utf-8-reader", "a/u.md", "utf-8 reader"), false},
	} {
		got := liftOrder([]SearchHit{first, c.hit}, c.query)
		if lifted := got[0] == c.hit.ID; lifted != c.lift {
			t.Errorf("%s: %q over %q: lifted %v, want %v", name, c.query, c.hit.Title, lifted, c.lift)
		}
	}
	// The heading that starts with the id beats the one that lists it second.
	leg := []SearchHit{first, titled("a/ui.md#done", "a/ui.md", "ULT-UI-02 + ULT-UI-04: DONE"), titled("a/ui.md#face", "a/ui.md", "ULT-UI-04: face")}
	if got := liftOrder(leg, "ULT-UI-04"); got[0] != "a/ui.md#face" {
		t.Errorf("lead: first %s, want the heading that starts with the id", got[0])
	}
}

func named(names ...string) []SearchHit {
	var out []SearchHit
	for _, n := range names {
		out = append(out, doc(n, n))
	}
	return out
}

// At k 60 a prior of 0.5 moves a leg's rank 1 to the weight of rank 62:
// last of 40. Half strength is rank 26.3, a tie-break (0.1) rank 5.4. The
// leg is longer than the full fall, or the three could not be told apart.
// Live, a proposed doc section has the prior at half strength; the sweep's
// exponent then scales every live prior.
func TestFusePriorStrengthBoundsHowFarAPriorMoves(t *testing.T) {
	proposed := doc("p.md#draft", "p.md")
	proposed.Status = DocProposed
	leg := []SearchHit{proposed}
	for i := 2; i <= 40; i++ {
		leg = append(leg, named(fmt.Sprintf("d%02d", i))...)
	}
	at := func(cfg FuseConfig) int {
		cfg.PerDoc = -1
		return slices.Index(ids(FuseWith(cfg, [][]SearchHit{leg}, "plain words", searchNow)), "p.md#draft")
	}
	for name, c := range map[string]struct {
		cfg  FuseConfig
		want int
	}{
		"off":             {FuseConfig{NoPriors: true}, 0},
		"live":            {FuseConfig{}, 25},
		"live, explicit":  {FuseConfig{DocPriorStrength: DocPriorStrength, PriorStrength: 1}, 25},
		"full":            {FuseConfig{DocPriorStrength: 1}, 39},
		"full, half":      {FuseConfig{DocPriorStrength: 1, PriorStrength: 0.5}, 25},
		"full, tie-break": {FuseConfig{DocPriorStrength: 1, PriorStrength: 0.1}, 4},
		"live, half":      {FuseConfig{PriorStrength: 0.5}, 11},
	} {
		if got := at(c.cfg); got != c.want {
			t.Errorf("%s: the proposed section is at index %d, want %d", name, got, c.want)
		}
	}
	// The doc strength is not a memory's: a suspect memory keeps the full prior.
	suspect := mem("mem_01", "curated")
	suspect.Suspect = true
	mems := []SearchHit{suspect}
	for i := 2; i <= 40; i++ {
		mems = append(mems, mem(fmt.Sprintf("mem_%02d", i), "curated"))
	}
	for _, cfg := range []FuseConfig{{}, {DocPriorStrength: 0.1}} {
		if got := slices.Index(ids(FuseWith(cfg, [][]SearchHit{mems}, "plain words", searchNow)), "mem_01"); got != 39 {
			t.Errorf("%+v: the suspect memory is at index %d, want 39", cfg, got)
		}
	}
	// The same exponent scales a boost: a pin still wins a near tie.
	pinned := mem("mem_2", "curated")
	pinned.Pinned = true
	got := FuseWith(FuseConfig{PriorStrength: 0.1}, [][]SearchHit{{mem("mem_1", "curated"), pinned, mem("mem_3", "curated")}}, "q", searchNow)
	if got[0].ID != "mem_2" {
		t.Errorf("a pin at strength 0.1 does not win rank 2 against rank 1: %v", ids(got))
	}
}

// The live value of every prior, read through the zero config: one hit in
// one leg scores prior / (k + 1). Only the proposed doc section is at half
// strength; suspect, pinned, named and record are a memory's and are whole.
func TestLivePriors(t *testing.T) {
	with := func(h SearchHit, set func(*SearchHit)) SearchHit {
		set(&h)
		return h
	}
	for name, c := range map[string]struct {
		hit   SearchHit
		query string
		want  float64
	}{
		"plain memory":    {mem("mem_1", "curated"), "q", 1},
		"plain doc":       {doc("a.md#s", "a.md"), "q", 1},
		"record tier":     {mem("mem_1", TierRecord), "q", 0.85},
		"pinned":          {with(mem("mem_1", "curated"), func(h *SearchHit) { h.Pinned = true }), "q", 1.2},
		"suspect memory":  {with(mem("mem_1", "curated"), func(h *SearchHit) { h.Suspect = true }), "q", 0.5},
		"proposed memory": {with(mem("mem_1", "curated"), func(h *SearchHit) { h.Status = DocProposed }), "q", 0.5},
		"named memory":    {mem("mem_1", "curated"), "what is mem_1", 1.5},
		"named file":      {doc("plan-v3.md#s", "plan-v3.md"), "open plan-v3.md", 1.5},
		"proposed doc":    {with(doc("a.md#s", "a.md"), func(h *SearchHit) { h.Status = DocProposed }), "q", math.Sqrt(0.5)},
		"named proposed doc": {with(doc("plan-v3.md#s", "plan-v3.md"), func(h *SearchHit) { h.Status = DocProposed }), "open plan-v3.md",
			1.5 * math.Sqrt(0.5)},
		"episode, 30 days": {with(mem("mem_1", "curated"), func(h *SearchHit) {
			h.Kind, h.Date = KindEpisode, searchNow.Add(-EpisodeHalfLife)
		}), "q", 0.5},
	} {
		got := Fuse([][]SearchHit{{c.hit}}, c.query, searchNow)[0].Score * (RRFK + 1)
		if math.Abs(got-c.want) > 1e-12 {
			t.Errorf("%s: live prior %.6f, want %.6f", name, got, c.want)
		}
	}
}

// ULTRON-47: one memory that answers stands second; the rest keep their order.
func TestPlaceGivesTheBestMemoryTheSecondLine(t *testing.T) {
	doc := func(id string) SearchHit { return SearchHit{ID: id, Doc: id, Status: DocActive} }
	mem := func(id string, held, asked int, more ...func(*SearchHit)) SearchHit {
		h := SearchHit{ID: id, Status: MemoryActive, Tier: TierCurated, Held: held, InTitle: min(held, 1), Asked: asked}
		for _, f := range more {
			f(&h)
		}
		return h
	}
	titled := func(h *SearchHit) { h.Titled = true }
	bodyOnly := func(h *SearchHit) { h.InTitle = 0 }
	record := func(h *SearchHit) { h.Tier = TierRecord }
	pinned := func(h *SearchHit) { h.Tier, h.Pinned = TierRecord, true }
	harvested := func(h *SearchHit) { h.Tier, h.Source = TierRecord, SourceHarvested }
	suspect := func(h *SearchHit) { h.Suspect = true }
	lifted := func(id string) SearchHit { h := doc(id); h.Lifted = true; return h }
	closed := func(h *SearchHit) { h.Status = MemorySuperseded }
	long := func(h *SearchHit) { h.Title = "long" }
	for name, tc := range map[string]struct {
		in   []SearchHit
		want string
	}{
		"half of the words":         {[]SearchHit{doc("a"), doc("b"), doc("c"), mem("m", 2, 4)}, "a m* b c"},
		"half, none in the title":   {[]SearchHit{doc("a"), doc("b"), mem("m", 3, 4, bodyOnly)}, "a b m"},
		"under half":                {[]SearchHit{doc("a"), doc("b"), mem("m", 2, 5)}, "a b m"},
		"one word is no answer":     {[]SearchHit{doc("a"), doc("b"), mem("m", 1, 1, titled)}, "a b m"},
		"its whole title":           {[]SearchHit{doc("a"), doc("b"), mem("m", 2, 9, titled)}, "a m* b"},
		"a title that says nothing": {[]SearchHit{doc("a"), doc("b"), mem("m", 0, 2, titled)}, "a b m"},
		"only one goes":             {[]SearchHit{doc("a"), doc("b"), mem("m", 2, 3), mem("n", 2, 3)}, "a m* b n"},
		"more words first":          {[]SearchHit{doc("a"), doc("b"), mem("m", 2, 3), mem("n", 3, 3)}, "a n* b m"},
		"the title before words":    {[]SearchHit{doc("a"), doc("b"), mem("m", 3, 4), mem("n", 2, 4, titled)}, "a n* b m"},
		"the title before the tier": {[]SearchHit{doc("a"), doc("b"), mem("m", 2, 4), mem("n", 2, 4, titled, record)}, "a n* b m"},
		"the tier before the words": {[]SearchHit{doc("a"), doc("b"), mem("m", 3, 3, record), mem("n", 2, 3)}, "a n* b m"},
		"a pin before the words":    {[]SearchHit{doc("a"), doc("b"), mem("m", 3, 3, record), mem("n", 2, 3, pinned)}, "a n* b m"},
		"a harvest goes last":       {[]SearchHit{doc("a"), doc("b"), mem("m", 3, 3, harvested), mem("n", 2, 3, record)}, "a n* b m"},
		"the rank at last":          {[]SearchHit{doc("a"), doc("b"), mem("m", 2, 3, record), mem("n", 2, 3, record)}, "a m* b n"},
		"doubt never goes":          {[]SearchHit{doc("a"), doc("b"), mem("m", 3, 3, titled, suspect), mem("n", 2, 3)}, "a n* b m"},
		"closed goes last":          {[]SearchHit{doc("a"), doc("b"), mem("m", 3, 3, closed), mem("n", 2, 3)}, "a n* b m"},
		"doubt alone does not go":   {[]SearchHit{doc("a"), doc("b"), mem("m", 3, 3, titled, suspect)}, "a b m"},
		"closed alone goes":         {[]SearchHit{doc("a"), doc("b"), mem("m", 3, 3, closed)}, "a m* b"},
		"behind two named sections": {[]SearchHit{lifted("a"), lifted("b"), doc("c"), mem("m", 3, 3)}, "a b m* c"},
		"next to the named ones":    {[]SearchHit{lifted("a"), lifted("b"), mem("m", 3, 3), doc("c")}, "a b m c"},
		"already second":            {[]SearchHit{doc("a"), mem("m", 2, 2), doc("b")}, "a m b"},
		"already first":             {[]SearchHit{mem("m", 2, 2), doc("a"), mem("n", 2, 2)}, "m a n"},
		"too long to show":          {[]SearchHit{doc("a"), doc("b"), mem("m", 3, 3, long), mem("n", 2, 3)}, "a n* b m"},
		"none":                      {nil, ""},
	} {
		before := slices.Clone(tc.in)
		var got []string
		for _, h := range Place(tc.in, func(h SearchHit) bool { return h.Title != "long" }) {
			if h.Placed {
				h.ID += "*"
			}
			got = append(got, h.ID)
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
		if !slices.Equal(tc.in, before) {
			t.Errorf("%s: the list given was changed", name)
		}
	}
}

// A question that names two items gets both sections before the memory.
func TestPlaceComesAfterEverySectionAnIDLifted(t *testing.T) {
	doc := func(id, title string) SearchHit { return SearchHit{ID: id, Doc: id, Title: title, Status: DocActive} }
	ranked := Finish(FuseConfig{}, []SearchHit{doc("x", "Other"), doc("a", "DEMO-7 Mail"), doc("b", "DEMO-9 Export"),
		{ID: "m", Title: "Mail export", Status: MemoryActive, Asked: 2, Held: 2, InTitle: 2, Titled: true}}, "DEMO-7 and DEMO-9: mail export")
	var got []string
	for _, h := range Place(ranked, func(SearchHit) bool { return true }) {
		got = append(got, h.ID)
	}
	if want := []string{"a", "b", "m", "x"}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}
