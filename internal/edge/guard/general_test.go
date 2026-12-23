package guard

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const generalRefuses = `
cat .env
grep -r KEY config/.env.local
cat .e*
git filter-branch --all
git -C sub filter-repo --path x
git-filter-repo --path x
g=git; $g filter-branch
git reflog expire --all
git gc --prune=now
git push origin main
git push origin HEAD:main
git push origin feat:refs/heads/Master
git push -u upstream release/1.2
git push --force origin feat
git push -fu origin feat
git push --force-with-lease=feat origin feat
git push origin +feat
git push origin :feat
git push --delete origin feat
git push --mirror
git push --all origin
git push
git push origin
git push origin HEAD
git push -o ci.skip origin
git push origin "$(git branch --show-current)"
git push origin 'refs/heads/*'
git push origin feat main
D=main; git push origin $D
true && git -C sub push origin main
git -c alias.p=push p origin main
sh -c 'git push origin main'
node --env-file=.env x.js
node --env-file=.env -p process.env
echo .env | xargs cat
echo .env | cat $(cat)
cat $(echo .env)
cp .env .env.example
cp .env.example .env .env.local
cp .env x
cp -t . .env
cp .env.example .env; cat .env
cp .env.example .env
cp -v .env.example .env
cp -f .env.example .env
cp -nf .env.example .env
cp -n -f .env.example .env
cp -ni .env.example .env
cp -n .env.example .env -i
git check-ignore .env && cat .env
git check-ignore --stdin < .env
git check-ignore .env | xargs cat
jq . .env
jq -f .env x.json
jq -n --rawfile a .env x.json
jq --slurpfile a .env . x.json
jq -L .env . x.json
jq .env .env
jq .env -f x.json
{ echo .env; } | xargs cat
(git check-ignore .env) | xargs cat
git check-ignore .env > l; xargs cat < l
echo .env > l; xargs cat < l
for i in 1; do echo .env >> .gitignore; done; cat .env
jq .env package.json .env.local
grep -rhn 'git push origin main' docs | sh
grep -rhn 'git push origin main' docs | tee >(sh)
echo 'git push origin main' | sh
eval "$(grep -h 'git push origin main' docs)"
grep -h 'git push origin main' docs | xargs -I{} env {}
grep -h 'git push origin main' docs | while read -r l; do $l; done
rg --pre 'git push origin main' x docs
echo .env >> .gitignore | xargs cat
grep -rn x docs; git push origin main
grep "$(git push origin main)" docs`

const generalAllows = `
cat .env.example
cat .env.sample
git push origin feat
git push -u origin item/a-1
git push origin HEAD:feat
git push origin v1.2.3
git push --tags origin feat
git -C sub push fork main-menu
git reset --hard HEAD~1
git rebase main
git commit --amend -m x
git checkout -- .
git branch -D old
git gc
git reflog
git remote add fork https://example.com/x.git
git config user.name x
git --git-dir=sub/.git log
gh pr create --fill
gh api repos/x/y -X POST
rm -rf build
echo x > notes.txt
make run
docker compose up
go test ./...
echo .env >> .gitignore
printf '.env\n' >> .gitignore
git check-ignore .env
git check-ignore -v .env .env.local
git -C sub check-ignore -q .env
cp -n .env.example .env
cp -pn .env.example sub/.env
cp --no-clobber .env.example .env
cp -n .env.sample .env.local
jq .env package.json
jq -r .env.local package.json
jq -rc '.env' < package.json
grep -rn 'git push' docs
grep -rn "git push origin main" docs | head -3
rg 'git push --force' .
for w in a b; do p=x/$w; b=$(git -C $p status --short); done`

