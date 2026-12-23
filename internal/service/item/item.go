// Package item is the board's write path. Every change is one verb
// that domain.Item.Apply accepted, journaled in the transaction that writes
// the row it leaves.
package item

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// ErrDrift: the rows are not what the journal folds to.
var ErrDrift = errors.New("item: the rows are not the journal's fold")

// Store is repository/postgres.Item.
type Store interface {
	Write(ctx context.Context, fn func(domain.ItemTx) error) error
	Get(ctx context.Context, id string) (domain.Item, bool, error)
}

// Reader is repository/postgres.Item on the read-only pool: the board is
// read as ultron_ro.
type Reader interface {
	Views(ctx context.Context, f domain.ItemFilter) (domain.ItemPage, error)
	View(ctx context.Context, id string) (domain.ItemView, bool, error)
	Events(ctx context.Context, id string) ([]domain.ItemEvent, error)
	Journal(ctx context.Context) ([]domain.ItemEvent, []domain.Item, error)
	// MainSeen: a main session of project, still open, was seen after since.
	MainSeen(ctx context.Context, project string, since time.Time) (bool, error)
	// Told is Service.Told since a time.
	Told(ctx context.Context, project string, since time.Time, after int64) ([]domain.ItemTold, int64, error)
}

type Service struct {
	Store Store
	Read  Reader
	Now   func() time.Time // nil: time.Now
	Seen  *Presence        // nil: no loop and no waiting session is known
}

// ErrSecret: a text field looks like a credential. Nothing was written.
var ErrSecret = errors.New("item: a field looks like a secret")

func secret(s string) bool {
	if scanner.Suspicious(s) {
		return true
	}
	return strings.Contains(s, "\n") && slices.ContainsFunc(strings.Split(s, "\n"), scanner.Suspicious)
}

// gate scans every free-text field a caller wrote, before the journal is
// touched: the row and the journal are read back into sessions.
func gate(d domain.ItemData) error {
	text := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	list := func(p *[]string) string {
		if p == nil {
			return ""
		}
		return strings.Join(*p, "\n")
	}
	src := domain.ItemSource{}
	if d.Source != nil {
		src = *d.Source
	}
	for _, f := range []struct{ name, v string }{
		{"project", d.Project}, {"source.kind", src.Kind}, {"class", text(d.Class)}, {"checks", list(d.Checks)}, {"run", d.Run},
		{"title", text(d.Title)}, {"goal", text(d.Goal)}, {"context", text(d.Context)}, {"accept", text(d.Accept)},
		{"out_of_scope", text(d.OutOfScope)}, {"spec_ref", text(d.SpecRef)}, {"touches", list(d.Touches)},
		{"source", src.ExternalID + "\n" + src.URL}, {"dedup_key", d.DedupKey}, {"holder", d.Holder},
		{"reason", d.Reason}, {"answer", d.Answer},
	} {
		if secret(f.v) {
			return fmt.Errorf("%w: %s", ErrSecret, f.name)
		}
	}
	return nil
}

// Board lists items as the board shows them: live ones in queue order, then
// the last ones done.
func (s Service) Board(ctx context.Context, f domain.ItemFilter) (domain.ItemPage, error) {
	return s.Read.Views(ctx, f)
}

// View is one item as the board shows it.
func (s Service) View(ctx context.Context, id string) (domain.ItemView, error) {
	v, ok, err := s.Read.View(ctx, id)
	if err == nil && !ok {
		err = fmt.Errorf("%w: %s", domain.ErrItemNotFound, id)
	}
	return v, err
}

// The channel of the moves code derives.
const brainChannel = "code"

// A generated id skips the numbers imported ids already took.
const idTries = 1000

// now is the event clock, at the precision the row keeps: a replay reads
// the journaled time back and must find the same instant.
func (s Service) now() time.Time {
	now := time.Now
	if s.Now != nil {
		now = s.Now
	}
	return now().UTC().Truncate(time.Microsecond)
}

