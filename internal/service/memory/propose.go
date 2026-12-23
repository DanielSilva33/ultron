package memory

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
)

// Refusal is a propose or flag the gates turned down. Nothing was written.
type Refusal struct{ Reason, Message string }

func (r *Refusal) Error() string { return r.Reason + ": " + r.Message }

func refuse(reason, format string, a ...any) error {
	return &Refusal{Reason: reason, Message: fmt.Sprintf(format, a...)}
}

var (
	sourceLinesRE = regexp.MustCompile(`^L([0-9]{1,7})(-L([0-9]{1,7}))?$`)
	commitTreeRE  = regexp.MustCompile(`^tree [0-9a-f]{40}\n`)
)

const commitMax = 16 << 10

// deriveSource turns the bytes the edge read into source_ref and the anchor.
// The git sha is the sha1 of the commit object and the anchor hash the
// sha256 of the file, both computed here: a caller picks the bytes, never
// the digests, so no free hex rides in them. Neither byte string is kept.
// SHA-1 repositories only (a SHA-256 one has 64-hex trees and is refused).
func deriveSource(src *api.MemorySource) (ref, anchorPath, anchorHash string, err error) {
	if src == nil {
		return "", "", "", nil
	}
	p := src.Path
	base := path.Base(p)
	switch {
	case secret(p):
		return "", "", "", fmt.Errorf("%w: source path", ErrSecret)
	case p == "" || utf8.RuneCountInString(p) > 200 || path.IsAbs(p) || path.Clean(p) != p || p == "." ||
		p == ".." || strings.HasPrefix(p, "../") || strings.ContainsAny(p, "@\\") || scanner.HasControl(p):
		return "", "", "", fmt.Errorf("%w: source path: want a clean path inside the repository", domain.ErrInvalidMemory)
	case base == ".env" || strings.HasPrefix(base, ".env."):
		return "", "", "", fmt.Errorf("%w: source path: an env file is never a source", domain.ErrInvalidMemory)
	case len(src.Commit) > commitMax || !commitTreeRE.Match(src.Commit):
		return "", "", "", fmt.Errorf("%w: source commit: want the raw object of `git cat-file commit HEAD`", domain.ErrInvalidMemory)
	case len(src.File) > api.SourceFileMax:
		return "", "", "", fmt.Errorf("%w: source file is over %d KiB", domain.ErrInvalidMemory, api.SourceFileMax>>10)
	}
	h := sha1.New()
	fmt.Fprintf(h, "commit %d\x00", len(src.Commit))
	h.Write(src.Commit)
	ref = p + "@" + hex.EncodeToString(h.Sum(nil))
	if src.Lines != "" {
		m := sourceLinesRE.FindStringSubmatch(src.Lines)
		if m == nil {
			return "", "", "", fmt.Errorf("%w: source lines: want L<a>[-L<b>]", domain.ErrInvalidMemory)
		}
		a, _ := strconv.Atoi(m[1])
		b := a
		if m[3] != "" {
			b, _ = strconv.Atoi(m[3])
		}
		n := bytes.Count(src.File, []byte("\n"))
		if len(src.File) > 0 && src.File[len(src.File)-1] != '\n' {
			n++
		}
		if a < 1 || b < a || b > n {
			return "", "", "", fmt.Errorf("%w: source lines: outside the file's %d lines", domain.ErrInvalidMemory, n)
		}
		ref += ":" + src.Lines
	}
	sum := sha256.Sum256(src.File)
	return ref, p, hex.EncodeToString(sum[:]), nil
}

// textGates runs, in order, the scanner, the control-character check, the
// size caps and the language check on caller text.
// body is the multi-line field; every other field is one line.
func textGates(texts []domain.MemoryText, body string, bodyMax int, caps map[string]int) error {
	for _, t := range texts {
		if secret(t.Value) {
			return refuse(domain.ReasonSecret, "%s looks like a secret; nothing was stored", t.Field)
		}
	}
	for _, t := range texts {
		bad := domain.UnsafeRune
		if t.Field == "body" {
			bad = func(r rune) bool { return r != '\n' && r != '\t' && domain.UnsafeRune(r) }
		}
		if !utf8.ValidString(t.Value) {
			return refuse(domain.ReasonInvalid, "%s is not UTF-8", t.Field)
		}
		if strings.IndexFunc(t.Value, bad) >= 0 {
			return refuse(domain.ReasonControl, "%s holds a control, bidi or format character", t.Field)
		}
	}
	for _, t := range texts {
		if max, ok := caps[t.Field]; ok && utf8.RuneCountInString(t.Value) > max {
			return refuse(domain.ReasonTooLong, "%s is over %d characters", t.Field, max)
		}
	}
	if utf8.RuneCountInString(body) > bodyMax {
		return refuse(domain.ReasonTooLong, "body is over %d characters", bodyMax)
	}
	var prose strings.Builder
	for _, t := range texts {
		if t.Field == "title" || t.Field == "body" || t.Field == "note" {
			prose.WriteString(t.Value + "\n")
		}
	}
	if domain.NonEnglish(prose.String()) {
		return refuse(domain.ReasonNonEnglish, "rewrite in English; memories are stored in English")
	}
	return nil
}

