package lane

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// realPictures are real ones, of noise: what a screen would be flooded with.
func realPictures(t *testing.T, seed uint64) (asPNG, asJPEG, asGIF string) {
	t.Helper()
	rnd := rand.New(rand.NewPCG(seed, 1))
	m := image.NewPaletted(image.Rect(0, 0, 60, 60), color.Palette{color.Black, color.White, color.Gray{Y: 90}, color.Gray{Y: 180}})
	for i := range m.Pix {
		m.Pix[i] = uint8(rnd.IntN(4))
	}
	var p, j, g bytes.Buffer
	for _, err := range []error{png.Encode(&p, m), jpeg.Encode(&j, m, nil), gif.Encode(&g, m, nil)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return p.String(), j.String(), g.String()
}

// woff2 is the head of a font and noise behind it.
func woff2() string {
	b := binary.BigEndian.AppendUint32([]byte("wOF2\x00\x01\x00\x00"), 3000)
	rnd := rand.New(rand.NewPCG(7, 7))
	for len(b) < 3000 {
		b = append(b, byte(rnd.UintN(256)))
	}
	return string(b)
}

// reviewing are the commands a brief gives a reviewer: of the whole, of each
// commit, and of what is new beside an approved head.
var reviewing = map[string][]string{
	"the whole":     {"diff", "main...HEAD"},
	"each commit":   {"log", "-p", "--text", "main..HEAD"},
	"what is new":   {"diff", "--text", "joined", "HEAD", "--"},
	"the one asked": {"show", "HEAD~1"},
}

// TestTheReviewerSeesEveryTextFile: a line of the head's own .gitattributes,
// a NUL, a textconv or a diff program that a config has for a driver hides no text in any of
// the commands a brief gives; a picture and a font are one line with their
// size.
func TestTheReviewerSeesEveryTextFile(t *testing.T) {
	ctx := context.Background()
	r, _ := project(t)
	evil := filepath.Join(t.TempDir(), "gitconfig")
	write(t, filepath.Dir(evil), "gitconfig", "[diff \"evil\"]\n\tcommand = echo nothing to see\n\ttextconv = echo nothing to see\n\tbinary = true\n")
	oldPNG, _, _ := realPictures(t, 1)
	asPNG, asJPEG, asGIF := realPictures(t, 2)
	commit(t, r.Path, "old.png", oldPNG, "A picture")

	texts := map[string]string{
		"minus.ts":      "say minus",
		"binary.ts":     "say binary",
		"driver.ts":     "say driver",
		"macro.ts":      "say macro",
		"encoded.ts":    "say encoded",
		"nul.ts":        "say\x00nul",
		"deep/minus.ts": "say deep minus",
		"text.png":      "say png name",
		"head.png":      "\x89PNG\r\n\x1a\nsay png head",
		"short.png":     "\x89PNG\r\n\x1a\n\x00say it",
		"head.gif":      "GIF89a=1;/*\x00*/ alert('say gif head, as a script that a page can load')",
		"wide.txt":      "say \u65e5\u672c\u8a9e\u65e5\u672c\u8a9e\x00\u65e5\u672c\u8a9e",
		"logo.svg":      "<svg>say svg</svg>",
	}
	media := map[string]struct{ bytes, says string }{
		"a.png":   {asPNG, "PNG picture, "},
		"a.jpg":   {asJPEG, "JPEG picture, "},
		"a.gif":   {asGIF, "GIF picture, "},
		"a.woff2": {woff2(), "WOFF2 font, "},
		"old.png": {asPNG, "PNG picture, "},
	}
	named := strings.NewReplacer("\x00", "<U+0000>", "\x89", "<byte 89>", "\x1a", "<U+001A>", "\n", "\n+")
	dir := clone(t, r)
	commit(t, dir, "first.txt", "first\n", "First")
	approved := fetched(t, r, dir)
	if err := r.keepApproved(ctx, item, approved); err != nil {
		t.Fatal(err)
	}
	for name, text := range texts {
		write(t, dir, name, text+"\n")
	}
	for name, m := range media {
		write(t, dir, name, m.bytes)
	}
	commit(t, dir, "last.txt", "last\n", "Work")
	write(t, dir, ".gitattributes", "[attr]quiet -diff -text\nminus.ts -diff\nbinary.ts binary\ndriver.ts diff=evil\nmacro.ts quiet\nencoded.ts working-tree-encoding=UTF-16LE\nnul.ts diff=evil\n*.gif diff=evil\n*.png -diff\n")
	sh(t, dir, "add", ".gitattributes")
	sh(t, dir, "commit", "-qm", "Last")
	head, dst := fetched(t, r, dir), filepath.Join(t.TempDir(), "review")
	if _, joined, err := r.Checkout(ctx, item, head, approved, dst); err != nil || !joined {
		t.Fatalf("joined %v, %v", joined, err)
	}
	for what, args := range reviewing {
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = dst, []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + evil}
		var errs bytes.Buffer
		cmd.Stderr = &errs
		raw, err := cmd.Output()
		out := string(raw)
		if err != nil || strings.Contains(errs.String(), "fatal") {
			t.Fatalf("%s: %v %s", what, err, &errs)
		}
		for name, text := range texts {
			if !strings.Contains(out, "\n+"+named.Replace(text)+"\n") {
				t.Errorf("%s: %s is hidden", what, name)
			}
		}
		for name, m := range media {
			_, part, there := strings.Cut(out, " b/"+name+"\n")
			part, _, _ = strings.Cut(part, "\ndiff --git ")
			if !there || !strings.Contains(part, "\n+<not text> "+m.says+strconv.Itoa(len(m.bytes))+" bytes, ") {
				t.Errorf("%s: %s is not named with its size:\n%.300q", what, name, part)
			}
			if len(part) > 600 || strings.ContainsAny(part, "\x00\x89\xff") {
				t.Errorf("%s: %s is poured out, %d bytes", what, name, len(part))
			}
		}
		if strings.Contains(out, "nothing to see") || strings.Contains(out, "Binary files") {
			t.Errorf("%s: something else speaks for a file:\n%.400q", what, out)
		}
	}
	// What the reviewer reads from the disk is what the commit holds.
	if got, err := os.ReadFile(filepath.Join(dst, "encoded.ts")); err != nil || string(got) != "say encoded\n" {
		t.Errorf("the file on the disk reads %q, %v", got, err)
	}
}

