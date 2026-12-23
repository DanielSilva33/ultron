package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
)

// HarvestStore is what the harvest reads and records beside the journal.
type HarvestStore interface {
	HarvestUsed(ctx context.Context, project string, from time.Time) (n int, err error)
	HarvestSeen(ctx context.Context, batch string) (bool, error)
	ActiveIn(ctx context.Context, scopes []string) ([]domain.Memory, error)
	InDocs(ctx context.Context, scopes []string, norm string) (bool, error)
	SaveHarvest(ctx context.Context, b api.HarvestBatch) error
	HarvestBatches(ctx context.Context, limit int) ([]api.HarvestBatch, error)
	HarvestSince(ctx context.Context, from time.Time) (api.HarvestPasses, error)
	HarvestRows(ctx context.Context, batch string) ([]domain.Memory, error)
}

const (
	harvestKnown  = 40 // rows shown to the model as what a correction may name
	harvestListed = 50 // batches in a list
	globalScope   = "global"
)

// mayHarvest holds the brain's own switch: config.json is the edge's, and
// whoever has the edge token can skip it. Off is asked before the journal is
// touched, since the first harvest line shuts older brains out of it. An
// undo does not ask.
func (s *Service) mayHarvest(by domain.Class) error {
	switch {
	case !by.Allows(domain.CapHarvest):
		return ErrForbidden
	case !s.HarvestOn:
		return ErrHarvestOff
	}
	return nil
}

// harvested decodes a harvest line's record and refuses what Harvest never
// writes: any trust, a pin, a mark of attestation, a row outside a project, a
// proof with no quote. It asks for the quote's shape only: the rules about a
// yes change, a journaled line does not.
func harvested(l journal.Line) (domain.Memory, error) {
	var m domain.Memory
	dec := json.NewDecoder(bytes.NewReader(l.Rec))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil || m.ID != l.ID {
		return m, errors.New("the record is not a memory with the line's id")
	}
	switch {
	case m.Origin != domain.OriginHarvester || m.AuthorPrincipal != "class:"+l.By:
		return m, errors.New("a harvest record has the harvester's origin and the line's class")
	case m.Attested || m.Pinned || m.Suspicious || m.Status != domain.MemoryActive || m.Tier != domain.TierRecord || !strings.HasPrefix(m.Scope, "project:"):
		return m, errors.New("a harvest record is an active record of a project, unattested and unpinned")
	case slices.Contains(m.Tags, domain.TagProven) != (m.Evidence != "") || m.Evidence != "" && !domain.QuoteShaped(m.Evidence):
		return m, errors.New("a harvest record has a quote of a few words and the mark of it, or neither")
	case !slices.ContainsFunc(m.Tags, func(t string) bool {
		id, ok := strings.CutPrefix(t, domain.HarvestTag(""))
		return ok && domain.ValidHarvestBatch(id)
	}):
		return m, errors.New("a harvest record names its batch")
	}
	return m, m.Validate()
}

func dayOf(now time.Time) time.Time { return now.UTC().Truncate(24 * time.Hour) }

