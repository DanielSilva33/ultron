package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const dirNoteEnd = ".dir"

// dirNote holds the folder project's executor runs from, for a stop when
// lane.json does not give it any more.
func dirNote(home, project string) string {
	return filepath.Join(home, "state", "lane", project+dirNoteEnd)
}

func notedLaneDir(home, project string) string {
	dir, err := config.ReadSecret(dirNote(home, project))
	if err != nil || !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || filepath.Base(dir) != project {
		return ""
	}
	return dir
}

// noteLaneDir is called before an executor starts: one whose folder is not
// noted does not run.
func noteLaneDir(home, project, dir string) error {
	was := notedLaneDir(home, project)
	if was == dir {
		return nil
	}
	if was != "" {
		if alive, err := lane.Living(was); err != nil || alive {
			return errors.Join(fmt.Errorf("an executor of %s may still run from %s: end it first", project, was), err)
		}
	}
	return config.WriteSecret(dirNote(home, project), []byte(dir+"\n"))
}

// dropFalseNotes removes the notes of what is no lane.
func dropFalseNotes(home string) {
	notes, _ := os.ReadDir(filepath.Dir(dirNote(home, "x")))
	for _, n := range notes {
		if p, ok := strings.CutSuffix(n.Name(), dirNoteEnd); ok {
			if dir := notedLaneDir(home, p); dir != "" && !config.IsLane(dir) {
				_ = os.Remove(dirNote(home, p))
			}
		}
	}
}

// laneDirs is, by project, every folder an executor may run from: the one of
// lane.json first, those with a journal under its root, and the noted one.
// err is why lane.json did not load. For a stop and a kill, never for work.
func laneDirs(home string) (map[string][]string, error) {
	dirs := map[string][]string{}
	add := func(project, dir string) {
		if dir != "" && config.IsLane(dir) && !slices.Contains(dirs[project], dir) {
			dirs[project] = append(dirs[project], dir)
		}
	}
	path := config.LanePath(home)
	l, err := config.LoadLane(path)
	for _, p := range append(l.Slugs(), l.Refused()...) {
		add(p, filepath.Join(l.Root, p))
	}
	if root := or(l.Root, config.LaneRoot(path)); root != "" {
		all, _ := os.ReadDir(root)
		for _, d := range all {
			if dir := filepath.Join(root, d.Name()); config.Exists(lane.JournalPath(dir)) {
				add(d.Name(), dir)
			}
		}
	}
	notes, _ := os.ReadDir(filepath.Dir(dirNote(home, "x")))
	for _, n := range notes {
		if p, ok := strings.CutSuffix(n.Name(), dirNoteEnd); ok {
			add(p, notedLaneDir(home, p))
		}
	}
	if errors.Is(err, fs.ErrNotExist) && len(dirs) > 0 {
		err = fmt.Errorf("no %s", path)
	}
	return dirs, err
}
