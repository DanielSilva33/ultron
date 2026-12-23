package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Memory kinds: a closed enum. An episode is immutable.
const (
	KindDecision   = "decision"
	KindFact       = "fact"
	KindPreference = "preference"
	KindLesson     = "lesson"
	KindProcedure  = "procedure"
	KindEpisode    = "episode"
)

const (
	MemoryActive     = "active"
	MemorySuperseded = "superseded"
	MemoryRetired    = "retired"

	// TierRecord is searchable and never instruction-bearing: the only tier
	// a bearer-only write can reach.
	TierRecord = "record"
	// OriginImport: restored from an export folder, which proves nothing
	// about who wrote the memory first.
	OriginImport = "import"

	LinkSupersedes = "supersedes"

	MemoryTitleMax    = 120
	MemoryEvidenceMax = 200
	memoryListMax     = 16
)

var (
	memoryKinds    = []string{KindDecision, KindFact, KindPreference, KindLesson, KindProcedure, KindEpisode}
	memoryOrigins  = []string{"operator", "orchestrator", "agent", "harvester", OriginImport}
	memoryTiers    = []string{"operator", "curated", TierRecord, "quarantined"}
	memoryStatuses = []string{"proposed", MemoryActive, MemorySuperseded, "rejected", MemoryRetired}
	memoryLinks    = []string{LinkSupersedes, "duplicate_of", "derived_from", "relates_to", "contradicts"}

	memoryIDRE    = regexp.MustCompile(`^mem_[0-9A-HJKMNP-TV-Z]{26}$`)
	memoryScopeRE = regexp.MustCompile(`^((project|shared):[a-z0-9][a-z0-9._-]{0,63}|global)$`)
	memoryLangRE  = regexp.MustCompile(`^[a-z]{2}(-[A-Z]{2})?$`)
	memoryRunRE   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
	memoryItemRE  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	// path@<git sha>[:L<a>[-L<b>]]: a git ref, never a hook or tool name.
	memoryRefRE    = regexp.MustCompile(`^([^@[:cntrl:]]{1,200})@[0-9a-f]{7,64}(:L[0-9]{1,7}(-L[0-9]{1,7})?)?$`)
	memoryTagRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)
	memoryAuthorRE = regexp.MustCompile(`^class:(edge|agent|operator)$`)
	memoryHashRE   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ErrInvalidMemory wraps every validation failure. Messages name the field,
// never its content.
var ErrInvalidMemory = errors.New("invalid memory")

// ErrMemoryLine: the projector refuses a journal line, because the service
// that writes the journal could not have written it over those rows.
var ErrMemoryLine = errors.New("memory: a line the service did not write")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidMemory, fmt.Sprintf(format, a...))
}

// MemoryLink is an outgoing link, kept with the memory it starts from.
type MemoryLink struct {
	Kind string `json:"kind"`
	To   string `json:"to"`
}

