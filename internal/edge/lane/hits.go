package lane

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// hit is one rule that one place of one commit breaks, on however many lines.
// It never holds the value.
type hit struct {
	commit, rule string
	place        string // as an --accept names it: no two places of a commit share one
	says         string
	lines        int
}

func (h hit) String() string {
	s := fmt.Sprintf("commit %.12s: %s", h.commit, h.says)
	if h.lines > 1 {
		s += fmt.Sprintf(" on %d lines", h.lines)
	}
	return s
}

// The places that are no file. "%" is in no plain file name, and any other
// name is quoted: none of a worker's reads like one of these.
const (
	placeCommit    = "%commit"
	placeMessage   = "%message"
	placeSignature = "%signature"
	placeName      = "%name" // and its number in the commit: a name that is a secret is not shown
	placeFile      = "%file" // and the same number: what is in that file
)

const (
	ruleLogin  = "login"
	ruleEnv    = "env-file"
	ruleHidden = "hidden-text"
)

// placeOf is a file as an --accept names it: whole, unlike what name shows.
func placeOf(file string) string {
	if plainPlace.MatchString(file) {
		return file
	}
	return fmt.Sprintf("%+q", file)
}

// Accept is the operator's word that one rule may be broken at one place of one commit.
// Everything else that would be sent is read as before.
type Accept struct {
	Commit, Rule, Place string
	found               bool // a hit it was for
}

var (
	plainPlace   = regexp.MustCompile(`^[A-Za-z0-9@._/-]+$`)
	acceptCommit = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`) // whole: two commits can be made to start alike
	acceptRule   = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	shellPlain   = regexp.MustCompile(`^[A-Za-z0-9@._/:%-]+$`)
)

// ParseAccept reads COMMIT:RULE:PLACE, as a refused send lists it.
func ParseAccept(s string) (Accept, error) {
	f := strings.SplitN(s, ":", 3)
	if len(f) != 3 || !acceptCommit.MatchString(f[0]) || !acceptRule.MatchString(f[1]) || f[2] == "" {
		return Accept{}, errors.New("--accept wants COMMIT:RULE:PLACE, as `ultron lane publish P` lists it")
	}
	if f[1] == ruleLogin {
		return Accept{}, errors.New("the lane's login is never accepted: make a new one (`ultron lane login`), then the old one is a secret like any other")
	}
	return Accept{Commit: f[0], Rule: f[1], Place: f[2]}, nil
}

func (a Accept) String() string { return a.Commit + ":" + a.Rule + ":" + a.Place }

func (a *Accept) takes(h hit) bool {
	if a.Rule != h.rule || a.Place != h.place || h.commit != a.Commit {
		return false
	}
	a.found = true
	return true
}

// accepted are those the journal holds.
func accepted(es []Entry) (all []*Accept) {
	for _, e := range es {
		if rule, place, ok := strings.Cut(e.Why, ":"); ok && e.Kind == EntryAccepted {
			all = append(all, &Accept{Commit: e.Head, Rule: rule, Place: place})
		}
	}
	return all
}

// hitsMost bounds what a scan keeps. It goes on past it, and refuses.
const hitsMost = 200

// found files a hit, unless the operator accepted it.
func (s *secretScan) found(rule, place, says string) {
	h := hit{commit: s.commit, rule: rule, place: place, says: says, lines: 1}
	taken := false
	for _, a := range s.accepted {
		taken = a.takes(h) || taken
	}
	if taken {
		return
	}
	key := h.commit + ":" + rule + ":" + place
	if i, ok := s.at[key]; ok {
		if s.again == 0 { // else it is the same line
			s.hits[i].lines++
		}
		return
	}
	if len(s.hits) == hitsMost {
		s.over = true
		return
	}
	if s.at == nil {
		s.at = map[string]int{}
	}
	s.at[key] = len(s.hits)
	s.hits = append(s.hits, h)
}

// toWriter is a head's hits in the room a brief has for them.
func toWriter(hits []hit) string {
	if len(hits) == 1 {
		return hits[0].String() + "; take it out of every commit of the branch"
	}
	return listed(380, fmt.Sprintf("%d things to take out of every commit of the branch:", len(hits)), said(hits), "")
}

func said(hits []hit) (all []string) {
	for _, h := range hits {
		all = append(all, h.String())
	}
	return all
}

// toOperator refuses a send: a line for the journal, and each hit with what
// lets it out.
func toOperator(project string, hits []hit, over bool) error {
	no := &RefusedError{Why: fmt.Sprintf("%s; take it out of every commit, or see `ultron lane publish %s` for its --accept", hits[0], project)}
	if len(hits) > 1 {
		no.Why = listed(380, fmt.Sprintf("%d hits, `ultron lane publish %s` lists each with its --accept:", len(hits), project), said(hits), "")
	}
	for _, h := range hits {
		how := "  (never accepted)"
		if h.rule != ruleLogin {
			if how = fmt.Sprintf("%s:%s:%s", h.commit, h.rule, h.place); !shellPlain.MatchString(how) {
				how = quote(how)
			}
			how = "  --accept " + how
		}
		no.List = append(no.List, h.String()+how)
	}
	if over {
		no.List = append(no.List, fmt.Sprintf("and more: only the first %d are kept", hitsMost))
	}
	return no
}
