package lane

import (
	"context"
	"path"
	"slices"
	"strings"
)

// archiveHold are the names npm unpacks and installs when a file: dependency
// has them: the three of its own rule. Any other name is a folder to it.
var archiveHold = []string{"**/*.tgz", "**/*.tar.gz", "**/*.tar"}

func isArchive(p string) bool {
	return slices.ContainsFunc(archiveHold, func(h string) bool { held, _ := holds(h, p); return held })
}

// links are the links of a commit, by the name a Mac's disk knows each by.
type links struct {
	r  Repo
	at map[string]string // the blob that holds where it leads
}

func (r Repo) linksOf(ctx context.Context, rev string) (links, error) {
	out, err := run(ctx, r.Path, nil, "ls-tree", "-r", "-z", "--full-tree", rev)
	if err != nil {
		return links{}, err
	}
	ls := links{r, map[string]string{}}
	for l := range strings.SplitSeq(out, "\x00") {
		meta, p, _ := strings.Cut(l, "\t")
		if f := strings.Fields(meta); len(f) == 3 && f[0] == "120000" {
			ls.at[disk(p)] = f[2]
		}
	}
	return ls, nil
}

func (ls links) to(ctx context.Context, p string) (string, error) {
	return run(ctx, ls.r.Path, nil, "cat-file", "blob", ls.at[p])
}

// mostHops is how many links macOS follows on one path.
const mostHops = 32

// opened are the paths a disk goes through to open p, all but p itself: each
// link on the way, and the file at its end. One out of the repository ends it.
func (ls links) opened(ctx context.Context, p string) (met []string, err error) {
	var done []string
	todo := strings.Split(p, "/")
	for hops := 0; len(todo) > 0; {
		c := todo[0]
		todo = todo[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			if len(done) == 0 {
				return met, nil
			}
			done = done[:len(done)-1]
			continue
		}
		done = append(done, c)
		at := strings.Join(done, "/")
		if _, link := ls.at[at]; !link {
			continue
		}
		if hops++; hops > mostHops {
			return met, nil
		}
		met = append(met, at)
		to, err := ls.to(ctx, at)
		if err != nil {
			return nil, err
		}
		if path.IsAbs(to) {
			return met, nil
		}
		done, todo = done[:len(done)-1], append(strings.Split(disk(to), "/"), todo...)
	}
	return append(met, strings.Join(done, "/")), nil
}

// archives says of a path of rev, under its name on a Mac's disk, by which
// links it is opened as an archive: its bytes change with no change of a name
// that says so.
func (ls links) archives(ctx context.Context) (map[string][]string, error) {
	by := map[string][]string{}
	for p := range ls.at {
		if !isArchive(p) {
			continue
		}
		met, err := ls.opened(ctx, p)
		if err != nil {
			return nil, err
		}
		for _, m := range met {
			by[m] = append(by[m], p)
		}
	}
	for _, from := range by {
		slices.Sort(from)
	}
	return by, nil
}

// toArchive says whether p is a link that names an archive.
func (ls links) toArchive(ctx context.Context, p string) (bool, error) {
	if _, link := ls.at[disk(p)]; !link {
		return false, nil
	}
	to, err := ls.to(ctx, disk(p))
	return err == nil && isArchive(to), err
}
