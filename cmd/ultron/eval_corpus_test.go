package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/eval"
	"github.com/DanielSilva33/ultron/internal/eval/snapshot"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

func evalOK(t *testing.T, home string, args ...string) string {
	t.Helper()
	var out strings.Builder
	if err := evalCmd(home, args, &out); err != nil {
		t.Fatalf("eval %v: %v\n%s", args, err, out.String())
	}
	return out.String()
}

// resultOf reads the result file a run printed; the ranker's name is
// replaced by the file's path, for --compare.
func resultOf(t *testing.T, out string) *eval.Result {
	t.Helper()
	_, p, ok := strings.Cut(out, "results: ")
	if !ok {
		t.Fatalf("no results line:\n%s", out)
	}
	p = strings.TrimSpace(p)
	r, err := eval.ReadResult(p)
	if err != nil {
		t.Fatal(err)
	}
	r.Rankers[0].Name = p
	return r
}

// The incident this pins: new text entered the live roots between two runs
// of one build and the scores moved. A run on the snapshot reads the files
// as they were; a live run says how far it drifted; --compare refuses the
// pair.
func TestEvalSnapshotFreezesTheCorpus(t *testing.T) {
	home := t.TempDir()
	root := writePrivate(t, home, "")
	out := evalOK(t, home, "--set", "private", "--snapshot", "s1")
	if !strings.Contains(out, "snapshot s1: set private, 1 files") {
		t.Fatalf("snapshot line:\n%s", out)
	}
	if strings.Contains(out, root) {
		t.Fatalf("the snapshot line names the corpus root:\n%s", out)
	}
	out = evalOK(t, home, "--set", "private")
	before := resultOf(t, out)
	if !strings.Contains(out, "against live: identical") {
		t.Fatalf("no drift row for an unchanged corpus:\n%s", out)
	}

	// The live roots move: the answer to l2 leaves its section, and a new
	// file crowds it out of the top 5.
	doc := "# Lessons\n\n## Pin the toolchain\n\nSet GOTOOLCHAIN to auto.\n\n## Quote globs\n\nMoved.\n"
	if err := os.WriteFile(filepath.Join(root, "docs", "lessons.md"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	crowd := "# New\n"
	for _, h := range []string{"a", "b", "c", "d", "e", "f"} {
		crowd += "\n## Note " + h + "\n\nAn unmatched glob in zsh aborts.\n"
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "new.md"), []byte(crowd), 0o600); err != nil {
		t.Fatal(err)
	}

	out = evalOK(t, home, "--set", "private", "--corpus", "s1")
	frozen := resultOf(t, out)
	if !strings.Contains(out, "corpus: s1, 1 files") || !strings.Contains(out, "against live: 1 files added, 0 removed, 1 changed") {
		t.Fatalf("snapshot run: want the corpus and a drift row:\n%s", out)
	}
	if frozen.Corpus == nil || frozen.Corpus.Name != "s1" || frozen.Corpus.TakenAt == nil {
		t.Fatalf("result corpus %+v", frozen.Corpus)
	}
	if before.Corpus == nil || before.Corpus.Name != "live" || before.Corpus.Digest != frozen.Corpus.Digest {
		t.Fatalf("the snapshot's digest is not the live one of when it was taken: %+v vs %+v", before.Corpus, frozen.Corpus)
	}
	if got, want := frozen.Rankers[0].Summary.RecallAt5.Value, before.Rankers[0].Summary.RecallAt5.Value; got != want || want != 1 {
		t.Fatalf("R@5 on the snapshot %.2f, before the drift %.2f, want both 1", got, want)
	}

	out = evalOK(t, home, "--set", "private")
	live := resultOf(t, out)
	if live.Corpus.Digest == frozen.Corpus.Digest || live.Corpus.Files != 2 {
		t.Fatalf("live corpus after the drift: %+v", live.Corpus)
	}
	if live.Rankers[0].Summary.RecallAt5.Value >= 1 {
		t.Fatalf("the drift was meant to cost the live run a query: R@5 %.2f\n%s", live.Rankers[0].Summary.RecallAt5.Value, out)
	}
	if !strings.Contains(out, "drift: snapshot s1") || !strings.Contains(out, "1 files added, 0 removed, 1 changed, text +") {
		t.Fatalf("live run: no drift row:\n%s", out)
	}

	var sb strings.Builder
	err := evalCmd(home, []string{"--compare", live.Rankers[0].Name, frozen.Rankers[0].Name}, &sb)
	if err == nil || !strings.Contains(err.Error(), "different corpora") {
		t.Fatalf("compare of two corpora: err %v\n%s", err, sb.String())
	}
	// The same files under two names are one corpus.
	if err := evalCmd(home, []string{"--compare", before.Rankers[0].Name, frozen.Rankers[0].Name}, &sb); err != nil {
		t.Fatalf("compare of live-then and its snapshot: %v", err)
	}
}

func TestEvalSnapshotIsNeverOverwrittenAndATamperedOneIsRefused(t *testing.T) {
	home := t.TempDir()
	writePrivate(t, home, "")
	evalOK(t, home, "--set", "private", "--snapshot", "s1")
	var out strings.Builder
	if err := evalCmd(home, []string{"--set", "private", "--snapshot", "s1"}, &out); err == nil || !strings.Contains(err.Error(), "snapshot exists") {
		t.Fatalf("second take: %v", err)
	}
	for _, bad := range []string{"live", "../x", ".hidden"} {
		if err := evalCmd(home, []string{"--set", "private", "--snapshot", bad}, &out); err == nil {
			t.Errorf("snapshot name %q accepted", bad)
		}
	}
	if err := evalCmd(home, []string{"--set", "private", "--corpus", "nope"}, &out); err == nil {
		t.Error("a missing snapshot was scored")
	}
	stored := filepath.Join(home, "eval", "corpus", "s1", "files", "p", "docs", "lessons.md")
	b, err := os.ReadFile(stored)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, append(b, "\nedited\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := evalCmd(home, []string{"--set", "private", "--corpus", "s1"}, &out); err == nil || !strings.Contains(err.Error(), "changed on disk") {
		t.Fatalf("a tampered snapshot: %v", err)
	}
}

// Split so the repo's own canary scan never sees a whole key.
var plantedKey = "sk-ant-" + "api03-" + strings.Repeat("Q7x", 8)

// The copy lives in ULTRON_HOME: what the edge would not send to the brain
// is not stored there either.
func TestEvalSnapshotRunsTheScanner(t *testing.T) {
	home := t.TempDir()
	root := writePrivate(t, home, "")
	leak := "# Notes\n\n## Clean\n\nNothing here.\n\n## Key\n\nthe key is " + plantedKey + "\n"
	if err := os.WriteFile(filepath.Join(root, "docs", "leak.md"), []byte(leak), 0o600); err != nil {
		t.Fatal(err)
	}
	whole := "# Token " + plantedKey + "\n\nA flagged heading quarantines the file.\n"
	if err := os.WriteFile(filepath.Join(root, "docs", "whole.md"), []byte(whole), 0o600); err != nil {
		t.Fatal(err)
	}
	out := evalOK(t, home, "--set", "private", "--snapshot", "s1")
	if !strings.Contains(out, "2 files") || !strings.Contains(out, "left out 1 files and the text of 1 sections") {
		t.Fatalf("snapshot line:\n%s", out)
	}
	dir := filepath.Join(home, "eval", "corpus", "s1")
	if _, err := os.Stat(filepath.Join(dir, "files", "p", "docs", "whole.md")); err == nil {
		t.Error("a quarantined file was copied")
	}
	b, err := os.ReadFile(filepath.Join(dir, "files", "p", "docs", "leak.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "## Key\n\n"+scanner.Quarantined) || !strings.Contains(string(b), "Nothing here.") {
		t.Errorf("stored copy:\n%s", b)
	}
	var found []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), plantedKey) {
				found = append(found, p)
			}
		}
		return nil
	})
	if len(found) > 0 {
		t.Errorf("the key is in the snapshot: %v", found)
	}
	// The scanned live corpus and its copy are one corpus.
	if out := evalOK(t, home, "--set", "private", "--corpus", "s1"); !strings.Contains(out, "against live: identical") {
		t.Errorf("a fresh snapshot drifts from its own source:\n%s", out)
	}
}

