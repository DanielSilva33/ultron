package eval

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Set is a golden set file. See docs/eval.md#set-format.
type Set struct {
	Version int    `json:"version"`
	Name    string `json:"name"`
	Corpus  []Root `json:"corpus"`
	// Subsets is the closed list the queries may use, in report order.
	Subsets []string `json:"subsets"`
	// Gates by leg name; "*" applies to legs without their own entry.
	Gates   map[string]Gate `json:"gates,omitempty"`
	Queries []Query         `json:"queries"`
}

// Gate is a pass threshold on a leg's overall metrics; nil skips the check.
type Gate struct {
	RecallAt5Min    *float64 `json:"recall_at_5_min,omitempty"`
	RecallAt10Min   *float64 `json:"recall_at_10_min,omitempty"`
	RecallAt20Min   *float64 `json:"recall_at_20_min,omitempty"`
	MRRAt10Min      *float64 `json:"mrr_at_10_min,omitempty"`
	StaleHitRateMax *float64 `json:"stale_hit_rate_max,omitempty"`
	ScopeLeaksMax   *int     `json:"scope_leaks_max,omitempty"`
	TokensMedianMax *float64 `json:"tokens_median_max,omitempty"`
	LatencyP95MSMax *float64 `json:"latency_p95_ms_max,omitempty"`
	// PTDeltaMin bounds PT R@5 minus its English twins', in points: -10
	// lets the translations trail by at most ten.
	PTDeltaMin *float64 `json:"pt_delta_points_min,omitempty"`
}

// Query is one golden entry. Expect and MustNot hold path#heading anchors
// (or a whole path, or a mem_ id); an empty Expect is a scope-leak trap.
type Query struct {
	ID      string   `json:"id"`
	Query   string   `json:"query"`
	Lang    string   `json:"lang"`
	Caller  string   `json:"caller"`
	Scope   []string `json:"scope"`
	Expect  []string `json:"expect"`
	MustNot []string `json:"must_not,omitempty"`
	// Wrong names sections that must not stand above the right one: an
	// older note the right one replaced, a work file that crowds it out.
	Wrong  []string `json:"wrong,omitempty"`
	Subset string   `json:"subset"`
	// Pair is the id of the English twin of a translated query.
	Pair string `json:"pair,omitempty"`
}

// Request is the query as a leg may see it.
func (q Query) Request() Request {
	return Request{Text: q.Query, Lang: q.Lang, Caller: q.Caller, Scope: slices.Clone(q.Scope)}
}

const setVersion = 1

// Subset names with a meaning: a question about where a project stands
// now, and one whose right answer replaced an older note. A set that uses
// them still declares them in subsets.
const (
	SubsetNow   = "now"
	SubsetNewer = "newer"
)

var (
	Langs   = []string{"en", "pt"}
	Callers = []string{"agent", "operator"}

	idRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	scopeRe = regexp.MustCompile(`^(project|shared):[a-z0-9][a-z0-9._-]{0,63}$|^global$`)
)

// Source is a parsed set and where its corpus roots live.
type Source struct {
	Set    *Set
	Digest string // sha256 of the set file bytes
	open   func(root string) (fs.FS, error)
}

//go:embed fixture
var fixtureFS embed.FS

const maxSetBytes = 4 << 20

// LoadFixture is the tracked synthetic set, embedded in the binary.
func LoadFixture() (*Source, error) {
	b, err := fixtureFS.ReadFile("fixture/set.json")
	if err != nil {
		return nil, err
	}
	return parse(b, func(root string) (fs.FS, error) {
		if !fs.ValidPath(root) {
			return nil, fmt.Errorf("embedded root %q is not a relative path", root)
		}
		return fs.Sub(fixtureFS, path.Join("fixture", root))
	})
}

