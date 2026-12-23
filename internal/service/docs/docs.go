// Package docs chunks curated markdown into the doc index and runs the
// lexical query over it.
package docs

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/mdchunk"
)

// ErrInvalid: the request is a 400.
var ErrInvalid = errors.New("invalid doc request")

// ErrSecret: a piece looks like it holds a credential, so nothing of the doc
// is stored (422). The edge indexer quarantines such sections before
// sending; reaching this means a client skipped the scan.
var ErrSecret = errors.New("doc looks like it holds a credential")

type Store interface {
	UpsertDoc(ctx context.Context, d domain.Doc) (domain.DocStatus, error)
	ListDocs(ctx context.Context, root string) ([]domain.DocRef, error)
	RemoveDocs(ctx context.Context, root string, paths []string) (int, error)
}

type Searcher interface {
	SearchLexical(ctx context.Context, q domain.LexicalQuery) ([]domain.LexicalHit, error)
}

// ErrRootNotAllowed: the path's root is in no allowlist entry (403).
var ErrRootNotAllowed = errors.New("doc root is not in the index allowlist")

// ErrRootEnabled: a purge names a root that is still allowlisted (409).
var ErrRootEnabled = errors.New("doc root is still in the index allowlist")

// ErrScopeMismatch: the caller sent a scope its root does not have (422).
var ErrScopeMismatch = errors.New("scope disagrees with the root's configured scope")

// RootsFile is the live allowlist (config.IndexScopes).
type RootsFile interface {
	Get() domain.DocRoots
}

type Service struct {
	Store  Store
	Search Searcher
	// Roots maps an allowlisted root name, the first path segment, to its
	// scope. The scope is the root's, never the caller's, so no token can
	// move a doc to another scope by naming its path.
	Roots map[string]string
	// Live, when set, replaces Roots on every call: the brain follows the
	// roots file as `ultron index` rewrites it.
	Live RootsFile
	// Limit raises MaxLimit for the eval's miss analysis (DeepLimit); 0, the
	// brain's value, is MaxLimit.
	Limit int
	// Changed, when set, runs after an upsert that stored new chunks.
	Changed func()
}

const (
	maxPath    = 512
	maxTitle   = 200
	maxSummary = 512 // the doc.summary CHECK
	maxHeading = 1024
	maxChunks  = 2000
	maxHeader  = 512 // the chunk.header CHECK; ~128 tokens next to a 380-token body
	maxIdents  = 2048
	maxQuery   = 4096
	maxScopes  = 16
	MaxLimit   = 200 // the most hits one lexical query returns
	// DeepLimit bounds the eval's look past the cut: a leg read whole, or to
	// this many sections.
	DeepLimit = 5000
)

// Upsert binds the doc to its root's scope, chunks it, then stores it.
func (s Service) Upsert(ctx context.Context, req api.DocRequest) (api.DocResponse, error) {
	root, _, _ := strings.Cut(req.Path, "/")
	have, ok := s.Allowed()[root]
	switch {
	case !ok:
		return api.DocResponse{}, ErrRootNotAllowed
	case req.Scope != "" && req.Scope != have.Scope:
		return api.DocResponse{}, ErrScopeMismatch
	}
	req.Scope = have.Scope
	d, err := build(req, have.Quarantine)
	if err != nil {
		return api.DocResponse{}, err
	}
	st, err := s.Store.UpsertDoc(ctx, d)
	if err != nil {
		return api.DocResponse{}, err
	}
	if s.Changed != nil && st != domain.DocUnchanged {
		s.Changed()
	}
	return api.DocResponse{Status: string(st), Chunks: len(d.Chunks)}, nil
}

// Allowed is the allowlist now, never nil.
func (s Service) Allowed() domain.DocRoots {
	if s.Live != nil {
		if m := s.Live.Get(); m != nil {
			return m
		}
	}
	m := domain.DocRoots{}
	if s.Live == nil {
		for name, scope := range s.Roots {
			m[name] = domain.DocRoot{Scope: scope}
		}
	}
	return m
}

