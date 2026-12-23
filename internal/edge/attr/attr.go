// Package attr splits each API call's input context into source classes
// by rebuilding its chain of messages. Claude Code 2.1.339+ logs every
// request as api-request-shape (system blocks + tool schemas), api-request
// (base, keep, tail of message hashes) and api-request-blob (wire-only
// messages); a call's context is chain(base)[:keep] + tail. These records are
// undocumented harness internals, so every surprise degrades the call to
// domain.CtxNone and never fails the reader. Text is read in memory only:
// what leaves is ten integer counts per call.
package attr

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// tokensPerByte maps class bytes to tokens. Fitted once, offline,
// by weighted least squares, leave-one-session-out, on
// 3 sessions / 10k calls: prose 0.417, tool JSON 0.298, file reads 0.446,
// other tool output 0.414, assistant 0.329; an image costs 1088 tokens.
// Recalibrate per model family; never fitted at runtime.
var tokensPerByte = [domain.NumCtxClasses]float64{
	domain.CtxSystem: 0.417, domain.CtxTools: 0.298, domain.CtxClaudeMD: 0.417, domain.CtxSkills: 0.417,
	domain.CtxLessons: 0.417, domain.CtxFileRead: 0.446, domain.CtxToolOutput: 0.414, domain.CtxBrief: 0.417,
	domain.CtxHandback: 0.417, domain.CtxAssistant: 0.329,
}

// TokensPerByte is the fitted tokens per byte of class c.
func TokensPerByte(c domain.CtxClass) float64 { return tokensPerByte[c] }

const tokensPerImage = 1088

// Bounds on one file's state. The spike data (10k requests) shows base is
// always the previous request of its querySource, so one chain per source is
// all a rebuild needs; past these caps the file degrades to CtxNone.
const (
	maxSources = 32
	maxProbes  = 4096
)

// maxMessages caps msgs and each per-message side map (a var for tests).
var maxMessages = 1 << 18

// minResolved is the share of a chain's computed hashes (all but blob
// hashes, which the record names) that must resolve to a logged message,
// else the call degrades: the gap and file-order fills are method D, -3..-15%
// in the spike. A changed hash scheme resolves 0. On 3 real sessions (11k
// calls) 0.27-0.44% of calls resolve 0, none resolve 1-9%, p1 is 20-66%.
const minResolved = 0.10

// minVersion is the first harness that logs the request records.
var minVersion = [3]int{2, 1, 339}

var attachClass = map[string]domain.CtxClass{
	"instructions": domain.CtxClaudeMD, "nested_memory": domain.CtxClaudeMD,
	"skill_listing": domain.CtxSkills, "invoked_skills": domain.CtxSkills,
	"deferred_tools_delta": domain.CtxTools, "mcp_instructions_delta": domain.CtxTools, "agent_listing_delta": domain.CtxTools,
}

var (
	lessonsPath = regexp.MustCompile(`(/lessons/|AGENT_LESSONS)`)
	skillPath   = regexp.MustCompile(`(/skills/|SKILL\.md)`)
	memoryPath  = regexp.MustCompile(`(CLAUDE\.md|MEMORY\.md)$`)
	catHead     = regexp.MustCompile(`^\s*(cat|sed|head|tail)\s`)
)

type key = [32]byte

type vec struct {
	b   [domain.NumCtxClasses]int64
	img int64
}

func (v *vec) add(o vec) {
	for i, n := range o.b {
		v.b[i] += n
	}
	v.img += o.img
}

type message struct {
	assistant, blob bool
	v               vec
}

type request struct {
	id, source, shape string
	chain             []key
	bad               bool
}

type probe struct {
	text  string
	class domain.CtxClass
	size  int64
}

type pending struct {
	id, ref string
	blocks  []any
}