// LoadFile reads a set from disk; relative corpus roots resolve against the
// set file's folder.
func LoadFile(file string) (*Source, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxSetBytes+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxSetBytes {
		return nil, fmt.Errorf("%s: over %d bytes", file, maxSetBytes)
	}
	dir := filepath.Dir(file)
	return parse(b, func(root string) (fs.FS, error) {
		if !filepath.IsAbs(root) {
			root = filepath.Join(dir, root)
		}
		st, err := os.Stat(root)
		if err != nil {
			return nil, err
		}
		if !st.IsDir() {
			return nil, fmt.Errorf("%s: not a folder", root)
		}
		return os.DirFS(root), nil
	})
}

func parse(b []byte, open func(string) (fs.FS, error)) (*Source, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var s Set
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("set: %w", err)
	}
	if dec.More() {
		return nil, errors.New("set: trailing data after the JSON object")
	}
	sum := sha256.Sum256(b)
	return &Source{Set: &s, Digest: hex.EncodeToString(sum[:]), open: open}, nil
}

// Corpus loads the set's roots.
func (src *Source) Corpus() (*Corpus, error) { return LoadCorpus(src.Set.Corpus, src.open) }

// Validate checks the set's structure; with a corpus it also checks that
// every scope is declared and every anchor resolves.
func (s *Set) Validate(c *Corpus) error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	if s.Version != setVersion {
		bad("version: %d, want %d", s.Version, setVersion)
	}
	if !idRe.MatchString(s.Name) {
		bad("name: %q, want 1-64 of [A-Za-z0-9._-]", s.Name)
	}
	if len(s.Corpus) == 0 {
		bad("corpus: at least one root is required")
	}
	roots := map[string]bool{}
	scopes := map[string]bool{}
	for i, r := range s.Corpus {
		scopes[r.Scope] = true
		if !idRe.MatchString(r.Name) {
			bad("corpus[%d].name: %q, want 1-64 of [A-Za-z0-9._-]", i, r.Name)
		}
		if roots[r.Name] {
			bad("corpus[%d].name: %q is not unique", i, r.Name)
		}
		roots[r.Name] = true
		if r.Root == "" {
			bad("corpus[%d].root: empty", i)
		}
		if !scopeRe.MatchString(r.Scope) {
			bad("corpus[%d].scope: %q, want project:<slug>, shared:<slug> or global", i, r.Scope)
		}
		if !domain.ValidRootClass(r.Class) {
			bad("corpus[%d].class: %q, want one of %s", i, r.Class, strings.Join(domain.RootClasses, ", "))
		}
		for _, p := range r.Paths {
			if !fs.ValidPath(p) {
				bad("corpus[%d].paths: %q is not a clean relative path", i, p)
			}
		}
	}
	subsets := map[string]bool{}
	for _, n := range s.Subsets {
		if !idRe.MatchString(n) || subsets[n] {
			bad("subsets: %q is invalid or repeated", n)
		}
		subsets[n] = true
	}
	for leg := range s.Gates {
		if leg != "*" && !idRe.MatchString(leg) {
			bad("gates: bad leg name %q", leg)
		}
	}
	if len(s.Queries) == 0 {
		bad("queries: none")
	}
	byID := map[string]*Query{}
	for i := range s.Queries {
		q := &s.Queries[i]
		if !idRe.MatchString(q.ID) {
			bad("queries[%d].id: %q, want 1-64 of [A-Za-z0-9._-]", i, q.ID)
		} else if byID[q.ID] != nil {
			bad("queries[%d].id: %q is not unique", i, q.ID)
		}
		byID[q.ID] = q
	}
	for _, q := range s.Queries {
		at := func(f string) string { return fmt.Sprintf("query %s: %s", q.ID, f) }
		if strings.TrimSpace(q.Query) == "" {
			bad("%s empty", at("query"))
		}
		if !slices.Contains(Langs, q.Lang) {
			bad("%s %q, want one of %s", at("lang"), q.Lang, strings.Join(Langs, ", "))
		}
		if !slices.Contains(Callers, q.Caller) {
			bad("%s %q, want one of %s", at("caller"), q.Caller, strings.Join(Callers, ", "))
		}
		if !subsets[q.Subset] {
			bad("%s %q is not in subsets", at("subset"), q.Subset)
		}
		if len(q.Scope) == 0 {
			bad("%s empty", at("scope"))
		}
		for _, sc := range q.Scope {
			if !scopeRe.MatchString(sc) {
				bad("%s %q, want project:<slug>, shared:<slug> or global", at("scope"), sc)
			} else if !scopes[sc] {
				bad("%s %q is declared by no corpus root", at("scope"), sc)
			}
		}
		if len(q.Expect) == 0 && len(q.MustNot) == 0 && seesAll(q.Scope, s.Corpus) {
			bad("%s nothing to measure: no expect, no must_not and every scope visible", at("expect"))
		}
		for _, l := range q.Expect {
			if slices.Contains(q.MustNot, l) {
				bad("%s %q is also in must_not", at("expect"), l)
			}
		}
		for _, l := range q.MustNot {
			if i := slices.IndexFunc(q.Expect, func(e string) bool { return overlaps(e, l) }); i >= 0 {
				bad("%s %q overlaps expect %q: one hit would count as hit and stale", at("must_not"), l, q.Expect[i])
			}
		}
		for _, l := range q.Wrong {
			if i := slices.IndexFunc(q.Expect, func(e string) bool { return e == l || overlaps(e, l) }); i >= 0 {
				bad("%s %q overlaps expect %q: one hit would be right and wrong", at("wrong"), l, q.Expect[i])
			}
		}
		if len(q.Wrong) > 0 && len(q.Expect) == 0 {
			bad("%s without expect: nothing to stand above", at("wrong"))
		}
		if q.Subset == SubsetNewer && len(q.Wrong) == 0 {
			bad("%s %q needs wrong: the older note the right one replaced", at("subset"), SubsetNewer)
		}
		for f, labels := range [][]string{q.Expect, q.MustNot, q.Wrong} {
			f := [...]string{"expect", "must_not", "wrong"}[f]
			seen := map[string]bool{}
			for _, l := range labels {
				switch {
				case seen[l]:
					bad("%s %q repeated", at(f), l)
				case IsMemoryID(l):
					if !idRe.MatchString(l) {
						bad("%s bad memory id %q", at(f), l)
					}
				case !strings.Contains(l, "/") || !roots[strings.SplitN(l, "/", 2)[0]]:
					bad("%s %q does not start with a corpus root name", at(f), l)
				case c != nil && !c.Resolves(l):
					bad("%s %q resolves to no chunk in the corpus", at(f), l)
				}
				seen[l] = true
			}
		}
		if q.Pair != "" {
			t := byID[q.Pair]
			switch {
			case t == nil:
				bad("%s %q is not a query id", at("pair"), q.Pair)
			case q.Pair == q.ID:
				bad("%s points at itself", at("pair"))
			case q.Lang == "en" || t.Lang != "en":
				bad("%s a translated query pairs with an English twin", at("pair"))
			case !sameLabels(q.Expect, t.Expect):
				bad("%s expect differs from twin %s", at("pair"), t.ID)
			}
		}
	}
	return errors.Join(errs...)
}

// overlaps: one returned anchor can satisfy both labels, which happens only
// when they share a document and one of them is the bare document.
func overlaps(a, b string) bool {
	da, _, fa := strings.Cut(a, "#")
	db, _, fb := strings.Cut(b, "#")
	return !IsMemoryID(a) && da == db && (!fa || !fb)
}

// MemoryLabels counts labels that only the memory store can resolve.
func (s *Set) MemoryLabels() int {
	n := 0
	for _, q := range s.Queries {
		for _, l := range slices.Concat(q.Expect, q.MustNot) {
			if IsMemoryID(l) {
				n++
			}
		}
	}
	return n
}

// seesAll: a trap with no labels must hide some root, or it measures nothing.
func seesAll(scope []string, roots []Root) bool {
	for _, r := range roots {
		if !slices.Contains(scope, r.Scope) {
			return false
		}
	}
	return true
}

func sameLabels(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(x, y)
}
