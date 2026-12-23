package guard

import (
	"os"
	"path"
	"strings"
	"time"
)

func (g *Guard) write(c call, file string) Verdict {
	if g.isApprovals(file) {
		return Verdict{Reason: fill(approvalsReason, "{arg}", file)}
	}
	base := path.Base(file)
	for _, d := range g.Write.Deny {
		if d.Name.match(base) && !d.Except.match(base) {
			return Verdict{Reason: d.Reason}
		}
	}
	rel, inside := strings.CutPrefix(file, strings.TrimRight(g.Root, "/")+"/")
	if g.general {
		return Verdict{}
	}
	if !c.agent() {
		for _, d := range g.Write.Snapshot.Docs {
			if inside && inFolder(rel, d) {
				return Verdict{Snapshot: file}
			}
		}
		return Verdict{}
	}
	for _, p := range g.Write.Scratch {
		if strings.HasPrefix(file, p) && !under(file, g.Root) {
			return Verdict{}
		}
	}
	role, named := (*g.Roles)[c.who]
	folders := g.Write.Agents
	if named = named && role.Write != nil; named {
		folders = *role.Write
	}
	roots := make([]string, len(folders))
	for i, f := range folders {
		roots[i] = path.Join(g.Root, f)
		if inside && inFolder(rel, f) {
			return Verdict{}
		}
	}
	if !named {
		return Verdict{Reason: "subagent '" + c.who + "' may not write " + file + "."}
	}
	where := strings.Join(roots, ", ")
	if where == "" {
		where = "nothing (read-only role)"
	}
	return Verdict{Reason: c.who + " may write only under " + where + ". Root docs are the orchestrator's; propose deltas in your handback."}
}

// TakeSnapshot copies a doc into the history folder before it is written.
// A doc that is not there yet has nothing to keep.
func (g *Guard) TakeSnapshot(file string, now time.Time) error {
	fi, err := os.Stat(file)
	if os.IsNotExist(err) || err == nil && !fi.Mode().IsRegular() {
		return nil
	}
	if err != nil {
		return err
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	dir := path.Join(g.Root, g.Write.Snapshot.Dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".snapshot-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), fi.Mode().Perm())
	}
	if err == nil {
		err = os.Chtimes(tmp.Name(), fi.ModTime(), fi.ModTime())
	}
	if err != nil {
		return err
	}
	rel := strings.TrimPrefix(file, strings.TrimRight(g.Root, "/")+"/")
	return os.Rename(tmp.Name(), path.Join(dir, strings.ReplaceAll(rel, "/", "__")+"."+now.UTC().Format("20060102T150405Z")))
}