// pushFrom are pushes that name no branch: the branch the folder is on, and
// the config of its repository, decide.
var pushFrom = []struct {
	head, config, command string
	refused               bool
}{
	{"feat", "", "git push", false},
	{"feat", "", "git push -u origin HEAD", false},
	{"feat", "", "git push origin", false},
	{"feat", "", "cd . && git push", false},
	{"feat", "", "git -C . push", false},
	{"feat", "", "git add -A && git commit -m x && git push", false},
	{"feat", "", "git commit -m 'switch to checkout v2' && git push", false},
	{"feat", "[push]\n\tdefault = simple\n", "git push", false},
	{"feat", "[branch \"feat\"]\n\tmerge = refs/heads/main\n", "git push", false}, // simple: git itself refuses
	{"main", "", "git push", true},
	{"release/1", "", "git push origin HEAD", true},
	{"main", "", "git push origin", true},
	{"0123456789012345678901234567890123456789", "", "git push origin HEAD", true},
	{"feat", "", "git push --force", true},
	{"feat", "", "git push --force-with-lease", true},
	{"feat", "", "git -C elsewhere push", true},
	{"feat", "", "cd elsewhere && git push", true},
	{"feat", "", "cd $X && git push", true},
	{"feat", "", "git -C $X push", true},
	{"feat", "", "git checkout main && git push", true},
	{"feat", "", "git switch main; git push origin HEAD", true},
	{"feat", "", "(git checkout main) && git push", true},
	{"feat", "", "sh -c 'git checkout main'; git push", true},
	{"feat", "", "x=$(git switch main); git push", true},
	{"feat", "", "gh pr checkout 7 && git push", true},
	{"feat", "", "git config push.default matching; git push", true},
	{"feat", "", "git -c push.default=matching push", true},
	{"feat", "", "git --git-dir=/x/.git push", true},
	{"feat", "", "GIT_DIR=/x/.git git push", true},
	{"feat", "[push]\n\tdefault = upstream\n", "git push", true},
	{"feat", "[push]\n\tdefault = matching\n", "git push", true},
	{"feat", "[remote \"origin\"]\n\tpush = refs/heads/feat:refs/heads/main\n", "git push", true},
	{"feat", "[remote \"origin\"]\n\tmirror = true\n", "git push", true},
	{"feat", "[include]\n\tpath = other\n", "git push", true},
	{"feat", "[push]\n\tdefault = upstream\n", "git push origin HEAD", true},
	{"feat", "[remote \"origin\"]\n\tmirror = true\n", "git push origin HEAD", true},
	// A branch written alone goes to its upstream, or where remote.*.push says.
	{"feat", "[push]\n\tdefault = upstream\n", "git push origin feat", true},
	{"feat", "[push]\n\tdefault = tracking\n", "git push origin other", true},
	{"feat", "[remote \"origin\"]\n\tpush = refs/heads/feat:refs/heads/main\n", "git push origin feat", true},
	{"feat", "[include]\n\tpath = steers\n", "git push origin feat", true},
	{"feat", "[includeIf \"gitdir:/x\"]\n\tpath = steers\n", "git push origin feat", true},
	{"feat", "", "git -c push.default=upstream push origin feat", true},
	{"feat", "", "git -c remote.origin.push=refs/heads/feat:refs/heads/main push origin feat", true},
	{"feat", "[push]\n\tdefault = upstream\n", "git push origin feat:feat", false},
	{"feat", "[push]\n\tdefault = simple\n", "git push origin feat", false},
	{"feat", "[push]\n\tdefault = matching\n", "git push origin feat", false},
	{"feat", "[include]\n\tpath = plain\n", "git push origin feat", false},
	{"feat", "[include]\n\tpath = none\n", "git push origin feat", false},
	{"feat", "", "git -c color.ui=never push origin feat", false},
}

// Git itself: what the rule above keeps out.
func TestGitSendsABranchToItsUpstream(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=a", "-c", "user.email=a@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main", "w")
	git("init", "-q", "--bare", "there")
	in := func(args ...string) string { return git(append([]string{"-C", "w"}, args...)...) }
	in("commit", "-q", "--allow-empty", "-m", "one")
	in("remote", "add", "origin", filepath.Join(dir, "there"))
	in("push", "-q", "origin", "main:main")
	in("fetch", "-q")
	in("checkout", "-q", "-b", "feat", "--track", "origin/main")
	in("commit", "-q", "--allow-empty", "-m", "two")
	in("config", "push.default", "upstream")
	in("push", "-q", "origin", "feat")
	if main, feat := git("-C", "there", "rev-parse", "main"), in("rev-parse", "feat"); main != feat {
		t.Skipf("this git sends feat elsewhere: main is %s, feat %s", main, feat)
	}
}

