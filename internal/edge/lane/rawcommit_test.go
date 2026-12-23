package lane

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// forged writes a commit on top of dir's HEAD the way only a program can:
// headers go behind the committer, text is the message.
func forged(t *testing.T, dir, headers, text string) string {
	t.Helper()
	who := "Alice <alice@example.com> 1700000000 +0000\n"
	raw := "tree " + sh(t, dir, "rev-parse", "HEAD^{tree}") + "\nparent " + sh(t, dir, "rev-parse", "HEAD") + "\nauthor " + who + "committer " + who + headers + "\n" + text
	cmd := exec.Command("git", "hash-object", "-t", "commit", "-w", "--literally", "--stdin")
	cmd.Dir, cmd.Stdin = dir, strings.NewReader(raw)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.TrimSpace(string(out))
	sh(t, dir, "reset", "-q", "--hard", sha)
	return sha
}

// signed makes dir's git sign with a key of its own, as he may.
func signed(t *testing.T, dir string) {
	t.Helper()
	key := filepath.Join(t.TempDir(), "key")
	if out, err := exec.Command("/usr/bin/ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for k, v := range map[string]string{"gpg.format": "ssh", "user.signingkey": key, "commit.gpgsign": "true"} {
		sh(t, dir, "config", k, v)
	}
}

const pgpSignature = "gpgsig -----BEGIN PGP SIGNATURE-----\n \n iQIzBAABCAAdFiEE5q0T9f7hQm3Zk2VbX8nR4cL1wYcFAmV0b2sACgkQX8nR4cL1\n" +
	" wYd3Kg/9Hk2f7Qw1Zt5vN8mB4xR6yL0pS3uE9jC7aD2gT5hV8kM1nX4bW6qF0rZs\n =a1B2\n -----END PGP SIGNATURE-----\n"

// TestCommitsAreReadAsStored: what log and show leave out of a commit keeps
// it from main and from the address, and is not repeated.
func TestCommitsAreReadAsStored(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	key, login := scanner.Canaries()[0], "sk-ant-"+"oat01-"+strings.Repeat("Qw7_x-Zt", 11)+"AA" // no real one
	for name, c := range map[string]struct{ headers, text, want string }{
		"an unknown header":        {"x-note " + login + "\n", "Add\n", "holds a header git does not show (commit-header)"},
		"a second author":          {"author " + login + "\n", "Add\n", "holds a header git does not show (commit-header)"},
		"an encoding":              {"encoding latin1\n", "Add\n", "holds a header git does not show (commit-header)"},
		"one behind the signature": {pgpSignature + "x-note a\n", "Add\n", "holds a header git does not show (commit-header)"},
		"text after a NUL":         {"", "Add\n\x00" + login + "\n", "holds a NUL: git shows nothing of what follows it (commit-nul)"},
		"the login as a signature": {"gpgsig " + login + "\n", "Add\n", "its signature holds the lane's login"},
		"it in two lines of one":   {"gpgsig " + login[:40] + "\n " + login[40:] + "\n", "Add\n", "its signature holds"},
		"a secret in a signature":  {"gpgsig -----BEGIN PGP SIGNATURE-----\n Comment: " + key.Value + "\n -----END PGP SIGNATURE-----\n", "Add\n", "its signature holds what reads like a secret ("},
		"a guess in a signature":   {"gpgsig -----BEGIN PGP SIGNATURE-----\n Comment: " + strings.Repeat("9f3a7c1e", 8) + "\n -----END PGP SIGNATURE-----\n", "Add\n", "its signature holds what reads like a secret (hex)"},
		"a key as a signature":     {"gpgsig -----BEGIN OPENSSH PRIVATE KEY-----\n", "Add\n", "its signature holds what reads like a secret (pem)"},
	} {
		t.Run(name, func(t *testing.T) {
			clean := func(err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "oat01") || strings.Contains(err.Error(), key.Needle) {
					t.Errorf("got %v, want %q", err, c.want)
				}
			}
			p, bare, _ := publisher(t)
			p.Repo.Login = func() (string, error) { return login, nil }
			dst := clone(t, p.Repo)
			forged(t, dst, c.headers, c.text)
			commit(t, dst, "b.txt", "b\n", "Add b") // not the newest one
			// A session's: the lane writes it again without any of this, and
			// only a NUL, which no message of its own may hold, goes back.
			_, err := p.Repo.Fetch(ctx, item, bundle(t, dst))
			if nul := strings.Contains(c.text, "\x00"); nul != errors.As(err, new(*RefusedError)) || nul != (err != nil) || nul && !strings.Contains(err.Error(), "not plain text") {
				t.Errorf("a session's: %v", err)
			}

			// One that is in main all the same.
			forged(t, p.Repo.Path, c.headers, c.text)
			owe(t, p, sh(t, p.Repo.Path, "rev-parse", "HEAD"))
			was := at(t, bare)
			_, err = p.Send(ctx)
			clean(err)
			if at(t, bare) != was {
				t.Error("it was sent")
			}
		})
	}
}

