package snapshot

import (
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/eval"
)

func file(path, sum string, n int) File { return File{Path: path, SHA256: sum, Bytes: n} }

func TestCompareCountsEachKindOfDrift(t *testing.T) {
	snap := []File{file("r/a.md", "1", 100), file("r/b.md", "2", 100), file("r/c.md", "3", 100)}
	live := []File{file("r/a.md", "1", 100), file("r/b.md", "9", 150), file("r/d.md", "4", 89)}
	d := Compare(snap, live)
	if d.Added != 1 || d.Removed != 1 || d.Changed != 1 {
		t.Fatalf("drift %+v", d)
	}
	if got, want := d.String(), "1 files added, 1 removed, 1 changed, text +13.0%"; got != want {
		t.Fatalf("row %q, want %q", got, want)
	}
	if got := Compare(snap, snap).String(); got != "identical" {
		t.Fatalf("same files: %q", got)
	}
}

// The digest names a set of files, not the order a walk met them in.
func TestDigestIgnoresOrderAndSeesEveryField(t *testing.T) {
	a := []File{file("r/a.md", "1", 1), file("r/b.md", "2", 1)}
	if Digest(a) != Digest([]File{a[1], a[0]}) {
		t.Fatal("order changed the digest")
	}
	if Digest(a) == Digest([]File{file("r/a.md", "1", 1), file("r/b.md", "3", 1)}) || Digest(a) == Digest([]File{file("r/a.md", "1", 1), file("r/c.md", "2", 1)}) {
		t.Fatal("a changed hash or path kept the digest")
	}
}

// The now block picks the newest of two state notes, on a snapshot too. The
// date is no part of the digest: a checkout moves it, not the text.
func TestSnapshotKeepsTheDateOfAFile(t *testing.T) {
	day := time.Date(2026, 1, 19, 8, 0, 0, 0, time.UTC)
	c, err := eval.NewCorpus([]eval.Document{{Path: "r/a.md", Scope: "global", Text: "# A\nwords\n", Written: day}, {Path: "r/b.md", Scope: "global", Text: "# B\nwords\n"}})
	if err != nil {
		t.Fatal(err)
	}
	set := &eval.Set{Name: "s", Corpus: []eval.Root{{Name: "r", Scope: "global"}}}
	dir := t.TempDir()
	if _, err := Take(dir, "one", &eval.Source{Set: set}, c, day); err != nil {
		t.Fatal(err)
	}
	got, m, err := Load(dir, "one", set)
	if err != nil || !got.Documents[0].Written.Equal(day) || !got.Documents[1].Written.IsZero() {
		t.Fatalf("got %+v, %v", got, err)
	}
	if m.Files[0].Written = day.AddDate(0, 0, 1); Digest(m.Files) != m.Digest {
		t.Error("the date moved the digest")
	}
}
