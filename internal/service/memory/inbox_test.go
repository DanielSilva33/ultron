package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
)

func propose(t *testing.T, s *Service, by domain.Class, title, body, supersedes string) string {
	t.Helper()
	r := proposal(title, body)
	r.Supersedes = supersedes
	res, err := s.Propose(ctx, by, r)
	if err != nil || res.Reason != "" {
		t.Fatalf("propose %s: %+v %v", title, res, err)
	}
	return res.ID
}

// row is "status tier attested superseded_by" of one memory.
func row(t *testing.T, su *pgxpool.Pool, id string) string {
	t.Helper()
	var out string
	if err := su.QueryRow(ctx, `SELECT concat_ws(' ', status, tier, attested::text, coalesce(superseded_by, '-')) FROM memory WHERE id = $1`, id).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func jump(s *Service, d time.Duration) {
	prev := s.Now
	s.Now = func() time.Time { return prev().Add(d) }
}

// inboxHistory adds a flag and every inbox op to a store: accepted into
// curated, accepted over an active memory, rejected, merged, expired.
func inboxHistory(t *testing.T, s *Service, su *pgxpool.Pool, active, flagged string) (rows int, lines int64) {
	t.Helper()
	ok := must(t)
	body := "Run the check script from the item worktree through the env wrapper."
	p1 := propose(t, s, agent, "Curated", body, "")
	p2 := propose(t, s, agent, "Successor", "Run the gate through the wrapper, one item per worktree.", active)
	if _, err := s.Flag(ctx, agent, flagged, api.FlagRequest{Reason: domain.FlagStale, Note: "the stack moved", Project: "demo-app"}); err != nil {
		t.Fatal(err)
	}
	ok(s.Accept(ctx, op, p1, api.MemoryAction{Tier: domain.TierCurated}))
	ok(s.Accept(ctx, op, p2, api.MemoryAction{Supersedes: active}))
	ok(s.Reject(ctx, op, propose(t, s, agent, "Noise", "A proposal that says nothing the store needs.", ""), "noise"))
	ok(s.Merge(ctx, op, propose(t, s, agent, "Again", body+" Never from main.", ""), p1))
	p5 := propose(t, s, agent, "Left alone", "Nobody decides on this proposal for a month.", "")
	jump(s, domain.ProposalTTL+time.Hour)
	if n, err := s.Expire(ctx); err != nil || n != 1 || !strings.HasPrefix(row(t, su, p5), "rejected quarantined") {
		t.Fatalf("anchor: expire: %d %v, row %s", n, err, row(t, su, p5))
	}
	return 5, 11
}

// Scope 1 and 2: the verbs, and a proposer's link is shown, re-checked and
// never followed on its own.
func TestInboxVerbsNeverFollowALink(t *testing.T) {
	s, su := newStore(t)
	old := must(t)(s.Remember(ctx, op, lesson("Gate", "Run the gate from the item worktree, never from main.")))
	plain := propose(t, s, agent, "Plain", "Scratch files of an item go under its own scratch folder.", "")
	claim := propose(t, s, agent, "Claim", "Run the gate from the item worktree through the env wrapper only.", old)
	near := propose(t, s, agent, "Near", "Run the gate from the item worktree, never from main. Ever.", "")

	in, err := s.Inbox(ctx, op)
	if err != nil || len(in.Proposals) != 3 || len(in.Unattested) != 0 {
		t.Fatalf("inbox: %+v %v", in, err)
	}
	it := in.Proposals[1]
	if it.ID != claim || it.Kind != domain.KindLesson || it.Project != "demo-app" || it.Origin != "agent" || it.AgeDays != 0 ||
		len(it.Links) != 1 || it.Links[0] != (api.InboxLink{Kind: domain.LinkSupersedes, To: old, Status: "active", SameScope: true}) {
		t.Fatalf("inbox item: %+v", it)
	}
	if l := in.Proposals[2].Links; len(l) != 1 || l[0].Kind != domain.LinkDuplicateOf || l[0].To != old {
		t.Fatalf("near-duplicate link: %+v", l)
	}

	// A plain accept of a proposal that claims to supersede changes nothing.
	n := journalLines(t, s)
	if _, err := s.Accept(ctx, op, claim, api.MemoryAction{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("accept of a claiming proposal: %v", err)
	}
	if _, err := s.Accept(ctx, op, claim, api.MemoryAction{Supersedes: plain}); !errors.Is(err, ErrConflict) {
		t.Fatalf("accept over another target than the claimed one: %v", err)
	}
	if got := row(t, su, old) + "|" + row(t, su, claim); got != "active record false -|proposed quarantined false -" || journalLines(t, s) != n {
		t.Fatalf("a refused accept changed something: %s", got)
	}

	if r, err := s.Accept(ctx, op, plain, api.MemoryAction{}); err != nil || r.Tier != domain.TierRecord || !r.Unattested {
		t.Fatalf("accept: %+v %v", r, err)
	}
	if _, err := s.Accept(ctx, op, claim, api.MemoryAction{Supersedes: old}); err != nil {
		t.Fatal(err)
	}
	if got := row(t, su, old) + "|" + row(t, su, claim) + "|" + row(t, su, plain); got != "superseded record false "+claim+"|active record false -|active record false -" {
		t.Fatalf("after supersede --by: %s", got)
	}
	// Merge: the target is active and in scope; the proposal closes, linked.
	if _, err := s.Merge(ctx, op, near, old); !errors.Is(err, ErrConflict) {
		t.Fatalf("merge into a superseded memory: %v", err)
	}
	if _, err := s.Merge(ctx, op, near, claim); err != nil {
		t.Fatal(err)
	}
	var links int
	if err := su.QueryRow(ctx, `SELECT count(*) FROM memory_link WHERE from_id = $1 AND to_id = $2 AND kind = 'duplicate_of'`, near, claim).Scan(&links); err != nil || links != 1 {
		t.Fatalf("merge link: %d %v", links, err)
	}
	if got := row(t, su, near); got != "rejected quarantined false -" {
		t.Fatalf("merged proposal: %s", got)
	}
	// A decided proposal is decided once; reject needs a reason.
	if _, err := s.Reject(ctx, op, near, "again"); !errors.Is(err, ErrConflict) {
		t.Fatalf("reject of a closed proposal: %v", err)
	}
	last := propose(t, s, agent, "Last", "The inbox shows every link a proposal carries.", "")
	if _, err := s.Reject(ctx, op, last, " "); !errors.Is(err, ErrConflict) {
		t.Fatalf("reject without a reason: %v", err)
	}
	if _, err := s.Reject(ctx, op, last, "not a lesson"); err != nil || row(t, su, last) != "rejected quarantined false -" {
		t.Fatalf("reject: %v, %s", err, row(t, su, last))
	}
	if in, err := s.Inbox(ctx, op); err != nil || len(in.Proposals) != 0 {
		t.Fatalf("inbox after every decision: %+v %v", in, err)
	}
}

// Scope 2: the target is re-checked when the operator decides, not when the
// agent proposed.
func TestInboxRechecksTheTarget(t *testing.T) {
	s, su := newStore(t)
	old := must(t)(s.Remember(ctx, op, lesson("Gate", "Run the gate from the item worktree, never from main.")))
	other := must(t)(s.Remember(ctx, op, api.MemoryRequest{Kind: domain.KindLesson, Scope: "project:other-app", Title: "Elsewhere",
		Body: "A lesson that belongs to another project."}))
	claim := propose(t, s, agent, "Claim", "Run the gate through the env wrapper, one item per worktree.", old)
	free := propose(t, s, agent, "Free", "Scratch files of an item go under its own scratch folder.", "")
	for name, err := range map[string]error{
		"merge across scopes":     second(s.Merge(ctx, op, free, other)),
		"supersede across scopes": second(s.Accept(ctx, op, free, api.MemoryAction{Supersedes: other})),
		"merge into itself":       second(s.Merge(ctx, op, free, free)),
	} {
		if !errors.Is(err, ErrConflict) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := second(s.Merge(ctx, op, free, "mem_"+strings.Repeat("0", 26))); !errors.Is(err, ErrNotFound) {
		t.Errorf("merge into an unknown id: %v", err)
	}
	must(t)(s.Forget(ctx, op, old, "moved"))
	in, err := s.Inbox(ctx, op)
	if err != nil || in.Proposals[0].Links[0].Status != domain.MemoryRetired {
		t.Fatalf("the inbox shows the target as it is now: %+v %v", in, err)
	}
	if _, err := s.Accept(ctx, op, claim, api.MemoryAction{Supersedes: old}); !errors.Is(err, ErrConflict) {
		t.Fatalf("supersede of a memory retired since the proposal: %v", err)
	}
	if got := row(t, su, claim) + "|" + row(t, su, free) + "|" + row(t, su, other); got != "proposed quarantined false -|proposed quarantined false -|active record false -" {
		t.Fatalf("a refused decision changed something: %s", got)
	}
}

// Scope 3: a decision is the curating class's; the origin of a proposal buys
// nothing; a promotion by bearer token is stored unattested and listed.
func TestPromotionIsTheOperatorsAndUnattested(t *testing.T) {
	s, su := newStore(t)
	mine := propose(t, s, op, "Operator wrote it", "A proposal written with the operator token is still a proposal.", "")
	theirs := propose(t, s, agent, "Agent wrote it", "Scratch files of an item go under its own scratch folder.", "")
	if got := row(t, su, mine); got != "proposed quarantined false -" {
		t.Fatalf("anchor: an operator-class proposal: %s", got)
	}
	n := journalLines(t, s)
	for _, by := range []domain.Class{agent, domain.ClassEdge} {
		for name, err := range map[string]error{
			"accept": second(s.Accept(ctx, by, mine, api.MemoryAction{Tier: domain.TierCurated})),
			"record": second(s.Accept(ctx, by, theirs, api.MemoryAction{})),
			"reject": second(s.Reject(ctx, by, theirs, "no")),
			"merge":  second(s.Merge(ctx, by, theirs, mine)),
			"inbox":  second(s.Inbox(ctx, by)),
		} {
			if !errors.Is(err, ErrForbidden) {
				t.Errorf("%s by %s: %v", name, by, err)
			}
		}
	}
	if journalLines(t, s) != n || row(t, su, mine) != "proposed quarantined false -" {
		t.Fatalf("a forbidden decision wrote something")
	}
	if _, err := s.Accept(ctx, op, mine, api.MemoryAction{Tier: "operator"}); !errors.Is(err, domain.ErrInvalidMemory) {
		t.Fatalf("accept into the operator tier: %v", err)
	}
	r, err := s.Accept(ctx, op, theirs, api.MemoryAction{Tier: domain.TierCurated})
	if err != nil || !r.Unattested || row(t, su, theirs) != "active curated false -" {
		t.Fatalf("promotion: %+v %v, %s", r, err, row(t, su, theirs))
	}
	must(t)(s.Accept(ctx, op, mine, api.MemoryAction{}))
	in, err := s.Inbox(ctx, op)
	if err != nil || len(in.Unattested) != 1 || in.Unattested[0].ID != theirs || in.Unattested[0].Attested || in.Unattested[0].Tier != domain.TierCurated {
		t.Fatalf("the unattested promotion is listed, the record accept is not: %+v %v", in, err)
	}
	// The brain's own role cannot set attested afterwards.
	app := s.Store.(postgres.Memory).Pool
	if _, err := app.Exec(ctx, `UPDATE memory SET attested = true WHERE id = $1`, theirs); err == nil {
		t.Fatalf("ultron_app set attested on a promoted memory")
	}
}

// Scope 4: 30 days, journaled as the brain's, idempotent.
func TestExpireAfterThirtyDays(t *testing.T) {
	s, su := newStore(t)
	oldA := propose(t, s, agent, "Old A", "Nobody decides on this proposal for a month.", "")
	oldB := propose(t, s, agent, "Old B", "Nor on this one, which waits just as long.", "")
	jump(s, domain.ProposalTTL-time.Hour)
	if n, err := s.Expire(ctx); err != nil || n != 0 {
		t.Fatalf("anchor: before the TTL: %d %v", n, err)
	}
	fresh := propose(t, s, agent, "Fresh", "A proposal made a day before the others expire.", "")
	jump(s, 2*time.Hour)
	before := journalLines(t, s)
	if n, err := s.Expire(ctx); err != nil || n != 2 {
		t.Fatalf("expire: %d %v", n, err)
	}
	if got := row(t, su, oldA) + "|" + row(t, su, oldB) + "|" + row(t, su, fresh); got != "rejected quarantined false -|rejected quarantined false -|proposed quarantined false -" {
		t.Fatalf("after expire: %s", got)
	}
	lines, err := journal.Read(s.journalDir())
	if err != nil || len(lines) != before+2 {
		t.Fatalf("journal: %d lines, want %d: %v", len(lines), before+2, err)
	}
	for _, l := range lines[before:] {
		if l.Op != journal.OpExpire || l.By != journal.ByBrain || !strings.Contains(string(l.Rec), "expired") {
			t.Errorf("expire line: %s by %s %s", l.Op, l.By, l.Rec)
		}
	}
	if n, err := s.Expire(ctx); err != nil || n != 0 || journalLines(t, s) != before+2 {
		t.Fatalf("a second run: %d %v, %d lines", n, err, journalLines(t, s))
	}
	if _, err := s.Accept(ctx, op, oldA, api.MemoryAction{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("accept of an expired proposal: %v", err)
	}
}

// The brain's loop: a pass at start, one per tick, on the injected clock
// (the proposals are days old only there), idempotent, and it returns when
// the context ends.
func TestRunExpiryPassesOnStartAndTick(t *testing.T) {
	s, su := newStore(t)
	var mu sync.Mutex
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	s.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		at = at.Add(time.Second)
		return at
	}
	advance := func(d time.Duration) { mu.Lock(); at = at.Add(d); mu.Unlock() }
	old := propose(t, s, agent, "Old", "Nobody decides on this proposal for a month.", "")
	advance(domain.ProposalTTL + time.Hour)
	before := journalLines(t, s)

	runCtx, cancel := context.WithCancel(ctx)
	ticks, done := make(chan time.Time), make(chan struct{})
	go func() { defer close(done); s.RunExpiry(runCtx, ticks) }()
	tick := func() {
		t.Helper()
		select {
		case ticks <- time.Time{}:
		case <-time.After(10 * time.Second):
			t.Fatal("the loop is not waiting for a tick")
		}
	}
	// The loop takes a tick only after the pass before it: one tick means
	// the start pass is done.
	tick()
	if got := row(t, su, old); got != "rejected quarantined false -" || journalLines(t, s) != before+1 {
		t.Fatalf("after the start pass: %s, %d lines (want %d)", got, journalLines(t, s), before+1)
	}
	fresh := propose(t, s, agent, "Fresh", "A proposal made after the first one expired.", "")
	tick()
	if got := row(t, su, fresh); got != "proposed quarantined false -" {
		t.Fatalf("anchor: a pass before the TTL expired it: %s", got)
	}
	advance(domain.ProposalTTL + time.Hour)
	tick() // starts a pass that sees the new clock
	tick() // which is done once this one is taken
	if got := row(t, su, fresh); got != "rejected quarantined false -" {
		t.Fatalf("after a tick past the TTL: %s", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the loop outlived its context")
	}
	lines, err := journal.Read(s.journalDir())
	if err != nil || len(lines) != before+3 {
		t.Fatalf("journal: %d lines, want %d (one propose, two expiries over five passes): %v", len(lines), before+3, err)
	}
	for _, i := range []int{before, before + 2} {
		if l := lines[i]; l.Op != journal.OpExpire || l.By != journal.ByBrain {
			t.Errorf("line %d: %s by %s", l.Seq, l.Op, l.By)
		}
	}
}

// ULT-22b2a import trust. The export folder is plain files: one edited to
// claim the operator's origin, attestation and a higher tier comes back as an
// import, unattested, a record, written by the importing class, with the
// claim kept for display. Proposals and rejections come back as they were.
func TestImportTrustsNothingTheFolderClaims(t *testing.T) {
	a, _ := newStore(t)
	ok := must(t)
	curated := propose(t, a, agent, "Curated", "Run the check script from the item worktree through the env wrapper.", "")
	ok(a.Accept(ctx, op, curated, api.MemoryAction{Tier: domain.TierCurated}))
	open := propose(t, a, agent, "Open", "A proposal nobody has decided on when the store is exported.", "")
	closed := propose(t, a, agent, "Closed", "A proposal the operator turned down before the export.", "")
	ok(a.Reject(ctx, op, closed, "not durable"))
	ok(a.Export(ctx, op))

	b, su := newStore(t)
	if err := os.CopyFS(b.exportDir(), os.DirFS(a.exportDir())); err != nil {
		t.Fatal(err)
	}
	edit := func(id string, pairs ...string) {
		t.Helper()
		names, _ := filepath.Glob(filepath.Join(b.exportDir(), "project", "demo-app", "lesson", id+"-*.md"))
		if len(names) != 1 {
			t.Fatalf("anchor: one export file for %s, got %v", id, names)
		}
		raw, _ := os.ReadFile(names[0])
		text := string(raw)
		for i := 0; i < len(pairs); i += 2 {
			if !strings.Contains(text, pairs[i]) {
				t.Fatalf("anchor: %q not in the export file of %s:\n%s", pairs[i], id, text)
			}
			text = strings.Replace(text, pairs[i], pairs[i+1], 1)
		}
		if err := os.WriteFile(names[0], []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	edit(curated, `origin: "agent"`, `origin: "operator"`, "attested: false", "attested: true", `tier: "curated"`, `tier: "operator"`,
		`author_principal: "class:agent"`, `author_principal: "class:operator"`)
	edit(open, "attested: false", "attested: true", `tier: "quarantined"`, `tier: "curated"`)
	if res, err := b.Import(ctx, agent); !errors.Is(err, ErrForbidden) {
		t.Fatalf("import by an agent: %+v %v", res, err)
	}
	if res, err := b.Import(ctx, op); err != nil || res.Count != 3 {
		t.Fatalf("import: %+v %v", res, err)
	}
	get := func(id string) string {
		t.Helper()
		m, found, err := b.Store.Get(ctx, id)
		if err != nil || !found {
			t.Fatalf("row %s: %v %v", id, found, err)
		}
		return fmt.Sprintf("%s %s %s origin=%s claimed=%s attested=%v %s", m.Status, m.Tier, m.Scope, m.Origin, m.ClaimedOrigin, m.Attested, m.AuthorPrincipal)
	}
	for id, want := range map[string]string{
		curated: "active record project:demo-app origin=import claimed=operator attested=false class:operator",
		open:    "proposed quarantined project:demo-app origin=import claimed=agent attested=false class:operator",
		closed:  "rejected quarantined project:demo-app origin=import claimed=agent attested=false class:operator",
	} {
		if got := get(id); got != want {
			t.Errorf("%s:\n got %s\nwant %s", id, got, want)
		}
	}
	in, err := b.Inbox(ctx, op)
	if err != nil || len(in.Proposals) != 1 || in.Proposals[0].ID != open || in.Proposals[0].Origin != domain.OriginImport || len(in.Unattested) != 0 {
		t.Fatalf("inbox of the restored store: %+v %v", in, err)
	}
	// The claim is provenance: the application role cannot rewrite it.
	for _, set := range []string{"claimed_origin = NULL", "claimed_origin = 'harvester'", "origin = 'operator'", "attested = true"} {
		_, err := b.Store.(postgres.Memory).Pool.Exec(ctx, `UPDATE memory SET `+set+` WHERE id = $1`, curated)
		if err == nil || !strings.Contains(err.Error(), "immutable") {
			t.Errorf("UPDATE memory SET %s as the application role: %v", set, err)
		}
	}
	// A replay of the import's journal rebuilds the same rows, claim included.
	want := b.Status(ctx).RowHash
	if _, err := su.Exec(ctx, `DELETE FROM memory`); err != nil {
		t.Fatal(err)
	}
	if st := b.Status(ctx); st.Rows != 0 {
		t.Fatalf("anchor: the tables are empty before the replay: %+v", st)
	}
	if r, err := b.Replay(ctx, op, true); err != nil || r.RowHash != want || !strings.Contains(get(curated), "claimed=operator") {
		t.Fatalf("replay over emptied tables: %v, row hash %s, want %s", err, r.RowHash, want)
	}
	// The restored proposal is still the operator's to decide.
	if res, err := b.Accept(ctx, op, open, api.MemoryAction{}); err != nil || res.Tier != domain.TierRecord {
		t.Fatalf("accept of a restored proposal: %+v %v", res, err)
	}
}

// A purge takes one end of what an inbox decision joined: the proposal that
// replaced a memory, the memory it replaced, a merged proposal, a merge
// target, a plainly accepted proposal. The journal alone must rebuild the
// tables the purges left, with no link or superseded_by pointing at a hole.
func TestPurgeOfDecidedProposalsReplaysIdentically(t *testing.T) {
	s, su := newStore(t)
	ok := must(t)
	n := 0
	prop := func(title, body string) string {
		t.Helper()
		n++
		r := proposal(title, body)
		r.SourceRunID = fmt.Sprintf("run-%d", n)
		res, err := s.Propose(ctx, agent, r)
		if err != nil || res.Reason != "" {
			t.Fatalf("propose %s: %+v %v", title, res, err)
		}
		return res.ID
	}
	old1 := ok(s.Remember(ctx, op, lesson("Old one", "The first memory a proposal is going to replace.")))
	old2 := ok(s.Remember(ctx, op, lesson("Old two", "The second memory, purged after it was replaced.")))
	tgt3 := ok(s.Remember(ctx, op, lesson("Target three", "A memory that keeps a merged proposal's link until the purge.")))
	tgt4 := ok(s.Remember(ctx, op, lesson("Target four", "A merge target that is purged after the merge.")))
	new1 := prop("New one", "The proposal that replaces the first memory, then is purged.")
	ok(s.Accept(ctx, op, new1, api.MemoryAction{Supersedes: old1, Tier: domain.TierCurated}))
	new2 := prop("New two", "The proposal that outlives the memory it replaced.")
	ok(s.Accept(ctx, op, new2, api.MemoryAction{Supersedes: old2}))
	dup3 := prop("Duplicate three", "A proposal merged into target three, then purged.")
	ok(s.Merge(ctx, op, dup3, tgt3))
	dup4 := prop("Duplicate four", "A proposal merged into target four, which is purged.")
	ok(s.Merge(ctx, op, dup4, tgt4))
	plain := prop("Plain", "A proposal accepted on its own, then purged.")
	ok(s.Accept(ctx, op, plain, api.MemoryAction{}))
	count := func(sql string) (c int) {
		t.Helper()
		if err := su.QueryRow(ctx, sql).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := count(`SELECT count(*) FROM memory_link`); c != 4 {
		t.Fatalf("anchor: four links before the purges, got %d", c)
	}
	for _, id := range []string{new1, old2, dup3, tgt4, plain} {
		if _, err := s.Purge(ctx, op, id, "purge test"); err != nil {
			t.Fatalf("purge %s: %v", id, err)
		}
	}
	state := func() string {
		return row(t, su, old1) + "|" + row(t, su, new2) + "|" + row(t, su, tgt3) + "|" + row(t, su, dup4) +
			fmt.Sprintf("|%d rows %d links", count(`SELECT count(*) FROM memory`), count(`SELECT count(*) FROM memory_link`))
	}
	const want = "superseded record false -|active record false -|active record false -|rejected quarantined false -|4 rows 0 links"
	if got := state(); got != want {
		t.Fatalf("after the purges:\n got %s\nwant %s", got, want)
	}
	live := tableDigest(t, su)
	if _, err := su.Exec(ctx, `DELETE FROM memory`); err != nil {
		t.Fatal(err)
	}
	if c := count(`SELECT count(*) FROM memory`); c != 0 {
		t.Fatalf("anchor: empty tables before the replay, got %d rows", c)
	}
	if _, err := s.Replay(ctx, op, true); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if got := state(); got != want || tableDigest(t, su) != live {
		t.Fatalf("the replay differs from the live tables:\n got %s\nwant %s", got, want)
	}
	if st := s.Status(ctx); st.State != "ok" {
		t.Fatalf("status after the replay: %+v", st)
	}
}

// ULT-22b2b scope 1: an export file is plain text, so a proposal can come
// back scoped global and pinned. Import never keeps a pin, and Accept never
// lets a proposal into a scope Propose would have refused.
func TestImportedProposalCannotWidenItsScopeOrPin(t *testing.T) {
	a, _ := newStore(t)
	ok := must(t)
	pin := ok(a.Remember(ctx, op, api.MemoryRequest{Kind: domain.KindLesson, Scope: "project:demo-app", Title: "Pinned",
		Body: "The operator pinned this memory before the export.", Pinned: true}))
	open := propose(t, a, agent, "Open", "A proposal nobody has decided on when the store is exported.", "")
	plain := propose(t, a, agent, "Plain", "A second proposal the export file leaves as it was.", "")
	ok(a.Export(ctx, op))

	b, su := newStore(t)
	if err := os.CopyFS(b.exportDir(), os.DirFS(a.exportDir())); err != nil {
		t.Fatal(err)
	}
	names, _ := filepath.Glob(filepath.Join(b.exportDir(), "project", "demo-app", "lesson", open+"-*.md"))
	if len(names) != 1 {
		t.Fatalf("anchor: one export file for %s, got %v", open, names)
	}
	raw, _ := os.ReadFile(names[0])
	text := string(raw)
	for _, r := range [][2]string{{`scope: "project:demo-app"`, `scope: "global"`}, {"body_sha256: ", "pinned: true\nbody_sha256: "}} {
		if strings.Count(text, r[0]) != 1 {
			t.Fatalf("anchor: %q is not once in the export file:\n%s", r[0], text)
		}
		text = strings.Replace(text, r[0], r[1], 1)
	}
	if err := os.WriteFile(names[0], []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if m, err := parseExport([]byte(text)); err != nil || !m.Pinned || m.Scope != "global" {
		t.Fatalf("anchor: the edited file parses as a pinned global proposal: %+v %v", m, err)
	}
	if res, err := b.Import(ctx, op); err != nil || res.Count != 3 {
		t.Fatalf("import: %+v %v", res, err)
	}
	pinned := func(id string) (scope string, pinned bool) {
		t.Helper()
		if err := su.QueryRow(ctx, `SELECT scope, pinned FROM memory WHERE id = $1`, id).Scan(&scope, &pinned); err != nil {
			t.Fatal(err)
		}
		return scope, pinned
	}
	if scope, p := pinned(open); scope != "global" || p {
		t.Errorf("the forged proposal: scope %s pinned %v, want global and unpinned", scope, p)
	}
	if _, p := pinned(pin); p {
		t.Error("an imported memory kept the pin its file claimed")
	}
	for _, act := range []api.MemoryAction{{}, {Tier: domain.TierCurated}} {
		res, err := b.Accept(ctx, op, open, act)
		if !errors.Is(err, ErrConflict) || !strings.Contains(fmt.Sprint(err), "accepted into a project only") {
			t.Errorf("accept %+v of a global proposal: %+v %v, want the scope conflict", act, res, err)
		}
	}
	if got := row(t, su, open); got != "proposed quarantined false -" {
		t.Errorf("the refused proposal: %s", got)
	}
	// The scope rule is the only thing in the way: a project proposal and a
	// reject of the global one still go through.
	if res, err := b.Accept(ctx, op, plain, api.MemoryAction{}); err != nil || res.Tier != domain.TierRecord {
		t.Fatalf("accept of a project proposal: %+v %v", res, err)
	}
	ok(b.Reject(ctx, op, open, "forged scope"))
}

// ULT-22b2c scope 2: Propose takes a registered project only, and so does
// Accept: a proposal can come back from an export file under a slug this
// brain has never seen an event from.
func TestAcceptNeedsARegisteredProject(t *testing.T) {
	a, _ := newStore(t)
	ok := must(t)
	ghost := propose(t, a, agent, "Ghost", "A proposal whose export file is moved to an unknown project.", "")
	plain := propose(t, a, agent, "Plain", "A second proposal the export file leaves as it was.", "")
	ok(a.Export(ctx, op))

	b, su := newStore(t)
	if err := os.CopyFS(b.exportDir(), os.DirFS(a.exportDir())); err != nil {
		t.Fatal(err)
	}
	names, _ := filepath.Glob(filepath.Join(b.exportDir(), "project", "demo-app", "lesson", ghost+"-*.md"))
	if len(names) != 1 {
		t.Fatalf("anchor: one export file for %s, got %v", ghost, names)
	}
	raw, _ := os.ReadFile(names[0])
	if strings.Count(string(raw), `scope: "project:demo-app"`) != 1 {
		t.Fatalf("anchor: the scope is not once in the export file:\n%s", raw)
	}
	text := strings.Replace(string(raw), `scope: "project:demo-app"`, `scope: "project:ghost-app"`, 1)
	if err := os.WriteFile(names[0], []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := b.Import(ctx, op); err != nil || res.Count != 2 {
		t.Fatalf("import: %+v %v", res, err)
	}
	if known, err := b.Store.ProjectKnown(ctx, "ghost-app"); err != nil || known {
		t.Fatalf("anchor: ghost-app is not registered: %v %v", known, err)
	}
	lines := journalLines(t, b)
	for _, act := range []api.MemoryAction{{}, {Tier: domain.TierCurated}} {
		res, err := b.Accept(ctx, op, ghost, act)
		if !errors.Is(err, ErrConflict) || !strings.Contains(fmt.Sprint(err), "project:ghost-app, which is not a registered project") {
			t.Errorf("accept %+v into an unregistered project: %+v %v, want the conflict", act, res, err)
		}
	}
	if got := row(t, su, ghost); got != "proposed quarantined false -" || journalLines(t, b) != lines {
		t.Errorf("the refused proposal: %s, %d journal lines (want %d)", got, journalLines(t, b), lines)
	}
	// The slug is the only thing in the way: the other proposal goes
	// through, and so does this one once the project exists.
	if res, err := b.Accept(ctx, op, plain, api.MemoryAction{}); err != nil || res.Tier != domain.TierRecord {
		t.Fatalf("accept into a registered project: %+v %v", res, err)
	}
	register(t, su, "ghost-app")
	if res, err := b.Accept(ctx, op, ghost, api.MemoryAction{Tier: domain.TierCurated}); err != nil || res.Tier != domain.TierCurated {
		t.Fatalf("accept after the project registered: %+v %v", res, err)
	}
}
