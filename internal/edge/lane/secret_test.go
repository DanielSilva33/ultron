package lane

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/infra/scanner"
)

// TestFetchRefusesASecret: no planted credential enters the project's
// repository, a removed one included, and the refusal does not repeat it.
func TestFetchRefusesASecret(t *testing.T) {
	t.Parallel()
	r, tip := project(t)
	login := "sk-ant-" + "oat01-" + strings.Repeat("Qw7_x-Zt", 11) + "AA" // no real one
	try := func(t *testing.T, r Repo, do func(dst string)) error {
		t.Helper()
		dst := clone(t, r)
		do(dst)
		_, err := r.Fetch(context.Background(), item, bundle(t, dst))
		return err
	}
	t.Run("refused", func(t *testing.T) { // it ends when the last of them has: what they leave behind is read below
		for _, c := range scanner.Canaries() {
			if c.Name == "uuid" {
				continue // an id in a document, not a key
			}
			t.Run(c.Name, func(t *testing.T) {
				t.Parallel()
				err := try(t, r, func(dst string) {
					commit(t, dst, "src/a.ts", "// one\n"+strings.ReplaceAll(c.Value, "\n", " ")+"\n", "Add")
					commit(t, dst, "src/a.ts", "// one\n", "Remove it")
				})
				if err == nil || !strings.Contains(err.Error(), "src/a.ts holds what reads like a secret (") || strings.Contains(err.Error(), c.Needle) {
					t.Errorf("%s: %v", c.Name, err)
				}
			})
		}
		key := scanner.Canaries()[0]
		if err := try(t, r, func(dst string) { commit(t, dst, "b.txt", "b\n", "Use "+key.Value) }); err == nil || !strings.Contains(err.Error(), "its message holds") {
			t.Errorf("in a message: %v", err)
		}
		ofLogin := r
		ofLogin.Login = func() (string, error) { return login, nil }
		b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
		half := len(login) / 2
		pieces := func(s string) (out string) {
			for c := range slices.Chunk([]byte(s), 7) {
				out += "'" + string(c) + "',\n"
			}
			return out
		}
		for name, c := range map[string]struct{ file, text, msg, want string }{
			"in a text file with a NUL":              {"a.txt", "a\x00b\n" + key.Value + "\n", "Add", "a.txt holds what reads like a secret"},
			"a guess in a text file with a NUL":      {"a.txt", "a\x00b\n" + strings.Repeat("9f3a7c1e", 8) + "\n", "Add", "a.txt holds what reads like a secret (hex)"},
			"in a message that reads like a diff":    {"b.txt", "b\n", "Add\n\ndiff --git a/x b/x\n" + key.Value, "its message holds"},
			"in an empty file's name":                {key.Value + ".txt", "", "Add", "a file's name reads like a secret"},
			"in a binary file's name":                {key.Value + ".bin", "\x00\x01", "Add", "a file's name reads like a secret"},
			"the lane's login":                       {"c.txt", "x = " + login + "\n", "Add", "c.txt holds"},
			"the lane's login on two lines":          {"d.ts", "const a = \"" + login[:half] + "\" +\n  \"" + login[half:] + "\"\n", "Add", "d.ts holds"},
			"the lane's login as base64":             {"e.txt", b64(login) + "\n", "Add", "e.txt holds the lane's login"},
			"the lane's login as base64, one off":    {"e.txt", b64("t"+login) + "\n", "Add", "e.txt holds the lane's login"},
			"the lane's login as base64, two off":    {"e.txt", b64("t="+login+" and more") + "\n", "Add", "e.txt holds the lane's login"},
			"the lane's login as base64, wrapped":    {"e.txt", b64(login)[:50] + "\n" + b64(login)[50:] + "\n", "Add", "e.txt holds"},
			"the lane's login in short pieces":       {"e.txt", pieces(login), "Add", "e.txt holds the lane's login"},
			"its base64 in short pieces":             {"e.txt", pieces(b64(login)), "Add", "e.txt holds the lane's login"},
			"its base64 as a lock file's digest":     {"package-lock.json", `{"integrity": "sha512-` + b64(login) + `"}` + "\n", "Add", "package-lock.json holds the lane's login"},
			"behind a line that reads like a header": {"a.txt", "++ " + key.Value + "\n", "Add", "a.txt holds what reads like a secret"},
			"the lane's login in a file's name":      {"n/" + login, "x\n", "Add", "a file's name holds the lane's login"},
			"the lane's login split in a message":    {"f.txt", "f\n", "Add " + login[:half] + "\n" + login[half:], "its message holds"},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				err := try(t, ofLogin, func(dst string) { commit(t, dst, c.file, c.text, c.msg) })
				if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), key.Needle) || strings.Contains(err.Error(), login[:half]) {
					t.Errorf("%s: %v, want %q", name, err, c.want)
				}
			})
		}
	})
	r.Login = func() (string, error) { return "", errors.New("mode 0644") }
	if err := try(t, r, func(dst string) { commit(t, dst, "h.txt", "h\n", "Add") }); err == nil || errors.As(err, new(*RefusedError)) || !strings.Contains(err.Error(), "mode 0644") {
		t.Errorf("an unreadable login: %v", err)
	}
	r.Login = nil
	if refs := sh(t, r.Path, "for-each-ref", "refs/lane"); refs != "" {
		t.Errorf("a refused head is at %s", refs)
	}
	mainAt(t, r, tip)

	for part := range 4 { // images, or models, beside digests: each in a project of its own
		t.Run(fmt.Sprint("public ", part), func(t *testing.T) {
			t.Parallel()
			r, _ := project(t)
			if err := try(t, r, func(dst string) {
				commit(t, dst, "package-lock.json", `{"integrity": "sha512-`+strings.Repeat("aZ3+k9Qx/", 9)+`w=="}`+"\n", "Lock")
				for seed := byte(2 * part); seed < byte(2*part+2); seed++ {
					noise := make([]byte, 512<<10) // -race reads 100 KB a second here
					_, _ = rand.NewChaCha8([32]byte{seed}).Read(noise)
					write(t, dst, fmt.Sprintf("public/%d.png", seed), "\x89PNG\x00"+strings.Repeat("9f3a7c1e", 8)+"\x00"+string(noise))
				}
				commit(t, dst, "Dockerfile", "FROM node@sha256:"+strings.Repeat("0a1b2c3d", 8)+"\n", "Pin")
			}); err != nil {
				t.Errorf("public digests: %v", err)
			}
		})
	}
}

