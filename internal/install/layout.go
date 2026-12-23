// Package install puts a built ultron on this host as versions/<sha> behind
// two symlinks, current and previous, and swaps back when a build is bad.
// Every session's hook runs the installed binary, so each step leaves a
// working one: a link changes by rename, and only after the checks.
package install

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const (
	binName      = "ultron"
	manifestName = "build.json"
	stagingName  = ".staging"
	swapWait     = 30 * time.Second
)

// ErrMoved is a rollback refused because current is no longer the version
// the caller means to leave.
var ErrMoved = errors.New("current is another version now")

// ErrRed is a rollback refused because a watch found the previous version red.
var ErrRed = errors.New("the previous version was found red")

// versionID is a commit, or legacy-<hash> for a plain file found at Bin.
var versionID = regexp.MustCompile(`^(legacy-)?[0-9a-f]{12,64}$`)

// Layout is where the versions live (Root) and the path the hook, launchd
// and the shell run (Bin), a symlink to Root/current/ultron.
type Layout struct {
	Root, Bin string
	step      func(string) // test seam: called after each change on disk
}

// DefaultLayout is the installed one under the user's home; slug is "ultron",
// or the config.Place.Slug of a home with its own names.
func DefaultLayout(userHome, slug string) Layout {
	return Layout{
		Root: filepath.Join(userHome, ".local", "share", slug),
		Bin:  filepath.Join(userHome, ".local", "bin", slug),
	}
}

// Manifest describes one version; SHA256 pins its binary.
type Manifest struct {
	ID     string    `json:"id"`
	Built  time.Time `json:"built"`
	SHA256 string    `json:"sha256"`
	Red    string    `json:"red,omitempty"` // why a watch took it back
	// HookP95 is the hook's time when it was installed, 0 when not measured.
	HookP95 time.Duration `json:"hook_p95_ns,omitempty"`
}

func (l Layout) did(step string) {
	if l.step != nil {
		l.step(step)
	}
}

func (l Layout) versions() string         { return filepath.Join(l.Root, "versions") }
func (l Layout) dir(id string) string     { return filepath.Join(l.versions(), id) }
func (l Layout) staging() string          { return filepath.Join(l.versions(), stagingName) }
func (l Layout) src() string              { return filepath.Join(l.Root, ".src") }
func (l Layout) target() string           { return filepath.Join(l.Root, "current", binName) }
func (l Layout) Binary(id string) string  { return filepath.Join(l.dir(id), binName) }
func (l Layout) Current() (string, error) { return l.link("current") }

// Previous is the version a rollback goes to, "" when there is none.
func (l Layout) Previous() (string, error) { return l.link("previous") }

func (l Layout) ownerPath() string { return filepath.Join(l.Root, "owner") }

// owner is the home that signed, "" for nobody.
func (l Layout) owner() (string, error) {
	b, err := os.ReadFile(l.ownerPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// OwnedBy refuses a home whose names another one already installed under: a
// copied brain block gives both the same command, versions and labels.
func (l Layout) OwnedBy(home string) error {
	owner, err := l.owner()
	if err != nil {
		return err
	}
	if owner != "" {
		if config.SameDir(owner, home) {
			return nil
		}
		if !config.Exists(owner) {
			return fmt.Errorf("%s belongs to the Ultron home %s, which is not there: if it is gone for good, and not on a disk that is away, write %s in %s", l.Bin, owner, home, l.ownerPath())
		}
		return fmt.Errorf("%s belongs to the Ultron home %s (%s): the home %s needs a project of its own in the brain block of its config.json", l.Bin, owner, l.ownerPath(), home)
	}
	// Before the file, only the default home installed as `ultron`.
	if config.IsDefaultHome(home) || filepath.Base(l.Bin) != binName {
		return nil
	}
	for _, p := range []string{l.Bin, filepath.Join(l.Root, "current")} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s belongs to the default Ultron home: the home %s needs a project of its own in the brain block of its config.json (if it is the only one here, write its path in %s)", l.Bin, home, l.ownerPath())
		}
	}
	return nil
}

