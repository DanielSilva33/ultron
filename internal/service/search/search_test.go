package search

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
)

func TestSnippet(t *testing.T) {
	body := "# Deploy\n\nFirst check the queue.\n" + strings.Repeat("Filler sentence here. ", 20) + "\nThen rotate the signing key.\nLast line."
	if got := Snippet(body, "how to ROTATE it?", 160); !strings.HasPrefix(got, "Then rotate the signing key. Last line.") {
		t.Errorf("the line of the first query word: %q", got)
	}
	if got := Snippet(body, "zebra", 160); !strings.HasPrefix(got, "# Deploy First check the queue.") || utf8.RuneCountInString(got) != 160 || !strings.HasSuffix(got, "…") {
		t.Errorf("no match starts at the top, cut at 160: %q", got)
	}
	long := strings.Repeat("ação ", 60) + "needle " + strings.Repeat("ação ", 60)
	got := Snippet(long, "needle", 160)
	if !utf8.ValidString(got) || utf8.RuneCountInString(got) > 160 || !strings.Contains(got, "needle") {
		t.Errorf("a far match on a long multibyte line: %q", got)
	}
	if got := Snippet("a\x1b[2Jb\tc\u009bd\r\ne", "x", 160); got != "a [2Jb c d e" {
		t.Errorf("control characters: %q", got)
	}
	if got := Snippet("İİİİ needle", "needle", 160); !utf8.ValidString(got) {
		t.Errorf("case folding that changes byte lengths: %q", got)
	}
	if Snippet("", "x", 160) != "" {
		t.Error("empty body")
	}
}

func TestResultIsOneLine(t *testing.T) {
	h := domain.SearchHit{ID: "mem_1", Kind: "lesson", Scope: "global", Title: "A\ntitle " + strings.Repeat("x", 100), Body: "b",
		Tier: "record", Status: "active", Suspect: true, Source: "ULT-1", Date: time.Date(2026, 12, 19, 23, 0, 0, 0, time.FixedZone("x", -3*3600))}
	r := Result(h, "q")
	if utf8.RuneCountInString(r.Title) != titleMax || strings.ContainsAny(r.Line(), "\n\t") || r.Date != "2026-12-20" || r.Status != "active,stale_suspect" ||
		!strings.HasSuffix(r.Line(), " · b · [record · ULT-1 · 2026-12-20 · active,stale_suspect]") {
		t.Errorf("line %q", r.Line())
	}
}

type fakeDocs struct{ readable bool }

func (fakeDocs) Query(context.Context, domain.LexicalQuery) ([]domain.LexicalHit, error) {
	return nil, nil
}
func (f fakeDocs) Allowed() domain.DocRoots {
	if !f.readable {
		return domain.DocRoots{}
	}
	return domain.DocRoots{"demo-app": {Scope: "project:demo-app"}}
}

type fakeStore struct{ Store }

func (fakeStore) DocSection(context.Context, string, *string, int) (domain.DocSection, bool, error) {
	return domain.DocSection{Scope: "project:demo-app", Title: "T", Body: "x\x1b[2Jy\n\tz"}, true, nil
}

type fakeMemory struct{ m domain.Memory }

func (f fakeMemory) Get(context.Context, string) (domain.Memory, bool, error) { return f.m, true, nil }

// A section of a root since removed from the allowlist is not readable, the
// inbox is not readable, and a body loses its terminal controls.
func TestGetRefusesWhatSearchWouldNotReturn(t *testing.T) {
	ctx := context.Background()
	req := api.GetRequest{ID: "demo-app/x.md#y", Project: "demo-app"}
	if _, err := (Service{Docs: fakeDocs{}, Store: fakeStore{}}).Get(ctx, req); !errors.Is(err, ErrNotFound) {
		t.Errorf("a root out of the allowlist: %v", err)
	}
	got, err := Service{Docs: fakeDocs{readable: true}, Store: fakeStore{}}.Get(ctx, req)
	if err != nil || got.Body != "x [2Jy\n\tz" {
		t.Errorf("body %q %v", got.Body, err)
	}
	for _, m := range []domain.Memory{
		{Scope: "project:demo-app", Tier: "quarantined", Status: domain.MemoryActive},
		{Scope: "project:demo-app", Tier: "record", Status: "proposed"},
		{Scope: "project:demo-app", Tier: "record", Status: "rejected"},
		{Scope: "project:demo-billing", Tier: "record", Status: domain.MemoryActive},
	} {
		if _, err := (Service{Memory: fakeMemory{m}}).Get(ctx, api.GetRequest{ID: "mem_x", Project: "demo-app"}); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s %s %s: %v", m.Scope, m.Tier, m.Status, err)
		}
	}
	for _, id := range []string{"", "a\nb", strings.Repeat("a", 1101)} {
		if _, err := (Service{}).Get(ctx, api.GetRequest{ID: id}); !errors.Is(err, ErrInvalid) {
			t.Errorf("id of %d bytes: %v", len(id), err)
		}
	}
}

func (fakeStore) MemoryContradicted(context.Context, string, []string) ([]domain.Contradiction, error) {
	return nil, nil
}
func (fakeStore) MemoryStale(context.Context, string) (bool, error) { return false, nil }

