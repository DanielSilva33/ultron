package install

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Nine versions, two old ones in use: the newest five and the two in use stay.
func TestPruneKeepsTheLastFiveAndTheOnesInUse(t *testing.T) {
	l := Layout{Root: t.TempDir()}
	ids := make([]string, 9)
	for i := range ids {
		ids[i] = strings.Repeat(string("abcdef012"[i]), 40)
		if err := errors.Join(os.MkdirAll(l.staging(), 0o755), l.seal(l.staging(), Manifest{ID: ids[i], Built: time.Unix(int64(i)*60, 0)})); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(l.point("current", ids[0]), l.point("previous", ids[2])); err != nil {
		t.Fatal(err)
	}
	gone, err := l.prune()
	if err != nil || !slices.Equal(gone, []string{ids[3], ids[1]}) {
		t.Fatalf("removed %v, want the 4th and the 2nd oldest: %v", gone, err)
	}
	vs, err := l.List()
	if err != nil || len(vs) != 7 {
		t.Fatalf("%d versions left: %v", len(vs), err)
	}
}

func TestInstallPrunes(t *testing.T) {
	r := newRepo(t)
	in := installer(r, t.TempDir())
	var shas []string
	for range 2 {
		shas = append(shas, r.commit(""))
	}
	for i := range 6 {
		id := strings.Repeat(string("abcdef"[i]), 40)
		if err := errors.Join(os.MkdirAll(in.staging(), 0o755), in.seal(in.staging(), Manifest{ID: id, Built: time.Now().Add(-time.Duration(i+1) * time.Hour)})); err != nil {
			t.Fatal(err)
		}
	}
	in.must(t)
	vs, err := in.List()
	if err != nil || len(vs) != 5 || !vs[0].Current || vs[0].ID != shas[1] {
		t.Fatalf("%d versions after the install: %+v %v", len(vs), vs, err)
	}
}

func TestBrainPrune(t *testing.T) {
	r, h, b, sha := newBrain(t)
	h.addImage("sha256:pre", "null", "dev")
	h.tags[brainRepo+":pre-x"] = "sha256:pre"
	for range 7 {
		b.must(t, sha)
		sha = r.commit("")
	}
	var tags []string
	for ref := range h.tags {
		if tag := strings.TrimPrefix(ref, brainRepo+":"); versionID.MatchString(tag) {
			tags = append(tags, tag)
		}
	}
	if len(tags) != 5 || h.tags[brainRepo+":pre-x"] == "" {
		t.Fatalf("tags left: %v", h.tags)
	}
	if fs, _ := filepath.Glob(filepath.Join(b.Root, "brain", "*")); len(fs) != 5 {
		t.Fatalf("compose files left: %v", fs)
	}
	// An old image that runs again, by hand, outlives five newer ones.
	ref := brainRepo + ":" + slices.MinFunc(tags, func(x, y string) int {
		return slices.Index(h.order, h.tags[brainRepo+":"+x]) - slices.Index(h.order, h.tags[brainRepo+":"+y])
	})
	old := h.tags[ref]
	h.running = old
	b.must(t, sha)
	if h.tags[ref] != old || h.tags[brainPrevious] != old {
		t.Fatalf("the replaced image lost its tag: %v", h.tags)
	}
}

func TestPruneHandMade(t *testing.T) {
	_, h, b, sha := newBrain(t)
	b.Bin = filepath.Join(t.TempDir(), "ultron")
	hand, other := b.Bin+".pre-x", b.Bin+".prefs"
	if err := errors.Join(os.WriteFile(hand, nil, 0o755), os.WriteFile(other, nil, 0o755), os.Symlink(other, b.Bin+".pre-link")); err != nil {
		t.Fatal(err)
	}
	h.addImage("sha256:pre", "null", "dev")
	h.tags[brainRepo+":pre-x"], h.tags[brainRepo+":pre-live"], h.tags[brainRepo+":other"] = "sha256:pre", handID, "sha256:pre"
	// Nothing to go back to yet: both stay.
	if gone, err := b.PruneHandCopies(); err == nil || len(gone) > 0 {
		t.Fatalf("removed %v: %v", gone, err)
	}
	if gone, err := b.PruneHandImages(t.Context()); err == nil || len(gone) > 0 {
		t.Fatalf("removed %v: %v", gone, err)
	}
	// A red first install leaves :previous on the image that runs.
	h.broken[sha] = true
	if _, err := b.Run(t.Context()); err == nil || h.tags[brainPrevious] != handID || h.running != handID {
		t.Fatalf("the red install left %s, previous %s: %v", h.running, h.tags[brainPrevious], err)
	}
	if gone, err := b.PruneHandImages(t.Context()); err == nil || len(gone) > 0 {
		t.Fatalf("removed %v after a red install: %v", gone, err)
	}
	h.broken[sha] = false
	b.must(t, sha)
	prev, cur := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, id := range []string{prev, cur} {
		if err := errors.Join(os.MkdirAll(b.staging(), 0o755), b.seal(b.staging(), Manifest{ID: id}), b.point("current", id)); err != nil {
			t.Fatal(err)
		}
	}
	kept := func(when string) {
		t.Helper()
		if gone, err := b.PruneHandCopies(); err == nil || len(gone) > 0 {
			t.Fatalf("%s, removed %v: %v", when, gone, err)
		}
	}
	if err := b.point("previous", cur); err != nil { // as a cut rollback leaves it
		t.Fatal(err)
	}
	kept("previous is current")
	if err := errors.Join(b.point("previous", prev), b.setRed(prev, "too slow")); err != nil {
		t.Fatal(err)
	}
	kept("previous is red")
	if err := b.setRed(prev, ""); err != nil {
		t.Fatal(err)
	}
	if gone, err := b.PruneHandCopies(); err != nil || !slices.Equal(gone, []string{hand}) {
		t.Fatalf("removed %v: %v", gone, err)
	}
	gone, err := b.PruneHandImages(t.Context())
	if err != nil || !slices.Equal(gone, []string{brainRepo + ":pre-x"}) {
		t.Fatalf("removed %v (pre-live is the previous image): %v", gone, err)
	}
}

// HOME=/other and a copied home have the first one's image names.
func TestPruneLeavesAnotherHomesImages(t *testing.T) {
	_, h, b, _ := newBrain(t)
	h.addImage("sha256:pre", "null", "dev")
	h.tags[brainRepo+":pre-x"], h.tags[brainPrevious] = "sha256:pre", "sha256:pre"
	h.addImage("sha256:old", "null", "dev")
	h.tags[brainRepo+":pre-y"] = "sha256:old"
	mine := h.memory
	h.memory = t.TempDir()
	if gone, err := b.PruneHandImages(t.Context()); err == nil || !strings.Contains(err.Error(), "nothing was touched") || len(gone) != 0 || h.tags[brainRepo+":pre-y"] == "" {
		t.Fatalf("removed %v: %v", gone, err)
	}
	h.memory = mine
	if gone, err := b.PruneHandImages(t.Context()); err != nil || !slices.Equal(gone, []string{brainRepo + ":pre-y"}) {
		t.Fatalf("its own: removed %v: %v", gone, err)
	}
}