// OwnerGone reports a signature of a home that is not there any more.
func (l Layout) OwnerGone() bool {
	owner, err := l.owner()
	return err == nil && owner != "" && !config.Exists(owner)
}

// Claim signs the layout for home, or refuses as OwnedBy does. It takes the
// install lock to sign: of two homes that start at once, one is told no.
func (l Layout) Claim(home string) error {
	if err := l.OwnedBy(home); err != nil || l.signed() {
		return err
	}
	release, err := l.lock("install.lock", 0)
	if err != nil {
		return err
	}
	defer release()
	return l.sign(home)
}

func (l Layout) signed() bool {
	owner, err := l.owner()
	return err == nil && owner != ""
}

// sign is Claim for a caller that holds the install lock.
func (l Layout) sign(home string) error {
	if err := l.OwnedBy(home); err != nil || l.signed() {
		return err
	}
	if err := os.MkdirAll(l.Root, 0o755); err != nil {
		return err
	}
	tmp := l.ownerPath() + ".new"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := writeSynced(tmp, strings.NewReader(home+"\n"), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, l.ownerPath())
}

func (l Layout) link(name string) (string, error) {
	t, err := os.Readlink(filepath.Join(l.Root, name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	id := filepath.Base(t)
	if t != filepath.Join("versions", id) || !versionID.MatchString(id) {
		return "", fmt.Errorf("%s points at %q, not at a version", filepath.Join(l.Root, name), t)
	}
	return id, nil
}

// point makes Root/name name version id, by rename.
func (l Layout) point(name, id string) error {
	if err := setLink(filepath.Join(l.Root, name), filepath.Join("versions", id)); err != nil {
		return err
	}
	l.did(name)
	return nil
}

// setLink replaces path by a symlink in one rename. Its callers hold the
// swap lock, so the temporary name is theirs.
func setLink(path, target string) error {
	tmp := filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+".new")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncPath(filepath.Dir(path))
}

func syncPath(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// binPlain reports whether Bin is a plain file, as a build by hand leaves
// it. A symlink to anywhere else is someone's own setup: an error.
func (l Layout) binPlain() (bool, error) {
	st, err := os.Lstat(l.Bin)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case st.Mode().IsRegular():
		return true, nil
	case st.Mode()&fs.ModeSymlink == 0:
		return false, fmt.Errorf("%s is not a file", l.Bin)
	}
	t, err := os.Readlink(l.Bin)
	if err != nil {
		return false, err
	}
	if t != l.target() {
		return false, fmt.Errorf("%s is a symlink to %s, not to %s: move it away first", l.Bin, t, l.target())
	}
	return false, nil
}

func (l Layout) ensureBin() error {
	if t, err := os.Readlink(l.Bin); err == nil && t == l.target() {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(l.Bin), 0o755); err != nil {
		return err
	}
	if err := setLink(l.Bin, l.target()); err != nil {
		return err
	}
	l.did("bin")
	return nil
}

// adopt turns a plain file at Bin into a version and makes it current, so
// the first install can be undone like any other. Bin stays that file until
// the last rename. The file is linked, never touched.
func (l Layout) adopt() error {
	plain, err := l.binPlain()
	if err != nil || !plain {
		return err
	}
	st, err := os.Stat(l.Bin)
	if err != nil {
		return err
	}
	sum, err := fileSum(l.Bin)
	if err != nil {
		return err
	}
	id := "legacy-" + sum[:12]
	if _, err := os.Lstat(l.dir(id)); errors.Is(err, fs.ErrNotExist) {
		tmp := l.staging() + "-legacy"
		if err := os.RemoveAll(tmp); err != nil {
			return err
		}
		if err := os.MkdirAll(tmp, 0o755); err != nil {
			return err
		}
		if err := linkOrCopy(l.Bin, filepath.Join(tmp, binName)); err != nil {
			return err
		}
		if err := l.seal(tmp, Manifest{ID: id, Built: st.ModTime().UTC(), SHA256: sum}); err != nil {
			return err
		}
		l.did("adopt")
	} else if err != nil {
		return err
	}
	cur, err := l.Current()
	if err != nil {
		return err
	}
	if cur != "" && cur != id {
		if err := l.point("previous", cur); err != nil {
			return err
		}
	}
	if err := l.point("current", id); err != nil {
		return err
	}
	return l.ensureBin()
}

// seal writes the manifest into dir and renames dir to its version.
func (l Layout) seal(dir string, m Manifest) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := writeSynced(filepath.Join(dir, manifestName), bytes.NewReader(b), 0o644); err != nil {
		return err
	}
	if err := syncPath(dir); err != nil {
		return err
	}
	if err := os.Rename(dir, l.dir(m.ID)); err != nil {
		return err
	}
	return syncPath(l.versions())
}