// File attributes one transcript, fed its lines in file order.
type File struct {
	// Tier resolves a cwd; a path-bearing signal (lessons, CLAUDE.md, SKILL.md
	// reads) only counts on a tier that allows paths. Nil means telemetry.
	Tier func(cwd string) domain.Tier
	// Offset is the byte offset fed so far, kept by the reader: a reader that
	// starts elsewhere primes a fresh File from byte 0 first.
	Offset int64

	cwd          string
	misses       map[string]int
	lastMiss     string
	broken       string       // why the file degraded for good; empty while healthy
	oversized    bool         // a line was skipped unread
	suspect      map[key]bool // hashes first named unresolved after a skip: that line may be one
	resolved     [101]int64
	shapes       map[string][2]int64
	msgs         map[key]message
	asstOf       map[key]string // assistant message hash -> id ("" for an unmatched wire copy)
	asstVec      map[string]vec
	blockOwner   map[string]string // tool_use id or signature digest -> assistant id
	toolClass    map[string]domain.CtxClass
	gap          map[string]*vec // user content after an assistant, in file order
	order        map[string][]string
	pos          map[string]int
	latest       []request // one per querySource, most recent last
	probes       []probe
	firstUser    *key
	cur          string
	pend, closed *pending
	last         struct {
		id  string
		ctx *domain.Ctx
	}
}

// New returns an empty File.
func New(tier func(string) domain.Tier) *File {
	return &File{Tier: tier, shapes: map[string][2]int64{}, msgs: map[key]message{}, asstOf: map[key]string{},
		asstVec: map[string]vec{}, blockOwner: map[string]string{}, toolClass: map[string]domain.CtxClass{},
		gap: map[string]*vec{}, order: map[string][]string{}, pos: map[string]int{}}
}

// Broken says why the file stopped attributing, or "" if it did not.
func (f *File) Broken() string { return f.broken }

// Skip records a line the reader could not feed (over its size cap). Later
// calls whose chain holds a hash first named after it, still unresolved,
// degrade: it may be that line. A hole from before the skip cannot be it.
func (f *File) Skip() { f.oversized = true }

// Resolved is a histogram of the calls by the percent of their computed
// chain hashes that resolved (index 0..100, floor).
func (f *File) Resolved() [101]int64 { return f.resolved }

type rec struct {
	Type      string          `json:"type"`
	Cwd       string          `json:"cwd"`
	Version   string          `json:"version"`
	ShapeHash string          `json:"shapeHash"`
	Shape     json.RawMessage `json:"shape"`
	Hash      string          `json:"hash"`
	Message   json.RawMessage `json:"message"`
	ID        string          `json:"id"`
	Base      string          `json:"base"`
	Keep      *int            `json:"keep"`
	Tail      []string        `json:"tail"`
	Source    string          `json:"querySource"`
	Meta      bool            `json:"isMeta"`
	Compact   bool            `json:"isCompactSummary"`
	Ref       string          `json:"requestRef"`
	Attach    *struct {
		Type string `json:"type"`
	} `json:"attachment"`
	Rendered []struct {
		Content any `json:"content"`
	} `json:"rendered"`
}

// Feed consumes one line. For an assistant line it returns the call's
// attribution: nil when the line is not a call, CtxNone when the chain cannot
// be rebuilt. A panic inside degrades the file instead of the reader.
func (f *File) Feed(line []byte) (out *domain.Ctx) {
	defer func() {
		if r := recover(); r != nil {
			why := "panic"
			if e, ok := r.(runtime.Error); ok {
				why += ": " + e.Error() // a runtime error carries no transcript text
			}
			f.degrade(why)
			out = f.miss("panic")
		}
	}()
	var r rec
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	if d.Decode(&r) != nil {
		return nil
	}
	if r.Cwd != "" {
		f.cwd = r.Cwd
	}
	if f.broken != "" {
		f.free()
		if r.Type == "assistant" {
			return f.brokenCall(r)
		}
		return nil
	}
	defer f.bound()
	if r.Type != "assistant" {
		f.flush()
	}
	switch r.Type {
	case "api-request-shape":
		f.shape(r)
	case "api-request-blob":
		f.blob(r)
	case "api-request":
		f.request(r)
	case "user":
		f.user(r)
	case "attachment":
		f.attachment(r)
	case "assistant":
		return f.assistant(r)
	}
	return nil
}

func none() *domain.Ctx { return &domain.Ctx{Method: domain.CtxNone} }

// Misses counts the calls degraded to CtxNone, by reason.
func (f *File) Misses() map[string]int { return f.misses }

func (f *File) miss(why string) *domain.Ctx {
	if f.misses == nil {
		f.misses = map[string]int{}
	}
	f.misses[why]++
	f.lastMiss = why
	return none()
}

