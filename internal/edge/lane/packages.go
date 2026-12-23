package lane

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/DanielSilva33/ultron/internal/api"
)

const shrinkwrap, packageLock = "npm-shrinkwrap.json", "package-lock.json"

// lock is the file npm ci installs from, and the package.json beside it.
type lock struct {
	file, blob string
	packages   map[string]any // nil: none the lane can show the operator
	raw        []byte
	pkg        manifest
}

// blobID is git's name for these bytes.
func blobID(raw []byte) string {
	return fmt.Sprintf("%x", sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(raw), raw)))
}

func newLock(file string, raw []byte) lock {
	packages, _ := object(raw)["packages"].(map[string]any)
	return lock{file: file, blob: blobID(raw), packages: packages, raw: raw}
}

// object is a JSON file as npm reads it, nil when the lane cannot say. A
// struct would take "Packages" too, which npm does not read. Two keys npm
// tells apart can both be U+FFFD here, and one would hide the other.
func object(raw []byte) (top map[string]any) {
	if !utf8.Valid(raw) || json.Unmarshal(raw, &top) != nil || blurred(top) {
		return nil
	}
	return top
}

func blurred(v any) bool {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			if strings.ContainsRune(k, utf8.RuneError) || blurred(e) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, blurred)
	}
	return false
}

// unreadable is why a lock that names no packages is never asked about: one
// yes to it would install any.
func (l lock) unreadable() string { return l.file + " names no packages the lane can read" }

// readLock is the lock in dir, a worker's folder. npm reads a shrinkwrap
// first, but takes an empty one for none. blob is "" when the file is no
// regular one, or none at all.
func readLock(dir string) lock {
	l := lock{file: shrinkwrap}
	if fi, err := os.Lstat(filepath.Join(dir, l.file)); err != nil || fi.Mode().IsRegular() && fi.Size() == 0 {
		l.file = packageLock
	}
	if raw, ok := readRegular(filepath.Join(dir, l.file)); ok {
		l = newLock(l.file, raw)
	}
	if raw, ok := readRegular(filepath.Join(dir, packageJSON)); ok {
		l.pkg = newManifest(raw)
	} else if exists(filepath.Join(dir, packageJSON)) {
		l.pkg.blob = "unread" // no file's id
	}
	return l
}

// readRegular reads a worker's file: no link is followed, no pipe waited on.
func readRegular(path string) ([]byte, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	const most = 32 << 20
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > most {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, most))
	return raw, err == nil
}

// entry is what a commit holds under one name.
type entry struct{ mode, blob string }

func (e entry) regular() bool { return e.mode == "100644" || e.mode == "100755" }

// root lists the top folder of a commit.
func (r Repo) root(ctx context.Context, rev string) (map[string]entry, error) {
	out, err := run(ctx, r.Path, nil, "ls-tree", "-z", "--full-tree", rev)
	if err != nil {
		return nil, err
	}
	at := map[string]entry{}
	for l := range strings.SplitSeq(strings.TrimSuffix(out, "\x00"), "\x00") {
		meta, file, ok := strings.Cut(l, "\t")
		if f := strings.Fields(meta); ok && len(f) == 3 {
			at[file] = entry{f[0], f[2]}
		} else if l != "" {
			return nil, fmt.Errorf("git ls-tree of %s: a line nobody can read", rev)
		}
	}
	return at, nil
}

// lockAt is the lock of a commit, as readLock finds it once it is checked
// out. ok is false when the commit has none. One that npm would open under
// another name, or through a link, is a RefusedError: git shows other bytes.
func (r Repo) lockAt(ctx context.Context, sha string) (l lock, ok bool, err error) {
	at, err := r.root(ctx, sha)
	if err != nil {
		return l, false, err
	}
	for _, file := range slices.Sorted(maps.Keys(at)) {
		for _, npms := range []string{shrinkwrap, packageLock, packageJSON} {
			switch {
			case disk(file) != disk(npms):
			case file != npms:
				return l, false, refused("%s opens %s on a disk that folds case", name(file), npms)
			case !at[file].regular():
				return l, false, refused("%s is no regular file", npms)
			}
		}
	}
	for _, file := range []string{shrinkwrap, packageLock} {
		e, there := at[file]
		if !there || file == shrinkwrap && e.blob == newLock(file, nil).blob {
			continue
		}
		raw, err := run(ctx, r.Path, nil, "cat-file", "blob", e.blob)
		if err != nil {
			return l, false, err
		}
		l = newLock(file, []byte(raw))
		l.blob = e.blob // raw has lost its last line's end
		l.pkg, err = r.manifestAt(ctx, at)
		return l, err == nil, err
	}
	return l, false, nil
}