// The grep leg reads the corpus itself. Raw, it found the answer in a file
// no index holds, under the digest of the corpus without that file.
func TestEvalLiveScoresOnlyWhatTheScannerLetsThrough(t *testing.T) {
	home := t.TempDir()
	root := writePrivate(t, home, "")
	// Six sections that outrank both answers, in a file the scanner refuses.
	crowd := "# Token " + plantedKey + "\n"
	for _, h := range []string{"a", "b", "c", "d", "e", "f"} {
		crowd += "\n## Unmatched glob " + h + "\n\nunmatched glob in zsh, which GOTOOLCHAIN value, qual valor de GOTOOLCHAIN\n"
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "crowd.md"), []byte(crowd), 0o600); err != nil {
		t.Fatal(err)
	}
	evalOK(t, home, "--set", "private", "--snapshot", "s1")
	out := evalOK(t, home, "--set", "private")
	live := resultOf(t, out)
	frozen := resultOf(t, evalOK(t, home, "--set", "private", "--corpus", "s1"))
	if live.Corpus.Digest != frozen.Corpus.Digest {
		t.Fatalf("digests differ: %+v, %+v", live.Corpus, frozen.Corpus)
	}
	a, b := live.Rankers[0].Summary, frozen.Rankers[0].Summary
	if a.RecallAt5.Value != b.RecallAt5.Value || a.RecallAt5.Value != 1 {
		t.Errorf("one digest, two scores: live R@5 %.2f, snapshot %.2f", a.RecallAt5.Value, b.RecallAt5.Value)
	}
	if !strings.Contains(out, "; the scanner left out 1 files and the text of 0 sections\n") || live.Corpus.QuarantinedFiles != 1 {
		t.Errorf("the run does not say what it left out: %+v\n%s", live.Corpus, out)
	}
}

