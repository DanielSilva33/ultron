package turns

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
)

func agentFile(path string) bool { return strings.HasPrefix(filepath.Base(path), "agent-") }

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// sessions answers for one pass since when a session gives no turn, so its
// subagents, which have files of their own, stop with it.
type sessions struct {
	root  string
	off   string
	files map[string][]string  // session id to its transcripts
	state map[string]fileState // by path, as far as each was read
	gate  Gate
}

func (s sessions) allowed(cwd string) bool {
	_, _, ok := s.gate(cwd)
	return ok
}

// denied reports a turn of a session that ran with ULTRON_OFF=1, or one
// said at or after its session's first denied line. The session is the one
// its line names, the one whose folder holds path, or path's own.
func (s sessions) denied(path string, c cand) (bool, error) {
	ids := []string{c.session, strings.TrimSuffix(filepath.Base(path), ".jsonl")}
	if rel, err := filepath.Rel(s.root, filepath.Dir(path)); err == nil {
		ids = append(ids, strings.Split(rel, string(filepath.Separator))...)
	}
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		if marker, ok := edge.TurnOffPath(s.off, id); ok && s.off != "" {
			if _, err := os.Lstat(marker); err == nil {
				return true, nil
			} else if !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
		}
		for _, main := range s.files[id] {
			if main == path {
				continue
			}
			ws, err := s.advance(main)
			if err != nil {
				return false, err
			}
			ts, err := time.Parse(time.RFC3339Nano, c.ts)
			if ws.Denied > 0 && (err != nil || !ts.Before(ws.DeniedAt)) {
				return true, nil
			}
		}
	}
	return false, nil
}

// advance reads what path grew by since it was last looked at.
func (s sessions) advance(path string) (fileState, error) {
	ws := s.state[path]
	if ws.Denied > 0 {
		return ws, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return ws, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return ws, err
	}
	var ino uint64
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		ino = uint64(sys.Ino)
	}
	if ws.Ino != ino || fi.Size() < ws.Off || ws.Off > 0 && mark(f, ws.Off) != ws.Mark {
		ws = fileState{}
	}
	if fi.Size() == ws.Size {
		return ws, nil
	}
	_, next, err := read(f, ws, readOpts{maxLine: edge.MaxTranscriptLine, allowed: s.allowed})
	if err != nil {
		return ws, err
	}
	next.Ino, next.Size, next.Mark = ino, fi.Size(), mark(f, next.Off)
	s.state[path] = next
	return next, nil
}
