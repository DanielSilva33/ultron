package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// keepLast versions and images stay; the ones in use stay beyond it.
const keepLast = 5

// prune removes the versions past the newest keepLast. The caller holds the
// swap lock, so neither link moves meanwhile.
func (l Layout) prune() (gone []string, err error) {
	vs, err := l.List()
	if err != nil {
		return nil, err
	}
	for i, v := range vs {
		if i < keepLast || v.Current || v.Previous {
			continue
		}
		if err := os.RemoveAll(l.dir(v.ID)); err != nil {
			return gone, err
		}
		gone = append(gone, v.ID)
		l.did("prune")
	}
	return gone, nil
}

// HandCopies are the binaries set aside by hand beside Bin.
func (l Layout) HandCopies() ([]string, error) {
	paths, err := filepath.Glob(l.Bin + ".pre-*")
	return slices.DeleteFunc(paths, func(p string) bool {
		st, err := os.Lstat(p)
		return err != nil || !st.Mode().IsRegular()
	}), err
}

// PruneHandCopies removes them once a rollback has somewhere else to go.
func (l Layout) PruneHandCopies() ([]string, error) {
	release, err := l.lock("swap.lock", swapWait)
	if err != nil {
		return nil, err
	}
	defer release()
	cur, err := l.Current()
	if err != nil {
		return nil, err
	}
	prev, err := l.Previous()
	if err != nil {
		return nil, err
	}
	paths, err := l.HandCopies()
	if err != nil || len(paths) == 0 {
		return nil, err
	}
	if prev == "" || prev == cur {
		return nil, errors.New("no previous version yet: the copies made by hand are the only way back, kept")
	}
	if m, _ := l.manifest(prev); m.Red != "" {
		return nil, fmt.Errorf("%w (%s): the copies made by hand are the only way back, kept", ErrRed, m.Red)
	}
	for i, p := range paths {
		if err := os.Remove(p); err != nil {
			return paths[:i], err
		}
	}
	return paths, nil
}

// BrainImage is one tag of the brain's image.
type BrainImage struct {
	Tag, ID                 string
	Created                 time.Time
	Running, Live, Previous bool // by id: what the container, :dev and :previous are
}

// InUse images are never removed, whatever their tag.
func (i BrainImage) InUse() bool { return i.Running || i.Live || i.Previous }

// ByHand is a tag no install made: pre-<something>.
func (i BrainImage) ByHand() bool { return strings.HasPrefix(i.Tag, "pre-") }

// Images returns the brain's tags, newest build first.
func (b Brain) Images(ctx context.Context) ([]BrainImage, error) {
	running, err := b.Docker(ctx, "container", "inspect", "--format", "{{.Image}}", b.container("brain"))
	if err != nil {
		return nil, err
	}
	out, err := b.Docker(ctx, "image", "ls", "--no-trunc", "--format", "{{.Tag}}\t{{.ID}}\t{{.CreatedAt}}", b.repo())
	if err != nil {
		return nil, err
	}
	var all []BrainImage
	ids := map[string]string{}
	for line := range strings.Lines(out) {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) != 3 {
			return nil, fmt.Errorf("docker image ls printed %q", line)
		}
		at, err := time.Parse("2006-01-02 15:04:05 -0700 MST", f[2])
		if err != nil {
			return nil, err
		}
		ids[f[0]] = f[1]
		all = append(all, BrainImage{Tag: f[0], ID: f[1], Created: at})
	}
	for i := range all {
		id := all[i].ID
		all[i].Running, all[i].Live, all[i].Previous = id == running, id == ids["dev"], id == ids["previous"]
	}
	slices.SortStableFunc(all, func(a, b BrainImage) int { return b.Created.Compare(a.Created) })
	return all, nil
}

// prune removes the installed images past the newest keepLast, with their
// compose files. The caller holds the install lock.
func (b Brain) prune(ctx context.Context) error {
	all, err := b.Images(ctx)
	if err != nil {
		return err
	}
	kept := 0
	for _, i := range all {
		if !versionID.MatchString(i.Tag) {
			continue
		}
		if kept++; kept <= keepLast || i.InUse() {
			continue
		}
		if err := b.do(ctx, time.Minute, "image", "rm", b.repo()+":"+i.Tag); err != nil {
			return err
		}
		for _, name := range []string{i.Tag, i.Tag + replaced} {
			if err := os.RemoveAll(filepath.Dir(b.composeFile(name))); err != nil {
				return err
			}
		}
	}
	return nil
}

// PruneHandImages removes the pre-* tags once :previous is another image
// than the one that runs: after a red install it is the same.
func (b Brain) PruneHandImages(ctx context.Context) (gone []string, err error) {
	release, err := b.lock("install.lock", 0)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := b.owned(ctx); err != nil {
		return nil, err
	}
	all, err := b.Images(ctx)
	if err != nil {
		return nil, err
	}
	hasPrevious := slices.ContainsFunc(all, func(i BrainImage) bool { return i.Previous && !i.Running })
	for _, i := range all {
		if !i.ByHand() || i.InUse() {
			continue
		}
		if !hasPrevious {
			return nil, errors.New("no previous image yet: the images tagged by hand are the only way back, kept")
		}
		ref := b.repo() + ":" + i.Tag
		if _, err := b.Docker(ctx, "image", "rm", ref); err != nil {
			return gone, err
		}
		gone = append(gone, ref)
	}
	return gone, nil
}