// A label only the quarantined file could answer is refused before the
// snapshot's name is taken, not by every run on it.
func TestEvalSnapshotRefusesALabelTheScannerLeavesOut(t *testing.T) {
	home := t.TempDir()
	root := writePrivate(t, home, "")
	p := filepath.Join(root, "docs", "lessons.md")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(b, "\n## Token "+plantedKey+"\n\nText.\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs", "clean.md"), []byte("# Clean\n\nText.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	err = evalCmd(home, []string{"--set", "private", "--snapshot", "s1"}, &out)
	if err == nil || !strings.Contains(err.Error(), "scanner left 1 files out") {
		t.Fatalf("err %v\n%s", err, out.String())
	}
	if _, err := os.Lstat(filepath.Join(home, "eval", "corpus", "s1")); !os.IsNotExist(err) {
		t.Fatalf("the name is taken: %v", err)
	}
}

// What a run prints of a private set may leave the machine: a refused
// snapshot is named, never the home or a file of the set.
func TestEvalSnapshotErrorsNameNoPath(t *testing.T) {
	home := t.TempDir()
	writePrivate(t, home, "")
	evalOK(t, home, "--set", "private", "--snapshot", "s1")
	dir := filepath.Join(home, "eval", "corpus", "s1")
	files, stored := filepath.Join(dir, "files"), filepath.Join(dir, "files", "p", "docs", "lessons.md")
	refused := func(what, corpus, want string) {
		t.Helper()
		var out strings.Builder
		err := evalCmd(home, []string{"--set", "private", "--corpus", corpus}, &out)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err %v, want %q", what, err, want)
			return
		}
		for _, private := range []string{home, "lessons", "docs"} {
			if strings.Contains(err.Error(), private) {
				t.Errorf("%s: the error holds %q: %v", what, private, err)
			}
		}
	}
	refused("no such snapshot", "nope", "snapshot nope: manifest: open: no such file")
	b, err := os.ReadFile(stored)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stored, append(b, "\nedited\n"...), 0o600); err != nil {
		t.Fatal(err)
	}
	refused("an edited file", "s1", "file 1 of 1 in its manifest changed on disk")
	if err := os.Remove(stored); err != nil {
		t.Fatal(err)
	}
	refused("a missing file", "s1", "snapshot s1: file 1 of 1: ")
	if err := os.RemoveAll(files); err != nil {
		t.Fatal(err)
	}
	refused("a missing folder", "s1", "snapshot s1: open: no such file")

	corpus := filepath.Join(home, "eval", "corpus")
	if err := os.Chmod(corpus, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(corpus, 0o700)
	var out strings.Builder
	if err := evalCmd(home, []string{"--set", "private", "--snapshot", "s2"}, &out); err == nil || strings.Contains(err.Error(), home) || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("a folder that cannot be written: %v", err)
	}
}

// The copy is a private corpus: its folders are 0700 and its files 0600.
func TestEvalSnapshotIsOwnerOnly(t *testing.T) {
	home := t.TempDir()
	writePrivate(t, home, "")
	evalOK(t, home, "--set", "private", "--snapshot", "s1")
	files := 0
	err := filepath.WalkDir(filepath.Join(home, "eval", "corpus"), func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		want := os.FileMode(0o600)
		if d.IsDir() {
			want = 0o700
		} else {
			files++
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s: mode %o, want %o", filepath.Base(p), fi.Mode().Perm(), want)
		}
		return nil
	})
	if err != nil || files != 2 {
		t.Fatalf("%d files walked, want the manifest and one document; err %v", files, err)
	}
}

// A manifest is a file on disk: an entry that climbs out of the snapshot
// is refused even when the file it names hashes as it says.
func TestEvalSnapshotManifestCannotClimbOut(t *testing.T) {
	home := t.TempDir()
	writePrivate(t, home, "")
	evalOK(t, home, "--set", "private", "--snapshot", "s1")
	dir := filepath.Join(home, "eval", "corpus", "s1")
	inside := filepath.Join(dir, "files", "p", "docs", "lessons.md")
	b, err := os.ReadFile(inside)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "lessons.md"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := snapshot.ReadManifest(filepath.Dir(dir), "s1")
	if err != nil {
		t.Fatal(err)
	}
	m.Files[0].Path = "../lessons.md"
	m.Digest = snapshot.Digest(m.Files)
	mb, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := evalCmd(home, []string{"--set", "private", "--corpus", "s1"}, &out); err == nil || !strings.Contains(err.Error(), "path escapes from parent") {
		t.Fatalf("err %v\n%s", err, out.String())
	}
}
