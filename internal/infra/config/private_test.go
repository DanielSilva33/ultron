package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
)

// Only a 0600 regular file, read directly, yields a secret.
func TestReadSecretRefusesUnsafeFiles(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	if err := os.WriteFile(good, []byte("s3cr3t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, err := ReadSecret(good); err != nil || v != "s3cr3t" {
		t.Fatalf("0600 regular: %q %v", v, err)
	}
	open := filepath.Join(dir, "open")
	if err := os.WriteFile(open, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(open, 0o644)
	grp := filepath.Join(dir, "grp")
	if err := os.WriteFile(grp, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(grp, 0o640)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{"0644": open, "0640": grp, "symlink to 0600": link, "dir": sub, "fifo": fifo} {
		if v, err := ReadSecret(p); err == nil {
			t.Errorf("%s: accepted, read %q", name, v)
		}
	}
}

type fakeInfo struct {
	mode fs.FileMode
	uid  int
}

func (f fakeInfo) Name() string       { return "f" }
func (f fakeInfo) Size() int64        { return 0 }
func (f fakeInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeInfo) Sys() any           { return &syscall.Stat_t{Uid: uint32(f.uid)} }

// Owner rules need another uid, which a test without root cannot create on
// disk, so they run against a stat result.
func TestCheckFileOwner(t *testing.T) {
	me, other := os.Getuid(), os.Getuid()+1
	cases := []struct {
		uid    int
		rootOK bool
		ok     bool
	}{
		{me, false, true}, {me, true, true},
		{other, false, false}, {other, true, false},
		{0, false, me == 0}, {0, true, true},
	}
	for _, c := range cases {
		err := checkFile("f", fakeInfo{mode: 0o600, uid: c.uid}, 0o077, c.rootOK)
		if (err == nil) != c.ok {
			t.Errorf("uid %d rootOK %v: err %v, want ok=%v", c.uid, c.rootOK, err, c.ok)
		}
	}
}

// The brain's token-hash file is a credential: ReadTokenHashes applies the
// ReadSecret checks, not a plain read.
func TestReadTokenHashesRefusesUnsafeFiles(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "token-hashes.json")
	if err := WriteTokenHashes(good, map[domain.Class]string{domain.ClassEdge: "ab"}); err != nil {
		t.Fatal(err)
	}
	if m, err := ReadTokenHashes(good); err != nil || m[domain.ClassEdge] != "ab" {
		t.Fatalf("0600 regular: %v %v", m, err)
	}
	open := filepath.Join(dir, "open.json")
	if err := os.WriteFile(open, []byte(`{"edge":"ab"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(open, 0o644)
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]string{"0644": open, "symlink to 0600": link, "dir": dir, "fifo": fifo} {
		if m, err := ReadTokenHashes(p); err == nil {
			t.Errorf("%s: accepted, read %v", name, m)
		}
	}
}

// A symlink at a capture-policy path is refused, even to a valid 0600 file
// of this user: every readPrivate caller fails closed.
func TestReadPrivateRefusesSymlink(t *testing.T) {
	real, linked := t.TempDir(), t.TempDir()
	if err := SaveUser(real, demoUser()); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadUser(real); err != nil {
		t.Fatalf("real config: %v", err)
	}
	if err := os.Symlink(ConfigPath(real), ConfigPath(linked)); err != nil {
		t.Fatal(err)
	}
	_, errUser := LoadUser(linked)
	_, errHook := LoadHook(linked)
	_, errRouting := LoadRouting(ConfigPath(linked))
	for name, err := range map[string]error{"LoadUser": errUser, "LoadHook": errHook, "LoadRouting": errRouting} {
		if err == nil || !strings.Contains(err.Error(), "symlink") {
			t.Errorf("%s through a symlink: %v", name, err)
		}
	}
}