// Root removes the listed docs of one allowlisted root, then lists what the
// root still holds. A path outside the root is refused, so a caller cannot
// empty a root it did not name.
func (s Service) Root(ctx context.Context, req api.DocRootRequest) (api.DocRootResponse, error) {
	_, listed := s.Allowed()[req.Root]
	switch {
	case req.Purge && listed:
		return api.DocRootResponse{}, ErrRootEnabled
	case req.Purge:
		return s.purge(ctx, req)
	case !listed:
		return api.DocRootResponse{}, ErrRootNotAllowed
	}
	if len(req.Remove) > api.MaxDocRemove {
		return api.DocRootResponse{}, fmt.Errorf("%w: remove: at most %d paths", ErrInvalid, api.MaxDocRemove)
	}
	for _, p := range req.Remove {
		if !validPath(p) || !strings.HasPrefix(p, req.Root+"/") {
			return api.DocRootResponse{}, fmt.Errorf("%w: remove: every path is under the root", ErrInvalid)
		}
	}
	var out api.DocRootResponse
	if len(req.Remove) > 0 {
		n, err := s.Store.RemoveDocs(ctx, req.Root, req.Remove)
		if err != nil {
			return out, err
		}
		if out.Removed = n; n > 0 && s.Changed != nil {
			s.Changed()
		}
	}
	refs, err := s.Store.ListDocs(ctx, req.Root)
	if err != nil {
		return out, err
	}
	out.Docs = make([]api.DocRef, len(refs))
	for i, r := range refs {
		out.Docs[i] = api.DocRef(r)
	}
	return out, nil
}

// purge empties a root search no longer reads: its rows would still count in
// the word statistics and so move the ranking of every other root.
func (s Service) purge(ctx context.Context, req api.DocRootRequest) (out api.DocRootResponse, _ error) {
	if len(req.Remove) > 0 || strings.Contains(req.Root, "/") || !validPath(req.Root+"/x.md") {
		return out, fmt.Errorf("%w: purge: want one root name and no paths", ErrInvalid)
	}
	refs, err := s.Store.ListDocs(ctx, req.Root)
	if err != nil {
		return out, err
	}
	n := min(len(refs), api.MaxDocRemove)
	paths := make([]string, n)
	for i, r := range refs[:n] {
		paths[i] = r.Path
	}
	if n > 0 {
		if out.Removed, err = s.Store.RemoveDocs(ctx, req.Root, paths); err != nil {
			return out, err
		}
	}
	if out.Removed > 0 && s.Changed != nil {
		s.Changed()
	}
	out.Docs = make([]api.DocRef, 0, len(refs)-n)
	for _, r := range refs[n:] {
		out.Docs = append(out.Docs, api.DocRef(r))
	}
	return out, nil
}

// Build turns a request into a doc: heading sections from mdchunk (the eval
// corpus's chunker, so anchors match), cut into pieces within the token cap,
// identifier tokens from ident. A validation error wraps ErrInvalid; a
// scanner hit on the path, title or any piece is ErrSecret.
func Build(req api.DocRequest) (domain.Doc, error) { return build(req, false) }

// build with quarantine marks the sections the injection lint hits.
func build(req api.DocRequest, quarantine bool) (domain.Doc, error) {
	bad := func(f string) (domain.Doc, error) {
		return domain.Doc{}, fmt.Errorf("%w: %s", ErrInvalid, f)
	}
	switch {
	case !validPath(req.Path):
		return bad("path: want <root>/<rel>.md, relative, at most 512 bytes")
	case !domain.ValidScope(req.Scope):
		return bad("scope: want project:<slug>, shared:<slug> or global")
	case !utf8.ValidString(req.Title) || utf8.RuneCountInString(req.Title) > maxTitle:
		return bad("title: at most 200 characters")
	case req.GitSHA != "" && !validSHA(req.GitSHA):
		return bad("git_sha: want 40 or 64 lower-case hex")
	case len(req.Body) > api.MaxDocBody || !utf8.ValidString(req.Body) || strings.ContainsRune(req.Body, 0):
		return bad("body: UTF-8 without NUL, at most " + strconv.Itoa(api.MaxDocBody) + " bytes")
	}
	meta, _ := mdchunk.SplitMeta(req.Body)
	secs := mdchunk.Split(req.Body)
	if len(secs) > maxChunks {
		return bad("body: more than " + strconv.Itoa(maxChunks) + " sections")
	}
	d := domain.Doc{Path: req.Path, Scope: req.Scope, Title: req.Title, GitSHA: req.GitSHA,
		Summary: clipRunes(meta.Description, maxSummary)}
	if d.Title == "" {
		d.Title = clipRunes(meta.Name, maxTitle)
	}
	if d.Title == "" {
		d.Title = defaultTitle(req.Path, secs)
	}
	if rule := scanner.ScanDoc(req.Path + "\n" + d.Title + "\n" + d.Summary); rule != "" {
		return domain.Doc{}, fmt.Errorf("%w: path, title or summary (%s)", ErrSecret, rule)
	}
	d.Hash = domain.DocHash(req.Body, quarantine)
	pathIdents := ident.Tokens(req.Path)
	typeTag := strings.ToLower(meta.Field("type"))
	if typeRe.MatchString(typeTag) {
		pathIdents = append(pathIdents, "type:"+typeTag)
	}
	status := sectionStatus(meta, secs)
	for i, hit := range mdchunk.Flagged(req.Path+"\n"+d.Title, meta, secs, domain.InjectionLint) {
		if hit && quarantine {
			status[i] = domain.DocQuarantined
		}
	}
	for i, sec := range secs {
		if rule := scanner.ScanDoc(sec.Text); rule != "" { // a piece cut can split a secret
			return domain.Doc{}, fmt.Errorf("%w: section %d (%s)", ErrSecret, i, rule)
		}
		heading := clip(strings.Join(sec.Path, " > "), maxHeading)
		pieces := mdchunk.Pieces(sec.Text)
		for part, body := range pieces {
			if rule := scanner.ScanDoc(body); rule != "" {
				return domain.Doc{}, fmt.Errorf("%w: section %d part %d (%s)", ErrSecret, i, part, rule)
			}
			idents := append(append([]string{}, pathIdents...), ident.Tokens(heading+"\n"+body)...)
			d.Chunks = append(d.Chunks, domain.DocChunk{
				Ord: len(d.Chunks), Part: part, Heading: sec.Heading, Slug: sec.Slug, Path: heading,
				Header: Header(req.Path, d.Title, heading, part, len(pieces)), Body: body,
				Tokens: mdchunk.EstimateTokens(body), Idents: dedup(idents, maxIdents), Status: status[i],
			})
		}
	}
	if len(d.Chunks) > maxChunks {
		return bad("body: more than " + strconv.Itoa(maxChunks) + " pieces")
	}
	return d, nil
}