// manifestAt is the package.json of a commit whose top folder is at.
func (r Repo) manifestAt(ctx context.Context, at map[string]entry) (m manifest, err error) {
	e, there := at[packageJSON]
	switch {
	case !there:
		return m, nil
	case !e.regular():
		return manifest{blob: e.blob}, nil
	}
	raw, err := run(ctx, r.Path, nil, "cat-file", "blob", e.blob)
	if err != nil {
		return m, err
	}
	m = newManifest([]byte(raw))
	m.blob = e.blob
	return m, nil
}

// stillOn is base when head has nothing of main but what base has, and ""
// for one that was rebased since: that one is judged by main alone. A merge of
// main into the branch has base still: the lane writes it with one parent.
// base is the lane's own record. The merge base alone would do for a commit
// inside a landed branch too, whose lock file nobody was asked about.
func (r Repo) stillOn(ctx context.Context, base, head string) (string, error) {
	if base == "" {
		return "", nil
	}
	at, err := run(ctx, r.Path, nil, "merge-base", "refs/heads/"+r.Main, head)
	if exitCode(err) == 1 || err == nil && at != base { // 1: none
		return "", nil
	}
	return base, err
}

// allowed says whether l may be installed: main's own, with what main's
// package.json tells npm, or one the operator said yes to. Those of base, the commit of
// main its writer started from, are main's too, and
// what he changed is told against them.
// If not, ask is the question that is still open, or why there is none. asked
// are the texts the lane journaled for the item.
func (r Repo) allowed(ctx context.Context, l lock, base string, evs []api.ItemEvent, asked map[string]bool) (mains bool, why string, ask *question, err error) {
	from := "refs/heads/" + r.Main
	locked, told, was, err := r.has(ctx, from, l)
	if err == nil && base != "" && !(locked && told) {
		from = base
		locked, told, was, err = r.has(ctx, from, l)
	}
	switch {
	case err != nil:
		return false, "", nil, err
	case locked && told:
		return true, "", nil, nil
	case !locked && l.packages == nil:
		return false, l.unreadable(), nil, nil
	case !told && !l.pkg.readable():
		return false, packageJSON + " is no JSON the lane can read", nil, nil
	}
	q, err := r.lockQuestion(ctx, l, from, locked, was)
	if err != nil {
		return false, "", nil, err
	}
	answer, ok := q.answer(evs, asked)
	if !ok {
		return false, "", &q, ctx.Err()
	}
	if !yes.MatchString(answer) {
		why = "the operator did not say yes to this " + l.file
		if locked {
			why = "the operator did not say yes to this " + packageJSON
		}
	}
	return false, why, nil, nil
}

// has says whether rev holds the lock file l, and a package.json that tells
// npm the same as the one beside it.
func (r Repo) has(ctx context.Context, rev string, l lock) (locked, told bool, was manifest, err error) {
	at, err := r.root(ctx, rev)
	if err != nil {
		return false, false, was, err
	}
	if was, err = r.manifestAt(ctx, at); err != nil {
		return false, false, was, err
	}
	e := at[l.file]
	return e.regular() && e.blob == l.blob, l.pkg.same(was), was, nil
}

// lockQuestion asks the operator to install a lock, or a package.json, that is not
// main's. It names the blob of the one and what npm reads of the other, so
// his yes counts for these and no others, whatever main's are by then: what
// is added or changed is told against those of from, a commit of main. The brain takes 500 characters.
func (r Repo) lockQuestion(ctx context.Context, l lock, from string, locked bool, wasPkg manifest) (question, error) {
	const (
		end     = " Answer yes to install it for the gate and the next session, or say what to change."
		unnamed = ", not named here: the brain does not take an id or a key in one. Read "
		where   = " in the project's repository."
	)
	about := "install @" + l.blob
	if id := l.pkg.id(); id != "" {
		about += "+" + id
	}
	about += ": "
	full, count := about, ""
	if !l.pkg.same(wasPkg) {
		keys, odd := l.pkg.changed(wasPkg)
		own := notOwn(len(odd))
		count = fmt.Sprintf("%s changes %s%s", packageJSON, counted(len(keys), "key"), own)
		if len(keys) > 2 { // room for an address
			keys = append(keys[:2:2], fmt.Sprintf("%d more", len(keys)-2))
		}
		says, room := full+packageJSON+" changes "+strings.Join(keys, ", ")+own, 285
		if locked {
			room = 350
		}
		if full = listed(room, says, odd, " "); len(odd) == 0 {
			full = says + "; "
		}
	}
	if locked {
		return question{about: about, full: full + l.file + " is main's." + end,
			short: about + count + unnamed + "it with git cat-file blob " + l.pkg.blob + " | cat -v" + where + " " + l.file + " is main's." + end}, nil
	}
	mains, err := r.jsonKey(ctx, from, l.file, "packages")
	if err != nil {
		return question{}, err
	}
	was, _ := mains.(map[string]any)
	pkgs, odd := changedPackages(was, l.packages)
	q := question{about: about, full: listed(380, full+l.file+" adds or changes"+notOwn(odd), pkgs, end),
		short: fmt.Sprintf("%s%s adds or changes %s%s%sit with git cat-file blob %s | cat -v%s%s", about, l.file, counted(len(pkgs), "package"), notOwn(odd), unnamed, l.blob, where, end)}
	if count != "" {
		q.short = fmt.Sprintf("%s%s, %s %s%s%sthem with git cat-file blob ID | cat -v%s The IDs: the first above, and %s. Answer yes to install it, or say what to change.",
			about, count, l.file, counted(len(pkgs), "package"), notOwn(odd), unnamed, where, l.pkg.blob)
	}
	return q, nil
}