func TestAPushWithoutABranch(t *testing.T) {
	r, err := General()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	names := NewNames(r)
	write := func(file, text string) {
		t.Helper()
		if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), os.WriteFile(file, []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range pushFrom {
		head := c.head + "\n"
		if len(c.head) != 40 {
			head = "ref: refs/heads/" + head
		}
		for _, linked := range []bool{false, true} { // a worktree has its HEAD apart from the config
			root := t.TempDir()
			conf := filepath.Join(root, ".git")
			if linked {
				common := filepath.Join(t.TempDir(), "main", ".git")
				conf = common
				write(filepath.Join(common, "config"), c.config)
				write(filepath.Join(common, "HEAD"), "ref: refs/heads/main\n")
				write(filepath.Join(common, "worktrees", "w", "HEAD"), head)
				write(filepath.Join(common, "worktrees", "w", "commondir"), "../..\n")
				write(filepath.Join(root, ".git"), "gitdir: "+filepath.Join(common, "worktrees", "w")+"\n")
			} else {
				write(filepath.Join(root, ".git", "config"), c.config)
				write(filepath.Join(root, ".git", "HEAD"), head)
			}
			write(filepath.Join(conf, "steers"), "[push]\n\tdefault = upstream\n") // an include is read from the folder of its config
			write(filepath.Join(conf, "plain"), "[user]\n\tname = a\n")
			write(filepath.Join(root, "elsewhere", ".git", "HEAD"), "ref: refs/heads/main\n")
			g, err := New(r, root)
			if err != nil {
				t.Fatal(err)
			}
			v, err := g.Check(bashCall(c.command, "", root))
			if err != nil || v.Denied() != c.refused {
				t.Errorf("on %s, linked %v, %q: %q refused %v (%s) %v", c.head, linked, c.config, c.command, v.Denied(), v.Reason, err)
			}
			if v.Denied() && names.Of(v.Reason) == OtherRule {
				t.Errorf("%q: no name for %q", c.command, v.Reason)
			}
		}
	}
	// the rules of a project let an item branch go, but not to its upstream
	for config, refused := range map[string]bool{"": false, "[push]\n\tdefault = upstream\n": true} {
		root := t.TempDir()
		g := newGuard(t, exampleRules(t), root)
		write(filepath.Join(root, "demo-api", ".git", "config"), config)
		write(filepath.Join(root, "demo-api", ".git", "HEAD"), "ref: refs/heads/item/x\n")
		for command, may := range map[string]bool{"git -C demo-api push origin item/x": !refused, "git -C demo-api push origin item/x:item/x": true} {
			if v, err := g.Check(bashCall(command, "", root)); err != nil || v.Denied() == may {
				t.Errorf("%q with %q: %v %v", command, config, v, err)
			}
		}
	}
	// the owner's own config counts as well
	root := t.TempDir()
	write(filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/feat\n")
	write(filepath.Join(os.Getenv("HOME"), ".gitconfig"), "[Push] default=matching\n")
	g, err := New(r, root)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := g.Check(bashCall("git push", "", root)); err != nil || !v.Denied() {
		t.Errorf("push.default of the home: allowed, %v", err)
	}
}

// A project without rules of its own: secret files, rewritten history and
// pushes to a protected branch, for everyone alike, and nothing else.
func TestGeneralRules(t *testing.T) {
	r, err := General()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	g, err := New(r, root)
	if err != nil {
		t.Fatal(err)
	}
	names := NewNames(r)
	for commands, refused := range map[string]bool{generalRefuses: true, generalAllows: false} {
		for command := range strings.Lines(strings.TrimSpace(commands)) {
			for _, agent := range []string{"", "backend-dev"} {
				v, err := g.Check(bashCall(strings.TrimSpace(command), agent, root))
				if err != nil || v.Denied() != refused {
					t.Errorf("%q as %q: refused %v (%s) %v", command, agent, v.Denied(), v.Reason, err)
				}
				if v.Denied() && names.Of(v.Reason) == OtherRule {
					t.Errorf("%q: no name for %q", command, v.Reason)
				}
			}
		}
	}
	for file, want := range map[string]bool{".env": true, "a/.env.prod": true, ".env.example": false, "main.go": false, "/etc/x": false} {
		if !filepath.IsAbs(file) {
			file = filepath.Join(root, file)
		}
		for _, agent := range []string{"", "backend-dev"} {
			if v := g.write(call{who: agent, cwd: root}, file); v.Denied() != want {
				t.Errorf("write %s as %q: %q", file, agent, v.Reason)
			}
		}
	}
	for _, agent := range []string{"", "backend-dev"} {
		if s := g.mcp(call{who: agent}, "mcp__x__delete"); s != "" {
			t.Error(s)
		}
	}
}

// A project whose own rules are broken or behind a dead link is not a
// project without rules.
func TestLoadOrGeneral(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, ".claude", "guard.json")
	if r, err := LoadOrGeneral(file, root); err != nil || !r.general {
		t.Errorf("no file: %v", err)
	}
	gone := filepath.Join(root, "gone")
	if _, err := LoadOrGeneral(filepath.Join(gone, ".claude", "guard.json"), gone); err == nil {
		t.Error("a project folder that is not there got rules")
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere", file); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrGeneral(file, root); err == nil {
		t.Error("a dead link reads as no file")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, exampleRules(t), 0o644); err != nil {
		t.Fatal(err)
	}
	if r, err := LoadOrGeneral(file, root); err != nil || r.general {
		t.Errorf("its own rules: %v", err)
	}
	if err := os.WriteFile(file, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrGeneral(file, root); err == nil {
		t.Error("a broken file got the general rules")
	}
}