func micro(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC().Truncate(time.Microsecond)
	return &u
}

// Prefix is the prefix of a project's generated ids (<PROJECT>-<n>): the
// letters of its slug in upper case, eight at most.
func Prefix(project string) string {
	var b []byte
	for i := 0; i < len(project) && len(b) < 8; i++ {
		if c := project[i]; c >= 'a' && c <= 'z' {
			b = append(b, c-'a'+'A')
		}
	}
	if len(b) < 2 {
		return "ITEM"
	}
	return string(b)
}

// NextID takes a free generated id of project.
func NextID(ctx context.Context, tx domain.ItemTx, project string) (string, error) {
	for range idTries {
		n, err := tx.NextNumber(ctx, project)
		if err != nil {
			return "", err
		}
		id := fmt.Sprintf("%s-%d", Prefix(project), n)
		if _, taken, err := tx.Get(ctx, id); err != nil || !taken {
			return id, err
		}
	}
	return "", fmt.Errorf("%w: no free id under %s, pass one", domain.ErrItemConflict, Prefix(project))
}

// Create adds (op add) or proposes (op propose) an item; an empty id takes
// the project's next generated one. With a dedup key the project already
// holds, it returns that item and created false; an add that would land on
// another author's item is a conflict, so the operator's spec is never dropped unsaid.
func (s Service) Create(ctx context.Context, by domain.Principal, channel string, op domain.ItemOp, id string, d domain.ItemData) (it domain.Item, created bool, err error) {
	if op != domain.OpAdd && op != domain.OpPropose {
		return it, false, fmt.Errorf("%w: %s does not create an item", domain.ErrItemInvalid, op)
	}
	// Before the dedup read: a caller that may not create learns nothing.
	if _, err = domain.ItemMove(op, by, ""); err != nil {
		return it, false, err
	}
	if err = gate(d); err != nil {
		return it, false, err
	}
	if err = d.CheckKeys(id); err != nil {
		return it, false, err
	}
	at := s.now()
	err = s.Store.Write(ctx, func(tx domain.ItemTx) error {
		if d.DedupKey != "" {
			prev, ok, err := tx.Dedup(ctx, d.Project, d.DedupKey)
			if err != nil {
				return err
			}
			if ok && op == domain.OpAdd && (prev.OriginTrust != domain.TrustOperator || id != "" && id != prev.ID) {
				return fmt.Errorf("%w: %s (%s, from %s) already holds this dedup key", domain.ErrItemConflict, prev.ID, prev.State, prev.OriginTrust)
			}
			if ok {
				it = prev
				return nil
			}
		}
		var over error // the caps are for proposals: a card under an idea's ok has that one's
		if by == domain.PrincipalAgent {
			if over = quota(ctx, tx, d.Project, d.Run, at); over != nil && (d.Parent == "" || !errors.Is(over, domain.ErrItemQuota)) {
				return over
			}
		}
		if id == "" {
			if id, err = NextID(ctx, tx, d.Project); err != nil {
				return err
			}
		}
		if it, err = tx.Apply(ctx, domain.ItemEvent{ItemID: id, Op: op, By: by, Channel: channel, At: at, Data: d}); err != nil {
			return err
		}
		if by == domain.PrincipalAgent && d.Kind == domain.ItemTask && d.Parent != "" {
			if it, err = adoptAgents(ctx, tx, it, d.Run, at); err != nil {
				return err
			}
		}
		if over != nil && it.ApprovedAt == nil {
			return over
		}
		created = true
		it, err = Settle(ctx, tx, it, at)
		return err
	})
	if err != nil {
		return domain.Item{}, false, err
	}
	return it, created, nil
}