// Memory is one journal record and one row. Field order is the canonical
// encoding: JSON() bytes are what the journal digests and the row hash sums.
// Usage counters (hits, last_used_at) are not journaled and not here.
type Memory struct {
	ID     string `json:"id"`
	Kind   string `json:"kind"`
	Scope  string `json:"scope"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Lang   string `json:"lang"`
	Origin string `json:"origin"` // immutable; an edit is a new memory that supersedes
	// ClaimedOrigin: on an import, the origin its export file named. A
	// claim for display, never read for authority. Immutable.
	ClaimedOrigin string `json:"claimed_origin,omitempty"`
	Tier          string `json:"tier"`
	Status        string `json:"status"`
	// Attested is true only when a write is proven to come from a human.
	// Nothing sets it yet: a bearer token proves no one.
	Attested        bool       `json:"attested"`
	AuthorPrincipal string     `json:"author_principal"` // class:<token class>, set by the brain
	SourceRunID     string     `json:"source_run_id,omitempty"`
	SourceItem      string     `json:"source_item,omitempty"`
	SourceRef       string     `json:"source_ref,omitempty"`
	Evidence        string     `json:"evidence,omitempty"`
	RecordedAt      time.Time  `json:"recorded_at"`
	ValidFrom       time.Time  `json:"valid_from"`
	ValidTo         *time.Time `json:"valid_to,omitempty"`
	VerifiedAt      *time.Time `json:"verified_at,omitempty"`
	SupersededBy    string     `json:"superseded_by,omitempty"`
	Tags            []string   `json:"tags,omitempty"`
	Paths           []string   `json:"paths,omitempty"`
	Pinned          bool       `json:"pinned,omitempty"`
	AnchorPath      string     `json:"anchor_path,omitempty"`
	AnchorHash      string     `json:"anchor_hash,omitempty"`
	// Suspicious: the injection lint hit at write time. Immutable.
	Suspicious bool         `json:"suspicious,omitempty"`
	Links      []MemoryLink `json:"links,omitempty"`
}

// MemoryTime is the precision every memory time is kept at: UTC, at the
// microsecond Postgres stores, so a row reads back byte-identical.
func MemoryTime(t time.Time) time.Time { return t.UTC().Truncate(time.Microsecond) }

func memoryTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := MemoryTime(*t)
	return &v
}

// Canon returns m in canonical form: times normalised, lists sorted and
// de-duplicated, empty lists nil.
func (m Memory) Canon() Memory {
	m.RecordedAt, m.ValidFrom = MemoryTime(m.RecordedAt), MemoryTime(m.ValidFrom)
	m.ValidTo, m.VerifiedAt = memoryTimePtr(m.ValidTo), memoryTimePtr(m.VerifiedAt)
	m.Tags, m.Paths = sortedSet(m.Tags), sortedSet(m.Paths)
	links := slices.Clone(m.Links)
	slices.SortFunc(links, func(a, b MemoryLink) int {
		return strings.Compare(a.Kind+"\x00"+a.To, b.Kind+"\x00"+b.To)
	})
	if m.Links = slices.Compact(links); len(m.Links) == 0 {
		m.Links = nil
	}
	return m
}

func sortedSet(xs []string) []string {
	if len(xs) == 0 {
		return nil
	}
	out := slices.Clone(xs)
	slices.Sort(out)
	return slices.Compact(out)
}

// JSON is the canonical encoding of m.
func (m Memory) JSON() []byte {
	b, err := json.Marshal(m.Canon())
	if err != nil {
		panic(err) // no field can fail to encode
	}
	return b
}

// MemoryBodyMax is the body cap of a kind, in characters.
func MemoryBodyMax(kind string) int {
	switch kind {
	case KindLesson, KindFact, KindPreference:
		return 600
	}
	return 2000
}

// ValidMemoryID reports whether id has the mem_<ULID> shape.
func ValidMemoryID(id string) bool { return memoryIDRE.MatchString(id) }

// MemoryContentHash is the dedup key: the body lower-cased with every run of
// whitespace made one space.
func MemoryContentHash(body string) []byte {
	h := sha256.Sum256([]byte(strings.Join(strings.Fields(strings.ToLower(body)), " ")))
	return h[:]
}

// MemoryText is one free-text field of a memory, for the secret scanner.
type MemoryText struct{ Field, Value string }

// Texts lists every field that carries caller text.
func (m Memory) Texts() []MemoryText {
	out := []MemoryText{{"scope", m.Scope}, {"title", m.Title}, {"body", m.Body}, {"evidence", m.Evidence}, {"source_run_id", m.SourceRunID},
		{"source_item", m.SourceItem}, {"source_ref", memoryRefRE.ReplaceAllString(m.SourceRef, "$1")}, {"anchor_path", m.AnchorPath}}
	for _, t := range m.Tags {
		out = append(out, MemoryText{"tags", t})
	}
	for _, p := range m.Paths {
		out = append(out, MemoryText{"paths", p})
	}
	return out
}

func control(r rune) bool { return r < 0x20 || r >= 0x7f && r <= 0x9f }

func oneLine(field, s string, max int) error {
	switch {
	case !utf8.ValidString(s):
		return invalid("%s is not UTF-8", field)
	case utf8.RuneCountInString(s) > max:
		return invalid("%s is over %d characters", field, max)
	case strings.IndexFunc(s, control) >= 0:
		return invalid("%s holds a control character", field)
	}
	return nil
}

// Validate mirrors every CHECK of the memory table and adds the rules SQL
// does not hold. It runs before the journal is touched: a line the database
// would refuse could never be replayed.
func (m Memory) Validate() error {
	switch {
	case !ValidMemoryID(m.ID):
		return invalid("id is not mem_<ULID>")
	case !slices.Contains(memoryKinds, m.Kind):
		return invalid("kind: want one of %s", strings.Join(memoryKinds, ", "))
	case !memoryScopeRE.MatchString(m.Scope):
		return invalid("scope: want project:<slug>, shared:<group> or global")
	case !memoryLangRE.MatchString(m.Lang):
		return invalid("lang: want a code like en or pt-BR")
	case !slices.Contains(memoryOrigins, m.Origin):
		return invalid("origin")
	case m.ClaimedOrigin != "" && (m.Origin != OriginImport || m.ClaimedOrigin == OriginImport || !slices.Contains(memoryOrigins, m.ClaimedOrigin)):
		return invalid("claimed_origin: only an import has one")
	case !slices.Contains(memoryTiers, m.Tier):
		return invalid("tier")
	case !slices.Contains(memoryStatuses, m.Status):
		return invalid("status")
	case !memoryAuthorRE.MatchString(m.AuthorPrincipal):
		return invalid("author_principal")
	case strings.TrimSpace(m.Title) == "":
		return invalid("title is empty")
	case strings.TrimSpace(m.Body) == "":
		return invalid("body is empty")
	case !utf8.ValidString(m.Body):
		return invalid("body is not UTF-8")
	case utf8.RuneCountInString(m.Body) > MemoryBodyMax(m.Kind):
		return invalid("body is over %d characters for a %s", MemoryBodyMax(m.Kind), m.Kind)
	case strings.IndexFunc(m.Body, func(r rune) bool { return control(r) && r != '\n' && r != '\t' }) >= 0:
		return invalid("body holds a control character")
	case m.SourceRunID != "" && !memoryRunRE.MatchString(m.SourceRunID):
		return invalid("source_run_id")
	case m.SourceItem != "" && !memoryItemRE.MatchString(m.SourceItem):
		return invalid("source_item")
	case m.SourceRef != "" && !memoryRefRE.MatchString(m.SourceRef):
		return invalid("source_ref: want path@<git sha>[:L<a>-L<b>]")
	case m.AnchorHash != "" && !memoryHashRE.MatchString(m.AnchorHash):
		return invalid("anchor_hash: want a sha256 in hex")
	case (m.AnchorHash == "") != (m.AnchorPath == ""):
		return invalid("anchor_path and anchor_hash go together")
	case m.RecordedAt.IsZero() || m.ValidFrom.IsZero():
		return invalid("recorded_at and valid_from are required")
	case m.ValidTo != nil && m.ValidTo.Before(m.ValidFrom):
		return invalid("valid_to is before valid_from")
	case m.SupersededBy != "" && (!ValidMemoryID(m.SupersededBy) || m.SupersededBy == m.ID || m.Status != MemorySuperseded):
		return invalid("superseded_by")
	case m.Status == MemoryActive && m.ValidTo != nil:
		return invalid("valid_to: an active memory has none")
	case (m.Status == MemorySuperseded || m.Status == MemoryRetired) && m.ValidTo == nil:
		return invalid("valid_to: a superseded or retired memory has one")
	case len(m.Tags) > memoryListMax || len(m.Paths) > memoryListMax || len(m.Links) > memoryListMax:
		return invalid("over %d tags, paths or links", memoryListMax)
	}
	for _, f := range []struct {
		name, v string
		max     int
	}{{"title", m.Title, MemoryTitleMax}, {"evidence", m.Evidence, MemoryEvidenceMax}, {"anchor_path", m.AnchorPath, 512}} {
		if err := oneLine(f.name, f.v, f.max); err != nil {
			return err
		}
	}
	for _, t := range m.Tags {
		if !memoryTagRE.MatchString(t) {
			return invalid("tags: want lower-case words of up to 32 characters")
		}
	}
	for _, p := range m.Paths {
		if err := oneLine("paths", p, 200); err != nil || p == "" {
			return invalid("paths: want globs of 1 to 200 characters")
		}
	}
	for _, l := range m.Links {
		if !slices.Contains(memoryLinks, l.Kind) || !ValidMemoryID(l.To) || l.To == m.ID {
			return invalid("links")
		}
	}
	return nil
}

// MemoryOp is one journal line as the projection applies it. Rec is nil for
// a forget, a purge, and a line whose record was purged.
type MemoryOp struct {
	Seq       int64
	At        time.Time
	Op        string
	ID        string
	Ref       string
	Rec       *Memory
	Review    *MemoryReview // a flag
	Tier      string        // an accept: the tier the proposal lands in
	Prev, Sum string
}

// MemoryRowHash sums the canonical encoding of every row, in id order. It
// leaves out seq, so a store rebuilt by import (new seqs) hashes the same.
func MemoryRowHash(rows []Memory) string {
	rows = slices.Clone(rows)
	slices.SortFunc(rows, func(a, b Memory) int { return strings.Compare(a.ID, b.ID) })
	h := sha256.New()
	for _, m := range rows {
		h.Write(m.JSON())
		h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// NewMemoryID builds mem_<ULID>: 48 bits of Unix milliseconds, then 80 bits
// read from entropy.
func NewMemoryID(now time.Time, entropy io.Reader) (string, error) {
	var b [16]byte
	ms := uint64(now.UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	if _, err := io.ReadFull(entropy, b[6:]); err != nil {
		return "", err
	}
	// 128 bits as 26 base32 digits, most significant first (2 pad bits).
	out := make([]byte, 26)
	var acc, bits uint
	n := 25
	for i := 15; i >= 0; i-- {
		acc |= uint(b[i]) << bits
		bits += 8
		for bits >= 5 {
			out[n] = crockford[acc&31]
			acc >>= 5
			bits -= 5
			n--
		}
	}
	out[0] = crockford[acc&31]
	return "mem_" + string(out), nil
}

// MemoryFirstDivergence compares the rows a store holds with the rows its
// journal makes, both in id order, and names the first difference as
// "<id>: <what>", or "". It names a field, never a value.
func MemoryFirstDivergence(have, want []Memory) string {
	i, j := 0, 0
	for i < len(have) || j < len(want) {
		switch {
		case j == len(want) || i < len(have) && have[i].ID < want[j].ID:
			return have[i].ID + ": in the database, not in the journal"
		case i == len(have) || want[j].ID < have[i].ID:
			return want[j].ID + ": in the journal, not in the database"
		}
		var h, w map[string]json.RawMessage
		_ = json.Unmarshal(have[i].JSON(), &h)
		_ = json.Unmarshal(want[j].JSON(), &w)
		keys := make([]string, 0, len(h)+len(w))
		for k := range h {
			keys = append(keys, k)
		}
		for k := range w {
			if _, ok := h[k]; !ok {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			if string(h[k]) != string(w[k]) {
				return have[i].ID + ": " + k
			}
		}
		i, j = i+1, j+1
	}
	return ""
}

// ValidMemoryRun reports whether s may be a memory's source run.
func ValidMemoryRun(s string) bool { return memoryRunRE.MatchString(s) }

var uuidRE = regexp.MustCompile(`^[0-9A-Fa-f]{8}(-[0-9A-Fa-f]{4}){3}-[0-9A-Fa-f]{12}$`)

// RunName is what a memory, an item's claim or proposal and a signal's evidence
// keep of the run they come from: the first group of a UUID, as Claude Code
// names a session, and all of any other id. A whole UUID may as well be a
// vendor's token, so the scanner refuses one there.
func RunName(id string) string {
	if uuidRE.MatchString(id) {
		return id[:8]
	}
	return id
}