var memoryCaps = map[string]int{"title": domain.MemoryTitleMax, "evidence": domain.MemoryEvidenceMax,
	"tags": 32, "paths": 200, "source_run_id": 128, "source_item": 64, "source_ref": 200, "anchor_path": 512}

// tally counts proposals and flags per bucket, so the quota reads no line:
// one entry per run id that ever wrote one, per project-day and per
// class-day. Old days are never dropped (a few bytes each).
type tally struct{ runs, days, classes map[string]int }

func newTally() *tally {
	return &tally{runs: map[string]int{}, days: map[string]int{}, classes: map[string]int{}}
}

// runKey is the per-run bucket: a line without a run counts in a bucket of
// its project-day.
func runKey(project, run, day string) string {
	if run == "" {
		return "none\x00" + project + "\x00" + day
	}
	return run
}

func (t *tally) add(l journal.Line) {
	if len(l.Rec) == 0 || l.Op != journal.OpPropose && l.Op != journal.OpFlag {
		return
	}
	var rec struct {
		Scope       string `json:"scope"`
		Project     string `json:"project"`
		SourceRunID string `json:"source_run_id"`
	}
	if json.Unmarshal(l.Rec, &rec) != nil {
		return
	}
	p := rec.Project
	if l.Op == journal.OpPropose {
		p = strings.TrimPrefix(rec.Scope, "project:")
	}
	d := l.Time().UTC().Format(time.DateOnly)
	t.runs[runKey(p, rec.SourceRunID, d)]++
	t.days[d+"\x00"+p]++
	t.classes[d+"\x00"+l.By]++
}

func (t *tally) count(by domain.Class, project, run, day string) (perRun, perDay, perClass int) {
	return t.runs[runKey(project, run, day)], t.days[day+"\x00"+project], t.classes[day+"\x00"+string(by)]
}

// quota counts proposals and flags from the journal, the durable state a
// restart keeps: per run (a run id is the caller's claim, so this bound is
// soft), per project per UTC day, and per class per UTC day across every
// project for a non-operator class (the hard bound: a project is registered
// by working from its folder). The operator class is bound per run only: an
// agent that uses up a project's day must not lock the operator out.
//
// Today's duplicate proposals count too: they bump hits and write no line,
// so they live in memory and a restart forgets them.
func (s *Service) quota(by domain.Class, project, run string, now time.Time) error {
	if s.tally == nil {
		t := newTally()
		if _, err := journal.Scan(s.journalDir(), func(l journal.Line) error {
			t.add(l)
			return nil
		}); err != nil {
			return unavailable(err)
		}
		s.tally = t
	}
	day := now.UTC().Format(time.DateOnly)
	s.dups = slices.DeleteFunc(s.dups, func(l journal.Line) bool { return l.Time().UTC().Format(time.DateOnly) != day })
	dups := newTally()
	for _, l := range s.dups {
		dups.add(l)
	}
	perRun, perDay, perClass := s.tally.count(by, project, run, day)
	r, d, c := dups.count(by, project, run, day)
	perRun, perDay, perClass = perRun+r, perDay+d, perClass+c
	switch {
	case perRun >= domain.ProposalsPerRun:
		return refuse(domain.ReasonRateLimited, "this run has made %d proposals and flags", domain.ProposalsPerRun)
	case by != domain.ClassOperator && perDay >= domain.ProposalsPerProjectDay:
		return refuse(domain.ReasonRateLimited, "this project has made %d proposals and flags today (UTC)", domain.ProposalsPerProjectDay)
	case by != domain.ClassOperator && perClass >= domain.ProposalsPerClassDay:
		return refuse(domain.ReasonRateLimited, "%d proposals and flags today (UTC) across all projects", domain.ProposalsPerClassDay)
	}
	return nil
}