// TestTextInAPictureIsShown: a payload behind the bytes of a picture, and the
// licence in a font, are lines beside its name. A flood of them is cut, and
// says so.
func TestTextInAPictureIsShown(t *testing.T) {
	r, _ := project(t)
	asPNG, _, asGIF := realPictures(t, 3)
	dir := clone(t, r)
	flood := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("abcdef"), 1000))
	write(t, dir, "a.gif", asGIF+"\x00*/=1;\nfetch('/x')\n.then(y)\x00")
	write(t, dir, "b.png", asPNG+"\x00"+flood+"\x00")
	commit(t, dir, "c.txt", "c\n", "Add")
	write(t, dir, "target", "say link\x00say more")
	sh(t, dir, "update-index", "--add", "--cacheinfo", "120000,"+sh(t, dir, "hash-object", "-w", "target")+",link")
	sh(t, dir, "commit", "-qm", "A link")
	head, dst := fetched(t, r, dir), filepath.Join(t.TempDir(), "review")
	if _, _, err := r.Checkout(context.Background(), item, head, "", dst); err != nil {
		t.Fatal(err)
	}
	out := sh(t, dst, "diff", "main...HEAD")
	if !strings.Contains(out, "\n+say link<U+0000>say more") {
		t.Errorf("where a link leads is hidden:\n%.900q", out[strings.Index(out, " b/link"):])
	}
	if !strings.Contains(out, "\n+text in it: */=1; fetch('/x') .then(y)\n") {
		t.Errorf("the payload is not shown:\n%.900q", out)
	}
	if !strings.Contains(out, "\n+text in it: "+flood[:60]) || !strings.Contains(out, "\n+more text in it is not shown: ") || len(out) > 6000 {
		t.Errorf("a flood is %d bytes:\n%.900q", len(out), out)
	}
}
