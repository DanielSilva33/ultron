package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/api"
)

func TestSearchSaysTheIndexIsBeingRead(t *testing.T) {
	for degraded, want := range map[string]string{
		api.DegradedIndexing:                              "degraded: the index is being read, by words for now · scopes: ",
		api.DegradedIndexing + "," + api.DegradedNoRerank: "degraded: the index is being read, by words for now, no-rerank · scopes: ",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(api.SearchResponse{Degraded: degraded, Scopes: []string{"global"}})
		}))
		defer srv.Close()
		home := t.TempDir()
		writeTokens(t, home)
		var out bytes.Buffer
		if err := searchCmd(home, "/nowhere", "search", []string{"--brain", srv.URL, "--project", "demo-app", "rotate"}, &out); err != nil || !strings.HasPrefix(out.String(), want) {
			t.Errorf("%s: %v\n%s", degraded, err, out.String())
		}
	}
}

func TestGetPrintsTheQuestionBeforeItsAnswer(t *testing.T) {
	home := t.TempDir()
	writeTokens(t, home)
	var out bytes.Buffer
	args := []string{"--brain", forger{say: "Which\n\"vault\"?", answer: "the second"}.serve(t), "--project", "demo-app", "DEMO-7"}
	want := "\nquestion: \"Which 'vault'?\"\nowner's answer, 2026-01-20: \"the second\"\n"
	if err := searchCmd(home, "/nowhere", "get", args, &out); err != nil || !strings.Contains(out.String(), want) {
		t.Errorf("%v, no %q in\n%s", err, want, out.String())
	}
}