// TestALongLineIsReadWhole: what lies across a cut is found, and a removed
// line stays one to its end.
func TestALongLineIsReadWhole(t *testing.T) {
	was := lineMax
	t.Cleanup(func() { lineMax = was })                                                         // once the last of its parts is through
	lineMax = 64 << 10                                                                          // -race reads 100 KB a second
	key, login := scanner.Canaries()[0], "sk-ant-"+"oat01-"+strings.Repeat("Qw7_x-Zt", 11)+"AA" // no real one
	pieces := ""
	for c := range slices.Chunk([]byte(login), 3) {
		pieces += string(c) + strings.Repeat(" ", 400) // wider than what two parts share
	}
	read := func(t *testing.T, line string) []string {
		t.Helper()
		s := secretScan{login: loginForms(login), longest: 200, mac: NewMachine("/Users/alice", "alice")}
		for c := range slices.Chunk([]byte("\x00"+strings.Repeat("a1", 20)+"\ndiff --git a/b.txt b/b.txt\n"+line+"\n"), 1<<10) { // no line end in sight when it is cut
			if _, err := s.Write(c); err != nil {
				t.Fatal(err)
			}
		}
		return said(s.hits)
	}
	fill := func(n int, unit string) string {
		return strings.Repeat(unit, n/len(unit)) + strings.Repeat(" ", n%len(unit))
	}
	for name, c := range map[string]struct{ held, unit, want string }{
		"a key":              {" " + key.Value + " ", "ab ", "b.txt holds what reads like a secret (" + key.Name},
		"an address":         {" 192.168.1.10 ", "ab ", "b.txt holds a private address"},
		"a folder":           {" /Users/alice/x ", "ab, ", "b.txt holds a path of this Mac (home)"},
		"the login":          {" " + login + " ", "ab ", "b.txt holds the lane's login"},
		"the login in bits":  {pieces, "ab ", "b.txt holds the lane's login"},
		"behind odd letters": {" 192.168.1.10 ", "\u00e7\u00e3", "b.txt holds a private address"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, before := range []int{1, len(c.held) / 2, len(c.held) - 2} {
				got := strings.Join(read(t, "+"+fill(lineMax-1-before, c.unit)+c.held+fill(lineMax/8, c.unit)), "\n")
				if !strings.Contains(got, c.want) || strings.Contains(got, " lines") {
					t.Errorf("%s, %d bytes before the cut: %q, want %q on one line", name, before, got, c.want)
				}
			}
			if got := read(t, "-"+fill(lineMax+lineMax/8, c.unit)+c.held); len(got) > 0 {
				t.Errorf("%s in a line that goes: %q", name, got)
			}
		})
	}
	for shift := range 4 { // a cut falls on another byte of one each time
		t.Run(fmt.Sprint("digests ", shift), func(t *testing.T) {
			t.Parallel()
			var digests strings.Builder
			fmt.Fprint(&digests, "+", strings.Repeat(" ", shift*30))
			for i := 0; digests.Len() < lineMax+lineMax/8; i++ {
				sum := sha512.Sum512([]byte{byte(i), byte(i >> 8)})
				fmt.Fprint(&digests, `"node_modules/x": {"integrity": "sha512-`+base64.StdEncoding.EncodeToString(sum[:])+`"}, `)
			}
			if got := read(t, digests.String()); len(got) > 0 {
				t.Errorf("public digests in one long line: %q", got)
			}
		})
	}
}
