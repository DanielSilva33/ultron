package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// restartFile asks the executor of the project's folder to end after its step.
func restartFile(dir string) string { return filepath.Join(dir, "restart") }

// startedFrom is what a service's executor started from: the binary behind
// the installed link, and the files it read once.
type startedFrom struct {
	bin   string
	files map[string]string // path to what a change of it is called
	good  func() error      // the files as they are now can start another one
	out   io.Writer

	was  map[string]string
	told string // the change that is not good, said once
}

func newStartedFrom(bin, home, dir string, good func() error, out io.Writer) *startedFrom {
	s := &startedFrom{bin: bin, good: good, out: out, files: map[string]string{
		config.LanePath(home): "lane.json changed", config.ConfigPath(home): "config.json changed", restartFile(dir): "you asked for it"}}
	s.was, _ = s.look()
	return s
}

// look is a mark of each thing; ok is false when one cannot be read, as in
// the middle of a swap.
func (s *startedFrom) look() (marks map[string]string, ok bool) {
	marks, ok = map[string]string{}, true
	if real, err := filepath.EvalSymlinks(s.bin); err != nil {
		ok = false
	} else if fi, err := os.Stat(real); err != nil {
		ok = false
	} else {
		st, _ := fi.Sys().(*syscall.Stat_t)
		marks[s.bin] = fmt.Sprintf("%s %d %d %d", real, st.Ino, fi.Size(), fi.ModTime().UnixNano())
	}
	for path := range s.files {
		b, err := os.ReadFile(path)
		switch {
		case err == nil:
			marks[path] = fmt.Sprintf("%x", sha256.Sum256(b))
		case !errors.Is(err, fs.ErrNotExist):
			ok = false
		}
	}
	return marks, ok
}

// stale says why another executor must take over, "" for not. A file that
// could start none does not count: this one goes on with what it read. A new
// binary always does: the file may have a key that only it knows.
func (s *startedFrom) stale() string {
	is, ok := s.look()
	if !ok {
		return ""
	}
	if is[s.bin] != s.was[s.bin] {
		return "a new ultron is installed"
	}
	why, now := "", ""
	for path, says := range s.files {
		if is[path] != s.was[path] {
			why = or(why, says)
			now += path + is[path]
		}
	}
	if why == "" {
		s.told = ""
		return ""
	}
	if err := s.good(); err != nil {
		if id := fmt.Sprint(len(now), err); s.told != id {
			s.told = id
			fmt.Fprintf(s.out, "lane: %s, and no executor could start from it, so this one goes on: %v\n", why, err)
		}
		return ""
	}
	return why
}

const serviceLogMax = 1 << 20

// boundedLog keeps a log and the one before it, each at most max bytes long.
// It cuts the file in place: launchd holds it open too, for a crash's words.
type boundedLog struct {
	f    *os.File
	path string
	max  int64
}

func openBoundedLog(path string, max int64) (*boundedLog, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	l := &boundedLog{f: f, path: path, max: max}
	return l, l.cut(0)
}

func (l *boundedLog) cut(more int) error {
	fi, err := l.f.Stat()
	if err != nil || fi.Size()+int64(more) <= l.max {
		return err
	}
	old := io.NewSectionReader(l.f, max(fi.Size()-l.max, 0), l.max)
	to, err := os.OpenFile(l.path+".1", os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err = io.Copy(to, old); err != nil {
		return errors.Join(err, to.Close())
	}
	return errors.Join(to.Close(), l.f.Truncate(0))
}

func (l *boundedLog) Write(p []byte) (int, error) {
	if err := l.cut(len(p)); err != nil {
		return 0, err
	}
	return l.f.Write(p)
}

var errNoHold7d = errors.New("lane run: governor.hold_7d is not set in config.json, so the lane would work to the end of the week's plan: set the percent it stops at, for example 55")

// asService gives the executor launchd started its log and its marks.
func asService(self, home, project string, out io.Writer) (*startedFrom, io.Writer, func(), error) {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return nil, out, nil, err
	}
	if !domain.IsItemProject(project) {
		return nil, out, nil, fmt.Errorf("%q is not a project slug", project)
	}
	// First of all: one that fails below is started again, and says why, once a minute.
	log, err := openBoundedLog(laneService{home: home, userHome: userHome, project: project}.log(), serviceLogMax)
	if err != nil {
		return nil, out, nil, err
	}
	l, err := config.LoadLane(config.LanePath(home))
	if err == nil {
		err = l.Takes(project)
	}
	if err != nil {
		return nil, out, nil, errors.Join(err, log.f.Close())
	}
	good := func() error { return laneStarts(home, project) }
	return newStartedFrom(self, home, filepath.Join(l.Root, project), good, log), log, func() { _ = log.f.Close() }, nil
}

// laneStarts says why no executor of project could start from the files.
func laneStarts(home, project string) error {
	l, err := config.LoadLane(config.LanePath(home))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, _, err := laneRepo(ctx, home, l, project); err != nil {
		return err
	}
	u, err := userConfig(home)
	if err == nil && governorRules(u.Governor).Hold7d <= 0 {
		err = errNoHold7d
	}
	return err
}