// A harvested memory says so, with the words it stands on; another has no
// frame, even with evidence.
func TestAHarvestedMemoryIsFramed(t *testing.T) {
	m := domain.Memory{ID: "mem_x", Scope: "global", Tier: domain.TierCurated, Status: domain.MemoryActive, Title: "Port", Body: "Tests use 5441.",
		Origin: domain.OriginHarvester, Evidence: "a porta é\x1b[2J 5441"}
	get := func() api.GetResponse {
		t.Helper()
		res, err := Service{Store: fakeStore{}, Memory: fakeMemory{m}}.Get(context.Background(), api.GetRequest{ID: "mem_x"})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := get(); res.Frame != api.HarvestFrame || res.Quote != "a porta é [2J 5441" || res.Source != "harvested" {
		t.Errorf("get = %+v", res)
	}
	m.Origin, m.ClaimedOrigin = domain.OriginImport, domain.OriginHarvester
	if res := get(); res.Frame != api.HarvestFrame || res.Source != "harvested" {
		t.Errorf("an import of one = %+v", res)
	}
	m.Origin, m.ClaimedOrigin, m.SourceItem = "agent", "", "ULT-1"
	if res := get(); res.Frame != "" || res.Quote != "" || res.Source != "ULT-1" {
		t.Errorf("an agent's = %+v", res)
	}
	for source, want := range map[string]string{"harvested": api.HarvestFrame, "ULT-1": ""} {
		s := Service{Docs: fakeDocs{}, Store: memoryLeg{source}}
		res, err := s.Search(context.Background(), api.SearchRequest{Text: "port"})
		if err != nil || len(res.Results) != 1 || res.Frame != want || res.Results[0].Source != source {
			t.Errorf("search, source %s = %+v, %v", source, res, err)
		}
	}
}

// memoryLeg finds one memory with the given source.
type memoryLeg struct{ source string }

func (memoryLeg) DocSnippets(context.Context, []int64, int) (map[int64]domain.DocSnippet, error) {
	return nil, nil
}
func (memoryLeg) DocSection(context.Context, string, *string, int) (domain.DocSection, bool, error) {
	return domain.DocSection{}, false, nil
}
func (memoryLeg) MemoryContradicted(context.Context, string, []string) ([]domain.Contradiction, error) {
	return nil, nil
}
func (memoryLeg) MemoryStale(context.Context, string) (bool, error) { return false, nil }
func (l memoryLeg) SearchMemory(context.Context, domain.MemoryQuery) ([]domain.SearchHit, error) {
	return []domain.SearchHit{{ID: "mem_1", Kind: "fact", Scope: "global", Title: "Port", Body: "5441", Tier: "curated", Status: "active", Source: l.source}}, nil
}

// ULT-21c: bidi controls would reorder a body printed to a terminal; a
// plain RTL letter is text and stays.
func TestBidiControlsAreStripped(t *testing.T) {
	for _, r := range "\u202A\u202B\u202C\u202D\u202E\u2066\u2067\u2068\u2069" {
		in := "a" + string(r) + "b"
		if got := printable(in); got != "a b" {
			t.Errorf("printable(U+%04X) = %q", r, got)
		}
		if got := clean(in, 40); got != "a b" {
			t.Errorf("clean(U+%04X) = %q", r, got)
		}
	}
	if got := printable("a\u05D0b\n\tc"); got != "a\u05D0b\n\tc" {
		t.Errorf("an RTL letter and the line breaks survive: %q", got)
	}
}

type legStore struct {
	Store
	scopes *[]string
}

func (s legStore) SearchMemory(_ context.Context, q domain.MemoryQuery) ([]domain.SearchHit, error) {
	*s.scopes = q.Scopes
	return nil, nil
}

// ULT-21c: the response names shared:* (the CLI text and the JSON agree),
// while the legs still get the exact scopes and the shared flag.
func TestSearchResponseNamesSharedScopes(t *testing.T) {
	var got []string
	res, err := Service{Docs: fakeDocs{}, Store: legStore{scopes: &got}}.Search(context.Background(), api.SearchRequest{Text: "rotate", Project: "demo-app"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"project:demo-app", "global", "shared:*"}; !slices.Equal(res.Scopes, want) {
		t.Errorf("response scopes %v, want %v", res.Scopes, want)
	}
	if want := []string{"project:demo-app", "global"}; !slices.Equal(got, want) {
		t.Errorf("the legs read %v, want only the exact scopes %v", got, want)
	}
}

type contradicted struct{ fakeStore }

func (contradicted) MemoryContradicted(context.Context, string, []string) ([]domain.Contradiction, error) {
	return []domain.Contradiction{{ID: "mem_y", Harvested: true, Tier: domain.TierRecord}, {ID: "mem_z", Tier: domain.TierCurated}}, nil
}

func TestARowSaysWhatContradictsIt(t *testing.T) {
	m := domain.Memory{ID: "mem_x", Kind: domain.KindFact, Scope: "global", Tier: domain.TierRecord, Status: domain.MemoryActive}
	res, err := Service{Store: contradicted{}, Memory: fakeMemory{m}}.Get(context.Background(), api.GetRequest{ID: "mem_x"})
	// A model's reading against a rule must not look like another rule.
	if want := []string{"contradicted_by mem_y (harvested, record)", "contradicted_by mem_z (curated)"}; err != nil || !slices.Equal(res.Links, want) {
		t.Errorf("links = %v, %v", res.Links, err)
	}
}