// registered refuses a project slug no ingested event has made: an
// unregistered slug would open a fresh per-project quota.
func (s *Service) registered(ctx context.Context, project string) error {
	ok, err := s.Store.ProjectKnown(ctx, project)
	switch {
	case err != nil:
		return unavailable(err)
	case !ok:
		return refuse(domain.ReasonScope, "no registered project has that slug")
	}
	return nil
}

func proposer(by domain.Class) error {
	if !by.Allows(domain.CapPropose) {
		return ErrForbidden
	}
	return nil
}

// Propose stores an agent's proposal: status proposed, tier quarantined,
// unattested, origin and author from the token class. Gates run in order,
// fail closed, before the journal is touched: scanner, control characters,
// size, language, shape and scope, exact duplicate (bumps its hits, writes
// nothing), near-duplicate (linked), rate limit, injection lint (marked).
func (s *Service) Propose(ctx context.Context, by domain.Class, req api.ProposeRequest) (api.ProposeResult, error) {
	if err := proposer(by); err != nil {
		return api.ProposeResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.sync(ctx)
	if err != nil {
		return api.ProposeResult{}, err
	}
	now := s.now()
	draft := domain.Memory{Scope: req.Scope, Title: req.Title, Body: req.Body, Evidence: req.Evidence, SourceRunID: req.SourceRunID,
		SourceItem: req.SourceItem, Tags: req.Tags, Paths: req.Paths}
	if req.Source != nil {
		draft.AnchorPath = req.Source.Path
	}
	if err := textGates(draft.Texts(), req.Body, domain.MemoryBodyMax(req.Kind), memoryCaps); err != nil {
		return api.ProposeResult{}, err
	}
	project, ok := strings.CutPrefix(req.Scope, "project:")
	if _, err := domain.SearchScopes(project); !ok || project == "" || err != nil {
		return api.ProposeResult{}, refuse(domain.ReasonScope, "a proposal goes to project:<slug>; shared and global are the operator's")
	}
	if err := s.registered(ctx, project); err != nil {
		return api.ProposeResult{}, err
	}
	m, err := s.build(by, api.MemoryRequest{Kind: req.Kind, Scope: req.Scope, Title: req.Title, Body: req.Body,
		Tags: req.Tags, Paths: req.Paths, SourceRunID: req.SourceRunID, SourceItem: req.SourceItem,
		Evidence: req.Evidence, Source: req.Source}, now)
	if err == nil {
		m.Tier, m.Status = domain.TierQuarantined, domain.MemoryProposed
		if req.Supersedes != "" {
			m.Links = append(m.Links, domain.MemoryLink{Kind: domain.LinkSupersedes, To: req.Supersedes})
			err = s.supersedable(ctx, req.Supersedes, m.Scope)
		}
	}
	if err == nil {
		err = gate(m)
	}
	switch {
	case errors.Is(err, domain.ErrInvalidMemory):
		return api.ProposeResult{}, refuse(domain.ReasonInvalid, "%s", strings.TrimPrefix(err.Error(), domain.ErrInvalidMemory.Error()+": "))
	case err != nil:
		return api.ProposeResult{}, unavailable(err)
	}
	dup, err := s.Store.ProposalDuplicate(ctx, m.Scope, m.Kind, domain.MemoryContentHash(m.Body))
	if err != nil {
		return api.ProposeResult{}, unavailable(err)
	}
	if dup != "" {
		// A duplicate writes no line, so it is counted here: proposing one
		// body again cannot raise its hits past the quota. A logged get can
		// (searchlog), so cap that before anything ranks by hits.
		if err := s.quota(by, project, m.SourceRunID, now); err != nil {
			return api.ProposeResult{}, err
		}
		if err := s.Store.Hit(ctx, dup); err != nil {
			return api.ProposeResult{}, unavailable(err)
		}
		rec, _ := json.Marshal(map[string]string{"scope": m.Scope, "source_run_id": m.SourceRunID})
		s.dups = append(s.dups, journal.Line{TS: now.Format(journal.TimeLayout), Op: journal.OpPropose, By: string(by), Rec: rec})
		return api.ProposeResult{ID: dup, Reason: domain.ReasonDuplicate}, nil
	}
	cands, err := s.Store.Bodies(ctx, m.Scope, m.Kind)
	if err != nil {
		return api.ProposeResult{}, unavailable(err)
	}
	res := api.ProposeResult{}
	norm := domain.MemoryNorm(m.Body)
	for _, c := range cands {
		if domain.NearDuplicate(norm, domain.MemoryNorm(c.Body)) {
			res.DuplicateOf = c.ID
			m.Links = append(m.Links, domain.MemoryLink{Kind: domain.LinkDuplicateOf, To: c.ID})
			break
		}
	}
	if err := s.quota(by, project, m.SourceRunID, now); err != nil {
		return api.ProposeResult{}, err
	}
	var all strings.Builder
	for _, t := range m.Texts() {
		all.WriteString(t.Value + "\n")
	}
	m.Suspicious = domain.InjectionLint(all.String())
	m = m.Canon()
	out, err := s.commit(ctx, journal.Line{TS: now.Format(journal.TimeLayout), Op: journal.OpPropose, ID: m.ID, By: string(by), Rec: m.JSON()})
	res.ID, res.Seq, res.Suspicious = out.ID, out.Seq, m.Suspicious
	return res, err
}

// supersedable: the memory a proposal would replace is active and in its
// scope. An unknown id and one elsewhere get the same answer.
func (s *Service) supersedable(ctx context.Context, id, scope string) error {
	old, ok, err := s.Store.Get(ctx, id)
	if err != nil {
		return err
	}
	if !ok || old.Status != domain.MemoryActive || old.Scope != scope || old.Kind == domain.KindEpisode {
		return fmt.Errorf("%w: supersedes: no active memory of this scope has that id", domain.ErrInvalidMemory)
	}
	return nil
}

// Flag journals a review item on a memory the project can read. An unknown
// id and one outside the project's scopes get the same ErrNotFound. The note
// passes the text gates; flags share the proposal rate limit, which is
// checked before the id so a refusal never tells the two apart.
func (s *Service) Flag(ctx context.Context, by domain.Class, id string, req api.FlagRequest) (api.ProposeResult, error) {
	if err := proposer(by); err != nil {
		return api.ProposeResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.sync(ctx)
	if err != nil {
		return api.ProposeResult{}, err
	}
	texts := []domain.MemoryText{{Field: "project", Value: req.Project}, {Field: "note", Value: req.Note},
		{Field: "source_run_id", Value: req.SourceRunID}}
	if err := textGates(texts, "", 0, map[string]int{"note": domain.MemoryEvidenceMax, "source_run_id": 128}); err != nil {
		return api.ProposeResult{}, err
	}
	scopes, err := domain.SearchScopes(req.Project)
	if err != nil {
		return api.ProposeResult{}, refuse(domain.ReasonInvalid, "project: want a lower-case slug")
	}
	if req.Project != "" && req.Project != domain.OtherProject {
		if err := s.registered(ctx, req.Project); err != nil {
			return api.ProposeResult{}, err
		}
	}
	now := s.now()
	rid, err := domain.NewReviewID(now, rand.Reader)
	if err != nil {
		return api.ProposeResult{}, err
	}
	r := domain.MemoryReview{ID: rid, Memory: id, Reason: req.Reason, Note: req.Note, Project: req.Project,
		SourceRunID: req.SourceRunID, AuthorPrincipal: "class:" + string(by), RecordedAt: now, Suspicious: domain.InjectionLint(req.Note)}
	if !domain.ValidMemoryID(id) {
		r.Memory = "mem_00000000000000000000000000" // shape only: the lookup below answers for it
	}
	if err := r.Validate(); err != nil {
		return api.ProposeResult{}, refuse(domain.ReasonInvalid, "%s", strings.TrimPrefix(err.Error(), domain.ErrInvalidMemory.Error()+": "))
	}
	if err := s.quota(by, req.Project, req.SourceRunID, now); err != nil {
		return api.ProposeResult{}, err
	}
	m, ok, err := s.Store.Get(ctx, r.Memory)
	if err != nil {
		return api.ProposeResult{}, unavailable(err)
	}
	readable := ok && m.ID == id && m.Tier != domain.TierQuarantined &&
		(m.Status == domain.MemoryActive || m.Status == domain.MemorySuperseded || m.Status == domain.MemoryRetired)
	if !readable || !domain.ScopeReadable(m.Scope, scopes, true) {
		return api.ProposeResult{}, ErrNotFound
	}
	out, err := s.commit(ctx, journal.Line{TS: now.Format(journal.TimeLayout), Op: journal.OpFlag, ID: id, By: string(by), Rec: r.JSON()})
	return api.ProposeResult{ID: rid, Seq: out.Seq, Suspicious: r.Suspicious}, err
}