// quota bounds what agents file, with the caps of memory proposals. The run
// id is the caller's claim, so the day in all is the hard bound. The store
// serialises writers: the count holds until this transaction commits.
func quota(ctx context.Context, tx domain.ItemTx, project, run string, at time.Time) error {
	perRun, perProject, all, err := tx.AgentProposals(ctx, project, run, at.Truncate(24*time.Hour))
	switch {
	case err != nil:
		return err
	case perRun >= domain.ProposalsPerRun:
		return fmt.Errorf("%w: this run has proposed %d items", domain.ErrItemQuota, perRun)
	case perProject >= domain.ProposalsPerProjectDay:
		return fmt.Errorf("%w: agents have proposed %d items in this project today (UTC)", domain.ErrItemQuota, perProject)
	case all >= domain.ProposalsPerClassDay:
		return fmt.Errorf("%w: agents have proposed %d items today (UTC) across all projects", domain.ErrItemQuota, all)
	}
	return nil
}

// Apply moves an existing item and returns it as the transaction left it.
func (s Service) Apply(ctx context.Context, by domain.Principal, channel, id string, op domain.ItemOp, d domain.ItemData) (it domain.Item, err error) {
	if op == domain.OpAdd || op == domain.OpPropose {
		return it, fmt.Errorf("%w: %s creates an item", domain.ErrItemInvalid, op)
	}
	if err = gate(d); err != nil {
		return it, err
	}
	d.RunAfter, d.LandRetryAt, d.LaneUntil = micro(d.RunAfter), micro(d.LandRetryAt), micro(d.LaneUntil)
	at := s.now()
	err = s.Store.Write(ctx, func(tx domain.ItemTx) error {
		e := domain.ItemEvent{ItemID: id, Op: op, By: by, Channel: channel, At: at, Data: d}
		if op == domain.OpUnblock && by == domain.PrincipalOperator {
			it, err = answered(ctx, tx, e)
		} else {
			it, err = tx.Apply(ctx, e)
		}
		if err != nil {
			return err
		}
		// A set can satisfy what a dependency block waits on, and no later
		// landing would lift it. Only a set of deps: a block just placed stays.
		if op == domain.OpSet && d.Deps != nil && it.State == domain.ItemBlocked && it.BlockKind == domain.BlockDependency {
			next, moved, err := try(ctx, tx, id, domain.OpUnblock, at)
			if err != nil {
				return err
			}
			if moved {
				it = next
			}
		}
		it, err = Settle(ctx, tx, it, at)
		return err
	})
	if err != nil {
		return domain.Item{}, err
	}
	return it, nil
}

// answered writes the operator's unblock, from the terminal or from the page, and what a
// yes in it brings: the cards that an idea asked about.
func answered(ctx context.Context, tx domain.ItemTx, e domain.ItemEvent) (domain.Item, error) {
	yes, err := saidYes(ctx, tx, e.ItemID, e.Data)
	if err != nil {
		return domain.Item{}, err
	}
	it, err := tx.Apply(ctx, e)
	if err != nil {
		return it, err
	}
	return it, letIn(ctx, tx, it, yes, e.Channel, e.At)
}

// Settle makes, as the brain, the moves that follow from the one just
// written: a backlog item whose spec is complete becomes ready, and a
// dependency that lands frees the items waiting on it. The rules decide; a
// move they refuse is not made.
func Settle(ctx context.Context, tx domain.ItemTx, it domain.Item, at time.Time) (domain.Item, error) {
	if it.State == domain.ItemBacklog {
		next, moved, err := try(ctx, tx, it.ID, domain.OpReady, at)
		if err != nil {
			return it, err
		}
		if moved {
			it = next
		}
	}
	if it.State == domain.ItemDone || it.State == domain.ItemDropped {
		if err := closeIdeas(ctx, tx, it.ID, at); err != nil {
			return it, err
		}
	}
	if it.State != domain.ItemDone {
		return it, nil
	}
	waiting, err := tx.Dependents(ctx, it.ID)
	if err != nil {
		return it, err
	}
	for _, w := range waiting {
		op := domain.OpReady
		if w.State == domain.ItemBlocked {
			op = domain.OpUnblock
		}
		next, moved, err := try(ctx, tx, w.ID, op, at)
		if err == nil && moved && next.State == domain.ItemBacklog {
			_, _, err = try(ctx, tx, w.ID, domain.OpReady, at)
		}
		if err != nil {
			return it, err
		}
	}
	return it, nil
}

