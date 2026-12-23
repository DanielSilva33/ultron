// Package memory is the write path of the memory store. The journal is the
// truth and the tables its projection, so every mutation runs gates →
// journal append (fsync) → database transaction carrying the line's seq.
// A failed transaction leaves a line the next mutation or boot applies; a gate
// failure leaves nothing anywhere.
package memory

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
)

var (
	// ErrForbidden: the caller's class may not curate. Checked here as well
	// as on the route, so a wiring mistake cannot open the write path.
	ErrForbidden = errors.New("memory: the caller's class cannot curate")
	// ErrSecret: a text field looks like a credential. Nothing was written.
	ErrSecret   = errors.New("memory: a field looks like a secret")
	ErrNotFound = errors.New("memory: no such memory")
	ErrConflict = errors.New("memory: conflict")
	// ErrUnavailable: the journal or its projection cannot be trusted, so
	// writes are refused until an operator resolves it.
	ErrUnavailable = errors.New("memory: store unavailable")
	// ErrHarvestOff: this brain takes no harvested row.
	ErrHarvestOff = errors.New("memory: the harvest is off on this brain (brain.harvest in its config.json, or ULTRON_HARVEST)")
	// ErrPending: the line is journaled and durable; its projection failed
	// and is retried by the next mutation or boot.
	ErrPending = errors.New("memory: journaled, projection pending")
)

// Store is the projection (repository/postgres.Memory).
type Store interface {
	Head(ctx context.Context) (seq int64, sum string, err error)
	Apply(ctx context.Context, ops []domain.MemoryOp, purged map[string]bool, reset bool) error
	ApplyEach(ctx context.Context, ops iter.Seq2[domain.MemoryOp, error], purged map[string]bool, reset bool) error
	Dump(ctx context.Context) ([]domain.Memory, error)
	Get(ctx context.Context, id string) (domain.Memory, bool, error)
	Duplicate(ctx context.Context, scope, kind string, hash []byte) (string, error)
	ProposalDuplicate(ctx context.Context, scope, kind string, hash []byte) (string, error)
	ProjectKnown(ctx context.Context, slug string) (bool, error)
	Hit(ctx context.Context, id string) error
	Bodies(ctx context.Context, scope, kind string) ([]domain.Memory, error)
	Proposed(ctx context.Context) ([]domain.Memory, error)
	Unattested(ctx context.Context) ([]domain.Memory, error)
	HarvestStore
	Project(ctx context.Context, ops iter.Seq2[domain.MemoryOp, error], purged map[string]bool) (have, want []domain.Memory, err error)
}

// Service is the single writer of one memory folder: Dir/journal and
// Dir/export. Use it by pointer.
type Service struct {
	Store Store
	Dir   string
	Now   func() time.Time // nil: time.Now
	Log   *slog.Logger     // nil: discard

	HarvestOn bool // take harvested rows

	mu   sync.Mutex
	j    *journal.Journal
	dups []journal.Line // today's duplicate proposals, see quota
	// tally is what the quota counts, read from the journal once and kept
	// current by commit; nil means read it again.
	tally *tally
}

func (s *Service) journalDir() string { return filepath.Join(s.Dir, "journal") }
func (s *Service) exportDir() string  { return filepath.Join(s.Dir, "export") }

func (s *Service) now() time.Time {
	if s.Now != nil {
		return domain.MemoryTime(s.Now())
	}
	return domain.MemoryTime(time.Now())
}

func unavailable(err error) error { return fmt.Errorf("%w: %w", ErrUnavailable, err) }
func conflict(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrConflict, fmt.Sprintf(format, a...))
}

func curate(by domain.Class) error {
	if !by.Allows(domain.CapCurate) {
		return ErrForbidden
	}
	return nil
}

// Open takes the writer lock, verifies the chain and brings the projection
// up to the journal. The brain calls it on boot and keeps serving when it
// fails: memory writes are then refused with the reason.
func (s *Service) Open(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sync(ctx)
}

// Close releases the writer lock.
func (s *Service) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j != nil {
		_ = s.j.Close()
		s.j = nil
	}
}