// typeRe is a frontmatter type worth a tag: one short word. "feedback" is
// the identifier type:feedback, in a chunk and in a query.
var typeRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// Header is the context an embedding model reads before a piece: where it
// sits. Its words are in the lexical vectors already (title, heading path,
// path identifiers), so it adds nothing to the lexical leg.
func Header(path, title, heading string, part, parts int) string {
	h := path + " · " + title
	if heading != "" {
		h += " · " + heading
	}
	if parts > 1 {
		h += " · part " + strconv.Itoa(part+1) + "/" + strconv.Itoa(parts)
	}
	return clip(h, maxHeader)
}

func validPath(p string) bool {
	return len(p) <= maxPath && fs.ValidPath(p) && strings.Contains(p, "/") &&
		strings.EqualFold(path.Ext(p), ".md") && utf8.ValidString(p) &&
		!strings.ContainsFunc(p, func(r rune) bool { return r == '#' || r < 0x20 || r == 0x7f })
}

func validSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool { return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') })
}

// defaultTitle is the first heading, else the file name without .md.
func defaultTitle(p string, secs []mdchunk.Section) string {
	for _, s := range secs {
		if s.Heading && s.Title != "" {
			return clipRunes(s.Title, maxTitle)
		}
	}
	return clipRunes(strings.TrimSuffix(path.Base(p), path.Ext(p)), maxTitle)
}