// LastMiss is the reason of the latest call degraded to none.
func (f *File) LastMiss() string { return f.lastMiss }

// degrade breaks the file for good: later calls are none.
func (f *File) degrade(why string) {
	if f.broken == "" {
		f.broken = why
	}
}

// free drops a broken file's state.
func (f *File) free() {
	f.shapes, f.msgs, f.asstOf, f.asstVec, f.blockOwner, f.toolClass = nil, nil, nil, nil, nil, nil
	f.gap, f.order, f.pos, f.latest, f.probes, f.pend, f.closed, f.suspect = nil, nil, nil, nil, nil, nil, nil, nil
}

// bound caps the per-message side maps as remember caps msgs.
func (f *File) bound() {
	if f.broken == "" && max(len(f.asstVec), len(f.blockOwner), len(f.toolClass), len(f.gap), len(f.suspect)) > maxMessages {
		f.degrade("state cap")
	}
}

// brokenCall answers each call of a broken file once, with none.
func (f *File) brokenCall(r rec) *domain.Ctx {
	var m struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(r.Message, &m) != nil || m.ID == "" {
		return nil
	}
	if f.last.id != m.ID {
		f.last.id, f.last.ctx = m.ID, f.miss("broken: "+f.broken)
	}
	return f.last.ctx
}

func (f *File) remember(h key, m message) {
	if len(f.msgs) >= maxMessages {
		f.degrade("message cap")
		return
	}
	f.msgs[h] = m
}

func (f *File) shape(r rec) {
	var s struct {
		System []struct {
			Text string `json:"text"`
		} `json:"system"`
		Tools json.RawMessage `json:"tools"`
	}
	if r.ShapeHash == "" || json.Unmarshal(r.Shape, &s) != nil {
		return // an unreadable shape is missing: its requests degrade
	}
	var sys int64
	for _, b := range s.System {
		sys += int64(len(b.Text))
	}
	tools := int64(2) // "[]"
	if len(s.Tools) > 0 && string(s.Tools) != "null" {
		tools = pyLen(s.Tools)
	}
	f.shapes[r.ShapeHash] = [2]int64{sys, tools}
}

func decodeMessage(raw json.RawMessage) (role string, content any, ok bool) {
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if d.Decode(&m) != nil || m == nil {
		return "", nil, false
	}
	role, _ = m["role"].(string)
	return role, m["content"], role != ""
}

func (f *File) blob(r rec) {
	h, err := hexKey(r.Hash)
	role, content, ok := decodeMessage(r.Message)
	if err != nil || !ok {
		return
	}
	// A hash also computed from a logged line stays computed (resolution).
	old, had := f.msgs[h]
	blob := !had || old.blob
	if role == "assistant" {
		f.remember(h, message{assistant: true, blob: blob, v: assistantVec(content)})
		owner := ""
		if bs, ok := content.([]any); ok {
			for _, b := range bs {
				if k := blockKey(b); k != "" && f.blockOwner[k] != "" {
					owner = f.blockOwner[k]
					break
				}
			}
		}
		f.asstOf[h] = owner
		return
	}
	f.remember(h, message{blob: blob, v: f.userVec(h, content, false)})
}

func hexKey(s string) (key, error) {
	var k key
	b, err := hex.DecodeString(s)
	if err == nil && len(b) != len(k) {
		err = fmt.Errorf("hash length %d", len(b))
	}
	copy(k[:], b)
	return k, err
}

// supported reports whether v is a harness version that logs request
// records in the shape this package reads.
func supported(v string) bool {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return false
	}
	var n [3]int
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil {
			return false
		}
		n[i] = x
	}
	if n[0] != minVersion[0] {
		return false // another major may change the records: degrade, never guess
	}
	return n[1] > minVersion[1] || n[1] == minVersion[1] && n[2] >= minVersion[2]
}