// TestASignedCommitPasses: both kinds of signature, to main and the address.
func TestASignedCommitPasses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p, bare, _ := publisher(t)
	p.Repo.Login = func() (string, error) { return "sk-ant-" + "oat01-" + strings.Repeat("Qw7_x-Zt", 11), nil }
	dst := clone(t, p.Repo)
	forged(t, dst, pgpSignature, "Sign it\n")
	signed(t, dst)
	for range 20 { // each signature is another chance to look like a key
		sh(t, dst, "commit", "-q", "--allow-empty", "-m", "Sign it")
	}
	head := commit(t, dst, "b.txt", "b\n", "Add b")
	if raw := sh(t, dst, "cat-file", "commit", head); !strings.Contains(raw, "gpgsig -----BEGIN SSH SIGNATURE-----") {
		t.Fatalf("it is not signed: this proves nothing\n%s", raw)
	}
	head = fetched(t, p.Repo, dst)
	if raw := sh(t, p.Repo.Path, "log", "--format=raw", "main.."+head); strings.Contains(raw, "gpgsig") || strings.Count(raw, "\ncommitter ") != 22 {
		t.Fatalf("the lane's commits are signed, or not 22:\n%s", raw)
	}
	// his own signed commit on main is sent as it is
	signed(t, p.Repo.Path)
	sh(t, p.Repo.Path, "commit", "-q", "--allow-empty", "-m", "Sign it")
	m, err := p.Repo.Merge(ctx, item, head)
	if err == nil {
		err = p.Repo.Advance(ctx, m)
	}
	if err != nil {
		t.Fatal(err)
	}
	owe(t, p, m.SHA)
	if _, err := p.Send(ctx); err != nil || at(t, bare) != m.SHA {
		t.Errorf("signed commits: %v", err)
	}
}

// TestAnEmptyFolderIsSeen: git takes one from a program, its name can hold
// anything, and log, show and a checkout say nothing of it.
func TestAnEmptyFolderIsSeen(t *testing.T) {
	t.Parallel()
	ctx, login := context.Background(), "sk-ant-"+"oat01-"+strings.Repeat("Qw7_x-Zt", 11)+"AA" // no real one
	tree := func(dir, name, entries string) string {
		cmd := exec.Command("git", "mktree", "--missing")
		cmd.Dir, cmd.Stdin = dir, strings.NewReader(entries+"040000 tree "+emptyTree+"\t"+name+"\n")
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	plant := func(dir string, deep bool) string {
		top := sh(t, dir, "ls-tree", "HEAD") + "\n"
		id := tree(dir, login, top)
		if deep {
			cmd := exec.Command("git", "mktree")
			cmd.Dir, cmd.Stdin = dir, strings.NewReader(top+"040000 tree "+tree(dir, login, "")+"\tzz\n")
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			id = strings.TrimSpace(string(out))
		}
		sha := sh(t, dir, "commit-tree", id, "-p", "HEAD", "-m", "Add")
		sh(t, dir, "reset", "-q", "--hard", sha)
		return sha
	}
	for name, deep := range map[string]bool{"at the top": false, "in a folder": true} {
		r, tip := project(t)
		dst := clone(t, r)
		plant(dst, deep)
		commit(t, dst, "a.txt", "a\n", "Go on")
		if _, err := r.Fetch(ctx, item, bundle(t, dst)); err != nil { // a session's is not written again
			t.Errorf("%s: %v", name, err)
		}
		sh(t, r.Path, "reset", "-q", "--hard") // his own commits are judged before they are sent
		head := plant(r.Path, deep)
		if hits, err := r.secretIn(ctx, r.Path, tip, head, ""); err != nil || len(hits) != 1 || hits[0].rule != "empty-folder" {
			t.Errorf("%s: the scan: %v, %v", name, hits, err)
		}
	}
}
