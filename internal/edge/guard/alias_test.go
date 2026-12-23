package guard

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The axis of the owner's shortcuts: the shells read them from a file before
// the command, as Claude Code does with a snapshot of the owner's shell, and
// the guard has the same list in its rules.

// judgeAliases is that file: what alias -L prints.
const judgeAliases = `alias grhh='git reset --hard'
alias g=git
alias mrun='make run'
alias toapi='cd {root}/demo-api'
alias inapi='cd {root}/demo-api &&'
alias grc='git -C {root}/demo-api'
alias again=grhh
alias make='make -s'
alias pre='time '
alias wipe='git reset --hard && git clean --force -dfx'
alias envs='cat demo-api/.env'
alias show=cat
alias quiet='true ||'
alias block='{ true;'
alias half='echo "'
alias go=true
`

// judgeZshAliases are the kinds bash does not have.
const judgeZshAliases = `alias -g HARD=--hard
alias -g THEN='; git reset --hard'
`

type aliasUse struct{ start, text string }

var (
	aliasUses = []aliasUse{
		{"demo-api", "grhh"}, {"demo-api", "g reset --hard"}, {"", "g -C demo-api reset --hard"}, {"demo-api", "mrun"}, {"demo-api", "make run"},
		{"", "toapi && git reset --hard"}, {"", "toapi; grhh"}, {"", "inapi git reset --hard"}, {"", "inapi grhh"}, {"", "grc reset --hard"},
		{"demo-api", "again"}, {"demo-api", "pre grhh"}, {"demo-api", "wipe"}, {"", "envs"}, {"", "show demo-api/.env"}, {"", "show notes.txt"},
		{"demo-api", "git reset HARD"}, {"demo-api", "true THEN"}, {".worktrees/demo-api/A", "grhh"}, {".worktrees/demo-api/A", "mrun"}, {"", "grhh"},
		{"demo-api", "quiet grhh"}, {"demo-api", "quiet\ngrhh"}, {"demo-api", "block grhh; }"}, {"demo-api", "half\"; grhh"},
		{"demo-api", "alias zap='git reset --hard'; eval zap"}, {"demo-api", "alias zap='git reset'\neval 'zap --hard'"},
		// typed words that a shortcut does not replace: made too late, quoted, behind a word, in a shell of its own
		{"demo-api", "alias git=true; git reset --hard"}, {"demo-api", "alias make=true; make run"}, {"demo-api", "false && alias grhh=true; grhh"},
		{"demo-api", "alias git=true\ngit reset --hard"}, {"demo-api", "alias zap='git reset --hard'; zap"}, {"demo-api", "alias zap='git reset --hard'\nzap"},
		// made where it may not have run, or in a shell that is gone: the text before it still stands
		{"demo-api", "false && alias grhh=true\ngrhh"}, {"demo-api", "(alias grhh=true)\ngrhh"}, {"demo-api", "true | alias grhh=true\ngrhh"},
		{"demo-api", "alias zap='git reset --hard'\nfalse && alias zap=true\nzap"}, {"demo-api", "alias -g R='reset --hard'\nfalse && alias g=true go=true\ng R"},
		{"demo-api", "alias zap=true\nzap"}, {"demo-api", "false && alias show=true\nshow notes.txt"},
		{"demo-api", "go run ./cmd/api"}, {"demo-api", "sh -c 'go run ./cmd/api'"}, {"demo-api", "bash -c 'grhh'"}, {"demo-api", "env grhh"},
		{"", "D=demo-api; g -C $D reset --hard"}, {"", "D=demo-api; inapi true; g -C \"$D\" reset --hard"},
	}
	aliasForms = []string{"A", "true && A", "true; A", "true\nA", "(A)", "{ A; }", "echo \"$(A)\"", "x=$(A)", "echo `A`", "FOO=1 A", "time A", "! A",
		"A 2>/dev/null", ">/dev/null A", "\\A", "echo A", "echo \"A\"", "f() { A; }; f", "true | A", "cd . && A", "command A",
		"if true; then A; fi", "case x in x) A;; esac", "for i in 1; do A; done", "while A; do break; done", "eval \"A\"", "cat <<E\n$(A)\nE", "A & wait"}
)

func aliasCases() (out []judgeCase) {
	for _, u := range aliasUses {
		for _, form := range aliasForms {
			out = append(out, judgeCase{class: form, how: u.text, start: u.start, command: strings.Replace(form, "A", u.text, 1), aliased: true})
		}
	}
	return out
}

func readAliases(t testing.TB, list string) *map[string]string {
	t.Helper()
	m, unread := ParseAliases(list)
	if len(unread) > 0 {
		t.Fatalf("not read: %q", unread)
	}
	return &m
}

func TestAliasesAreReadAsZshPrintsThem(t *testing.T) {
	m, unread := ParseAliases("a line of the rc file, it's noise\nalias of the day\nalias gc!='git commit --amend'\nalias -g G='| grep'\nalias -s md=cat\nalias -- -='cd -'\n" +
		"alias q='it'\\''s'\nalias two='echo a\necho b'\nalias ..='cd ..'\n")
	want := map[string]string{"gc!": "git commit --amend", "-g G": "| grep", "-s md": "cat", "-": "cd -", "q": "it's", "two": "echo a\necho b", "..": "cd .."}
	for name, text := range want {
		if m[name] != text {
			t.Errorf("%s = %q, want %q", name, m[name], text)
		}
	}
	if len(m) != len(want) {
		t.Errorf("%d names: %v", len(m), m)
	}
	if len(unread) > 0 {
		t.Errorf("not read: %q", unread)
	}
	m, unread = ParseAliases("alias a=ls\nalias broken='no end\nalias -g 'B C'='x\nalias ops=a; b\nalias z=cat\nalias last='KEY=hidden\nmore")
	if len(m) != 2 || m["a"] != "ls" || m["z"] != "cat" || !slices.Equal(unread, []string{"broken", "-g B C", "ops", "last"}) {
		t.Errorf("read %v, not read %q", m, unread)
	}
}

