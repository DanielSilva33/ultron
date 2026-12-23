package memory

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

const op, agent = domain.ClassOperator, domain.ClassAgent

var ctx = context.Background()

// newStore is a memory service on its own database (as ultron_app) and its
// own folder, with a clock that moves one second per reading.
func newStore(t *testing.T) (*Service, *pgxpool.Pool) {
	t.Helper()
	db := pgtest.New(t)
	su := db.Pool(t, "")
	if _, err := postgres.Migrate(ctx, su, migrations.FS); err != nil {
		t.Fatal(err)
	}
	register(t, su, "demo-app", "Other-App")
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	s := &Service{Store: postgres.Memory{Pool: db.Pool(t, "ultron_app")}, Dir: t.TempDir(),
		Now: func() time.Time { at = at.Add(time.Second); return at }}
	t.Cleanup(s.Close)
	return s, su
}

// register makes the project rows the projector makes from ingested events.
func register(t *testing.T, su *pgxpool.Pool, slugs ...string) {
	t.Helper()
	for _, slug := range slugs {
		if _, err := su.Exec(ctx, `INSERT INTO project (slug) VALUES ($1) ON CONFLICT DO NOTHING`, slug); err != nil {
			t.Fatal(err)
		}
	}
}

// testSource is what the edge sends for internal/service/memory/memory.go.
func testSource() *api.MemorySource {
	return &api.MemorySource{Path: "internal/service/memory/memory.go", Lines: "L1-L9",
		Commit: []byte("tree " + strings.Repeat("0", 40) + "\nauthor A <a@example.com> 0 +0000\n\nmsg\n"),
		File:   []byte(strings.Repeat("line\n", 10))}
}

func lesson(title, body string) api.MemoryRequest {
	return api.MemoryRequest{Kind: domain.KindLesson, Scope: "project:demo-app", Title: title, Body: body}
}