func counted(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

// notOwn counts the odd ones: the operator has room for some of a long list only.
func notOwn(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(" (%d not plainly the registry's own)", n)
}

// keep puts a worker's two files in the project's repository, under no ref, so
// the question's command shows these bytes. A git of the operator's in the worker's
// clone would obey the worker's config, its pager among it.
func (r Repo) keep(ctx context.Context, l lock) error {
	if err := r.keepBlob(ctx, l.file, l.blob, l.raw); err != nil || l.pkg.blob == "" {
		return err
	}
	return r.keepBlob(ctx, packageJSON, l.pkg.blob, l.pkg.raw)
}

func (r Repo) keepBlob(ctx context.Context, file, blob string, raw []byte) error {
	f, err := os.CreateTemp("", "ultron-lock-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if got, err := run(ctx, r.Path, nil, "hash-object", "-w", "--no-filters", "--", f.Name()); err != nil || got != blob {
		return errors.Join(fmt.Errorf("%s could not be kept for him to read", file), err)
	}
	return nil
}

// anIntegrity is one that holds a tarball. npm takes a word it cannot read for
// none and checks nothing, and a sha1 can be forged.
var anIntegrity = regexp.MustCompile(`^sha(256|384|512)-[A-Za-z0-9+/]+={0,2}$`)

// What a package's name and version may be for its address to say them: a
// slash more, and "a/../evil" is another package's.
var (
	aName    = regexp.MustCompile(`^(@[A-Za-z0-9_~-][A-Za-z0-9._~-]*/)?[A-Za-z0-9_~-][A-Za-z0-9._~-]*$`)
	aVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
)

// changedPackages names what now installs and was did not, one word or a few
// each: first the odd ones, whose address is not the registry's own for that
// name and version, or that have no integrity to hold a tarball to.
func changedPackages(was, now map[string]any) (out []string, odd int) {
	var own []string
	for at, v := range now {
		if at == "" || reflect.DeepEqual(was[at], v) { // "" is the project itself
			continue
		}
		p, _ := v.(map[string]any)
		version, _ := p["version"].(string)
		from, _ := p["resolved"].(string)
		integrity, _ := p["integrity"].(string)
		held := slices.ContainsFunc(strings.Fields(integrity), anIntegrity.MatchString)
		pkg := at
		if i := strings.LastIndex(at, "node_modules/"); i >= 0 {
			pkg = at[i+len("node_modules/"):]
		}
		s := name(pkg + "@" + version)
		plain := aName.MatchString(pkg) && aVersion.MatchString(version) && from == fmt.Sprintf("https://registry.npmjs.org/%s/-/%s-%s.tgz", pkg, path.Base(pkg), version)
		if plain && held {
			own = append(own, s)
			continue
		}
		if !plain {
			s += " from " + name(or(from, "no address"))
		}
		if !held {
			s += " with no integrity"
		}
		out = append(out, s)
	}
	for at, v := range now { // npm takes an address in one before the locked package
		if at == "" || reflect.DeepEqual(was[at], v) {
			continue
		}
		p, _ := v.(map[string]any)
		for _, k := range []string{"dependencies", "optionalDependencies", "peerDependencies"} {
			for _, s := range addresses(k, p[k], nil) {
				out = append(out, name(at)+" needs "+s)
			}
		}
	}
	slices.Sort(out)
	slices.Sort(own)
	out, own = slices.Compact(out), slices.Compact(own)
	if odd = len(out); odd+len(own) == 0 {
		return []string{"no package"}, 0
	}
	return append(out, own...), odd
}