func try(ctx context.Context, tx domain.ItemTx, id string, op domain.ItemOp, at time.Time) (domain.Item, bool, error) {
	it, err := tx.Apply(ctx, domain.ItemEvent{ItemID: id, Op: op, By: domain.PrincipalBrain, Channel: brainChannel, At: at})
	if errors.Is(err, domain.ErrItemConflict) {
		return it, false, nil
	}
	return it, err == nil, err
}

func (s Service) Get(ctx context.Context, id string) (domain.Item, error) {
	it, ok, err := s.Store.Get(ctx, id)
	if err == nil && !ok {
		err = fmt.Errorf("%w: %s", domain.ErrItemNotFound, id)
	}
	return it, err
}

// Events returns one item's journal, oldest first.
func (s Service) Events(ctx context.Context, id string) ([]domain.ItemEvent, error) {
	return s.Read.Events(ctx, id)
}

// Verify folds the journal through the rules and holds the result against
// the rows. A journaled event the rules refuse, a row no event explains and
// a row that differs from its fold are all ErrDrift.
func (s Service) Verify(ctx context.Context) error {
	_, err := s.Check(ctx)
	return err
}

// Check is Verify with what it read; an ErrDrift still fills it.
func (s Service) Check(ctx context.Context) (c domain.ItemCheck, err error) {
	evs, rows, err := s.Read.Journal(ctx)
	if err != nil {
		return c, err
	}
	c.Items, c.Events = len(rows), len(evs)
	want, err := domain.ReplayItems(evs)
	if err != nil {
		// The fold stops here: what follows is not compared.
		if re := (*domain.ItemReplayError)(nil); errors.As(err, &re) {
			c.Drifted, c.StoppedAt = []string{re.ItemID}, re.Seq
		}
		return c, fmt.Errorf("%w: %w", ErrDrift, err)
	}
	var bad []string
	for _, r := range rows {
		w, ok := want[r.ID]
		delete(want, r.ID)
		if !ok {
			c.Drifted, bad = append(c.Drifted, r.ID), append(bad, r.ID+" (no event)")
		} else if d := diff(w, r); len(d) > 0 {
			c.Drifted, bad = append(c.Drifted, r.ID), append(bad, fmt.Sprintf("%s (%s)", r.ID, strings.Join(d, ", ")))
		}
	}
	for id := range want {
		c.Drifted, bad = append(c.Drifted, id), append(bad, id+" (no row)")
	}
	if len(bad) == 0 {
		return c, nil
	}
	slices.Sort(bad)
	slices.Sort(c.Drifted)
	return c, fmt.Errorf("%w: %s", ErrDrift, strings.Join(bad, "; "))
}

// diff names the fields in which two items differ.
func diff(a, b domain.Item) []string {
	va, vb := reflect.ValueOf(canon(a)), reflect.ValueOf(canon(b))
	var out []string
	for i := range va.NumField() {
		if !reflect.DeepEqual(va.Field(i).Interface(), vb.Field(i).Interface()) {
			out = append(out, va.Type().Field(i).Name)
		}
	}
	return out
}

// canon removes what a round trip through the row changes without changing
// the value: the zone of a time, nil against an empty list.
func canon(it domain.Item) domain.Item {
	for _, l := range []*[]string{&it.Deps, &it.Touches, &it.Checks} {
		if len(*l) == 0 {
			*l = nil
		}
	}
	for _, t := range []**time.Time{&it.RunAfter, &it.LandedAt, &it.LandRetryAt, &it.ApprovedAt, &it.LaneUntil} {
		if *t != nil {
			u := (*t).UTC()
			*t = &u
		}
	}
	it.CreatedAt, it.UpdatedAt = it.CreatedAt.UTC(), it.UpdatedAt.UTC()
	return it
}
