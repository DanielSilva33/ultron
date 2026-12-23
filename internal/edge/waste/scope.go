package waste

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/ident"
)

// ErrInput marks a request the caller got wrong: a malformed id, or a
// session or item with no transcript.
var ErrInput = errors.New("bad input")

// A session id is a file name stem.
var idRE = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,79}$`)

// Scope is the set of runs one report covers. A call outside it stays in
// its run with Skip set, so turn numbers match the transcript.
type Scope struct {
	Kind, Value string
	Runs        []*Run
	Source      string // an item's: who named its runs, "brain" or "transcripts"
	Missing     int    // runs the brain names with no transcript here
}

func (s *Scope) run(session, agent string) *Run {
	for _, r := range s.Runs {
		if r.Session == session && r.Agent == agent {
			return r
		}
	}
	return nil
}

// Session is a session's main thread and every subagent it launched.
func Session(root, id string) (*Scope, error) {
	if !idRE.MatchString(id) {
		return nil, fmt.Errorf("%w: session %q", ErrInput, id)
	}
	mains, _ := filepath.Glob(filepath.Join(root, "*", id+".jsonl"))
	dirs, _ := filepath.Glob(filepath.Join(root, "*", id, "subagents"))
	if len(mains)+len(dirs) == 0 {
		return nil, fmt.Errorf("%w: no transcript for session %s", ErrInput, id)
	}
	s := &Scope{Kind: "session", Value: id}
	rd := NewReader()
	for _, m := range mains {
		if err := s.add(rd, m); err != nil {
			return nil, err
		}
	}
	for _, d := range dirs {
		if err := s.addSubagents(rd, d, nil); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Scope) add(rd *Reader, path string) error {
	r, err := rd.Read(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}
	s.Runs = append(s.Runs, r)
	return nil
}

// addSubagents reads a session's subagent transcripts: all of them, or
// those in only.
func (s *Scope) addSubagents(rd *Reader, dir string, only map[string]bool) error {
	subs, _ := filepath.Glob(filepath.Join(dir, "agent-*.jsonl"))
	for _, p := range subs {
		if id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "agent-"), ".jsonl"); only != nil && !only[id] {
			continue
		}
		if err := s.add(rd, p); err != nil {
			return err
		}
	}
	return nil
}

// mainFiles lists the main transcripts under root, oldest first: a resumed
// session copies its source's messages, and the source must own them.
func mainFiles(root string, since time.Time) []string {
	type file struct {
		path string
		mod  time.Time
	}
	var fs []file
	all, _ := filepath.Glob(filepath.Join(root, "*", "*.jsonl"))
	for _, p := range all {
		if st, err := os.Stat(p); err == nil && !st.ModTime().Before(since) {
			fs = append(fs, file{p, st.ModTime()})
		}
	}
	slices.SortFunc(fs, func(a, b file) int { return cmp.Or(a.mod.Compare(b.mod), cmp.Compare(a.path, b.path)) })
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.path
	}
	return out
}

// ItemOf is the item an Agent call works on (ident.AgentItem).
func ItemOf(desc string) string {
	item, _ := ident.AgentItem(desc)
	return item
}

// RunRef is one of an item's runs; Agent is empty for a main thread.
type RunRef struct{ Session, Agent string }

// Item is the runs of one item, across sessions, by the Agent calls whose
// description names it: what the transcripts know without the brain.
func Item(root, item string) (*Scope, error) {
	if !ident.IsItemID(item) {
		return nil, fmt.Errorf("%w: item %q", ErrInput, item)
	}
	s := &Scope{Kind: "item", Value: item, Source: "transcripts"}
	rd := NewReader()
	needle := []byte(item)
	for _, m := range mainFiles(root, time.Time{}) {
		if ok, err := mentions(m, needle); err != nil {
			return nil, err
		} else if !ok {
			continue
		}
		main, err := rd.Read(m)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", filepath.Base(m), err)
		}
		agents := map[string]bool{}
		for _, c := range main.Calls {
			for _, t := range c.Tools {
				if t.Agent != "" && ItemOf(t.Desc) == item {
					agents[t.Agent] = true
				}
			}
		}
		if len(agents) == 0 {
			continue
		}
		s.launcher(main, agents)
		if err := s.addSubagents(rd, filepath.Join(strings.TrimSuffix(m, ".jsonl"), "subagents"), agents); err != nil {
			return nil, err
		}
	}
	if len(s.Runs) == 0 {
		return nil, fmt.Errorf("%w: no Agent call for item %s", ErrInput, item)
	}
	return s, nil
}

// ItemRuns is the runs the brain says are the item's, read from their
// transcripts; Missing counts those with none on this host.
func ItemRuns(root, item string, refs []RunRef) (*Scope, error) {
	s := &Scope{Kind: "item", Value: item, Source: "brain"}
	own, agents := map[string]bool{}, map[string]map[string]bool{}
	for _, r := range refs {
		if !idRE.MatchString(r.Session) {
			return nil, fmt.Errorf("%w: session %q", ErrInput, r.Session)
		}
		if agents[r.Session] == nil {
			agents[r.Session] = map[string]bool{}
		}
		if r.Agent == "" {
			own[r.Session] = true
		} else {
			agents[r.Session][r.Agent] = true
		}
	}
	rd := NewReader()
	for _, m := range mainFiles(root, time.Time{}) {
		session := strings.TrimSuffix(filepath.Base(m), ".jsonl")
		if agents[session] == nil {
			continue
		}
		main, err := rd.Read(m)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", filepath.Base(m), err)
		}
		if own[session] {
			s.Runs = append(s.Runs, main)
		} else {
			s.launcher(main, agents[session])
		}
	}
	for _, session := range slices.Sorted(maps.Keys(agents)) {
		dirs, _ := filepath.Glob(filepath.Join(root, "*", session, "subagents"))
		for _, d := range dirs {
			if err := s.addSubagents(rd, d, agents[session]); err != nil {
				return nil, err
			}
		}
	}
	for _, r := range refs {
		if s.run(r.Session, r.Agent) == nil {
			s.Missing++
		}
	}
	if s.Missing == len(refs) {
		return nil, fmt.Errorf("%w: none of the %d runs of item %s has a transcript here", ErrInput, len(refs), item)
	}
	return s, nil
}

// launcher adds the main thread that ran the item's agents. Its calls are no
// item's: they are summed apart, and only the ones that launched or messaged
// an agent of the item stay unskipped.
func (s *Scope) launcher(main *Run, agents map[string]bool) {
	main.Orchestrator = true
	for _, c := range main.Calls {
		c.Skip = !slices.ContainsFunc(c.Tools, func(t *Tool) bool {
			return agents[t.Agent] || t.Name == "SendMessage" && agents[t.To]
		})
	}
	s.Runs = append(s.Runs, main)
}

// mentions reports whether a file holds needle, without decoding it.
func mentions(path string, needle []byte) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		b, _, skipped, partial, err := edge.ReadLine(r, edge.MaxTranscriptLine)
		if err != nil {
			return false, err
		}
		if !skipped && bytes.Contains(b, needle) {
			return true, nil
		}
		if partial {
			return false, nil
		}
	}
}

// Since is every session with a call in the last d: the calls before the
// cut are skipped.
func Since(root string, d time.Duration, now time.Time) (*Scope, error) {
	if d <= 0 {
		return nil, fmt.Errorf("%w: since %s", ErrInput, d)
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("%w: no transcripts root", ErrInput)
	}
	cut := now.Add(-d)
	s := &Scope{Kind: "since", Value: d.String()}
	rd := NewReader()
	for _, m := range mainFiles(root, cut) {
		n := len(s.Runs)
		if err := s.add(rd, m); err != nil {
			return nil, err
		}
		if err := s.addSubagents(rd, filepath.Join(strings.TrimSuffix(m, ".jsonl"), "subagents"), nil); err != nil {
			return nil, err
		}
		for _, r := range s.Runs[n:] {
			for _, c := range r.Calls {
				c.Skip = c.TS.Before(cut)
			}
		}
	}
	s.Runs = slices.DeleteFunc(s.Runs, func(r *Run) bool {
		return !slices.ContainsFunc(r.Calls, func(c *Call) bool { return !c.Skip })
	})
	return s, nil
}
