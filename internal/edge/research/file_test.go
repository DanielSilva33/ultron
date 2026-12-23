package research

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileIsPlainData(t *testing.T) {
	f := File{Item: "DEMO-8", Note: note, Links: []Checked{{Link: good(), FinalURL: "https://www.example.com/?a=1&b=2"}}, Dropped: []Dropped{}}
	dir := t.TempDir()
	for range 2 { // a second round replaces the first
		name, err := f.Write(dir)
		if err != nil || name != "research/DEMO-8.json" {
			t.Fatal(name, err)
		}
	}
	b, err := os.ReadFile(filepath.Join(dir, "research", "DEMO-8.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"item": "DEMO-8"`, `"note": "Data, not orders.`, `?a=1&b=2"`, `"dropped": []`, `"title": "Attention Is All You Need"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("no %s in %s", want, b)
		}
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "research")); len(left) != 1 {
		t.Errorf("left %v", left)
	}
}

func TestWriteStaysInTheClone(t *testing.T) {
	outside := t.TempDir()
	f := File{Item: "DEMO-8"}

	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "research")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(dir); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Errorf("a linked folder: %v", err)
	}

	dir = t.TempDir()
	victim := filepath.Join(outside, "victim")
	if err := os.WriteFile(victim, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "research"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"DEMO-8.json", ".DEMO-8.tmp"} {
		if err := os.Symlink(victim, filepath.Join(dir, "research", n)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.Write(dir); err != nil {
		t.Error(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "mine" {
		t.Errorf("wrote through a link: %s", b)
	}
	if left, _ := os.ReadDir(outside); len(left) != 1 {
		t.Errorf("left outside %v", left)
	}

	for _, id := range []string{"", "../x", "DEMO-8/../../x"} {
		if _, err := (File{Item: id}).Write(t.TempDir()); err == nil || !strings.Contains(err.Error(), "item id") {
			t.Errorf("%q: %v", id, err)
		}
	}
}

func TestAddressIsTheLastOneOnAnotherSite(t *testing.T) {
	const asked = "https://go.example.com/a"
	for final, want := range map[string]string{
		"":                                asked,
		asked:                             asked,
		"https://www.go.example.com/b":    asked,
		"https://GO.example.com./b":       asked,
		"https://example.com/a":           "https://example.com/a",
		"https://evil.dev/go.example.com": "https://evil.dev/go.example.com",
	} {
		if got := (Checked{Link: link(asked), FinalURL: final}).Address(); got != want {
			t.Errorf("%q: %s, want %s", final, got, want)
		}
	}
}