// sync runs before every mutation: it checks that the files still hold the
// chain the writer verified, checks that chain against the head the database
// holds, and applies any line the projection is missing. The whole chain is
// read on a start and whenever a file's size, times or inode moved; otherwise
// no line is read, and none is ever kept.
func (s *Service) sync(ctx context.Context) error {
	if s.j != nil && s.j.Held() != nil && s.j.Lost() {
		s.j = nil // it closed itself: claim again, after the peer's lines
	}
	if s.j != nil {
		// Its own append that could not be taken back: start again behind it.
		held, _ := s.j.Head()
		if t, torn := errors.AsType[*journal.TailError](s.j.Check()); torn && t.Seq == held {
			_ = s.j.Close()
			s.j = nil
		}
	}
	if s.j == nil {
		j, err := s.start(ctx)
		if err != nil {
			return unavailable(err)
		}
		s.j, s.tally = j, nil
	}
	if err := s.j.Check(); err != nil {
		return unavailable(err)
	}
	jseq, jsum := s.j.Head()
	seq, sum, err := s.Store.Head(ctx)
	switch {
	case err != nil:
		return unavailable(err)
	case seq > jseq:
		return unavailable(&TruncatedError{Journal: jseq, DB: seq})
	case seq == jseq && seq > 0 && sum != jsum:
		return unavailable(errDiverged)
	case seq < jseq:
		if err := s.Store.ApplyEach(ctx, s.ops(seq, sum, jseq, jsum), s.j.Purged(), false); err != nil {
			return unavailable(err)
		}
		s.log().Info("memory_replayed", "from_seq", seq+1, "to_seq", jseq)
	}
	return s.finishPurges()
}

// start opens the journal, and sets a torn last line aside when that line is
// all that is wrong and the database is not past the last whole one, so it
// does not hold the cut line. In doubt nothing is cut.
func (s *Service) start(ctx context.Context) (*journal.Journal, error) {
	j, err := journal.Start(s.journalDir())
	tail, torn := errors.AsType[*journal.TailError](err)
	if !torn {
		return j, err
	}
	seq, sum, doubt := s.Store.Head(ctx)
	if doubt == nil {
		v, _ := s.look(seq) // the good prefix
		doubt = v.compare(seq, sum)
	}
	if doubt != nil {
		return nil, fmt.Errorf("%w; it stays as it is, docs/memory.md has the way to mend it: %w", err, doubt)
	}
	j, aside, err := journal.StartPast(s.journalDir(), *tail)
	if aside != "" {
		s.log().Warn("memory_torn_line_set_aside", "file", filepath.Base(aside), "after_seq", tail.Seq)
	}
	return j, err
}

// finishPurges redoes a purge whose redaction or export removal failed after
// its line was journaled, so the plaintext does not wait for a restart.
func (s *Service) finishPurges() error {
	for _, id := range s.j.Unredacted() {
		if _, err := s.j.Redact(id); err != nil {
			return unavailable(err)
		}
		s.tally = nil
	}
	purged := s.j.Purged()
	if len(purged) == 0 {
		return nil
	}
	if err := pruneExport(s.exportDir(), func(rel string) bool {
		id, _, _ := strings.Cut(filepath.Base(rel), "-")
		return !purged[id]
	}); err != nil {
		return unavailable(err)
	}
	return nil
}

// sourceError marks an error that came from reading the journal, so a
// caller can tell it from a database failure.
type sourceError struct{ error }

func (e *sourceError) Unwrap() error { return e.error }

// ops streams the lines after seq as projector ops, verifying the chain as it
// reads, so a replay of any length holds one line at a time. It fails when
// the line at seq does not carry sum (the database applied another chain)
// and when the files do not end at the head the caller compared.
func (s *Service) ops(seq int64, sum string, headSeq int64, headSum string) iter.Seq2[domain.MemoryOp, error] {
	return func(yield func(domain.MemoryOp, error) bool) {
		stopped := false
		st, err := journal.Scan(s.journalDir(), func(l journal.Line) error {
			switch {
			case l.Seq == seq && l.Sum != sum:
				return errDiverged
			case l.Seq <= seq:
				return nil
			}
			op, err := toOp(l)
			if err == nil && !yield(op, nil) {
				stopped, err = true, errStop
			}
			return err
		})
		if err == nil && (st.Seq != headSeq || st.Sum != headSum) {
			err = &journal.ChangedError{Held: headSeq, Found: st.Seq}
		}
		if err != nil && !stopped {
			yield(domain.MemoryOp{}, &sourceError{err})
		}
	}
}

var errStop = errors.New("stop")

// view is the journal as one call sees it: its head, its purged ids and the
// sum of the line at the database's seq ("" when it has no such line).
type view struct {
	seq     int64
	sum, at string
	purged  map[string]bool
}

