package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
)

func TestAnswerSectionsCountsPiecesTermsAndVectors(t *testing.T) {
	_, app, ro := docsDB(t)
	ctx := context.Background()
	p, r := Docs{Pool: app}, Reader{Pool: ro}
	filler := strings.Repeat("lorem ipsum dolor sit amet ", 40)
	// Three pieces: quasar in the first, nebula and DEMO-123 in the last.
	upsert(t, p, "app/a.md", "project:demo-app", "intro quasar\n\n# Long\n"+filler+"quasar once.\n\n"+filler+"\n\n"+filler+
		"nebula DEMO-123 last.\n\n# Short\nquasar nebula together.\n\n# Old\nStatus: superseded\n\nquasar.\n")
	space := domain.EmbedSpace{Model: "m1", Dim: domain.EmbedDim}
	// A vector for every piece but the last of Long.
	pend, err := Embeddings{Pool: app}.PendingEmbeddings(ctx, space.Key(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var vs []domain.ChunkVector
	for _, c := range pend {
		if !strings.Contains(c.Body, "nebula DEMO-123") {
			v := make([]float32, domain.EmbedDim)
			v[0] = 1
			vs = append(vs, domain.ChunkVector{ChunkID: c.ID, V: v})
		}
	}
	if err := (Embeddings{Pool: app}).StoreEmbeddings(ctx, space, vs); err != nil {
		t.Fatal(err)
	}
	text := "quasar nebula DEMO-123"
	ask := func(slug *string, whole bool) []domain.AnswerSection {
		t.Helper()
		got, err := r.AnswerSections(ctx, domain.AnswerQuery{Path: "app/a.md", Slug: slug, WholeDoc: whole, Text: text,
			Idents: ident.Tokens(text), Space: space.Key()})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	str := func(s string) *string { return &s }
	// en lexemes: quasar, nebula, demo, 123 (the parser's split); idents: demo-123, demo, 123.
	long := ask(str("long"), false)
	if len(long) != 1 || long[0].Pieces != 3 || long[0].Embedded != 2 || long[0].Scope != "project:demo-app" ||
		long[0].Status != domain.DocActive || long[0].Terms <= long[0].BestTerms || long[0].BestTerms < 4 {
		t.Fatalf("long: %+v, want 3 pieces, 2 embedded, the last piece's terms below the section's", long)
	}
	short := ask(str("short"), false)
	if len(short) != 1 || short[0].Pieces != 1 || short[0].Terms != 2 || short[0].BestTerms != 2 || short[0].Embedded != 1 {
		t.Fatalf("short: %+v, want one piece holding both terms", short)
	}
	if old := ask(str("old"), false); len(old) != 1 || old[0].Status != domain.DocSuperseded {
		t.Fatalf("old: %+v, want superseded", old)
	}
	if lead := ask(nil, false); len(lead) != 1 || lead[0].Terms != 1 {
		t.Fatalf("text before the first heading: %+v, want one section with quasar", lead)
	}
	if all := ask(nil, true); len(all) != 4 {
		t.Fatalf("whole doc: %d sections, want 4", len(all))
	}
	if none := ask(str("absent"), false); len(none) != 0 {
		t.Fatalf("unknown slug: %+v, want no row", none)
	}
	got, err := r.AnswerSections(ctx, domain.AnswerQuery{Path: "app/a.md", Slug: str("short"), Text: text, Space: "other"})
	if err != nil || len(got) != 1 || got[0].Embedded != 0 || got[0].Terms != 2 {
		t.Fatalf("another space, no idents: %+v (%v), want 0 embedded and the 2 english terms", got, err)
	}
}
