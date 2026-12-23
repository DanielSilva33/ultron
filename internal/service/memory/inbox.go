package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
)

// acceptRec is the record of an accept line. It has no attested field: a
// bearer token proves a class, not a person, so nothing can claim presence.
type acceptRec struct {
	Tier string `json:"tier"`
}

// Authority of the inbox. Every decision is the
// curating class's, and that is the whole rule: a proposal's origin is the
// token class that wrote it and is never read here, and a decision is
// stored unattested whatever the tier or scope.

func inboxItem(m domain.Memory, now time.Time) api.InboxItem {
	return api.InboxItem{ID: m.ID, Kind: m.Kind, Project: strings.TrimPrefix(m.Scope, "project:"), Origin: m.Origin,
		Title: m.Title, Tier: m.Tier, Attested: m.Attested, RecordedAt: m.RecordedAt.Format(time.RFC3339),
		AgeDays: max(0, int(now.Sub(m.RecordedAt)/(24*time.Hour))), Suspicious: m.Suspicious,
		NonEnglish: domain.NonEnglish(m.Title + "\n" + m.Body)}
}

// Inbox lists the proposals, oldest first, each link with the state of its
// target, and the active memories promoted without attestation.
func (s *Service) Inbox(ctx context.Context, by domain.Class) (api.Inbox, error) {
	if err := curate(by); err != nil {
		return api.Inbox{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := api.Inbox{Proposals: []api.InboxItem{}, Unattested: []api.InboxItem{}}
	rows, err := s.Store.Proposed(ctx)
	if err != nil {
		return out, unavailable(err)
	}
	now := s.now()
	for _, m := range rows {
		it := inboxItem(m, now)
		for _, l := range m.Links {
			il := api.InboxLink{Kind: l.Kind, To: l.To, Status: "missing"}
			t, ok, err := s.Store.Get(ctx, l.To)
			if err != nil {
				return out, unavailable(err)
			}
			if ok {
				il.Status, il.SameScope = t.Status, t.Scope == m.Scope
			}
			it.Links = append(it.Links, il)
		}
		out.Proposals = append(out.Proposals, it)
	}
	if rows, err = s.Store.Unattested(ctx); err != nil {
		return out, unavailable(err)
	}
	for _, m := range rows {
		out.Unattested = append(out.Unattested, inboxItem(m, now))
	}
	return out, nil
}

// proposal loads a row an inbox verb may decide on.
func (s *Service) proposal(ctx context.Context, id string) (domain.Memory, error) {
	if !domain.ValidMemoryID(id) {
		return domain.Memory{}, ErrNotFound
	}
	p, ok, err := s.Store.Get(ctx, id)
	switch {
	case err != nil:
		return p, unavailable(err)
	case !ok:
		return p, ErrNotFound
	case p.Status != domain.MemoryProposed:
		return p, conflict("%s is %s, not proposed", id, p.Status)
	}
	return p, nil
}

// target re-checks, at decision time, the memory a proposal would replace
// or duplicate: it exists, is active and is in the proposal's scope.
func (s *Service) target(ctx context.Context, p domain.Memory, id string) (time.Time, error) {
	old, at, err := s.active(ctx, id)
	switch {
	case err != nil:
		return at, err
	case old.ID == p.ID || old.Scope != p.Scope:
		return at, conflict("%s is not in the proposal's scope", id)
	}
	return at, nil
}

// Accept makes a proposal an active memory of tier record or curated.
// With supersedes it replaces that memory, as `supersede <id> --by` asks.
// A link the proposer chose is never followed on its own: a proposal that
// claims to supersede is accepted only by naming that same target.
func (s *Service) Accept(ctx context.Context, by domain.Class, id string, a api.MemoryAction) (api.MemoryResult, error) {
	if err := curate(by); err != nil {
		return api.MemoryResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.sync(ctx)
	if err != nil {
		return api.MemoryResult{}, err
	}
	tier := a.Tier
	if tier == "" {
		tier = domain.TierRecord
	}
	if tier != domain.TierRecord && tier != domain.TierCurated {
		return api.MemoryResult{}, invalidTier()
	}
	p, err := s.proposal(ctx, id)
	if err != nil {
		return api.MemoryResult{}, err
	}
	// Propose refuses any other scope, so only an import can hold one here.
	if !strings.HasPrefix(p.Scope, "project:") {
		return api.MemoryResult{}, conflict("%s is scoped %s: a proposal is accepted into a project only; reject it and write the memory as the operator", id, p.Scope)
	}
	// Propose checks the slug too; a restored or edited export file may
	// name a project this brain has never seen an event from.
	var unknown *Refusal
	if err := s.registered(ctx, strings.TrimPrefix(p.Scope, "project:")); errors.As(err, &unknown) {
		return api.MemoryResult{}, conflict("%s is scoped %s, which is not a registered project: work from that project's folder once, or reject it", id, p.Scope)
	} else if err != nil {
		return api.MemoryResult{}, err
	}
	claimed := ""
	if i := slices.IndexFunc(p.Links, func(l domain.MemoryLink) bool { return l.Kind == domain.LinkSupersedes }); i >= 0 {
		claimed = p.Links[i].To
	}
	switch {
	case claimed != "" && a.Supersedes == "":
		return api.MemoryResult{}, conflict("%s claims to supersede %s: decide with supersede %s --by %s, or reject it", id, claimed, claimed, id)
	case claimed != "" && claimed != a.Supersedes:
		return api.MemoryResult{}, conflict("%s claims to supersede %s, not %s", id, claimed, a.Supersedes)
	}
	now := s.now()
	if a.Supersedes != "" {
		if now, err = s.target(ctx, p, a.Supersedes); err != nil {
			return api.MemoryResult{}, err
		}
	}
	dup, err := s.Store.Duplicate(ctx, p.Scope, p.Kind, domain.MemoryContentHash(p.Body))
	switch {
	case err != nil:
		return api.MemoryResult{}, unavailable(err)
	case dup != "" && dup == a.Supersedes:
		return api.MemoryResult{}, conflict("the body is unchanged")
	case dup != "":
		return api.MemoryResult{}, conflict("%s already holds this body: merge %s --into %s", dup, id, dup)
	}
	rec, _ := json.Marshal(acceptRec{Tier: tier})
	res, err := s.commit(ctx, journal.Line{TS: now.Format(journal.TimeLayout), Op: journal.OpAccept, ID: id, Ref: a.Supersedes,
		By: string(by), Rec: rec})
	res.Tier, res.Unattested = tier, true
	return res, err
}

func invalidTier() error {
	return fmt.Errorf("%w: tier: want %s or %s", domain.ErrInvalidMemory, domain.TierRecord, domain.TierCurated)
}

// Reject closes a proposal. The reason stays in the journal.
func (s *Service) Reject(ctx context.Context, by domain.Class, id, reason string) (api.MemoryResult, error) {
	return s.close(ctx, by, id, journal.OpReject, "", reason)
}

// Merge closes a proposal as a duplicate of an active memory in its scope.
// The target is not changed: content is immutable.
func (s *Service) Merge(ctx context.Context, by domain.Class, id, into string) (api.MemoryResult, error) {
	return s.close(ctx, by, id, journal.OpMerge, into, "")
}

func (s *Service) close(ctx context.Context, by domain.Class, id, op, into, reason string) (api.MemoryResult, error) {
	if err := curate(by); err != nil {
		return api.MemoryResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.sync(ctx)
	if err != nil {
		return api.MemoryResult{}, err
	}
	if op == journal.OpReject && strings.TrimSpace(reason) == "" {
		return api.MemoryResult{}, conflict("reject needs a reason")
	}
	rec, err := gateReason(reason)
	if err != nil {
		return api.MemoryResult{}, err
	}
	p, err := s.proposal(ctx, id)
	if err != nil {
		return api.MemoryResult{}, err
	}
	if op == journal.OpMerge {
		if _, err := s.target(ctx, p, into); err != nil {
			return api.MemoryResult{}, err
		}
	}
	return s.commit(ctx, journal.Line{TS: s.now().Format(journal.TimeLayout), Op: op, ID: id, Ref: into, By: string(by), Rec: rec})
}

// Expire closes every proposal recorded more than domain.ProposalTTL ago:
// nothing but an inbox verb touches a proposal, and each of them ends it.
// The brain runs it on a ticker; a second run finds nothing.
func (s *Service) Expire(ctx context.Context) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	err := s.sync(ctx)
	if err != nil {
		return 0, err
	}
	rows, err := s.Store.Proposed(ctx)
	if err != nil {
		return 0, unavailable(err)
	}
	now := s.now()
	rec, _ := json.Marshal(struct {
		Reason string `json:"reason"`
	}{"expired"})
	n := 0
	for _, m := range rows {
		if now.Sub(m.RecordedAt) < domain.ProposalTTL {
			continue
		}
		l := journal.Line{TS: now.Format(journal.TimeLayout), Op: journal.OpExpire, ID: m.ID, By: journal.ByBrain, Rec: rec}
		if _, err := s.commit(ctx, l); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// RunExpiry runs Expire once at start, then on every tick, until ctx ends.
// A failed pass is logged and the next tick tries again.
func (s *Service) RunExpiry(ctx context.Context, ticks <-chan time.Time) {
	passes, total := 0, 0
	defer func() { s.log().Info("memory_expiry_stopped", "passes", passes, "expired", total) }()
	for ctx.Err() == nil {
		n, err := s.Expire(ctx)
		passes, total = passes+1, total+n
		switch {
		case err != nil && ctx.Err() == nil:
			s.log().Warn("memory_expiry_failed", "error", err.Error(), "expired", n)
		case n > 0:
			s.log().Info("memory_proposals_expired", "count", n)
		}
		select {
		case <-ctx.Done():
		case <-ticks:
		}
	}
}