// look takes the view from the writer's checkpoint while the files still
// match it, and from a scan of the chain otherwise: when no writer is open,
// when a file moved, and when the database is behind (the sum at its seq is
// then in the lines). On an error the view is that of the good prefix.
func (s *Service) look(dbSeq int64) (view, error) {
	if s.j != nil && s.j.Check() == nil {
		v := view{purged: s.j.Purged()}
		v.seq, v.sum = s.j.Head()
		switch {
		case dbSeq == v.seq:
			v.at = v.sum
			return v, nil
		case dbSeq > v.seq || dbSeq <= 0:
			return v, nil
		}
	}
	var v view
	st, err := journal.Scan(s.journalDir(), func(l journal.Line) error {
		if l.Seq == dbSeq {
			v.at = l.Sum
		}
		return nil
	})
	v.seq, v.sum, v.purged = st.Seq, st.Sum, st.Purged
	return v, err
}

func (v view) compare(seq int64, sum string) error {
	switch {
	case seq > v.seq:
		return &TruncatedError{Journal: v.seq, DB: seq}
	case seq > 0 && v.at != sum:
		return errDiverged
	}
	return nil
}

// TruncatedError: the database applied lines the journal no longer has.
type TruncatedError struct{ Journal, DB int64 }

func (e *TruncatedError) Error() string {
	return fmt.Sprintf("journal truncated: it ends at seq %d, the database is at seq %d", e.Journal, e.DB)
}

var errDiverged = errors.New("journal diverged: the line at the database's seq has another sum")

func toOps(lines []journal.Line) ([]domain.MemoryOp, error) {
	ops := make([]domain.MemoryOp, 0, len(lines))
	for _, l := range lines {
		op, err := toOp(l)
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, nil
}

// toOp is one line as the projector takes it. It refuses what no call of
// this service could have journaled: the chain has no key, so a line that
// verifies may still have been appended by hand.
func toOp(l journal.Line) (domain.MemoryOp, error) {
	op := domain.MemoryOp{Seq: l.Seq, At: l.Time(), Op: l.Op, ID: l.ID, Ref: l.Ref, Prev: l.Prev, Sum: l.Sum}
	// The twin of curate and proposer: the class a line names could not
	// have made that call. An expire is the brain's (journal check).
	need := domain.CapCurate
	if l.Op == journal.OpPropose || l.Op == journal.OpFlag {
		need = domain.CapPropose
	}
	if l.Op == journal.OpHarvest {
		need = domain.CapHarvest
	}
	if l.Op != journal.OpExpire && !domain.Class(l.By).Allows(need) {
		return op, fmt.Errorf("journal seq %d: the %s class cannot write a %s line", l.Seq, l.By, l.Op)
	}
	if len(l.Rec) > 0 && l.Op == journal.OpFlag {
		var r domain.MemoryReview
		dec := json.NewDecoder(bytes.NewReader(l.Rec))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r); err != nil || r.Memory != l.ID {
			return op, fmt.Errorf("journal seq %d: the record is not a review of the line's memory", l.Seq)
		}
		op.Review = &r
	}
	if l.Op == journal.OpHarvest && len(l.Rec) > 0 {
		m, err := harvested(l)
		if err != nil {
			return op, fmt.Errorf("journal seq %d: %w", l.Seq, err)
		}
		op.Rec = &m
	}
	if _, carries := recShapes[l.Op]; carries && len(l.Rec) > 0 {
		var m domain.Memory
		dec := json.NewDecoder(bytes.NewReader(l.Rec))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&m); err != nil || m.ID != l.ID {
			return op, fmt.Errorf("journal seq %d: the record is not a memory with the line's id", l.Seq)
		}
		// No writer stores a record above the record tier or attested: an
		// accept line raises the tier, and nothing attests yet.
		if m.Attested || m.Tier != domain.TierRecord && m.Tier != domain.TierQuarantined {
			return op, fmt.Errorf("journal seq %d: a %s record cannot carry attestation or a tier above record", l.Seq, l.Op)
		}
		shape := recShapes[l.Op]
		tier, ok := shape.tiers[m.Status]
		ok = ok && m.Tier == tier
		switch {
		case l.Op == journal.OpPropose && (m.Pinned || !ok):
			return op, fmt.Errorf("journal seq %d: a propose record is a quarantined, unpinned proposal", l.Seq)
		case m.Pinned && !shape.pin:
			return op, fmt.Errorf("journal seq %d: an import record is never pinned", l.Seq)
		case !ok:
			return op, fmt.Errorf("journal seq %d: no writer stores a %s record as %s in the %s tier", l.Seq, l.Op, m.Status, m.Tier)
		}
		op.Rec = &m
	}
	if len(l.Rec) > 0 && l.Op == journal.OpAccept {
		var a acceptRec
		dec := json.NewDecoder(bytes.NewReader(l.Rec))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil || a.Tier != domain.TierRecord && a.Tier != domain.TierCurated {
			return op, fmt.Errorf("journal seq %d: the record is not an accept into record or curated", l.Seq)
		}
		op.Tier = a.Tier
	}
	return op, nil
}