// promote makes id current and the version it replaces previous. A cut
// after the first rename leaves both naming the old version.
func (l Layout) promote(id string) error {
	if err := l.adopt(); err != nil {
		return err
	}
	cur, err := l.Current()
	if err != nil {
		return err
	}
	if cur != id {
		if cur != "" {
			if err := l.point("previous", cur); err != nil {
				return err
			}
		}
		if err := l.point("current", id); err != nil {
			return err
		}
	}
	return l.ensureBin()
}

func (l Layout) manifest(id string) (m Manifest, err error) {
	b, err := os.ReadFile(filepath.Join(l.dir(id), manifestName))
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("%s: %w", filepath.Join(l.dir(id), manifestName), err)
	}
	return m, nil
}

// setRed rewrites the version's manifest in one rename; "" clears the mark.
// The caller holds the swap lock.
func (l Layout) setRed(id, why string) error {
	m, err := l.manifest(id)
	if err != nil || m.Red == why {
		return err
	}
	m.Red = why
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	path := filepath.Join(l.dir(id), manifestName)
	if err := os.RemoveAll(path + ".new"); err != nil {
		return err
	}
	if err := writeSynced(path+".new", bytes.NewReader(b), 0o644); err != nil {
		return err
	}
	if err := os.Rename(path+".new", path); err != nil {
		return err
	}
	return syncPath(l.dir(id))
}

// intact fails unless the version's binary is the one its manifest pins.
func (l Layout) intact(id string) error {
	m, err := l.manifest(id)
	if err != nil {
		return err
	}
	sum, err := fileSum(l.Binary(id))
	if err != nil {
		return err
	}
	if m.ID != id || sum != m.SHA256 {
		return fmt.Errorf("version %s changed after it was installed", id)
	}
	return nil
}

// Version is one line of `ultron versions`.
type Version struct {
	Manifest
	Current, Previous bool
}

// List returns the installed versions, newest build first.
func (l Layout) List() ([]Version, error) {
	cur, err := l.Current()
	if err != nil {
		return nil, err
	}
	prev, err := l.Previous()
	if err != nil {
		return nil, err
	}
	es, err := os.ReadDir(l.versions())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Version
	for _, e := range es {
		if !versionID.MatchString(e.Name()) {
			continue
		}
		m, err := l.manifest(e.Name())
		if err != nil {
			m = Manifest{} // an unreadable one lists as the oldest
		}
		m.ID = e.Name()
		out = append(out, Version{Manifest: m, Current: m.ID == cur, Previous: m.ID == prev})
	}
	slices.SortStableFunc(out, func(a, b Version) int { return b.Built.Compare(a.Built) })
	return out, nil
}

// lock takes an exclusive flock on Root/name, waiting at most wait. The
// kernel drops it with the process, so a killed install blocks nobody.
func (l Layout) lock(name string, wait time.Duration) (release func(), err error) {
	if err := os.MkdirAll(l.versions(), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(l.Root, name), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) || time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("another ultron install, rollback, uninstall, brain up or brain down holds %s, wait for its end: %w", filepath.Join(l.Root, name), err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func linkOrCopy(src, dst string) error {
	if os.Link(src, dst) == nil {
		return nil
	}
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	return writeSynced(dst, f, 0o755)
}

func writeSynced(path string, r io.Reader, mode fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	return errors.Join(err, f.Sync(), f.Close())
}