// clip cuts s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func dedup(ts []string, max int) []string {
	seen := make(map[string]bool, len(ts))
	out := make([]string, 0, min(len(ts), max))
	for _, t := range ts {
		if !seen[t] && len(out) < max {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// Lexical runs the OR query for text over the given scopes: the raw leg,
// superseded sections included.
func (s Service) Lexical(ctx context.Context, text string, scopes []string, limit int) ([]domain.LexicalHit, error) {
	return s.Query(ctx, domain.LexicalQuery{Text: text, Scopes: scopes, Limit: limit, Superseded: true})
}

// Query validates q, tokenizes its text and runs it, under q.Roots or the
// allowlist now.
func (s Service) Query(ctx context.Context, q domain.LexicalQuery) ([]domain.LexicalHit, error) {
	text, scopes, limit := q.Text, q.Scopes, q.Limit
	switch {
	case len(text) > maxQuery || !utf8.ValidString(text) || strings.ContainsRune(text, 0):
		return nil, fmt.Errorf("%w: query: UTF-8 without NUL, at most %d bytes", ErrInvalid, maxQuery)
	case len(scopes) == 0 || len(scopes) > maxScopes:
		return nil, fmt.Errorf("%w: scopes: want 1-%d", ErrInvalid, maxScopes)
	case limit < 1 || limit > max(MaxLimit, min(s.Limit, DeepLimit)):
		return nil, fmt.Errorf("%w: limit: want 1-%d", ErrInvalid, max(MaxLimit, min(s.Limit, DeepLimit)))
	}
	for _, sc := range scopes {
		if !domain.ValidScope(sc) {
			return nil, fmt.Errorf("%w: scope %q", ErrInvalid, sc)
		}
	}
	q.Idents = ident.Tokens(text)
	for _, w := range strings.Fields(strings.ToLower(text)) { // a type tag is no identifier shape
		if t, ok := strings.CutPrefix(w, "type:"); ok && typeRe.MatchString(t) {
			q.Idents = append(q.Idents, w)
		}
	}
	if q.Roots == nil {
		q.Roots = s.Allowed()
	}
	hits, err := s.Search.SearchLexical(ctx, q)
	if err != nil {
		return nil, err
	}
	// A root since removed from the allowlist, or given another scope, left
	// rows the doc route now refuses to fix: they stay unreadable.
	return slices.DeleteFunc(hits, func(h domain.LexicalHit) bool { return !q.Roots.Readable(h.Path, h.Scope) }), nil
}

// leadLines is how far below a heading a status marker is looked for.
const leadLines = 8

// sectionStatus reads what each section says about itself and applies it
// down the heading tree: a marker under a heading covers its sub-sections,
// one in the frontmatter or the text before the first heading covers the
// file.
func sectionStatus(meta mdchunk.Meta, secs []mdchunk.Section) []string {
	out := make([]string, len(secs))
	file := metaStatus(meta)
	under := map[string]string{} // heading path → its status
	for i, sec := range secs {
		st := worse(file, markedStatus(sec))
		if !sec.Heading {
			file = st
		}
		for n := 1; n < len(sec.Path); n++ {
			st = worse(st, under[strings.Join(sec.Path[:n], "\x00")])
		}
		if sec.Heading {
			under[strings.Join(sec.Path, "\x00")] = st
		}
		out[i] = st
	}
	return out
}

// metaStatus reads the frontmatter: status:, a superseded_by: that names
// something, or a description that starts with "superseded".
func metaStatus(m mdchunk.Meta) string {
	low := func(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
	st := statusWord(low(m.Field("status")))
	switch by := low(m.Field("superseded_by")); {
	case by != "" && by != "null" && by != "~" && by != "[]" && by != "none", startsWord(low(m.Description), "superseded"):
		st = domain.DocSuperseded
	}
	return st
}

// statusWord is the status a "status:" value names.
func statusWord(v string) string {
	switch {
	case startsWord(v, "superseded", "deprecated", "obsolete"):
		return domain.DocSuperseded
	case startsWord(v, "proposal", "proposed", "draft"):
		return domain.DocProposed
	}
	return domain.DocActive
}

func worse(a, b string) string {
	rank := map[string]int{domain.DocProposed: 1, domain.DocSuperseded: 2}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// markedStatus finds a status marker in a section's first lines: a line
// that starts with "superseded" (a banner), or "Status: <word>". Markdown
// emphasis and quote marks around it are ignored. "Supersedes X" and "superseded in
// part" are not markers, and neither is a table row or a fenced block: a
// cell or a quoted example that starts with the word says nothing about
// the section.
func markedStatus(sec mdchunk.Section) string {
	lines := strings.Split(sec.Text, "\n")
	if sec.Heading && len(lines) > 0 {
		lines = lines[1:]
	}
	st, seen, fence := domain.DocActive, 0, false
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "```") || strings.HasPrefix(l, "~~~") {
			fence = !fence
			continue
		}
		table := strings.HasPrefix(l, "|")
		l = strings.ToLower(strings.Trim(l, " \t\r>*_`#-"))
		if l == "" {
			continue
		}
		if seen++; seen > leadLines {
			break
		}
		if fence || table {
			continue
		}
		if v, ok := strings.CutPrefix(l, "status"); ok {
			if v, ok = strings.CutPrefix(strings.TrimLeft(v, " *_"), ":"); ok {
				st = worse(st, statusWord(strings.TrimLeft(v, " *_\"'`")))
			}
			continue
		}
		if startsWord(l, "superseded") {
			st = worse(st, domain.DocSuperseded)
		}
	}
	return st
}

// startsWord: s starts with one of words, not as the head of a longer word.
func startsWord(s string, words ...string) bool {
	for _, w := range words {
		if rest, ok := strings.CutPrefix(s, w); ok && (rest == "" || rest[0] < 'a' || rest[0] > 'z') {
			return !strings.HasPrefix(rest, " in part")
		}
	}
	return false
}