// recShapes is every op that carries a memory record, with the only tier
// each status may come in and whether the record may be pinned. Anything
// else was appended by hand: an accept line turns a proposed row into an
// active, curated one, so a proposed record from any op but propose (and
// import, which unpins) would carry its pin there.
var recShapes = map[string]struct {
	tiers map[string]string // status -> tier
	pin   bool
}{
	journal.OpRemember:  {map[string]string{domain.MemoryActive: domain.TierRecord}, true},
	journal.OpSupersede: {map[string]string{domain.MemoryActive: domain.TierRecord}, true},
	journal.OpPropose:   {map[string]string{domain.MemoryProposed: domain.TierQuarantined}, false},
	journal.OpImport: {map[string]string{
		domain.MemoryActive: domain.TierRecord, domain.MemorySuperseded: domain.TierRecord, domain.MemoryRetired: domain.TierRecord,
		domain.MemoryProposed: domain.TierQuarantined, memoryRejected: domain.TierQuarantined,
	}, false},
}

func secret(s string) bool {
	if scanner.Suspicious(s) {
		return true
	}
	return strings.Contains(s, "\n") && slices.ContainsFunc(strings.Split(s, "\n"), scanner.Suspicious)
}

// gate is everything a record must pass before the journal is touched: the
// scanner on every text field first, then the shape.
func gate(m domain.Memory) error {
	for _, t := range m.Texts() {
		if secret(t.Value) {
			return fmt.Errorf("%w: %s", ErrSecret, t.Field)
		}
	}
	return m.Validate()
}

func gateReason(reason string) ([]byte, error) {
	if secret(reason) {
		return nil, fmt.Errorf("%w: reason", ErrSecret)
	}
	if len(reason) > domain.MemoryEvidenceMax || scanner.HasControl(reason) {
		return nil, fmt.Errorf("%w: reason: want one line of up to %d bytes", domain.ErrInvalidMemory, domain.MemoryEvidenceMax)
	}
	return json.Marshal(struct {
		Reason string `json:"reason"`
	}{reason})
}

// build fills what only the brain sets. A bearer token proves a class, not a
// person: the write is unattested and lands in the record tier.
func (s *Service) build(by domain.Class, req api.MemoryRequest, now time.Time) (domain.Memory, error) {
	id, err := domain.NewMemoryID(now, rand.Reader)
	if err != nil {
		return domain.Memory{}, err
	}
	lang := req.Lang
	if lang == "" {
		lang = "en"
	}
	ref, anchorPath, anchorHash, err := deriveSource(req.Source)
	if err != nil {
		return domain.Memory{}, err
	}
	return domain.Memory{
		ID: id, Kind: req.Kind, Scope: req.Scope, Title: req.Title, Body: req.Body, Lang: lang,
		Origin: string(by), Tier: domain.TierRecord, Status: domain.MemoryActive, Attested: false,
		AuthorPrincipal: "class:" + string(by),
		SourceRunID:     req.SourceRunID, SourceItem: req.SourceItem, SourceRef: ref, Evidence: req.Evidence,
		RecordedAt: now, ValidFrom: now, Tags: req.Tags, Paths: req.Paths, Pinned: req.Pinned,
		AnchorPath: anchorPath, AnchorHash: anchorHash,
	}.Canon(), nil
}

// replays refuses a line the replay would refuse, before it is durable: once
// journaled it would stop every later write.
func replays(lines ...journal.Line) error {
	if _, err := toOps(lines); err != nil {
		return fmt.Errorf("memory: not journaled, the replay would refuse the line: %w", err)
	}
	return nil
}

// commit appends one line and projects it.
func (s *Service) commit(ctx context.Context, l journal.Line) (api.MemoryResult, error) {
	if err := replays(l); err != nil {
		return api.MemoryResult{}, err
	}
	l, err := s.j.Append(l)
	if err != nil {
		return api.MemoryResult{}, unavailable(err)
	}
	res := api.MemoryResult{ID: l.ID, Seq: l.Seq}
	if s.tally != nil {
		s.tally.add(l)
	}
	ops, err := toOps([]journal.Line{l})
	if err == nil {
		err = s.Store.Apply(ctx, ops, s.j.Purged(), false)
	}
	if err != nil {
		s.log().Error("memory_projection_failed", "seq", l.Seq, "op", l.Op, "error", err.Error())
		return res, fmt.Errorf("%w (seq %d): %w", ErrPending, l.Seq, err)
	}
	s.log().Info("memory_op", "seq", l.Seq, "op", l.Op, "id", l.ID, "by", l.By)
	return res, nil
}

