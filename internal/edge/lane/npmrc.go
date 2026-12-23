package lane

import (
	"context"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/api"
)

const npmrc = ".npmrc"

// npmrcs are the files of a commit that npm reads its settings from, in any
// folder: npm ci in the top one, and npm run in the one it runs in.
func (r Repo) npmrcs(ctx context.Context, rev string) (map[string]entry, error) {
	out, err := run(ctx, r.Path, nil, "ls-tree", "-r", "-z", "--full-tree", rev)
	if err != nil {
		return nil, err
	}
	at := map[string]entry{}
	for l := range strings.SplitSeq(out, "\x00") {
		meta, p, _ := strings.Cut(l, "\t")
		if f := strings.Fields(meta); len(f) == 3 && disk(path.Base(p)) == disk(npmrc) {
			at[p] = entry{f[0], f[2]}
		}
	}
	return at, nil
}

// npmrcAllowed says whether npm may run with these: each is main's own, or
// that of base, or one the operator said yes to. A setting can end every script well
// (script-shell), or make a fault of the files look like one of the network.
func (r Repo) npmrcAllowed(ctx context.Context, has map[string]entry, base string, evs []api.ItemEvent, asked map[string]bool) (why string, ask *question, err error) {
	if len(has) == 0 {
		return "", nil, nil
	}
	known := []map[string]entry{}
	for _, rev := range []string{"refs/heads/" + r.Main, base} {
		if rev != "" {
			of, err := r.npmrcs(ctx, rev)
			if err != nil {
				return "", nil, err
			}
			known = append(known, of)
		}
	}
	fresh := maps.Clone(has)
	maps.DeleteFunc(fresh, func(p string, e entry) bool {
		return slices.ContainsFunc(known, func(of map[string]entry) bool {
			return of[p] == e || e.regular() && of[p].regular() && of[p].blob == e.blob
		})
	})
	for _, p := range slices.Sorted(maps.Keys(fresh)) {
		e := fresh[p]
		if !e.regular() {
			return name(p) + " is no regular file", nil, nil
		}
		about, twins := "npm config @"+e.blob+" ", -1
		for _, other := range fresh {
			if other.regular() && other.blob == e.blob {
				twins++
			}
		}
		which := name(p) + " "
		if twins > 0 {
			which += "and " + counted(twins, "more file") + " of the same bytes "
		}
		says := "is new or changed, and npm reads it in the gate: a line of it can make a check pass that did not run. Read it with git cat-file blob " + e.blob +
			" | cat -v in the project's repository. Answer yes to run the gate with it, or say what to change."
		q := question{about: about, full: about + which + says, short: about + "a " + npmrc + " " + says}
		answer, ok := q.answer(evs, asked) // to these bytes, in whichever folder
		if !ok {
			return "", &q, nil
		}
		if !yes.MatchString(answer) {
			return "the operator did not say yes to this " + npmrc, nil, nil
		}
	}
	return "", nil, nil
}

// npmrcOn is npmrcAllowed for the one npm ci reads in a clone, a worker's
// folder. What the operator is asked about is kept for him to read.
func (r Runner) npmrcOn(ctx context.Context, dir, base string, evs []api.ItemEvent, asked map[string]bool) (why string, ask *question, err error) {
	file := filepath.Join(dir, npmrc)
	if !exists(file) {
		return "", nil, nil
	}
	raw, ok := readRegular(file)
	if !ok {
		return name(npmrc) + " is no regular file", nil, nil
	}
	e := entry{"100644", blobID(raw)}
	if why, ask, err = r.Repo.npmrcAllowed(ctx, map[string]entry{npmrc: e}, base, evs, asked); ask != nil {
		err = r.Repo.keepBlob(ctx, npmrc, e.blob, raw)
	}
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", npmrc, err)
	}
	return why, ask, nil
}