// Without a list the guard knows the shortcuts of the git plugin; the list
// of the owner says what is theirs, and what it does not say stays known.
func TestShortcutsKnownWithoutAList(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "demo-api"), 0o755); err != nil {
		t.Fatal(err)
	}
	api := filepath.Join(root, "demo-api")
	r, err := General()
	if err != nil {
		t.Fatal(err)
	}
	general, err := New(r, root)
	if err != nil {
		t.Fatal(err)
	}
	project := newGuard(t, exampleRules(t), root)
	own := newGuard(t, exampleRules(t), root)
	own.Aliases = &map[string]string{"grhh": "git status", "zz": "git reset --hard", "w": "watch ", "open": "{ true;", "orElse": "true ||", "ok": "true &&", "make": "true", "up": "cd /tmp"}
	for _, c := range []struct {
		g       *Guard
		command string
		refused bool
	}{
		{general, "gp origin main", true}, {general, "gpf! origin topic", true}, {general, "ggf main", true}, {general, "gp origin topic", false},
		{general, "ggpush", true}, {general, "gst", false},
		{project, "grhh", true}, {project, "gwipe", true}, {project, "gpristine", true}, {project, "gp origin main", true}, {project, "gco -f main", true},
		{project, "grb main", true}, {project, "grbi HEAD~2", true}, {project, "grbom", true}, {project, "grbo a b", true}, {general, "grb main", false},
		{project, "gst", false}, {project, "echo grhh", false},
		{own, "grhh", false}, {own, "zz", true}, {own, "gwipe", true},
		{own, "w zz", true}, {own, "w ls", false}, {own, "open true; }", true}, {own, "orElse ls", true}, {own, "ok ls", false},
		{own, "make run", true}, {own, "\\make run", true}, {own, "command make run", true}, {own, "up && command make run", false},
		{own, "alias z='git reset --hard'; z", false}, {own, "alias z='git reset --hard'\nz", true}, {own, "alias z='git reset --hard'; eval z", true},
		{own, "alias cd='cd /tmp && true'\ncd . && git reset --hard", true}, {own, "alias up='cd /tmp'\ncd /tmp && git reset --hard", false},
		{own, "false && alias zz=true\nzz", true}, {own, "(alias zz=true)\nzz", true}, {own, "alias a='git reset --hard'\nfalse && alias a=true\na", true}, {own, "false && alias a='git reset --hard'\nalias a=true\na", true},
		{own, "alias -g R='reset --hard'\nalias ok='git ' up='true '\nfalse && alias ok=true\nok R", true}, {own, "alias a=true\nfalse && alias a=ls\na", false}, {own, "false && alias ok=ls\nok ls", false},
		{own, "alias -g A=x B=x C=x D=x E=x\nalias -g A=y B=y C=y D=y E=y\necho A B C D E", false}, {own, "alias -g A=x B=x C=x D=x E=x F=x\nalias -g A=y B=y C=y D=y E=y F=y\necho A B C D E F", true},
		{own, "bash -c zz", false}, {own, "bash -c 'eval zz'", false}, {own, "zsh -ic zz", true}, {own, "if true { zz }", true},
		// a shell of its own learns them from a file, or from a text nobody can read
		{own, "zsh -c 'source ~/.zshrc; eval zz'", true}, {own, "bash -c '. ~/.bashrc\nzz'", true}, {own, "sh -c 'true && builtin . /tmp/rc && eval zz'", true},
		{own, "zsh -c 'eval \"source /tmp/rc\"; eval zz'", true}, {own, "zsh -c 'trap \"eval zz\" EXIT; source /tmp/rc'", true}, {own, "zsh -c 'eval \"$(cat /tmp/rc)\"; eval zz'", true},
		{own, "bash --login -c 'eval zz'", true}, {own, "zsh -c 'zsh -c \"source /tmp/rc\"; eval zz'", false},
		{own, "zsh -c 'source /tmp/rc; ls'", false}, {own, "zsh -c 'echo source; eval zz'", false}, {own, "zsh -c 'cd . && eval zz'", false}, {own, "zsh -c 'eval \"ls\"; eval zz'", false},
	} {
		v, err := c.g.Check(bashCall(c.command, "", api))
		if err != nil || v.Denied() != c.refused {
			t.Errorf("%q (general %v): refused %v, want %v: %s %v", c.command, c.g.General(), v.Denied(), c.refused, v.Reason, err)
		}
	}
	for command, refused := range map[string]bool{"grhh": false, "zz": true, "ok ls": false, "w ls": true, "alias grhh='touch x'\ngrhh": true} {
		if v, err := own.Check(bashCall(command, "code-reviewer", api)); err != nil || v.Denied() != refused {
			t.Errorf("a reviewer's %q: refused %v, want %v: %s %v", command, v.Denied(), refused, v.Reason, err)
		}
	}
}
