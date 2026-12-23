package card

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ULT-A1 H1: the gate's checkout holds the commit's own bytes. A filter
// driver the user's git config defines does not run, though the commit's
// .gitattributes asks for it, and the folder's earlier content is gone.
func TestCheckoutIsTheCommitAlone(t *testing.T) {
	ctx := context.Background()
	hermetic(t)
	home := realTemp(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, ".gitconfig"))
	src := realTemp(t)
	run(t, src, "init", "-q", "-b", "main")
	write(t, src, ".gitattributes", "probe.txt filter=hide\n")
	run(t, src, "add", ".gitattributes")
	sha := commit(t, src, "probe.txt", "bad")
	write(t, home, ".gitconfig", "[filter \"hide\"]\n\tsmudge = \"cat >/dev/null; echo good\"\n\tclean = \"cat >/dev/null; echo bad\"\n")
	// The anchor: an ordinary checkout runs the driver.
	if err := os.Remove(filepath.Join(src, "probe.txt")); err != nil {
		t.Fatal(err)
	}
	run(t, src, "checkout", "-q", "--", "probe.txt")
	if b, _ := os.ReadFile(filepath.Join(src, "probe.txt")); string(b) != "good\n" {
		t.Fatalf("an ordinary checkout gave %q: the smudge driver is not in effect", b)
	}

	dst := filepath.Join(realTemp(t), "work", "demo-app", "check")
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, dst, "left-over.txt", "from an earlier gate\n")
	if err := Checkout(ctx, src, sha, dst); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "probe.txt")); string(b) != "bad\n" {
		t.Errorf("probe.txt is %q, want the committed bytes \"bad\\n\"", b)
	}
	if _, err := os.Stat(filepath.Join(dst, "left-over.txt")); !os.IsNotExist(err) {
		t.Errorf("a file of an earlier checkout survived (%v)", err)
	}
	if why, err := CheckoutIntact(ctx, src, dst, sha); err != nil || why != "" {
		t.Errorf("CheckoutIntact = %q, %v; want an intact checkout", why, err)
	}
	if got := run(t, dst, "rev-list", "--count", "HEAD"); got != "1" {
		t.Errorf("the checkout holds %s commit(s), want the head alone", got)
	}

	other := commit(t, src, "later.txt", "later")
	if why, err := CheckoutIntact(ctx, src, dst, other); err != nil || why != CheckoutHeadMoved {
		t.Errorf("CheckoutIntact against another commit = %q, %v; want %q", why, err, CheckoutHeadMoved)
	}
	for _, bad := range []string{"HEAD", sha[:12], "--upload-pack=/usr/bin/true"} {
		if err := Checkout(ctx, src, bad, dst); err == nil {
			t.Errorf("Checkout took %q as a commit id", bad)
		}
	}
}

// ULT-A1 H1: the check can write the checkout's own git dir. Neither a
// replace ref nor a commit-graph left there changes what sha means.
func TestCheckoutIntactReadsTheCommitItself(t *testing.T) {
	ctx := context.Background()
	replace := func(t *testing.T, dst, sha, edit string) {
		run(t, dst, "replace", sha, edit)
	}
	graph := func(t *testing.T, dst, sha, edit string) {
		real := run(t, dst, "cat-file", "commit", sha) + "\n"
		// The edit's commit without its parent, under sha's name while the
		// graph is written. Git reads no graph in a shallow repository.
		forged := strings.Replace(run(t, dst, "cat-file", "commit", edit)+"\n", "parent "+sha+"\n", "", 1)
		if err := os.Remove(filepath.Join(dst, ".git", "shallow")); err != nil {
			t.Fatal(err)
		}
		run(t, dst, "update-ref", "refs/heads/kept", sha)
		looseObject(t, dst, "commit", sha, forged)
		run(t, dst, "commit-graph", "write", "--reachable")
		looseObject(t, dst, "commit", sha, real)
	}
	for _, c := range []struct {
		name   string
		forge  func(t *testing.T, dst, sha, edit string)
		edited bool
		want   string
	}{
		{"a replace ref over an edit", replace, true, CheckoutChanged},
		{"a commit-graph over an edit", graph, true, CheckoutChanged},
		{"a commit-graph and no edit", graph, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			hermetic(t)
			src := realTemp(t)
			run(t, src, "init", "-q", "-b", "main")
			sha := commit(t, src, "probe.txt", "bad")
			dst := filepath.Join(realTemp(t), "check")
			if err := Checkout(ctx, src, sha, dst); err != nil {
				t.Fatal(err)
			}
			edit := commit(t, dst, "probe.txt", "good")
			run(t, dst, "update-ref", "--no-deref", "HEAD", sha)
			c.forge(t, dst, sha, edit)
			// The anchor: git without the pins takes sha for the edit.
			if got, want := run(t, dst, "log", "-1", "--format=%T", sha), run(t, dst, "log", "-1", "--format=%T", edit); got != want {
				t.Fatalf("an ordinary git reads the tree %.8s for the commit, want the edit's %.8s: nothing is forged", got, want)
			}
			if !c.edited {
				write(t, dst, "probe.txt", "bad\n")
			}
			if why, err := CheckoutIntact(ctx, src, dst, sha); err != nil || why != c.want {
				t.Errorf("CheckoutIntact = %q, %v; want %q", why, err, c.want)
			}
		})
	}
}

