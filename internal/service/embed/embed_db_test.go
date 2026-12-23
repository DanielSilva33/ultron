package embed_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/embedder"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/service/docs"
	"github.com/DanielSilva33/ultron/internal/service/embed"
	"github.com/DanielSilva33/ultron/internal/service/search"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
	"github.com/DanielSilva33/ultron/migrations"
)

// concepts stands in for a cross-lingual model: a text's vector says which
// concept it names, in English or Portuguese.
var concepts = [][]string{{"rotate", "rotacion"}, {"backup", "cópia"}, {"invoice", "fatura"}}

func fakeEmbedder(t *testing.T, model string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Input []string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		var data []item
		for i, s := range req.Input {
			v := []float32{0, 0, 0, 0.01}
			for c, words := range concepts {
				for _, word := range words {
					if strings.Contains(strings.ToLower(s), word) {
						v[c] = 1
					}
				}
			}
			data = append(data, item{i, v})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"model": model, "data": data})
	}))
}

func ids(res api.SearchResponse) []string {
	var out []string
	for _, r := range res.Results {
		out = append(out, r.ID)
	}
	return out
}

func TestSearchFusesTheVectorLegAndDegradesWithoutIt(t *testing.T) {
	db := pgtest.New(t)
	ctx := context.Background()
	if _, err := postgres.Migrate(ctx, db.Pool(t, ""), migrations.FS); err != nil {
		t.Fatal(err)
	}
	app, reader := db.Pool(t, "ultron_app"), postgres.Reader{Pool: db.Pool(t, "ultron_ro")}
	srv := fakeEmbedder(t, "m-a")
	defer srv.Close()
	client, err := embedder.New(srv.URL+"/v1/embeddings", "m-a", 4, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	space := domain.EmbedSpace{Model: "m-a", Dim: 4}
	em := &embed.Service{Queries: client, Store: postgres.Embeddings{Pool: app}, Search: reader, Space: space}
	d := docs.Service{Store: postgres.Docs{Pool: app}, Search: reader, Roots: map[string]string{"docs": "project:demo-app"}}
	for path, body := range map[string]string{
		"docs/keys.md":    "# Keys\n\nRotate the signing key every quarter.\n",
		"docs/backup.md":  "# Backup\n\nThe backup runs hourly.\n",
		"docs/billing.md": "# Billing\n\nAn invoice is issued monthly.\n",
	} {
		if _, err := d.Upsert(ctx, api.DocRequest{Path: path, Body: body}); err != nil {
			t.Fatal(err)
		}
	}
	svc := search.Service{Docs: d, Store: reader, Memory: postgres.Memory{Pool: reader.Pool}, Vector: em}
	en := api.SearchRequest{Text: "backup hourly", Project: "demo-app"}
	// The first pass has not run: the embedder is up, the store is empty.
	res, err := svc.Search(ctx, en)
	if err != nil || res.Degraded != api.DegradedNoVector || !slices.Equal(ids(res), []string{"docs/backup.md#backup"}) {
		t.Fatalf("before the first pass: degraded %q, %v, %v: want the lexical hit, degraded", res.Degraded, ids(res), err)
	}
	if st, err := em.Sync(ctx); err != nil || st.Embedded != 3 {
		t.Fatalf("sync %+v, %v: want 3 embedded", st, err)
	}
	// No lexical leg can answer a Portuguese query; the vector leg does.
	pt := api.SearchRequest{Text: "rotacionar a chave", Project: "demo-app"}
	res, err = svc.Search(ctx, pt)
	if err != nil || res.Degraded != "" || len(res.Results) == 0 || res.Results[0].ID != "docs/keys.md#keys" {
		t.Fatalf("PT query with the embedder up: degraded %q, %v, %v: want docs/keys.md#keys first, not degraded", res.Degraded, ids(res), err)
	}
	// The docs root left the allowlist: its vectors stay stored, unreadable.
	gone, moved := svc, d
	moved.Roots = map[string]string{"notes": "project:demo-app"}
	gone.Docs = moved
	if res, err = gone.Search(ctx, pt); err != nil || res.Degraded != "" || len(res.Results) != 0 {
		t.Fatalf("PT query, docs root removed: degraded %q, %v, %v: want no hit, not degraded", res.Degraded, ids(res), err)
	}
	// A section both legs return outranks one only the vector leg returns.
	if res, err = svc.Search(ctx, en); err != nil || res.Degraded != "" || res.Results[0].ID != "docs/backup.md#backup" || len(res.Results) != 3 {
		t.Fatalf("EN query: degraded %q, %v, %v", res.Degraded, ids(res), err)
	}

	// The embedder answers as another model: its vectors are not ours.
	other := fakeEmbedder(t, "m-b")
	defer other.Close()
	wrong, _ := embedder.New(other.URL, "m-a", 4, time.Second)
	bad := svc
	bad.Vector = &embed.Service{Queries: wrong, Search: reader, Space: space}
	if res, err = bad.Search(ctx, en); err != nil || res.Degraded != api.DegradedNoVector || !slices.Equal(ids(res), []string{"docs/backup.md#backup"}) {
		t.Fatalf("another model answering: degraded %q, %v, %v: want the lexical hit, degraded", res.Degraded, ids(res), err)
	}

	// The embedder stops.
	srv.Close()
	if res, err = svc.Search(ctx, en); err != nil || res.Degraded != api.DegradedNoVector || !slices.Equal(ids(res), []string{"docs/backup.md#backup"}) {
		t.Fatalf("embedder stopped: degraded %q, %v, %v: want the lexical hit and degraded: no-vector", res.Degraded, ids(res), err)
	}
	if res, err = svc.Search(ctx, pt); err != nil || res.Degraded != api.DegradedNoVector || len(res.Results) != 0 {
		t.Fatalf("embedder stopped, PT query: degraded %q, %v, %v", res.Degraded, ids(res), err)
	}
	strict := svc
	strict.Tune.Strict = true
	if _, err = strict.Search(ctx, en); err == nil {
		t.Error("strict tuning answered without its vector leg")
	}
	// No embedder configured at all.
	svc.Vector = nil
	if res, err = svc.Search(ctx, en); err != nil || res.Degraded != api.DegradedNoVector {
		t.Fatalf("no vector leg: degraded %q, %v", res.Degraded, err)
	}
}