// Remember stores a new memory. The same body already active in the scope
// and kind returns that memory and writes nothing, so a retry is safe.
func (s *Service) Remember(ctx context.Context, by domain.Class, req api.MemoryRequest) (api.MemoryResult, error) {
	if err := curate(by); err != nil {
		return api.MemoryResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.sync(ctx)
	if err != nil {
		return api.MemoryResult{}, err
	}
	now := s.now()
	m, err := s.build(by, req, now)
	if err == nil {
		err = gate(m)
	}
	if err != nil {
		return api.MemoryResult{}, err
	}
	dup, err := s.Store.Duplicate(ctx, m.Scope, m.Kind, domain.MemoryContentHash(m.Body))
	if err != nil {
		return api.MemoryResult{}, unavailable(err)
	}
	if dup != "" {
		return api.MemoryResult{ID: dup, Duplicate: true}, nil
	}
	return s.commit(ctx, journal.Line{TS: now.Format(journal.TimeLayout), Op: journal.OpRemember, ID: m.ID, By: string(by), Rec: m.JSON()})
}

// active loads a memory a supersede or forget may act on, and the time of
// the op: never before the memory's own valid_from, even on a clock set back.
func (s *Service) active(ctx context.Context, id string) (domain.Memory, time.Time, error) {
	if !domain.ValidMemoryID(id) {
		return domain.Memory{}, time.Time{}, ErrNotFound
	}
	old, ok, err := s.Store.Get(ctx, id)
	switch {
	case err != nil:
		return old, time.Time{}, unavailable(err)
	case !ok:
		return old, time.Time{}, ErrNotFound
	case old.Status != domain.MemoryActive:
		return old, time.Time{}, conflict("%s is %s, not active", id, old.Status)
	}
	now := s.now()
	if now.Before(old.ValidFrom) {
		now = old.ValidFrom
	}
	return old, now, nil
}

// Supersede is the only edit: a new memory replaces id, which stays as
// history with valid_to set. Origin and provenance are the new write's own.
func (s *Service) Supersede(ctx context.Context, by domain.Class, id string, req api.MemoryRequest) (api.MemoryResult, error) {
	if err := curate(by); err != nil {
		return api.MemoryResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.sync(ctx)
	if err != nil {
		return api.MemoryResult{}, err
	}
	old, now, err := s.active(ctx, id)
	if err != nil {
		return api.MemoryResult{}, err
	}
	if old.Kind == domain.KindEpisode {
		return api.MemoryResult{}, conflict("an episode is immutable")
	}
	if req.Kind == "" {
		req.Kind = old.Kind
	}
	if req.Scope == "" {
		req.Scope = old.Scope
	}
	if req.Lang == "" {
		req.Lang = old.Lang
	}
	if req.Title == "" {
		req.Title = old.Title
	}
	if req.Tags == nil {
		req.Tags = old.Tags
	}
	if req.Paths == nil {
		req.Paths = old.Paths
	}
	m, err := s.build(by, req, now)
	if err != nil {
		return api.MemoryResult{}, err
	}
	m.Links = []domain.MemoryLink{{Kind: domain.LinkSupersedes, To: old.ID}}
	if err := gate(m); err != nil {
		return api.MemoryResult{}, err
	}
	dup, err := s.Store.Duplicate(ctx, m.Scope, m.Kind, domain.MemoryContentHash(m.Body))
	switch {
	case err != nil:
		return api.MemoryResult{}, unavailable(err)
	case dup == old.ID:
		return api.MemoryResult{}, conflict("the body is unchanged")
	case dup != "":
		return api.MemoryResult{}, conflict("%s already holds this body", dup)
	}
	return s.commit(ctx, journal.Line{TS: now.Format(journal.TimeLayout), Op: journal.OpSupersede, ID: m.ID, Ref: old.ID,
		By: string(by), Rec: m.JSON()})
}

// Forget retires a memory: a tombstone op. The content stays in the journal,
// the row and the export; Purge is what erases.
func (s *Service) Forget(ctx context.Context, by domain.Class, id, reason string) (api.MemoryResult, error) {
	if err := curate(by); err != nil {
		return api.MemoryResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.sync(ctx)
	if err != nil {
		return api.MemoryResult{}, err
	}
	rec, err := gateReason(reason)
	if err != nil {
		return api.MemoryResult{}, err
	}
	_, now, err := s.active(ctx, id)
	if err != nil {
		return api.MemoryResult{}, err
	}
	return s.commit(ctx, journal.Line{TS: now.Format(journal.TimeLayout), Op: journal.OpForget, ID: id, By: string(by), Rec: rec})
}

// Purge erases a memory's content: a purge line is appended, every earlier
// record of the id is replaced in place by its digest (the chain still
// verifies, no seq moves), the row and its export file are deleted. Backups
// taken before it still hold the content. A crash after the append is
// finished by the next Open.
func (s *Service) Purge(ctx context.Context, by domain.Class, id, reason string) (api.MemoryResult, error) {
	if err := curate(by); err != nil {
		return api.MemoryResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.sync(ctx)
	if err != nil {
		return api.MemoryResult{}, err
	}
	rec, err := gateReason(reason)
	if err != nil {
		return api.MemoryResult{}, err
	}
	// The one read of the chain a purge makes: is the id in any line.
	known := false
	if _, err := journal.Scan(s.journalDir(), func(l journal.Line) error {
		known = known || l.ID == id
		return nil
	}); err != nil {
		return api.MemoryResult{}, unavailable(err)
	}
	if !known || s.j.Purged()[id] {
		return api.MemoryResult{}, ErrNotFound
	}
	l := journal.Line{TS: s.now().Format(journal.TimeLayout), Op: journal.OpPurge, ID: id, By: string(by), Rec: rec}
	if err := replays(l); err != nil {
		return api.MemoryResult{}, err
	}
	if l, err = s.j.Append(l); err != nil {
		return api.MemoryResult{}, unavailable(err)
	}
	res := api.MemoryResult{ID: id, Seq: l.Seq}
	s.tally = nil // a redacted proposal or flag no longer counts
	if res.Files, err = s.j.Redact(id); err != nil {
		return res, unavailable(fmt.Errorf("purge journaled at seq %d, redaction failed (the next start finishes it): %w", l.Seq, err))
	}
	ops, _ := toOps([]journal.Line{l})
	if err := s.Store.Apply(ctx, ops, s.j.Purged(), false); err != nil {
		return res, fmt.Errorf("%w (seq %d): %w", ErrPending, l.Seq, err)
	}
	if err := pruneExport(s.exportDir(), func(rel string) bool {
		return !strings.HasPrefix(filepath.Base(rel), id+"-")
	}); err != nil {
		return res, fmt.Errorf("purged; the export file could not be removed: %w", err)
	}
	s.log().Info("memory_op", "seq", l.Seq, "op", l.Op, "id", id, "by", l.By, "files", len(res.Files))
	return res, nil
}

// Replay rebuilds the projection from the journal alone. A journal that does
// not verify is never replayed. One that is shorter than the database, or
// disagrees with it, is replayed only with force: the journal is the truth,
// and the caller has just been told what the database would lose.
func (s *Service) Replay(ctx context.Context, by domain.Class, force bool) (api.MemoryResult, error) {
	if err := curate(by); err != nil {
		return api.MemoryResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.j != nil && s.j.Lost() {
		s.j = nil // it closed itself: claim again
	}
	if s.j != nil && s.j.Check() != nil {
		// The files changed under the writer: take the lock again on what is there.
		_ = s.j.Close()
		s.j = nil
	}
	if s.j == nil {
		j, err := s.start(ctx)
		if err != nil {
			return api.MemoryResult{}, unavailable(err)
		}
		s.j, s.tally = j, nil
	}
	jseq, jsum := s.j.Head()
	seq, sum, err := s.Store.Head(ctx)
	if err != nil {
		return api.MemoryResult{}, unavailable(err)
	}
	if !force {
		v, err := s.look(seq)
		if err == nil {
			err = v.compare(seq, sum)
		}
		if err != nil {
			return api.MemoryResult{}, unavailable(fmt.Errorf("%w; replay with force to take the journal anyway", err))
		}
	}
	if err := s.Store.ApplyEach(ctx, s.ops(0, "", jseq, jsum), s.j.Purged(), true); err != nil {
		return api.MemoryResult{}, unavailable(err)
	}
	rows, err := s.Store.Dump(ctx)
	if err != nil {
		return api.MemoryResult{}, unavailable(err)
	}
	s.log().Info("memory_replay", "lines", jseq, "rows", len(rows), "force", force)
	return api.MemoryResult{Count: int(jseq), Seq: jseq, RowHash: domain.MemoryRowHash(rows)}, nil
}

// Export writes every memory, whatever its status, to
// Dir/export/<scope>/<kind>/<id>-<slug>.md and removes files of memories
// that are gone. Import needs nothing else.
func (s *Service) Export(ctx context.Context, by domain.Class) (api.MemoryResult, error) {
	if err := curate(by); err != nil {
		return api.MemoryResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sync(ctx); err != nil {
		return api.MemoryResult{}, err
	}
	rows, err := s.Store.Dump(ctx)
	if err != nil {
		return api.MemoryResult{}, unavailable(err)
	}
	if err := os.MkdirAll(s.exportDir(), 0o700); err != nil {
		return api.MemoryResult{}, err
	}
	keep := map[string]bool{}
	for _, m := range rows {
		rel := exportPath(m)
		keep[rel] = true
		if err := config.WriteSecret(filepath.Join(s.exportDir(), rel), marshalExport(m)); err != nil {
			return api.MemoryResult{}, err
		}
	}
	if err := pruneExport(s.exportDir(), func(rel string) bool { return keep[rel] }); err != nil {
		return api.MemoryResult{}, err
	}
	return api.MemoryResult{Count: len(rows), RowHash: domain.MemoryRowHash(rows)}, nil
}

// imported strips every authority claim from an export file. The folder is
// plain files, so what it says about a memory's origin, author, tier and
// attestation is a claim, and so is its pin: the row comes back as an import
// by the importing class, unattested, unpinned, at most a record, and still a
// quarantined proposal if nobody had decided on it. A proposal's scope is
// kept as the file says and Accept refuses any that is not a project. The origin the file named is kept for display.
// The lint runs again: a file cannot clear its own mark.
func imported(m domain.Memory, by domain.Class) domain.Memory {
	if m.Origin != domain.OriginImport {
		m.ClaimedOrigin = m.Origin
	}
	m.Origin, m.Attested, m.AuthorPrincipal = domain.OriginImport, false, "class:"+string(by)
	m.Pinned = false // a pin selects what every brief carries: a claim like the tier
	m.Tier = domain.TierRecord
	if m.Status == domain.MemoryProposed || m.Status == memoryRejected {
		m.Tier = domain.TierQuarantined
	}
	var all strings.Builder
	for _, t := range m.Texts() {
		all.WriteString(t.Value + "\n")
	}
	m.Suspicious = m.Suspicious || domain.InjectionLint(all.String())
	return m.Canon()
}

const memoryRejected = "rejected"

// Import restores an empty store from Dir/export alone. It is a restore, not
// a second write path: it refuses a store that holds anything, and every
// file passes the same gates as a new write. It cannot mint trust: see
// imported. Proposals come back as proposals, so the inbox survives.
func (s *Service) Import(ctx context.Context, by domain.Class) (api.MemoryResult, error) {
	if err := curate(by); err != nil {
		return api.MemoryResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.sync(ctx)
	if err != nil {
		return api.MemoryResult{}, err
	}
	have, err := s.Store.Dump(ctx)
	if err != nil {
		return api.MemoryResult{}, unavailable(err)
	}
	if held, _ := s.j.Head(); held > 0 || len(have) > 0 {
		return api.MemoryResult{}, conflict("import restores an empty store; this one holds %d journal lines and %d rows", held, len(have))
	}
	ms, err := readExport(s.exportDir())
	if err != nil {
		return api.MemoryResult{}, fmt.Errorf("%w: export: %w", domain.ErrInvalidMemory, err)
	}
	slices.SortFunc(ms, func(a, b domain.Memory) int { return strings.Compare(a.ID, b.ID) })
	ids, live := map[string]bool{}, map[string]bool{}
	for i, m := range ms {
		if err := gate(m); err != nil {
			return api.MemoryResult{}, fmt.Errorf("%s: %w", m.ID, err)
		}
		m = imported(m, by)
		if err := m.Validate(); err != nil {
			return api.MemoryResult{}, fmt.Errorf("%s: %w", m.ID, err)
		}
		ms[i] = m
		key := m.Scope + "\x00" + m.Kind + "\x00" + string(domain.MemoryContentHash(m.Body))
		switch {
		case ids[m.ID]:
			return api.MemoryResult{}, conflict("%s appears twice", m.ID)
		case m.Status == domain.MemoryActive && live[key]:
			return api.MemoryResult{}, conflict("%s repeats an active body", m.ID)
		}
		ids[m.ID] = true
		live[key] = live[key] || m.Status == domain.MemoryActive
	}
	now := s.now().Format(journal.TimeLayout)
	batch := make([]journal.Line, 0, len(ms))
	for _, m := range ms {
		for _, l := range m.Links {
			if !ids[l.To] {
				return api.MemoryResult{}, conflict("%s links to a memory the export lacks", m.ID)
			}
		}
		if m.SupersededBy != "" && !ids[m.SupersededBy] {
			return api.MemoryResult{}, conflict("%s is superseded by a memory the export lacks", m.ID)
		}
		batch = append(batch, journal.Line{TS: now, Op: journal.OpImport, ID: m.ID, By: string(by), Rec: m.JSON()})
	}
	if err := replays(batch...); err != nil {
		return api.MemoryResult{}, err
	}
	written, err := s.j.Init(batch)
	if err != nil {
		return api.MemoryResult{}, unavailable(err)
	}
	ops, err := toOps(written)
	if err == nil {
		err = s.Store.Apply(ctx, ops, nil, false)
	}
	if err != nil {
		return api.MemoryResult{Count: len(ms)}, fmt.Errorf("%w: %w", ErrPending, err)
	}
	s.log().Info("memory_import", "memories", len(ms), "by", string(by))
	return api.MemoryResult{Count: len(ms), Seq: int64(len(written)), RowHash: domain.MemoryRowHash(ms)}, nil
}

// Status reports the journal against its projection. It checks the files
// against the writer's checkpoint and reads the chain only when one moved, or
// when the database is behind; it changes nothing.
func (s *Service) Status(ctx context.Context) api.MemoryStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := api.MemoryStatus{State: "ok"}
	seq, sum, derr := s.Store.Head(ctx)
	v, jerr := s.look(seq)
	st.JournalSeq, st.JournalSum = v.seq, v.sum
	rows, rerr := s.Store.Dump(ctx)
	if derr = errors.Join(derr, rerr); derr != nil {
		st.State, st.Reason = "unavailable", "database: "+derr.Error()
		return st
	}
	st.DBSeq, st.DBSum, st.Rows, st.RowHash = seq, sum, len(rows), domain.MemoryRowHash(rows)
	var trunc *TruncatedError
	cerr := v.compare(seq, sum)
	switch {
	case jerr != nil:
		st.State, st.Reason = "broken", jerr.Error()
	case errors.As(cerr, &trunc):
		st.State, st.Reason = "truncated", cerr.Error()
	case cerr != nil:
		st.State, st.Reason = "diverged", cerr.Error()
	case seq < st.JournalSeq:
		st.State, st.Reason = "behind", "the next write or start applies the missing lines"
	}
	return st
}

// Verify replays the whole journal beside the tables and names the first row
// that differs. The head proves which lines were applied; only this proves
// the rows are still what those lines made: an UPDATE moves no head. It
// changes nothing, and reports a field's name, never its content.
func (s *Service) Verify(ctx context.Context) api.MemoryVerify {
	s.mu.Lock()
	defer s.mu.Unlock()
	seq, sum, err := s.Store.Head(ctx)
	v, jerr := s.look(seq)
	switch {
	case jerr != nil:
		return api.MemoryVerify{State: "broken", Reason: jerr.Error()}
	case err != nil:
		return api.MemoryVerify{State: "unavailable", Reason: "database: " + err.Error()}
	case v.compare(seq, sum) != nil || seq != v.seq:
		return api.MemoryVerify{State: "skipped", Reason: fmt.Sprintf("the database is at seq %d and the journal at %d: see status", seq, v.seq)}
	}
	have, want, err := s.Store.Project(ctx, s.ops(0, "", v.seq, v.sum), v.purged)
	var src *sourceError
	switch {
	case errors.As(err, &src), errors.Is(err, domain.ErrMemoryLine):
		return api.MemoryVerify{State: "broken", Reason: err.Error()}
	case err != nil:
		return api.MemoryVerify{State: "unavailable", Reason: "database: " + err.Error()}
	}
	out := api.MemoryVerify{State: "ok", Rows: len(want), RowHash: domain.MemoryRowHash(want), DBRowHash: domain.MemoryRowHash(have)}
	if out.First = domain.MemoryFirstDivergence(have, want); out.First != "" || out.RowHash != out.DBRowHash {
		out.State, out.Reason = "diverged", "the rows are not what the journal makes; a replay rebuilds them from the journal"
	}
	return out
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.DiscardHandler)
}