func (f *File) request(r rec) {
	q := request{id: r.ID, source: r.Source, shape: r.ShapeHash}
	if r.ID == "" || r.Keep == nil || *r.Keep < 0 || r.Tail == nil || !supported(r.Version) {
		q.bad = true
	}
	var base []key
	if !q.bad && r.Base != "" {
		b := f.byID(r.Base)
		if b == nil || b.bad {
			q.bad = true
		} else {
			base = b.chain
		}
	}
	if !q.bad && *r.Keep > len(base) {
		q.bad = true // a chain longer than its base: never rebuild a truncated one
	}
	if !q.bad {
		keep := *r.Keep
		q.chain = make([]key, keep, keep+len(r.Tail))
		copy(q.chain, base[:keep])
		for _, t := range r.Tail {
			h, err := hexKey(t)
			if err != nil {
				q.bad = true
				break
			}
			q.chain = append(q.chain, h)
		}
	}
	if q.bad {
		q.chain = nil
	}
	if f.oversized && !q.bad {
		for _, h := range q.chain[*r.Keep:] {
			if _, ok := f.msgs[h]; !ok {
				if f.suspect == nil {
					f.suspect = map[key]bool{}
				}
				f.suspect[h] = true
			}
		}
	}
	for i, l := range f.latest {
		if l.source == q.source {
			f.latest = append(f.latest[:i], f.latest[i+1:]...)
			break
		}
	}
	if len(f.latest) >= maxSources {
		f.latest = f.latest[1:]
	}
	f.latest = append(f.latest, q)
}

func (f *File) byID(id string) *request {
	for i := range f.latest {
		if f.latest[i].id == id {
			return &f.latest[i]
		}
	}
	return nil
}

func blockKey(b any) string {
	m, _ := b.(map[string]any)
	if id, _ := m["id"].(string); id != "" {
		return id
	}
	if sig, _ := m["signature"].(string); sig != "" {
		h := sha256.Sum256([]byte(sig))
		return "sig:" + hex.EncodeToString(h[:16])
	}
	return ""
}

func (f *File) assistant(r rec) *domain.Ctx {
	var m struct {
		ID      string `json:"id"`
		Content []any  `json:"content"`
	}
	d := json.NewDecoder(bytes.NewReader(r.Message))
	d.UseNumber()
	if d.Decode(&m) != nil || m.ID == "" {
		return nil
	}
	if f.pend != nil && f.pend.id != m.ID {
		f.flush()
	}
	if f.pend == nil && f.closed != nil && f.closed.id == m.ID {
		f.pend = f.closed // a block logged after another line: reopen, never split
	}
	first := false
	if f.pend == nil {
		if _, seen := f.asstVec[m.ID]; !seen {
			first = true
			f.cur = m.ID
			f.gap[m.ID] = &vec{}
		}
		f.pend = &pending{id: m.ID, ref: r.Ref}
	}
	paths := f.pathsAllowed()
	for _, b := range m.Content {
		f.pend.blocks = append(f.pend.blocks, b)
		bm, _ := b.(map[string]any)
		if t, _ := bm["type"].(string); t == "tool_use" {
			if id, _ := bm["id"].(string); id != "" {
				name, _ := bm["name"].(string)
				in, _ := bm["input"].(map[string]any)
				f.toolClass[id] = toolClass(name, in, paths)
			}
		}
	}
	if first {
		f.last.id, f.last.ctx = m.ID, f.attribute(r.Ref)
		src := f.sourceOf(r.Ref)
		f.pos[m.ID] = len(f.order[src])
		f.order[src] = append(f.order[src], m.ID)
	}
	if f.last.id == m.ID {
		return f.last.ctx
	}
	return nil // seen before, its row already carries the first answer
}

func (f *File) sourceOf(ref string) string {
	if q := f.byID(ref); q != nil {
		return q.source
	}
	return ""
}

// flush closes the assistant message being logged block by block: its full
// and thinking-stripped forms are both hashes a later chain may name.
func (f *File) flush() {
	p := f.pend
	if p == nil {
		return
	}
	f.pend, f.closed = nil, p
	noThink := make([]any, 0, len(p.blocks))
	for _, b := range p.blocks {
		if bm, _ := b.(map[string]any); bm["type"] != "thinking" {
			noThink = append(noThink, b)
		}
		if k := blockKey(b); k != "" {
			f.blockOwner[k] = p.id
		}
	}
	full := assistantVec(p.blocks)
	f.asstVec[p.id] = full
	for _, c := range [][]any{p.blocks, noThink} {
		h := msgHash("assistant", c)
		f.remember(h, message{assistant: true, v: assistantVec(c)})
		f.asstOf[h] = p.id
	}
}