func must(t *testing.T) func(api.MemoryResult, error) string {
	return func(r api.MemoryResult, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
}

// history writes every op: a superseded pair, a forgotten fact, an episode,
// a memory with every optional field, a purged successor and a purged leaf.
func history(t *testing.T, s *Service) (kept, purged []string) {
	t.Helper()
	ok := must(t)
	a := ok(s.Remember(ctx, op, lesson("Gate from the worktree", "Run the gate from the item worktree, never from main.")))
	b := ok(s.Remember(ctx, op, api.MemoryRequest{Kind: domain.KindDecision, Scope: "global", Title: "Journal first <&>",
		Body: "The journal is the truth.\n\tThe tables are a projection; é and \u2028 survive.", Lang: "pt-BR",
		Tags: []string{"memory", "design"}, Paths: []string{"internal/service/memory/**"}, Pinned: true,
		SourceRunID: "run-1", SourceItem: "ULT-22a", Evidence: "docs/memory.md", Source: testSource()}))
	c := ok(s.Supersede(ctx, op, a, api.MemoryRequest{Body: "Run the gate from the item worktree through ultron-env."}))
	d := ok(s.Remember(ctx, op, api.MemoryRequest{Kind: domain.KindFact, Scope: "shared:infra", Title: "Port", Body: "The brain listens on 7730."}))
	ok(s.Forget(ctx, op, d, "moved"))
	e := ok(s.Remember(ctx, op, api.MemoryRequest{Kind: domain.KindEpisode, Scope: "project:demo-app", Title: "Outage", Body: "The stack was recreated."}))
	f := ok(s.Supersede(ctx, op, b, api.MemoryRequest{Title: "Leaked", Body: "purge-needle-successor body"}))
	ok(s.Purge(ctx, op, f, "held a leak"))
	g := ok(s.Remember(ctx, op, lesson("Leaf", "purge-needle-leaf body")))
	ok(s.Purge(ctx, op, g, ""))
	return []string{a, b, c, d, e}, []string{f, g}
}

// tableDigest covers every column, seq and usage counters included, so it is
// stricter than the row hash; the head is part of it.
func tableDigest(t *testing.T, su *pgxpool.Pool) string {
	t.Helper()
	var d string
	if err := su.QueryRow(ctx, `SELECT
	(SELECT md5(coalesce(string_agg(m::text, '|' ORDER BY id), '')) FROM memory m) ||
	(SELECT md5(coalesce(string_agg(l::text, '|' ORDER BY from_id, to_id, kind), '')) FROM memory_link l) ||
	(SELECT md5(coalesce(string_agg(r::text, '|' ORDER BY id), '')) FROM memory_review r) ||
	(SELECT seq::text || sum FROM memory_journal_head)`).Scan(&d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAFailedRedactionIsFinishedByTheNextWrite(t *testing.T) {
	s, _ := newStore(t)
	id := must(t)(s.Remember(ctx, op, lesson("Redacted late", "late-needle body")))
	if _, err := s.Export(ctx, op); err != nil {
		t.Fatal(err)
	}
	exported := func() bool {
		m, _ := filepath.Glob(filepath.Join(s.exportDir(), "project", "demo-app", domain.KindLesson, id+"-*.md"))
		return len(m) == 1
	}
	// A read-only folder lets the append through and fails the redact copy.
	dir := s.journalDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if _, err := s.Purge(ctx, op, id, ""); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("purge on a read-only folder: %v", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(journalBytes(t, s), []byte("late-needle")) || !exported() {
		t.Fatal("anchor: the failed purge left the body in the journal and the export")
	}
	must(t)(s.Remember(ctx, op, lesson("Next write", "unrelated body")))
	if bytes.Contains(journalBytes(t, s), []byte("late-needle")) {
		t.Error("the next write left the purged body in the journal")
	}
	if exported() {
		t.Error("the next write left the purged export file")
	}
}

func TestALostWriterClaimIsReclaimedByTheNextWrite(t *testing.T) {
	s, _ := newStore(t)
	must(t)(s.Remember(ctx, op, lesson("Before", "first body")))
	if err := os.Remove(filepath.Join(s.journalDir(), "WRITER")); err != nil {
		t.Fatal(err)
	}
	old := s.j
	must(t)(s.Remember(ctx, op, lesson("After", "second body")))
	if !old.Lost() || s.j == old {
		t.Fatal("the write kept the journal whose claim was lost")
	}
	if b := journalBytes(t, s); !bytes.Contains(b, []byte("second body")) {
		t.Fatalf("journal after the reclaim:\n%s", b)
	}
}

func TestTheNextWriteFollowsAPeerThatAppended(t *testing.T) {
	s, _ := newStore(t)
	must(t)(s.Remember(ctx, op, lesson("Before", "first body")))
	// The peer runs on the other kernel, here on a copy of the files.
	peer := &Service{Store: s.Store, Dir: t.TempDir(), Now: s.Now}
	t.Cleanup(peer.Close)
	copyJournal(t, s.journalDir(), peer.journalDir())
	path := filepath.Join(s.journalDir(), "WRITER")
	if err := os.WriteFile(path, []byte(`{"host":"brain-1","pid":1,"kind":"container"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	must(t)(peer.Remember(ctx, op, lesson("Peer", "peer body")))
	peer.Close()
	copyJournal(t, peer.journalDir(), s.journalDir())
	if err := os.Remove(path); err != nil { // the peer stopped cleanly
		t.Fatal(err)
	}
	must(t)(s.Remember(ctx, op, lesson("After", "third body")))
	lines, err := journal.Read(s.journalDir())
	if err != nil {
		t.Fatal(err)
	}
	if seq, _, err := s.Store.Head(ctx); err != nil || len(lines) != 3 || seq != 3 {
		t.Fatalf("after the peer: %d lines, database head %d (%v)", len(lines), seq, err)
	}
	if b := journalBytes(t, s); !bytes.Contains(b, []byte("peer body")) || !bytes.Contains(b, []byte("third body")) {
		t.Fatalf("journal after the peer:\n%s", b)
	}
}

func copyJournal(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(to, 0o700); err != nil {
		t.Fatal(err)
	}
	names, _ := filepath.Glob(filepath.Join(from, "*.jsonl"))
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err == nil {
			err = os.WriteFile(filepath.Join(to, filepath.Base(n)), b, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func journalBytes(t *testing.T, s *Service) []byte {
	t.Helper()
	var all []byte
	names, _ := filepath.Glob(filepath.Join(s.journalDir(), "*.jsonl"))
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, b...)
	}
	return all
}

// Accept: drop the memory tables, replay, identical row hash.
func TestReplayAfterDropIsIdentical(t *testing.T) {
	s, su := newStore(t)
	kept, _ := history(t, s)
	rows, lines := inboxHistory(t, s, su, kept[2], kept[4])
	rows, lines = rows+len(kept), lines+10
	before, digest := s.Status(ctx), tableDigest(t, su)
	if before.State != "ok" || before.Rows != rows || before.JournalSeq != lines || before.DBSeq != lines {
		t.Fatalf("anchor: %+v", before)
	}
	if _, err := su.Exec(ctx, `DROP TABLE memory_review, memory_link, memory, memory_journal_head CASCADE`); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(ctx); st.State != "unavailable" {
		t.Fatalf("anchor: the tables are gone, status says %+v", st)
	}
	// Every migration that shapes the memory tables, in order.
	for _, name := range []string{"0018_memory.sql", "0020_search.sql", "0022_memory_propose.sql", "0023_memory_claimed_origin.sql"} {
		ddl, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := su.Exec(ctx, string(ddl)); err != nil {
			t.Fatal(err)
		}
	}
	if st := s.Status(ctx); st.State != "behind" || st.Rows != 0 || st.RowHash == before.RowHash {
		t.Fatalf("anchor: empty tables, status says %+v", st)
	}
	res, err := s.Replay(ctx, op, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.RowHash != before.RowHash || res.Count != int(lines) {
		t.Errorf("row hash after replay %s (%d lines), before %s", res.RowHash, res.Count, before.RowHash)
	}
	if got := tableDigest(t, su); got != digest {
		t.Errorf("the replayed tables differ from the live ones in some column")
	}
	if st := s.Status(ctx); st != before {
		t.Errorf("status after replay %+v, before %+v", st, before)
	}
	// A restart on emptied tables takes the same path without the verb.
	if _, err := su.Exec(ctx, `DELETE FROM memory; UPDATE memory_journal_head SET seq = 0, sum = ''`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	if got := tableDigest(t, su); got != digest {
		t.Errorf("the tables rebuilt on boot differ from the live ones")
	}
}

// Accept: a truncated journal tail is reported, whether a line was cut
// short or whole lines are gone, and nothing is written behind it.
func TestTruncatedJournalIsReported(t *testing.T) {
	cut := func(t *testing.T, s *Service, keepLastLineBytes int) {
		t.Helper()
		s.Close()
		path := filepath.Join(s.journalDir(), "2026-12.jsonl")
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		lastStart := bytes.LastIndexByte(b[:len(b)-1], '\n') + 1
		if err := os.Truncate(path, int64(lastStart+keepLastLineBytes)); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("line cut short", func(t *testing.T) {
		s, _ := newStore(t)
		history(t, s)
		must(t)(s.Remember(ctx, op, lesson("Last", "The line the cut removes.")))
		rows := s.Status(ctx).Rows
		cut(t, s, 40)
		size := len(journalBytes(t, s))
		st := s.Status(ctx)
		if st.State != "broken" || !strings.Contains(st.Reason, "truncated tail in 2026-12.jsonl") || st.JournalSeq != 10 || st.Rows != rows {
			t.Fatalf("status %+v", st)
		}
		var tail *journal.TailError
		for name, err := range map[string]error{
			"remember":     second(s.Remember(ctx, op, lesson("After", "A write behind a torn tail."))),
			"replay":       second(s.Replay(ctx, op, false)),
			"forced":       second(s.Replay(ctx, op, true)),
			"export":       second(s.Export(ctx, op)),
			"open on boot": s.Open(ctx),
		} {
			if !errors.Is(err, ErrUnavailable) || !errors.As(err, &tail) || tail.Seq != 10 {
				t.Errorf("%s on a torn tail: %v", name, err)
			}
		}
		if got := len(journalBytes(t, s)); got != size {
			t.Errorf("journal grew from %d to %d bytes behind a torn tail", size, got)
		}
		if got := s.Status(ctx).Rows; got != rows {
			t.Errorf("rows %d, want %d: a torn journal must not be replayed", got, rows)
		}
	})
	t.Run("whole line gone", func(t *testing.T) {
		s, _ := newStore(t)
		history(t, s)
		must(t)(s.Remember(ctx, op, lesson("Last", "The line the cut removes.")))
		before := s.Status(ctx)
		cut(t, s, 0)
		if _, err := journal.Read(s.journalDir()); err != nil {
			t.Fatalf("anchor: the shorter chain still verifies on its own: %v", err)
		}
		st := s.Status(ctx)
		if st.State != "truncated" || !strings.Contains(st.Reason, "ends at seq 10, the database is at seq 11") {
			t.Fatalf("status %+v", st)
		}
		var trunc *TruncatedError
		for name, err := range map[string]error{
			"remember": second(s.Remember(ctx, op, lesson("After", "A write on a cut journal."))),
			"replay":   second(s.Replay(ctx, op, false)),
			"open":     s.Open(ctx),
		} {
			if !errors.Is(err, ErrUnavailable) || !errors.As(err, &trunc) || trunc.Journal != 10 || trunc.DB != 11 {
				t.Errorf("%s on a cut journal: %v", name, err)
			}
		}
		if got := s.Status(ctx); got.Rows != before.Rows || got.RowHash != before.RowHash || got.JournalSeq != 10 {
			t.Errorf("a refused replay changed the store: %+v", got)
		}
		// With force the journal wins and the last memory is lost.
		if _, err := s.Replay(ctx, op, true); err != nil {
			t.Fatal(err)
		}
		if got := s.Status(ctx); got.State != "ok" || got.DBSeq != 10 {
			t.Errorf("after a forced replay: %+v", got)
		}
	})
	t.Run("file cut under a live writer", func(t *testing.T) {
		s, _ := newStore(t)
		history(t, s)
		must(t)(s.Remember(ctx, op, lesson("Last", "The line the cut removes.")))
		path := filepath.Join(s.journalDir(), "2026-12.jsonl")
		b, _ := os.ReadFile(path)
		if err := os.Truncate(path, int64(bytes.LastIndexByte(b[:len(b)-1], '\n')+1)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Remember(ctx, op, lesson("After", "A write on a cut journal.")); !errors.Is(err, ErrUnavailable) ||
			!strings.Contains(err.Error(), "changed under the writer") {
			t.Fatalf("remember: %v", err)
		}
	})
}

func second[T any](_ T, err error) error { return err }

// Accept (service half): no class but the operator's can write, and a
// refused call leaves no journal file behind.
func TestOnlyTheOperatorClassWrites(t *testing.T) {
	s, _ := newStore(t)
	id := "mem_01JFA0000000000000000000AA"
	for _, by := range []domain.Class{agent, domain.ClassEdge, ""} {
		for name, err := range map[string]error{
			"remember":  second(s.Remember(ctx, by, lesson("T", "An agent write."))),
			"supersede": second(s.Supersede(ctx, by, id, lesson("T", "An agent write."))),
			"forget":    second(s.Forget(ctx, by, id, "")),
			"purge":     second(s.Purge(ctx, by, id, "")),
			"replay":    second(s.Replay(ctx, by, true)),
			"export":    second(s.Export(ctx, by)),
			"import":    second(s.Import(ctx, by)),
		} {
			if !errors.Is(err, ErrForbidden) {
				t.Errorf("%s as %q: %v", name, by, err)
			}
		}
	}
	if ents, _ := os.ReadDir(s.Dir); len(ents) != 0 {
		t.Fatalf("a refused caller left %d entries in the memory folder", len(ents))
	}
	id = must(t)(s.Remember(ctx, op, lesson("T", "An operator write.")))
	rows, _ := s.Store.Dump(ctx)
	if len(rows) != 1 || rows[0].Origin != "operator" || rows[0].AuthorPrincipal != "class:operator" || rows[0].Attested ||
		rows[0].Tier != domain.TierRecord || rows[0].Status != domain.MemoryActive {
		t.Fatalf("anchor: an operator write is recorded as an unattested record: %+v", rows)
	}
	if !bytes.Contains(journalBytes(t, s), []byte(`"by":"operator"`)) {
		t.Fatal("the journal line does not carry the caller class")
	}
}

// Accept: a planted secret never reaches the journal (grep = 0), through
// any text field of any verb, nor through an import.
func TestPlantedSecretNeverReachesTheJournal(t *testing.T) {
	s, _ := newStore(t)
	const anchor = "anchor-clean-title"
	id := must(t)(s.Remember(ctx, op, lesson(anchor, "A clean memory the grep must find.")))
	size := len(journalBytes(t, s))
	canaries := scanner.Canaries()
	if len(canaries) != 12 {
		t.Fatalf("anchor: %d canaries", len(canaries))
	}
	for _, c := range canaries {
		with := func(edit func(r *api.MemoryRequest)) api.MemoryRequest {
			r := lesson("Planted "+c.Name, "A memory for canary "+c.Name+".")
			edit(&r)
			return r
		}
		for field, err := range map[string]error{
			"title":       second(s.Remember(ctx, op, with(func(r *api.MemoryRequest) { r.Title = c.Value }))),
			"body":        second(s.Remember(ctx, op, with(func(r *api.MemoryRequest) { r.Body = "first line\nkey: " + c.Value + "\nlast" }))),
			"evidence":    second(s.Remember(ctx, op, with(func(r *api.MemoryRequest) { r.Evidence = c.Value }))),
			"source_path": second(s.Remember(ctx, op, with(func(r *api.MemoryRequest) { r.Source = testSource(); r.Source.Path = "a/" + c.Value }))),
			"source_item": second(s.Remember(ctx, op, with(func(r *api.MemoryRequest) { r.SourceItem = c.Value }))),
			"run":         second(s.Remember(ctx, op, with(func(r *api.MemoryRequest) { r.SourceRunID = c.Value }))),
			"paths":       second(s.Remember(ctx, op, with(func(r *api.MemoryRequest) { r.Paths = []string{"a/**", c.Value} }))),
			"tags":        second(s.Remember(ctx, op, with(func(r *api.MemoryRequest) { r.Tags = []string{c.Value} }))),
			"supersede":   second(s.Supersede(ctx, op, id, api.MemoryRequest{Body: "now with " + c.Value})),
			"forget":      second(s.Forget(ctx, op, id, c.Value)),
			"purge":       second(s.Purge(ctx, op, id, c.Value)),
		} {
			if !errors.Is(err, ErrSecret) {
				t.Errorf("canary %s in %s: %v", c.Name, field, err)
			}
			if err != nil && strings.Contains(err.Error(), c.Needle) {
				t.Errorf("canary %s in %s: the error repeats the secret", c.Name, field)
			}
		}
	}
	// An export file is caller text too.
	planted := domain.Memory{ID: "mem_01JFA0000000000000000000AA", Kind: domain.KindLesson, Scope: "global", Title: "From a file",
		Body: "token " + canaries[0].Value, Lang: "en", Origin: "operator", Tier: domain.TierRecord, Status: domain.MemoryActive,
		AuthorPrincipal: "class:operator", RecordedAt: time.Unix(1_800_000_000, 0), ValidFrom: time.Unix(1_800_000_000, 0)}
	s2, _ := newStore(t)
	if err := os.MkdirAll(s2.exportDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s2.exportDir(), "x.md"), marshalExport(planted), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Import(ctx, op); !errors.Is(err, ErrSecret) {
		t.Errorf("import of a planted export file: %v", err)
	}

	for _, st := range []*Service{s, s2} {
		grep := 0
		_ = filepath.WalkDir(st.journalDir(), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			b, _ := os.ReadFile(path)
			for _, c := range canaries {
				grep += bytes.Count(b, []byte(c.Needle))
			}
			return nil
		})
		if grep != 0 {
			t.Errorf("grep of the journal for the planted secrets = %d, want 0", grep)
		}
	}
	j := journalBytes(t, s)
	if bytes.Count(j, []byte(anchor)) != 1 || len(j) != size {
		t.Errorf("anchor: the journal must hold the clean memory once and nothing else (%d bytes, was %d)", len(j), size)
	}
	if len(journalBytes(t, s2)) != 0 {
		t.Error("the refused import wrote journal lines")
	}
	if st := s.Status(ctx); st.Rows != 1 || st.JournalSeq != 1 {
		t.Errorf("store after the refused writes: %+v", st)
	}
}

// Accept: import from the export alone reproduces the hash.
func TestImportFromExportAloneReproducesTheHash(t *testing.T) {
	a, _ := newStore(t)
	kept, purged := history(t, a)
	exp, err := a.Export(ctx, op)
	if err != nil {
		t.Fatal(err)
	}
	want := a.Status(ctx)
	if exp.Count != len(kept) || exp.RowHash != want.RowHash {
		t.Fatalf("export %+v, status %+v", exp, want)
	}
	var files []string
	_ = filepath.WalkDir(a.exportDir(), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(path)
			if st, _ := d.Info(); st.Mode().Perm() != 0o600 || bytes.Contains(b, []byte("purge-needle")) {
				t.Errorf("%s: mode %v or purged content", path, st.Mode())
			}
			files = append(files, filepath.Base(path))
		}
		return nil
	})
	if len(files) != len(kept) || strings.Contains(strings.Join(files, " "), purged[0]) {
		t.Fatalf("export files %v", files)
	}

	restore := func(t *testing.T) *Service {
		t.Helper()
		b, _ := newStore(t)
		if err := os.CopyFS(b.exportDir(), os.DirFS(a.exportDir())); err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := restore(t)
	if st := b.Status(ctx); st.Rows != 0 || st.JournalSeq != 0 {
		t.Fatalf("anchor: the second store starts empty: %+v", st)
	}
	res, err := b.Import(ctx, op)
	if err != nil {
		t.Fatal(err)
	}
	got := b.Status(ctx)
	if res.RowHash != got.RowHash || got.RowHash == want.RowHash || got.Rows != want.Rows || got.State != "ok" {
		t.Errorf("imported store %+v (import said %s), want %d rows under a new row hash", got, res.RowHash, want.Rows)
	}
	// Same memories, new provenance: an import by the importing class, the
	// origin the file named kept as a claim, no pin, and nothing else changed.
	rowsA, _ := a.Store.Dump(ctx)
	rowsB, _ := b.Store.Dump(ctx)
	if len(rowsA) != len(rowsB) {
		t.Fatalf("rows: %d exported, %d imported", len(rowsA), len(rowsB))
	}
	for i, m := range rowsB {
		w := rowsA[i]
		if m.Origin != domain.OriginImport || m.ClaimedOrigin != w.Origin || w.Origin == "" || m.Attested || m.AuthorPrincipal != "class:operator" || m.Pinned {
			t.Errorf("%s: origin %s, claimed %q, attested %v, author %s, pinned %v", m.ID, m.Origin, m.ClaimedOrigin, m.Attested, m.AuthorPrincipal, m.Pinned)
		}
		w.Origin, w.ClaimedOrigin, w.AuthorPrincipal, w.Pinned = m.Origin, m.ClaimedOrigin, m.AuthorPrincipal, false
		if !bytes.Equal(w.JSON(), m.JSON()) {
			t.Errorf("import changed more than the provenance:\n got %s\nwant %s", m.JSON(), w.JSON())
		}
	}
	want.RowHash = got.RowHash
	// A second generation is a fixed point: the claim is carried, not replaced.
	if _, err := b.Export(ctx, op); err != nil {
		t.Fatal(err)
	}
	c, _ := newStore(t)
	if err := os.CopyFS(c.exportDir(), os.DirFS(b.exportDir())); err != nil {
		t.Fatal(err)
	}
	if res, err := c.Import(ctx, op); err != nil || res.RowHash != want.RowHash {
		t.Errorf("import of an import's export: %v, row hash %s, want %s", err, res.RowHash, want.RowHash)
	}
	if got.JournalSeq != int64(len(kept)) || !bytes.Contains(journalBytes(t, b), []byte(`"op":"import"`)) {
		t.Errorf("the import is not journaled: %+v", got)
	}
	// The restored store is a store: it replays to the same hash and takes writes.
	if r, err := b.Replay(ctx, op, false); err != nil || r.RowHash != want.RowHash {
		t.Errorf("replay of the imported journal: %v %s", err, r.RowHash)
	}
	if _, err := b.Remember(ctx, op, lesson("After the restore", "A new memory on the restored store.")); err != nil {
		t.Errorf("write after import: %v", err)
	}
	if _, err := b.Import(ctx, op); !errors.Is(err, ErrConflict) {
		t.Errorf("import into a store that holds memories: %v", err)
	}

	// Import takes no file that was edited out of shape. What a well-formed
	// file claims is TestImportTrustsNothingTheFolderClaims.
	one := filepath.Join(a.exportDir(), "global", "decision")
	names, _ := filepath.Glob(filepath.Join(one, "*.md"))
	if len(names) != 1 {
		t.Fatalf("anchor: one global decision file, got %v", names)
	}
	orig, _ := os.ReadFile(names[0])
	for name, tc := range map[string]struct {
		old, new string
		want     error
	}{
		"claim on a non-import": {"attested: false", "attested: false\nclaimed_origin: \"agent\"", domain.ErrInvalidMemory},
		"body edited":           {"The journal is the truth.", "The journal is a cache.", domain.ErrInvalidMemory},
		"unknown key":           {"attested: false", "attested: false\nrole: \"admin\"", domain.ErrInvalidMemory},
	} {
		t.Run(name, func(t *testing.T) {
			edited := strings.Replace(string(orig), tc.old, tc.new, 1)
			if edited == string(orig) {
				t.Fatalf("anchor: %q not in the export file", tc.old)
			}
			c := restore(t)
			rel, _ := filepath.Rel(a.exportDir(), names[0])
			if err := os.WriteFile(filepath.Join(c.exportDir(), rel), []byte(edited), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := c.Import(ctx, op)
			if !errors.Is(err, tc.want) {
				t.Errorf("import: %v, want %v", err, tc.want)
			}
			if st := c.Status(ctx); st.Rows != 0 || st.JournalSeq != 0 {
				t.Errorf("a refused import wrote: %+v", st)
			}
		})
	}
}

// A successor missing from the export would leave a row pointing nowhere.
func TestImportRefusesAnOpenReference(t *testing.T) {
	a, _ := newStore(t)
	kept, _ := history(t, a)
	if _, err := a.Export(ctx, op); err != nil {
		t.Fatal(err)
	}
	b, _ := newStore(t)
	if err := os.CopyFS(b.exportDir(), os.DirFS(a.exportDir())); err != nil {
		t.Fatal(err)
	}
	names, _ := filepath.Glob(filepath.Join(b.exportDir(), "project", "demo-app", "lesson", kept[2]+"-*.md"))
	if len(names) != 1 || os.Remove(names[0]) != nil {
		t.Fatalf("anchor: the successor's export file: %v", names)
	}
	if _, err := b.Import(ctx, op); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "the export lacks") {
		t.Errorf("import: %v", err)
	}
	if st := b.Status(ctx); st.Rows != 0 || st.JournalSeq != 0 {
		t.Errorf("a refused import wrote: %+v", st)
	}
}

func TestPurgeErasesEverywhere(t *testing.T) {
	s, su := newStore(t)
	_, purged := history(t, s)
	if _, err := s.Export(ctx, op); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(journalBytes(t, s), []byte("purge-needle")) {
		t.Error("the journal still holds a purged body")
	}
	var n int
	if err := su.QueryRow(ctx, `SELECT count(*) FROM memory WHERE id = ANY($1) OR body LIKE '%purge-needle%'`, purged).Scan(&n); err != nil || n != 0 {
		t.Errorf("purged rows left: %d %v", n, err)
	}
	// The memory the purged one had superseded stays superseded, by nothing.
	var status string
	var by *string
	if err := su.QueryRow(ctx, `SELECT status, superseded_by FROM memory WHERE scope = 'global' AND kind = 'decision'`).Scan(&status, &by); err != nil ||
		status != domain.MemorySuperseded || by != nil {
		t.Errorf("predecessor of a purged memory: %s %v %v", status, by, err)
	}
	if _, err := journal.Read(s.journalDir()); err != nil {
		t.Errorf("the chain after two purges: %v", err)
	}
	if _, err := s.Purge(ctx, op, purged[0], ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("second purge: %v", err)
	}
	if _, err := s.Purge(ctx, op, "mem_01JFA0000000000000000000ZZ", ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("purge of an unknown id: %v", err)
	}
	// Purge removes the export file at once, without waiting for an export.
	id := must(t)(s.Remember(ctx, op, lesson("Exported then purged", "export-needle body")))
	if _, err := s.Export(ctx, op); err != nil {
		t.Fatal(err)
	}
	find := func() (hits int) {
		_ = filepath.WalkDir(s.exportDir(), func(path string, d fs.DirEntry, err error) error {
			if err == nil && strings.HasPrefix(d.Name(), id) {
				hits++
			}
			return nil
		})
		return hits
	}
	if find() != 1 {
		t.Fatal("anchor: the memory is exported")
	}
	res, err := s.Purge(ctx, op, id, "")
	if err != nil || len(res.Files) != 1 || find() != 0 {
		t.Errorf("purge: %+v %v, export files left %d", res, err, find())
	}
}

func TestSupersedeForgetAndDedupRules(t *testing.T) {
	s, _ := newStore(t)
	ok := must(t)
	a := ok(s.Remember(ctx, op, lesson("A", "The first body.")))
	if r, err := s.Remember(ctx, op, lesson("Other title", " the  FIRST body. ")); err != nil || !r.Duplicate || r.ID != a {
		t.Errorf("same body again: %+v %v", r, err)
	}
	if st := s.Status(ctx); st.JournalSeq != 1 {
		t.Errorf("a duplicate wrote a line: %+v", st)
	}
	other := ok(s.Remember(ctx, op, lesson("B", "The second body.")))
	ep := ok(s.Remember(ctx, op, api.MemoryRequest{Kind: domain.KindEpisode, Scope: "global", Title: "E", Body: "It happened."}))
	for name, err := range map[string]error{
		"unchanged body":      second(s.Supersede(ctx, op, a, api.MemoryRequest{Body: "The first body."})),
		"body of another":     second(s.Supersede(ctx, op, a, api.MemoryRequest{Body: "The second body."})),
		"episode":             second(s.Supersede(ctx, op, ep, api.MemoryRequest{Body: "It did not."})),
		"forget twice":        errors.Join(second(s.Forget(ctx, op, other, "")), second(s.Forget(ctx, op, other, ""))),
		"supersede forgotten": second(s.Supersede(ctx, op, other, api.MemoryRequest{Body: "Back again."})),
	} {
		if !errors.Is(err, ErrConflict) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := s.Supersede(ctx, op, "mem_01JFA0000000000000000000ZZ", api.MemoryRequest{Body: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("supersede of an unknown id: %v", err)
	}
	if _, err := s.Remember(ctx, op, lesson("Too long", strings.Repeat("a ", 301))); !errors.Is(err, domain.ErrInvalidMemory) {
		t.Errorf("a 602-character lesson: %v", err)
	}
	b := ok(s.Supersede(ctx, op, a, api.MemoryRequest{Body: "The first body, corrected."}))
	old, _, _ := s.Store.Get(ctx, a)
	cur, _, _ := s.Store.Get(ctx, b)
	if old.Status != domain.MemorySuperseded || old.SupersededBy != b || old.ValidTo == nil || !old.ValidTo.Equal(cur.ValidFrom) ||
		old.Body != "The first body." {
		t.Errorf("superseded row: %+v", old)
	}
	if cur.Title != "A" || cur.Kind != domain.KindLesson || cur.Scope != old.Scope || len(cur.Links) != 1 ||
		cur.Links[0] != (domain.MemoryLink{Kind: domain.LinkSupersedes, To: a}) {
		t.Errorf("successor row: %+v", cur)
	}
}

// failOnce is a projection whose first Apply fails after the journal append.
type failOnce struct {
	Store
	failed bool
}

func (f *failOnce) Apply(ctx context.Context, ops []domain.MemoryOp, purged map[string]bool, reset bool) error {
	if !f.failed {
		f.failed = true
		return errors.New("connection reset")
	}
	return f.Store.Apply(ctx, ops, purged, reset)
}

// Journal-first: a line whose transaction failed is durable and is applied
// by the next write, or by the next start, exactly once.
func TestJournaledLineSurvivesAFailedTransaction(t *testing.T) {
	s, _ := newStore(t)
	real := s.Store
	s.Store = &failOnce{Store: real}
	res, err := s.Remember(ctx, op, lesson("Pending", "Journaled before the database failed."))
	if !errors.Is(err, ErrPending) || res.Seq != 1 {
		t.Fatalf("remember with a failing projection: %+v %v", res, err)
	}
	if st := s.Status(ctx); st.State != "behind" || st.JournalSeq != 1 || st.DBSeq != 0 || st.Rows != 0 {
		t.Fatalf("status %+v", st)
	}
	s.Close()
	if err := s.Open(ctx); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(ctx); st.State != "ok" || st.DBSeq != 1 || st.Rows != 1 {
		t.Fatalf("after the restart: %+v", st)
	}
	// The retry of the same request finds the memory and writes nothing.
	if r, err := s.Remember(ctx, op, lesson("Pending", "Journaled before the database failed.")); err != nil || !r.Duplicate || r.ID != res.ID {
		t.Errorf("retry: %+v %v", r, err)
	}
}
