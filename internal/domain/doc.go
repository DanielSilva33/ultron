package domain

import (
	"crypto/sha256"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Doc is one curated markdown file split into chunks. Files stay truth: the
// index is a projection the indexer can rebuild.
type Doc struct {
	Path  string
	Scope string
	Title string
	// Summary is the frontmatter description, searched at title weight.
	Summary string
	Hash    [32]byte // of the body and the chunker version, see DocIndexVersion
	GitSHA  string   // "" when unknown
	Chunks  []DocChunk
}

// DocIndexVersion is part of every doc hash: bump it when the chunker or the
// tokenizer changes, so an unchanged file is chunked again.
const DocIndexVersion = 6

// DocChunk is one piece of a heading section; a long section is several,
// numbered by Part, under one anchor. Slug is meaningful only with Heading;
// the text before the first heading has none.
type DocChunk struct {
	Ord     int
	Part    int
	Heading bool
	Slug    string
	Path    string // heading path, "A > B > C"
	Header  string // contextual header: doc path, title, heading path, part
	Body    string
	Tokens  int
	Idents  []string
	Status  string // DocActive, DocProposed, DocSuperseded or DocQuarantined
}

type DocStatus string

const (
	DocCreated   DocStatus = "created"
	DocUpdated   DocStatus = "updated"
	DocUnchanged DocStatus = "unchanged"
)

// DocRoot is what the index allowlist says of one root.
type DocRoot struct {
	Scope, Class string
	Quarantine   bool // its injection-lint hits leave default results
}

// DocRoots is one reading of the allowlist, by root name. A query carries
// one from end to end, so its legs and its render read the same version.
// Never changed once handed out.
type DocRoots map[string]DocRoot

// Of is the root of a doc path; the zero DocRoot when it is not listed.
func (r DocRoots) Of(path string) DocRoot {
	name, _, _ := strings.Cut(path, "/")
	return r[name]
}

// Readable reports whether a stored doc may be read back: its root is still
// listed, with the scope the row carries.
func (r DocRoots) Readable(path, scope string) bool {
	return scope != "" && r.Of(path).Scope == scope
}

// Get makes a fixed set a docs.RootsFile.
func (r DocRoots) Get() DocRoots { return r }

// LexicalQuery is an OR query over both tsvectors. Idents come from the Go
// tokenizer; Text is stemmed by Postgres.
type LexicalQuery struct {
	Text   string
	Idents []string
	Scopes []string
	Limit  int
	// Roots is the allowlist this query reads under; docs.Service fills it in
	// when it is nil.
	Roots DocRoots
	// Shared adds every shared:* scope to Scopes. Superseded keeps the
	// superseded and quarantined sections, which a default search leaves out.
	Shared, Superseded bool
	// BM25 rescores the step-1 candidates (ladder step 2). Off live: on the
	// private set it lowered fused MRR 0.41 → 0.30; the eval legs
	// lexical-bm25 and search-bm25 keep it measurable.
	BM25 bool
}

// LexicalHit is one ranked section; ChunkID, Part and Tokens are its best
// piece's.
type LexicalHit struct {
	ChunkID int64
	Status  string
	Path    string
	Heading bool
	Slug    string
	Title   string // heading path, "A > B"; "" before the first heading
	Scope   string
	Part    int
	Tokens  int
	Score   float64
}

// Anchor is doc#slug, or the bare doc for the text before the first heading.
func (h LexicalHit) Anchor() string {
	if h.Heading {
		return h.Path + "#" + h.Slug
	}
	return h.Path
}

var scopeRe = regexp.MustCompile(`^((project|shared):[a-z0-9][a-z0-9._-]{0,63}|global)$`)

// Root classes: what kind of text an index root holds. Search may weigh a
// hit by its root's class and by whether the root is the asking project's
// (RootPrior).
const (
	RootDocs     = "docs"     // a repository's own documentation
	RootMemory   = "memory"   // agent memory folders
	RootPushed   = "pushed"   // CLAUDE.md: a session already has this text
	RootNotes    = "notes"    // study notes
	RootSessions = "sessions" // session logs
)

// RootClasses lists them; "" is a root nobody classified, read as RootDocs.
var RootClasses = []string{RootDocs, RootMemory, RootPushed, RootNotes, RootSessions}

// ValidRootClass: one of RootClasses, or "" for a root without one.
func ValidRootClass(c string) bool { return c == "" || slices.Contains(RootClasses, c) }

// The class prior's factors, at full strength. Off live (FuseConfig.RootStrength).
const (
	PriorRootMemory = 0.95
	PriorRootOther  = 0.9
	PriorRootStudy  = 0.8
)

// RootPrior orders doc hits by where they come from: the asking project's
// own docs, then memory and global docs, then another project's text, then
// study notes and session logs. scopes are the ones the query names; a
// shared:* hit the caller reads by flag is another project's.
func RootPrior(class, scope string, scopes []string) float64 {
	switch {
	case class == RootNotes || class == RootSessions:
		return PriorRootStudy
	case !slices.Contains(scopes, scope):
		return PriorRootOther
	case class == RootMemory || scope == "global":
		return PriorRootMemory
	}
	return 1
}

// ValidScope: project:<slug>, shared:<group> or global.
func ValidScope(s string) bool { return scopeRe.MatchString(s) }

// AnswerQuery names the sections of one golden label for the eval's miss
// analysis: a section (Slug nil is the text before the first heading), or
// with WholeDoc every section of the file. Space is the embedding space key
// whose coverage is counted; "" counts none.
type AnswerQuery struct {
	Path     string
	Slug     *string
	WholeDoc bool
	Text     string
	Idents   []string
	Space    string
}

// AnswerSection is how the index holds one section. Terms counts the
// distinct query lexemes its pieces hold together, BestTerms the most one
// piece holds: Terms above BestTerms means a piece boundary splits the
// query's words.
type AnswerSection struct {
	Scope, Status    string
	Pieces, Embedded int
	Terms, BestTerms int
}

// DocHash is a doc's stored content hash: the body under the chunker's
// version. The edge computes it too, to send only what changed. quarantine
// is the root's lint policy, which decides the stored statuses: a root that
// changes sides is indexed again.
func DocHash(body string, quarantine bool) [32]byte {
	v := "v" + strconv.Itoa(DocIndexVersion)
	if quarantine {
		v += "q"
	}
	return sha256.Sum256([]byte(v + "\x00" + body))
}

// DocRef is one indexed doc as the edge compares it; Hash is DocHash in hex.
type DocRef struct{ Path, Scope, Hash string }

// RescanText is a memory row as the secret rescan reads it.
type RescanText struct{ ID, Text string }

// ProbePick is a piece the yesterday probe looks for.
type ProbePick struct{ ID, Title, Scope string }