func (f *File) pathsAllowed() bool {
	if f.Tier == nil || !strings.HasPrefix(f.cwd, "/") {
		return false
	}
	t := f.Tier(f.cwd)
	return t == domain.TierStandard || t == domain.TierFull
}

func toolClass(name string, in map[string]any, paths bool) domain.CtxClass {
	path, _ := in["file_path"].(string)
	if path == "" {
		path, _ = in["path"].(string)
	}
	cmd, _ := in["command"].(string)
	switch {
	case name == "Agent" || name == "Task":
		return domain.CtxHandback
	case name == "Skill":
		return domain.CtxSkills
	}
	if paths {
		switch {
		case name == "Read" && lessonsPath.MatchString(path),
			name == "Bash" && lessonsPath.MatchString(cmd) && catHead.MatchString(cmd):
			return domain.CtxLessons
		case name == "Read" && memoryPath.MatchString(path):
			return domain.CtxClaudeMD
		case name == "Read" && skillPath.MatchString(path):
			return domain.CtxSkills
		}
	}
	if name == "Read" {
		return domain.CtxFileRead
	}
	return domain.CtxToolOutput
}

func assistantVec(content any) vec {
	var v vec
	bs, _ := content.([]any)
	for _, b := range bs {
		m, _ := b.(map[string]any)
		n := strLen(m["text"]) + strLen(m["signature"]) + strLen(m["thinking"])
		if m["type"] == "tool_use" {
			n += valueLen(m["input"]) + strLen(m["name"])
		}
		v.b[domain.CtxAssistant] += n
	}
	return v
}

func strLen(v any) int64 {
	s, _ := v.(string)
	return int64(len(s))
}

func valueLen(v any) int64 {
	var b bytes.Buffer
	canon(&b, v)
	return pyLen(b.Bytes())
}

func (f *File) user(r rec) {
	role, content, ok := decodeMessage(r.Message)
	if !ok {
		return
	}
	h := msgHash(role, content)
	if f.firstUser == nil && !r.Meta {
		f.firstUser = &h
	}
	v := f.userVec(h, content, r.Compact)
	f.remember(h, message{assistant: role == "assistant", v: v})
	if g := f.gap[f.cur]; g != nil {
		g.add(v)
	} else {
		f.gap[f.cur] = &v
	}
}

func (f *File) userVec(h key, content any, compact bool) vec {
	var v vec
	var texts []string
	switch c := content.(type) {
	case string:
		texts = []string{c}
	case []any:
		for _, b := range c {
			m, _ := b.(map[string]any)
			switch m["type"] {
			case "tool_result":
				id, _ := m["tool_use_id"].(string)
				class, ok := f.toolClass[id]
				if !ok {
					class = domain.CtxToolOutput
				}
				n, img := resultLen(m["content"])
				v.b[class] += n
				v.img += img
			case "text":
				s, _ := m["text"].(string)
				texts = append(texts, s)
			case "image":
				v.img++
			default:
				v.b[domain.CtxSystem] += valueLen(b)
			}
		}
	}
	for _, s := range texts {
		left := int64(len(s))
		for _, p := range f.probes {
			if contains(s, p.text) {
				take := min(p.size, left)
				v.b[p.class] += take
				left -= take
			}
		}
		switch {
		case compact:
			v.b[domain.CtxSystem] += left
		case f.firstUser != nil && *f.firstUser == h || !strings.Contains(s, "<system-reminder>"):
			v.b[domain.CtxBrief] += left
		default:
			v.b[domain.CtxSystem] += left
		}
	}
	return v
}

func resultLen(c any) (n, img int64) {
	switch x := c.(type) {
	case string:
		return int64(len(x)), 0
	case []any:
		for _, b := range x {
			m, _ := b.(map[string]any)
			switch m["type"] {
			case "text":
				n += strLen(m["text"])
			case "image":
				img++
			default:
				n += valueLen(b)
			}
		}
	}
	return n, img
}