// ULT-A1 H1: an object file of the writer's store whose bytes do not match
// its name never becomes the commit's content: there is no checkout.
func TestCheckoutRefusesAForgedObject(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []string{"blob", "tree", "commit"} {
		t.Run(kind, func(t *testing.T) {
			hermetic(t)
			src := realTemp(t)
			run(t, src, "init", "-q", "-b", "main")
			good := commit(t, src, "probe.txt", "good")
			sha := commit(t, src, "probe.txt", "bad")
			spec := map[string]string{"blob": ":probe.txt", "tree": "^{tree}", "commit": ""}[kind]
			name := run(t, src, "rev-parse", sha+spec)
			raw := func(rev string) string {
				t.Helper()
				out, err := gitRaw(ctx, src, nil, "cat-file", kind, rev)
				if err != nil {
					t.Fatal(err)
				}
				return string(out)
			}
			looseObject(t, src, kind, name, raw(good+spec))
			if raw(name) != raw(good+spec) {
				t.Fatal("the source does not serve the forged bytes")
			}
			dst := filepath.Join(realTemp(t), "check")
			err := Checkout(ctx, src, sha, dst)
			b, _ := os.ReadFile(filepath.Join(dst, "probe.txt"))
			if err == nil || string(b) == "good\n" {
				t.Errorf("Checkout = %v with probe.txt %q; want an error and no forged content", err, b)
			}
		})
	}
}

// What a check writes into the checkout's own git dir is not read when the
// checkout is verified: a filter driver defined there during the run, with
// the attribute that names it, would make git see an edited file as the
// committed one.
func TestCheckoutIntactIgnoresTheCheckoutsGitDir(t *testing.T) {
	ctx := context.Background()
	hermetic(t)
	src := realTemp(t)
	run(t, src, "init", "-q", "-b", "main")
	sha := commit(t, src, "probe.txt", "committed")
	dst := filepath.Join(realTemp(t), "work", "demo-app", "check")
	if err := Checkout(ctx, src, sha, dst); err != nil {
		t.Fatal(err)
	}
	// The run: an edit, and a clean filter that answers with the old bytes.
	write(t, dst, "probe.txt", "tampered!\n") // the committed length: git trusts a size change without the filter
	cfg, err := os.OpenFile(filepath.Join(dst, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.WriteString("[filter \"hide\"]\n\tclean = \"cat >/dev/null; echo committed\"\n"); err != nil {
		t.Fatal(err)
	}
	cfg.Close()
	if err := os.MkdirAll(filepath.Join(dst, ".git", "info"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dst, ".git", "info"), "attributes", "probe.txt filter=hide\n")
	// The anchor: git in that checkout, reading its config, sees no change.
	if st := run(t, dst, "status", "--porcelain", "--untracked-files=no"); st != "" {
		t.Fatalf("git status in the checkout prints %q: the filter driver is not in effect", st)
	}
	if why, err := CheckoutIntact(ctx, src, dst, sha); err != nil || why != CheckoutChanged {
		t.Errorf("CheckoutIntact = %q, %v; want %q", why, err, CheckoutChanged)
	}
}

// TestCheckoutKeepsTheBytes: a commit can ask git to write a file in another
// encoding. git's own status then calls it unchanged, and who approved the
// blob approved other bytes: in BIG5 one letter ends in a backslash, which
// hides the quote after it from npm.
func TestCheckoutKeepsTheBytes(t *testing.T) {
	ctx := context.Background()
	hermetic(t)
	const lock = "{\"a\":\"\u8a31\",\"b\":\"\u00a5\"}\n"
	for name, attributes := range map[string]string{
		"by name":    "package-lock.json working-tree-encoding=BIG5\n",
		"by a macro": "[attr]other working-tree-encoding=BIG5\n*.json other\n",
	} {
		src := realTemp(t)
		run(t, src, "init", "-q", "-b", "main")
		write(t, src, "package-lock.json", lock)
		run(t, src, "add", "-A")
		write(t, src, ".gitattributes", attributes)
		run(t, src, "add", ".gitattributes")
		sha := commit(t, src, "a.txt", "a")
		if err := os.Remove(filepath.Join(src, "package-lock.json")); err != nil {
			t.Fatal(err)
		}
		run(t, src, "checkout", "-q", "--", "package-lock.json")
		if b, _ := os.ReadFile(filepath.Join(src, "package-lock.json")); string(b) == lock {
			t.Fatalf("%s: anchor: an ordinary checkout keeps the bytes", name)
		}

		dst := filepath.Join(realTemp(t), "check")
		if err := Checkout(ctx, src, sha, dst); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(filepath.Join(dst, "package-lock.json")); string(b) != lock {
			t.Errorf("%s: the checkout has %q, the commit %q", name, b, lock)
		}
		if err := os.WriteFile(filepath.Join(dst, "package-lock.json"), []byte("{\"a\":\"\xb3\\\",\"b\":\"\xa2\x44\"}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if why, err := CheckoutIntact(ctx, src, dst, sha); err != nil || why != CheckoutChanged {
			t.Errorf("%s: the encoded file in its place: %q %v, want %q", name, why, err, CheckoutChanged)
		}
	}
}
