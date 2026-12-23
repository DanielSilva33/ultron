package brainclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/service/ingest"
)

type endProjector struct{}

func (endProjector) Project(_ context.Context, b domain.SpoolBatch) (domain.IngestResult, error) {
	return domain.IngestResult{Cursor: b.End, Accepted: len(b.Events)}, nil
}

// fakeBrain runs the real envelope and line validation behind a bare handler.
func fakeBrain(t *testing.T) *httptest.Server {
	t.Helper()
	svc := ingest.Service{P: endProjector{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req api.IngestRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":{"code":"invalid_json","message":"x"}}`, http.StatusBadRequest)
			return
		}
		res, err := svc.Ingest(r.Context(), req)
		if errors.Is(err, ingest.ErrInvalid) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": api.ErrorDetail{Code: "invalid_batch", Message: err.Error()}})
			return
		}
		_ = json.NewEncoder(w).Encode(res)
	}))
	t.Cleanup(srv.Close)
	return srv
}

const goodLine = `{"v":1,"id":"0123456789abcdef0123456789abcdef","ts":"2026-12-17T10:00:00Z","event":"Stop","session":"s-1"}`

// A non-UTF-8 line must not stall its file: it is shipped blank (and
// rejected), and the cursor still covers its bytes.
func TestShipFileBlanksInvalidUTF8(t *testing.T) {
	path := filepath.Join(t.TempDir(), "2026-12-17.jsonl")
	data := goodLine + "\n" + `{"v":1,"desc":"bad ` + "\xff\xfe" + `"}` + "\n" + goodLine + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Client{BaseURL: fakeBrain(t).URL, Token: "t", Host: "mac-1", HostKind: "mac"}
	st, err := c.ShipFile(context.Background(), path, 0)
	if err != nil {
		t.Fatalf("ship: %v", err)
	}
	if st.Cursor != int64(len(data)) || st.Lines != 3 || st.Rejected != 1 || st.Accepted != 2 {
		t.Fatalf("stats %+v, want cursor %d", st, len(data))
	}
}

// End never exceeds the bytes read: a trailing partial line stays behind.
func TestShipFileLeavesPartialLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "2026-12-17.jsonl")
	data := goodLine + "\n" + `{"v":1,"id":"par`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	c := &Client{BaseURL: fakeBrain(t).URL, Token: "t", Host: "mac-1", HostKind: "mac"}
	st, err := c.ShipFile(context.Background(), path, 0)
	if err != nil || st.Cursor != int64(len(goodLine)+1) || st.Lines != 1 {
		t.Fatalf("stats %+v err %v", st, err)
	}
}

func TestUpsertDocPostsAndSurfacesRefusals(t *testing.T) {
	var got api.DocRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != api.DocsPath || r.Header.Get("Authorization") != "Bearer edge-tok" {
			http.Error(w, "wrong request", http.StatusBadRequest)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		if got.Path == "x/no.md" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"root_not_allowed","message":"doc root is not in the index allowlist"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"unchanged","chunks":3}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, Token: "edge-tok"}
	res, err := c.UpsertDoc(context.Background(), api.DocRequest{Path: "notes/a.md", Body: "# A\n"})
	if err != nil || res.Status != "unchanged" || res.Chunks != 3 || got.Body != "# A\n" {
		t.Fatal(res, err, got)
	}
	_, err = c.UpsertDoc(context.Background(), api.DocRequest{Path: "x/no.md", Body: "# A\n"})
	if se, ok := errors.AsType[*StatusError](err); !ok || se.Status != http.StatusForbidden || !strings.Contains(err.Error(), "root_not_allowed") {
		t.Fatal(err)
	}
}