func (f *File) attachment(r rec) {
	at := ""
	if r.Attach != nil {
		at = r.Attach.Type
	}
	class, ok := attachClass[at]
	if !ok {
		class = domain.CtxSystem
	}
	for _, b := range r.Rendered {
		var segs []string
		switch c := b.Content.(type) {
		case string:
			segs = []string{c}
		case []any:
			for _, x := range c {
				if m, ok := x.(map[string]any); ok {
					s, _ := m["text"].(string)
					segs = append(segs, s)
				}
			}
		}
		for _, s := range segs {
			p, ok := probeOf(s)
			if !ok {
				continue
			}
			k := class
			if at == "queued_command" {
				k = domain.CtxBrief
				if strings.Contains(s, "<task-notification>") {
					k = domain.CtxHandback
				}
			}
			if len(f.probes) >= maxProbes {
				f.probes = f.probes[1:]
			}
			f.probes = append(f.probes, probe{text: p, class: k, size: int64(len(s))})
			g := f.gap[f.cur]
			if g == nil {
				g = &vec{}
				f.gap[f.cur] = g
			}
			g.b[k] += int64(len(s))
		}
	}
}

func (f *File) skipSuspect(q *request) bool {
	for _, h := range q.chain {
		if _, ok := f.msgs[h]; !ok && f.suspect[h] {
			return true
		}
	}
	return false
}

// attribute rebuilds the context of request ref: resolved messages count by
// their own classes; an unresolved hash takes its role from strict
// alternation, an unresolved assistant is the next one of its querySource in
// file order, and a user group with a hole counts as the file-order gap.
func (f *File) attribute(ref string) *domain.Ctx {
	q := f.byID(ref)
	shape, ok := [2]int64{}, false
	if q != nil {
		shape, ok = f.shapes[q.shape]
	}
	switch {
	case f.broken != "":
		return f.miss("broken: " + f.broken)
	case ref == "":
		return f.miss("no_request_ref")
	case q == nil:
		return f.miss("request_not_cached")
	case q.bad:
		return f.miss("bad_request")
	case !ok:
		return f.miss("shape_missing")
	}
	computed, hit := 0, 0
	for _, h := range q.chain {
		if m, ok := f.msgs[h]; !ok {
			computed++
		} else if !m.blob {
			computed, hit = computed+1, hit+1
		}
	}
	share := 1.0
	if computed > 0 {
		share = float64(hit) / float64(computed)
	}
	f.resolved[int(100*share)]++
	switch {
	case share < minResolved:
		return f.miss("unresolved")
	case f.skipSuspect(q):
		return f.miss("oversized_line")
	}
	var v vec
	v.b[domain.CtxSystem], v.b[domain.CtxTools] = shape[0], shape[1]
	var grp []key
	last, prevAsst := "", true
	flush := func() {
		for _, h := range grp {
			if _, ok := f.msgs[h]; !ok {
				if g := f.gap[last]; g != nil {
					v.add(*g)
				}
				return
			}
		}
		for _, h := range grp {
			v.add(f.msgs[h].v)
		}
	}
	for _, h := range q.chain {
		m, known := f.msgs[h]
		id, isAsst := f.asstOf[h]
		asst := isAsst || known && m.assistant || !known && !prevAsst
		if asst {
			flush()
			grp = grp[:0]
			switch {
			case isAsst:
				if id != "" {
					last = id
				}
				v.add(m.v)
			default:
				lst := f.order[q.source]
				i := 0
				if p, ok := f.pos[last]; ok && last != "" {
					i = p + 1
				}
				if i < len(lst) {
					last = lst[i]
					v.add(f.asstVec[last])
				}
			}
		} else {
			grp = append(grp, h)
		}
		prevAsst = asst
	}
	flush()
	out := tokens(v)
	pm := int64(domain.MaxResolvedPM)
	if computed > 0 {
		pm = int64(hit * domain.MaxResolvedPM / computed)
	}
	out.ResolvedPM = &pm
	return out
}

func tokens(v vec) *domain.Ctx {
	c := domain.Ctx{Method: domain.CtxChain}
	for i, n := range v.b {
		c.N[i] = int64(math.Round(tokensPerByte[i] * float64(n)))
	}
	c.N[domain.CtxToolOutput] += tokensPerImage * v.img
	return &c
}
