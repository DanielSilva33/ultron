package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/edge/research"
)

func researchAnswer(t *testing.T, urls ...string) string {
	t.Helper()
	var a research.Answer
	for _, u := range urls {
		a.Links = append(a.Links, research.Link{URL: u, Title: "A title", Author: "Someone", Kind: "article", Language: "en", Access: "free", Summary: "What it says.", Why: "It is short."})
	}
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "answer.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// The real resolver and dialer: no packet leaves, both hosts are this machine.
func TestResearchCheckRefusesThisMachine(t *testing.T) {
	p := researchAnswer(t, "https://127.0.0.1/a", "https://localhost/b")
	var out, info bytes.Buffer
	if err := researchCmd(t.Context(), []string{"check", p}, &out, &info); err != nil {
		t.Fatal(err)
	}
	var f research.File
	if err := json.Unmarshal(out.Bytes(), &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Links) != 0 || len(f.Dropped) != 2 {
		t.Fatalf("links %v, dropped %v", f.Links, f.Dropped)
	}
	for _, d := range f.Dropped {
		if !strings.Contains(d.Why, "not a public address") {
			t.Errorf("%s: %s", d.URL, d.Why)
		}
	}
	if got := info.String(); got != "0 opened, 0 of them with another title, 2 dropped\n" {
		t.Errorf("info %q", got)
	}
}

func TestResearchCheckWritesTheItemsFile(t *testing.T) {
	p, dir := researchAnswer(t, "https://127.0.0.1/a"), t.TempDir()
	var out, info bytes.Buffer
	if err := researchCmd(t.Context(), []string{"check", p, "--item", "DEMO-8", "--dir", dir}, &out, &info); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "research", "DEMO-8.json"))
	if err != nil {
		t.Fatal(err)
	}
	if out.String() != "research/DEMO-8.json\n" || !strings.Contains(string(b), `"item": "DEMO-8"`) {
		t.Errorf("out %q, file %s", out.String(), b)
	}
}

func TestResearchCheckRefusals(t *testing.T) {
	good := researchAnswer(t, "https://127.0.0.1/a")
	for want, args := range map[string][]string{
		"usage: ultron research": {"check"},
		"usage: ultron":          {"check", good, "--item", "DEMO-8"},
		"no item id":             {"check", good, "--item", "../x", "--dir", t.TempDir()},
		"link 1: the url is not": {"check", researchAnswer(t, "http://example.com/")},
	} {
		var out, info bytes.Buffer
		if err := researchCmd(t.Context(), args, &out, &info); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", args[1:], err, want)
		}
	}
}
