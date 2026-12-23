package domain

import (
	"cmp"
	"errors"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Fusion: reciprocal rank over each leg's top LegDepth, then
// multiplicative priors, then at most MaxPerDoc sections of one file.
// Fixed by design: RRFK, the record tier and the suspect prior; PriorExact and
// PriorPinned are this code's choice (a named id or file beats rank 1 from
// rank 31; a pin beats it from rank 13). DocPriorStrength is the exponent
// on PriorSuspect for a proposed doc section: 0.5^0.5 = 0.71 costs a leg's
// rank 1 25 places where the full prior cost 61, burying a clear winner
// (measured on the private set). Memory priors are not scaled.
const (
	RRFK             = 60
	LegDepth         = 50
	MaxPerDoc        = 2
	PriorRecord      = 0.85
	PriorExact       = 1.5
	PriorPinned      = 1.2
	PriorSuspect     = 0.5
	DocPriorStrength = 0.5
	EpisodeHalfLife  = 30 * 24 * time.Hour
)

// KindDoc is the kind of a doc section among memory kinds.
const KindDoc = "doc"

// Doc section status, read from the file (see service/docs). A superseded
// section is out of a default search; a proposed one ranks as a suspect.
const (
	DocActive     = "active"
	DocProposed   = "proposed"
	DocSuperseded = "superseded"
	// DocQuarantined: the injection lint hit the section. A default search
	// leaves it out, as it does a superseded one.
	DocQuarantined = "quarantined"
	// DocSuspicious: the lint hit a section of a root the operator listed.
	// Set at render only, never stored: the hit stays and carries the word.
	DocSuspicious = "suspicious"
)

// TierCurated is the tier of every doc section: an operator keeps the file.
const TierCurated = "curated"

// MemoryQuery is the memory leg's OR query. Scopes are exact; Shared adds
// every shared:* scope. Stale adds superseded and retired memories.
type MemoryQuery struct {
	Text   string
	Scopes []string
	Shared bool
	Stale  bool
	Limit  int
}

// Contradiction is an active memory that speaks against another. Who wrote it
// goes with it: a model's reading weighs less than a rule of the owner.
type Contradiction struct {
	ID        string
	Harvested bool
	Tier      string
}

// SearchHit is one ranked result of either class.
type SearchHit struct {
	ID      string // mem_<ULID>, or a doc anchor (path#slug)
	Kind    string // a memory kind, or KindDoc
	Scope   string
	Title   string // a doc hit: its heading path ("A > B"), or the file's title before the first heading
	Body    string // what the snippet is cut from
	Tier    string
	Status  string
	Source  string // source item or ref; a doc's git sha
	Date    time.Time
	Pinned  bool
	Suspect bool
	Doc     string // file of a doc hit, "" for a memory
	ChunkID int64  // best piece of a doc hit
	// RootPrior is a doc hit's class factor (RootPrior); 0 is none.
	RootPrior float64
	Score     float64
	// Of a memory, in telling words: the query's, those it holds, those its
	// title holds, and whether the query holds the whole title.
	Asked, Held, InTitle int
	Titled               bool
	Placed               bool // moved up by Place
	Lifted               bool // put first by an item id of the query (liftIDs)
}

// Answers is the one rule for a memory that Place may move up: the query holds
// its whole title, or it holds half of the query's telling words, two at
// least, one of them in the title. A row in doubt never answers.
func (h SearchHit) Answers() bool {
	return h.Doc == "" && !h.Suspect && h.Held > 1 && (h.Titled || h.InTitle > 0 && 2*h.Held >= h.Asked)
}

// Place moves the best memory that answers the query behind the first hit,
// or behind every section an item id lifted, when it stands lower: a doc
// section can stand in two legs and a memory only in one, so its rank says
// little of its match. One line, and the others keep their order. The best is
// an active one, then by its title, its standing, its words and its rank;
// fits leaves out one too long to show.
func Place(ranked []SearchHit, fits func(SearchHit) bool) []SearchHit {
	best := -1
	for i, h := range ranked {
		if h.Answers() && fits(h) && (best < 0 || beats(h, ranked[best])) {
			best = i
		}
	}
	at := 1
	for at < len(ranked) && ranked[at].Lifted {
		at++
	}
	if best <= at {
		return ranked
	}
	h := ranked[best]
	h.Placed = true
	return slices.Insert(slices.Delete(slices.Clone(ranked), best, best+1), at, h)
}

func beats(a, b SearchHit) bool {
	return cmp.Or(cmp.Compare(b2i(a.Status == MemoryActive), b2i(b.Status == MemoryActive)), cmp.Compare(b2i(a.Titled), b2i(b.Titled)),
		cmp.Compare(standing(a), standing(b)), cmp.Compare(a.Held, b.Held)) > 0
}

// standing: a memory the operator pinned or accepted as curated, then a plain
// record (what remember writes), then one that a harvest wrote.
func standing(h SearchHit) int {
	switch {
	case h.Pinned || h.Tier != TierRecord:
		return 2
	case h.Source == SourceHarvested:
		return 0
	}
	return 1
}

// DocSnippet is what a doc hit shows besides its anchor.
type DocSnippet struct {
	Title, Heading, Body, GitSHA string
	IndexedAt                    time.Time
}

// DocSection is one heading section read back whole, its pieces joined.
type DocSection struct {
	Scope, Title, Heading, Status, GitSHA string
	Body                                  string
	Truncated                             bool // Body is cut
	IndexedAt                             time.Time
}

var projectSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// ErrInvalidProject: the project is not a slug.
var ErrInvalidProject = errors.New("project: want a slug ([a-z0-9][a-z0-9._-]{0,63})")

// SharedScope names every shared:* scope in a response; no row has it.
const SharedScope = "shared:*"

// SearchScopes are the exact scopes a caller working in project may read:
// its own and global. Every shared:* scope is added by the legs. No project
// (or _other) reads only global and shared; another project's scope is
// never in the list.
func SearchScopes(project string) ([]string, error) {
	switch {
	case project == "" || project == OtherProject:
		return []string{"global"}, nil
	case !projectSlugRe.MatchString(project):
		return nil, ErrInvalidProject
	}
	return []string{"project:" + project, "global"}, nil
}

// ScopeReadable is the scope rule of SearchScopes applied to one item.
func ScopeReadable(scope string, exact []string, shared bool) bool {
	return slices.Contains(exact, scope) || shared && strings.HasPrefix(scope, "shared:")
}

// Fuse merges ranked legs (best first) into one list. A hit two legs return
// sums both reciprocal ranks; its fields come from the first leg that has it.
func Fuse(legs [][]SearchHit, query string, now time.Time) []SearchHit {
	return FuseWith(FuseConfig{}, legs, query, now)
}

// FuseConfig tunes the fusion for the eval sweep; a zero field is the live
// constant. Weights[i] scales leg i's reciprocal ranks (0 or absent is 1).
// A negative PerDoc is no per-file cap; NoPriors ranks by reciprocal rank
// alone. The miss analysis reads both to see what a stage dropped.
type FuseConfig struct {
	K, Depth, PerDoc int
	Weights          []float64
	NoPriors         bool
	// NoIDHeading switches off the id lift: for each item id in the query,
	// the section whose heading holds that id goes first (see liftIDs).
	NoIDHeading bool
	// DocPriorStrength overrides the constant; 1 is the full suspect prior.
	DocPriorStrength float64
	// PriorStrength is the exponent on every live prior: 0 and 1 leave
	// them, 0.5 is half of them in log space, 0.1 a tie-break (a suspect
	// loses about four places at k 60, not sixty). NoPriors is off.
	PriorStrength float64
	// RootStrength is the exponent on every doc hit's RootPrior; 0, the
	// live value, leaves the root classes out of the ranking.
	RootStrength float64
}

func (c FuseConfig) weight(leg int) float64 {
	if leg < len(c.Weights) && c.Weights[leg] > 0 {
		return c.Weights[leg]
	}
	return 1
}

func FuseWith(cfg FuseConfig, legs [][]SearchHit, query string, now time.Time) []SearchHit {
	return Finish(cfg, FuseRaw(cfg, legs, query, now), query)
}

// FuseRaw is the scored order before Finish: every section either leg
// returned, once. It is what a second stage reorders.
func FuseRaw(cfg FuseConfig, legs [][]SearchHit, query string, now time.Time) []SearchHit {
	k, depth := cmp.Or(cfg.K, RRFK), cmp.Or(cfg.Depth, LegDepth)
	byID := map[string]*SearchHit{}
	var order []*SearchHit
	for n, leg := range legs {
		for i, h := range leg[:min(len(leg), depth)] {
			p, ok := byID[h.ID]
			if !ok {
				c := h
				c.Score = 0
				p = &c
				byID[h.ID] = p
				order = append(order, p)
			}
			p.Score += cfg.weight(n) / (float64(k) + float64(i+1))
		}
	}
	named, docStrength := queryNames(query), cmp.Or(cfg.DocPriorStrength, DocPriorStrength)
	out := make([]SearchHit, 0, len(order))
	for _, p := range order {
		if !cfg.NoPriors {
			p.Score *= priorAt(prior(*p, named, now, docStrength), cfg.PriorStrength)
			if cfg.RootStrength > 0 && p.RootPrior > 0 {
				p.Score *= math.Pow(p.RootPrior, cfg.RootStrength)
			}
		}
		out = append(out, *p)
	}
	slices.SortStableFunc(out, func(a, b SearchHit) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(b2i(a.Doc != ""), b2i(b.Doc != "")), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// Finish applies the rules no ranking stage may override: the id lift,
// then the per-file cap.
func Finish(cfg FuseConfig, ranked []SearchHit, query string) []SearchHit {
	out := slices.Clone(ranked)
	if !cfg.NoIDHeading {
		out = liftIDs(out, QueryIDs(query))
	}
	perFile := cmp.Or(cfg.PerDoc, MaxPerDoc)
	if perFile < 0 {
		return out
	}
	perDoc := map[string]int{}
	return slices.DeleteFunc(out, func(h SearchHit) bool {
		if h.Doc == "" {
			return false
		}
		perDoc[h.Doc]++
		return perDoc[h.Doc] > perFile
	})
}

// Reranked orders raw's first len(scores) hits by a second stage's scores,
// best first. A hit the query names whole (its id, or its file's path)
// goes ahead of them, in first-stage order; a bare file name is one more
// word for the model, or README.md in a query would put every README
// first. The rest of raw follows untouched.
// Finish still runs after it.
func Reranked(raw []SearchHit, scores []float64, query string) []SearchHit {
	n := min(len(scores), len(raw))
	named := queryNames(query)
	type scored struct {
		h     SearchHit
		score float64
		named bool
	}
	head := make([]scored, n)
	for i := range n {
		h := raw[i]
		head[i] = scored{h, scores[i], named[strings.ToLower(h.ID)] || h.Doc != "" && named[strings.ToLower(h.Doc)]}
	}
	slices.SortStableFunc(head, func(a, b scored) int {
		switch {
		case a.named != b.named:
			return cmp.Compare(b2i(b.named), b2i(a.named))
		case a.named:
			return 0
		}
		return cmp.Compare(b.score, a.score)
	})
	out := make([]SearchHit, 0, len(raw))
	for _, c := range head {
		out = append(out, c.h)
	}
	return append(out, raw[n:]...)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func prior(h SearchHit, named map[string]bool, now time.Time, docStrength float64) float64 {
	f := 1.0
	if h.Tier == TierRecord {
		f *= PriorRecord
	}
	if h.Pinned {
		f *= PriorPinned
	}
	switch {
	case h.Doc != "" && h.Status == DocProposed:
		f *= math.Pow(PriorSuspect, docStrength)
	case h.Suspect || h.Status == DocProposed:
		f *= PriorSuspect
	}
	if h.Kind == KindEpisode && now.After(h.Date) {
		f *= math.Pow(0.5, float64(now.Sub(h.Date))/float64(EpisodeHalfLife))
	}
	if namedBy(h, named) {
		f *= PriorExact
	}
	return f
}

// queryNames are the query words that look like an id or a file: a memory
// id, or a word with a digit, dot, slash, dash or underscore. A plain word
// never names a file, so "plan" does not boost plan.md.
func queryNames(query string) map[string]bool {
	named := map[string]bool{}
	for _, w := range strings.Fields(strings.ToLower(query)) {
		w = strings.Trim(w, "\"'`()[]{}<>,;:?!")
		w = strings.TrimSuffix(w, ".")
		if len(w) >= 4 && strings.ContainsFunc(w, func(r rune) bool {
			return unicode.IsDigit(r) || strings.ContainsRune("./_-", r)
		}) {
			named[w] = true
		}
	}
	return named
}

func namedBy(h SearchHit, named map[string]bool) bool {
	if len(named) == 0 {
		return false
	}
	if named[strings.ToLower(h.ID)] {
		return true
	}
	if h.Doc == "" {
		return false
	}
	doc := strings.ToLower(h.Doc)
	base := path.Base(doc)
	return named[doc] || named[base] || named[strings.TrimSuffix(base, path.Ext(base))]
}

var ptWords = map[string]bool{"não": true, "que": true, "para": true, "como": true, "onde": true, "qual": true,
	"quais": true, "uma": true, "dos": true, "das": true, "por": true, "com": true, "está": true, "são": true,
	"quando": true, "nao": true, "esta": true, "sao": true, "nos": true, "pelo": true, "pela": true, "em": true,
	"da": true, "de": true, "o": true, "os": true, "um": true, "foi": true, "ser": true}

var enWords = map[string]bool{"the": true, "what": true, "which": true, "where": true, "when": true, "how": true,
	"is": true, "are": true, "does": true, "did": true, "for": true, "with": true, "of": true, "and": true,
	"to": true, "in": true, "on": true, "why": true, "was": true, "it": true, "we": true, "do": true}

// QueryLang guesses pt or en from stop words and Portuguese diacritics. It
// feeds telemetry only; ranking never reads it.
func QueryLang(text string) string {
	pt, en := 0, 0
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) }) {
		switch {
		case ptWords[w]:
			pt++
		case enWords[w]:
			en++
		}
		if strings.ContainsAny(w, "ãõçáéíóúâêôà") {
			pt += 2
		}
	}
	if pt > en {
		return "pt"
	}
	return "en"
}

// StopWordsPT are Portuguese words that say nothing about a question, beside
// the ones Postgres knows; the english parser drops its own.
const StopWordsPT = "à ao aos às com como da das de dela dele dos é ela ele em entre essa esse esta está este eu foi há isso isto já lá mais mas meu minha muito na não nao nas nem nos nós onde os ou para pela pelo por porque pra qual quais quando que quem são sao se sem ser seu sua só sobre também tambem tem ter um uma você voce vai"