// HarvestState is asked before a model is: with nothing left there is
// nothing to pay for.
func (s *Service) HarvestState(ctx context.Context, by domain.Class, project string) (api.HarvestState, error) {
	if err := s.mayHarvest(by); err != nil {
		return api.HarvestState{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sync(ctx); err != nil {
		return api.HarvestState{}, err
	}
	scope, err := s.harvestScope(ctx, project)
	if err != nil {
		return api.HarvestState{}, err
	}
	used, err := s.Store.HarvestUsed(ctx, project, dayOf(s.now()))
	if err != nil {
		return api.HarvestState{}, unavailable(err)
	}
	rows, err := s.Store.ActiveIn(ctx, []string{scope, globalScope})
	if err != nil {
		return api.HarvestState{}, unavailable(err)
	}
	st := api.HarvestState{Left: max(domain.HarvestPerProjectDay-used, 0), Known: []api.HarvestKnown{}}
	for _, m := range rows {
		if nameable(m, scope) && !m.Suspicious && len(st.Known) < harvestKnown {
			st.Known = append(st.Known, api.HarvestKnown{ID: m.ID, Kind: m.Kind, Title: m.Title})
		}
	}
	return st, nil
}

func (s *Service) harvestScope(ctx context.Context, project string) (string, error) {
	if _, err := domain.SearchScopes(project); err != nil || project == "" || project == domain.OtherProject {
		return "", refuse(domain.ReasonScope, "want a project slug")
	}
	return "project:" + project, s.registered(ctx, project)
}

// nameable: a memory the model is shown, to correct by its id.
func nameable(m domain.Memory, scope string) bool {
	return m.Status == domain.MemoryActive && (m.Scope == scope || m.Scope == globalScope) &&
		m.Kind != domain.KindEpisode && m.Tier != "operator" && !m.Pinned
}

// Harvest stores what a model read out of a person's turns, active at once
// and as a record of its project, whatever the model says: the quote is his,
// the title and the body are not. A quote that stands in what he typed
// (domain.QuoteIn) is kept and tagged, and earns nothing. A correction
// contradicts the row it names and leaves it as it is. A row a gate refuses
// is counted and leaves nothing behind.
func (s *Service) Harvest(ctx context.Context, by domain.Class, req api.HarvestRequest) (api.HarvestResult, error) {
	res := api.HarvestResult{Batch: req.Batch, IDs: []string{}, Dropped: map[string]int{}}
	if err := s.mayHarvest(by); err != nil {
		return res, err
	}
	switch {
	case !domain.ValidHarvestBatch(req.Batch):
		return res, refuse(domain.ReasonInvalid, "batch: want 12 hex digits")
	case len(req.Rows) > domain.HarvestRowsPerPass:
		return res, refuse(domain.ReasonInvalid, "over %d rows", domain.HarvestRowsPerPass)
	case len(req.Said) == 0 || len(req.Said) > domain.HarvestTurnsPerPass ||
		slices.ContainsFunc(req.Said, func(t string) bool { return utf8.RuneCountInString(t) > domain.MaxTurnText }):
		return res, refuse(domain.ReasonInvalid, "said: want 1 to %d turns", domain.HarvestTurnsPerPass)
	case !domain.ValidMemoryRun(req.Session) || strings.Contains(req.Session, ":"):
		return res, refuse(domain.ReasonInvalid, "session")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sync(ctx); err != nil {
		return res, err
	}
	scope, err := s.harvestScope(ctx, req.Project)
	if err != nil {
		return res, err
	}
	if res.Repeat, err = s.Store.HarvestSeen(ctx, req.Batch); err != nil {
		return res, unavailable(err)
	}
	if res.Repeat {
		// It may have broken off after a row. Without the pass's own record,
		// no list shows the rows it did store, and nobody could undo them.
		rows, err := s.Store.HarvestRows(ctx, req.Batch)
		if err != nil {
			return res, unavailable(err)
		}
		return res, s.savePass(ctx, req, len(rows), res.Dropped)
	}
	for _, r := range req.Rows {
		m, err := s.harvestRow(ctx, by, req, r, scope)
		if ref, ok := errors.AsType[*Refusal](err); ok {
			res.Dropped[ref.Reason]++
			continue
		}
		if err != nil {
			return res, err
		}
		res.IDs = append(res.IDs, m.ID)
	}
	return res, s.savePass(ctx, req, len(res.IDs), res.Dropped)
}

// savePass records the pass; one already recorded stays as it is.
func (s *Service) savePass(ctx context.Context, req api.HarvestRequest, stored int, dropped map[string]int) error {
	if err := s.Store.SaveHarvest(ctx, api.HarvestBatch{ID: req.Batch, Project: req.Project, Session: req.Session, At: s.now(),
		Turns: len(req.Said), Stored: stored, Dropped: dropped}); err != nil {
		return unavailable(err)
	}
	return nil
}

func (s *Service) harvestRow(ctx context.Context, by domain.Class, req api.HarvestRequest, r api.HarvestRow, scope string) (domain.Memory, error) {
	var none domain.Memory
	if !slices.Contains(domain.HarvestKinds, r.Kind) {
		return none, refuse(domain.ReasonInvalid, "kind")
	}
	// What stands around the quote is what the checks read: a quote the operator did not
	// type, by a letter, leaves them nothing. One of a word or two stands all
	// over a long turn and says nothing: its shape is asked first.
	sentences := ""
	if domain.QuoteShaped(r.Quote) {
		sentences = domain.QuotedSentences(r.Quote, req.Said)
	}
	if sentences == "" {
		return none, refuse(domain.ReasonNoQuote, "no words of his to read")
	}
	// Beside a turn that holds an order to the reader, a row may be that
	// order's: only the words of a clean turn keep it.
	clean := slices.DeleteFunc(slices.Clone(req.Said), domain.HarvestLint)
	if len(clean) < len(req.Said) && domain.QuotedSentences(r.Quote, clean) == "" {
		return none, refuse(domain.ReasonLint, "its words stand in no clean turn")
	}
	proven := domain.QuoteIn(r.Quote, clean)
	tags := []string{domain.HarvestTag(req.Batch)}
	mr := api.MemoryRequest{Kind: r.Kind, Scope: scope, Title: r.Title, Body: r.Body, SourceRunID: domain.RunName(req.Session)}
	if proven { // any other is not kept: it would read as proof
		mr.Evidence, tags = domain.FoldQuote(r.Quote), append(tags, domain.TagProven)
	}
	if r.Kind == domain.KindCorrection {
		mr.Kind, tags = domain.KindFact, append(tags, domain.KindCorrection)
	}
	now := s.now()
	var links []domain.MemoryLink
	named := ""
	if r.Replaces != "" && (r.Kind == domain.KindCorrection || r.Kind == domain.KindDecision) {
		old, ok, err := s.Store.Get(ctx, r.Replaces)
		if err != nil {
			return none, unavailable(err)
		}
		if proven {
			named = r.Replaces
		}
		// Not one it was shown: the row stands alone.
		if ok && old.Status == domain.MemoryActive && (old.Scope == scope || old.Scope == globalScope) {
			links = append(links, domain.MemoryLink{Kind: domain.LinkContradicts, To: old.ID})
		}
	}
	mr.Tags = tags
	m, err := s.build(by, mr, now)
	if err != nil {
		return none, err
	}
	m.Origin, m.Links = domain.OriginHarvester, links
	if err := textGates(m.Texts(), m.Body, domain.MemoryBodyMax(m.Kind), memoryCaps); err != nil {
		return none, err
	}
	var all strings.Builder
	for _, t := range m.Texts() {
		all.WriteString(t.Value + "\n")
	}
	switch {
	case domain.HarvestLint(all.String()):
		return none, refuse(domain.ReasonLint, "reads like an instruction override")
	case domain.AuthorityLint(all.String()), domain.GivesLeave(sentences):
		return none, refuse(domain.ReasonAuthority, "a memory never grants permission")
	}
	if err := gate(m); err != nil {
		return none, refuse(domain.ReasonInvalid, "%s", err)
	}
	if err := s.harvestKnownAlready(ctx, m, scope, named); err != nil {
		return none, err
	}
	used, err := s.Store.HarvestUsed(ctx, req.Project, dayOf(s.now()))
	if err != nil {
		return none, unavailable(err)
	}
	if used >= domain.HarvestPerProjectDay {
		return none, refuse(domain.ReasonOverBudget, "the day's budget is used up")
	}
	m = m.Canon()
	_, err = s.commit(ctx, journal.Line{TS: now.Format(journal.TimeLayout), Op: journal.OpHarvest, ID: m.ID, By: string(by), Rec: m.JSON()})
	return m, err
}

// harvestKnownAlready refuses a body an active memory or a doc already says.
// The row a quoted correction names does not count: it may repeat its words.
func (s *Service) harvestKnownAlready(ctx context.Context, m domain.Memory, scope, named string) error {
	scopes := []string{scope, globalScope}
	have, err := s.Store.ActiveIn(ctx, scopes)
	if err != nil {
		return unavailable(err)
	}
	norm := domain.MemoryNorm(m.Body)
	for _, h := range have {
		hn := domain.MemoryNorm(h.Body)
		if hn != norm && (h.ID == named || !domain.NearDuplicate(norm, hn)) {
			continue
		}
		if err := s.Store.Hit(ctx, h.ID); err != nil {
			return unavailable(err)
		}
		return refuse(domain.ReasonDuplicate, "%s says it", h.ID)
	}
	if utf8.RuneCountInString(norm) < domain.NearDuplicateMin {
		return nil
	}
	switch in, err := s.Store.InDocs(ctx, scopes, norm); {
	case err != nil:
		return unavailable(err)
	case in:
		return refuse(domain.ReasonInDocs, "a doc says it")
	}
	return nil
}

// Batches lists the newest harvest passes that stored a row, and adds up all
// of the last day.
func (s *Service) Batches(ctx context.Context) (api.HarvestBatches, error) {
	bs, err := s.Store.HarvestBatches(ctx, harvestListed)
	if err != nil {
		return api.HarvestBatches{}, unavailable(err)
	}
	if bs == nil {
		bs = []api.HarvestBatch{}
	}
	day, err := s.Store.HarvestSince(ctx, s.now().Add(-24*time.Hour))
	if err != nil {
		return api.HarvestBatches{}, unavailable(err)
	}
	return api.HarvestBatches{Batches: bs, LastDay: day}, nil
}

// UndoBatch takes back a pass: its active rows retire. It is safe to run twice, and after a failure.
func (s *Service) UndoBatch(ctx context.Context, by domain.Class, batch string) (api.HarvestUndo, error) {
	res := api.HarvestUndo{Batch: batch}
	if err := curate(by); err != nil {
		return res, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.sync(ctx); err != nil {
		return res, err
	}
	if !domain.ValidHarvestBatch(batch) {
		return res, ErrNotFound
	}
	rows, err := s.Store.HarvestRows(ctx, batch)
	if err != nil {
		return res, unavailable(err)
	}
	if len(rows) == 0 {
		return res, ErrNotFound
	}
	rec, err := gateReason("undo of batch " + batch)
	if err != nil {
		return res, err
	}
	for _, m := range rows {
		if m.Status != domain.MemoryActive {
			res.Left++
			continue
		}
		now := s.now()
		if now.Before(m.ValidFrom) {
			now = m.ValidFrom
		}
		if _, err := s.commit(ctx, journal.Line{TS: now.Format(journal.TimeLayout), Op: journal.OpUndo, ID: m.ID, By: string(by), Rec: rec}); err != nil {
			return res, fmt.Errorf("%d of %d rows taken back: %w", res.Retired, len(rows), err)
		}
		res.Retired++
	}
	return res, nil
}
