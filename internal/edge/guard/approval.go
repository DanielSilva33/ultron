package guard

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// ApprovedName is the file of the home that holds every rules file the owner
// approved, its bytes and their sum. Whoever can write a project can write its
// guard.json too, so the guard believes one only when its bytes are these.
const ApprovedName = "guard-approved.json"

// Approval is what the owner approved for one rules file.
type Approval struct {
	SHA256 string    `json:"sha256"`
	At     time.Time `json:"at"`
	Rules  []byte    `json:"rules,omitempty"` // an older ultron kept none
}

// The states of a rules file before its approval.
const (
	Approved = "approved"
	changed  = "changed after the owner approved it"
	gone     = "gone, and the owner had approved it"
	never    = "not approved by the owner"
	missing  = "not there"
	unread   = "not readable, and the owner had approved it"
)

// lockedReason: what a call is told while the rules cannot be believed.
const lockedReason = "the rules file {arg} is {cmd}, so only looking is allowed (ls, cat, grep, git status and the like, one plain command after the other). " +
	"The owner, in their own terminal: `ultron guard approve --rules '{arg}'`."

// editedNote: what a session is told once while its rules file is not the
// approved one.
const editedNote = "ultron guard: the rules file {arg} is {cmd}. The guard follows the rules approved before. " +
	"The owner, in their own terminal, sees the difference and approves it: `ultron guard approve --rules '{arg}'`."

const lookRole = "look"

// lookOnly are the general rules for a caller who may only read.
func lookOnly(reason string) (*Rules, error) {
	r, err := General()
	if err != nil {
		return nil, err
	}
	args := map[string]Pattern{}
	for name, re := range map[string]string{
		"find": `^-(ok|okdir|exec|execdir|delete|fprint|fprint0|fprintf|fls)$`,
		"rg":   `^--(pre|hostname-bin)(=|$)`,
		"git":  `^(--output(=|$)|--open-files-in-pager|--ext-diff|--textconv|-[a-z]*O)`,
		"sort": `^(-[A-Za-z]*o|--output|--compress-program)`,
		"tree": `^-[A-Za-z]*o$`,
		"file": `^(-[A-Za-z]*C|--compile)`,
	} {
		args[name] = Pattern{regexp.MustCompile(re)}
	}
	r.locked, r.ReadOnlyArgs = reason, &args
	r.Roles = &map[string]Role{lookRole: {ReadOnly: true}}
	r.ReadOnly = &[]string{"git", "rg", "grep", "ls", "cat", "head", "tail", "wc", "find", "jq", "echo", "printf", "pwd", "diff", "sort", "tree", "file", "stat", "true", "test", "["}
	r.Git.Read = []string{"status", "diff", "log", "show", "blame", "grep", "ls-files", "rev-parse", "describe", "cat-file", "shortlog", "merge-base", "name-rev"}
	return r, nil
}

// lookTools read and start nothing.
var lookTools = set("Read", "Grep", "Glob", "LS", "NotebookRead", "BashOutput", "TaskOutput")

func approvals(home string) (map[string]Approval, error) {
	s, err := config.ReadSecret(filepath.Join(home, ApprovedName))
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]Approval{}, nil
	}
	if err != nil {
		return nil, err
	}
	var m map[string]Approval
	if err := json.Unmarshal([]byte(s), &m); err != nil || m == nil {
		return nil, fmt.Errorf("%s holds no approvals", ApprovedName)
	}
	return m, nil
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// Approve writes down that the owner approved these bytes for a rules file;
// nil bytes take the approval back.
func Approve(home, file string, b []byte, now time.Time) error {
	m, err := approvals(home)
	if err != nil {
		return err
	}
	if b == nil {
		delete(m, file)
	} else {
		m[file] = Approval{sum(b), now.UTC(), b}
	}
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteSecret(filepath.Join(home, ApprovedName), append(out, '\n'))
}

// Found is a rules file beside what the owner approved of it.
type Found struct {
	State    string
	Now      []byte // nil when it is not there or cannot be read
	Approved []byte // nil when no bytes are kept
}

// State reads a rules file and says whether the owner approved what it
// holds. named: somebody wrote its name out, so it has to be there.
func State(home, file string, named bool) (Found, error) {
	m, err := approvals(home)
	if err != nil {
		return Found{}, err
	}
	a, known := m[file]
	if a.Rules != nil && sum(a.Rules) != a.SHA256 {
		return Found{}, fmt.Errorf("%s: the rules kept for %s are not the ones its sum names", ApprovedName, file)
	}
	b, err := readRules(file)
	switch {
	case errors.Is(err, fs.ErrNotExist) && known:
		return Found{gone, nil, a.Rules}, nil
	case errors.Is(err, fs.ErrNotExist) && named:
		return Found{State: missing}, nil
	case errors.Is(err, fs.ErrNotExist):
		return Found{State: Approved}, nil // the general rules, which no file changes
	case err != nil && a.Rules != nil:
		return Found{unread, nil, a.Rules}, nil
	case err != nil:
		return Found{}, err
	case !known:
		return Found{State: never, Now: b}, nil
	case a.SHA256 != sum(b):
		return Found{changed, b, a.Rules}, nil
	}
	return Found{Approved, b, a.Rules}, nil
}

// LoadApproved gives the rules of a project the owner approved, also while
// the file holds others; the general rules when there is no file and nobody
// named one; and rules that let a call only look in every other case.
func LoadApproved(home, file, root string, named bool) (*Rules, error) {
	found, err := State(home, file, named)
	b := found.Now
	switch {
	case err != nil:
		return nil, err
	case found.State != Approved && found.Approved == nil:
		return lookOnly(fill(lockedReason, "{arg}", file, "{cmd}", found.State))
	case found.State != Approved:
		b = found.Approved
	case b == nil:
		if _, err := os.Stat(root); err != nil {
			return nil, err
		}
		return General()
	}
	r, err := Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if found.State != Approved {
		r.edited, r.note = true, fill(editedNote, "{arg}", file, "{cmd}", found.State)
	}
	return r, nil
}

// look answers for rules nobody approved: a call that only looks may run.
func (g *Guard) look(c call, tool, command string) Verdict {
	switch {
	case lookTools[tool]:
		return Verdict{}
	case slices.Contains(*g.ShellTools, tool):
		c.who = lookRole
		if g.shell(c, command) == "" {
			return Verdict{Hook: "guard_bash"}
		}
		return Verdict{Hook: "guard_bash", Reason: g.locked}
	}
	return Verdict{Hook: "guard", Reason: g.locked}
}

// plainLook keeps out what makes another program of a command that looks: a
// variable set before it, a word in front of it, a program by its path, and
// the git options that name a program or a repository.
func (w *walker) plainLook(toks []string, assigns []assign, wrapped bool) bool {
	if len(assigns) > 0 || wrapped {
		return false
	}
	if len(toks) == 0 {
		return true
	}
	dir := path.Dir(toks[0])
	if strings.Contains(toks[0], "/") && dir != "/bin" && dir != "/usr/bin" {
		return false
	}
	if toks[0] != "git" {
		return true
	}
	g := parseGit(toks)
	return len(g.config) == 0 && !g.redirect && !g.elsewhere && g.unknown == ""
}
