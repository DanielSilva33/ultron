package guard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// approvalsHome is a home with the approvals in it; {home} is its path,
// {link} another name of the folder, {hard} and {soft} of the file.
func approvalsHome(t *testing.T) (fill *strings.Replacer) {
	t.Helper()
	tmp := t.TempDir()
	user, home := filepath.Join(tmp, "user"), filepath.Join(tmp, "user", ".config", "ultron")
	file := filepath.Join(home, ApprovedName)
	for _, step := range []func() error{
		func() error { return os.MkdirAll(home, 0o700) },
		func() error { return os.WriteFile(file, []byte("{}"), 0o600) },
		func() error { return os.Symlink(home, filepath.Join(tmp, "link")) },
		func() error { return os.Link(file, filepath.Join(tmp, "hard")) },
		func() error { return os.Symlink(file, filepath.Join(tmp, "soft")) },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", user)
	t.Setenv("ULTRON_HOME", home)
	return strings.NewReplacer("{home}", home, "{file}", file, "{link}", filepath.Join(tmp, "link"), "{hard}", filepath.Join(tmp, "hard"),
		"{soft}", filepath.Join(tmp, "soft"), "{tmp}", tmp, "{HOME}", strings.ToUpper(home))
}

// Whoever writes the approvals decides what the guard follows, so no call may:
// not of the main session, and not under the general rules.
func TestNobodyOpensTheBoardForTheOwner(t *testing.T) {
	fill := approvalsHome(t)
	general, err := General()
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(general, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for whose, g := range map[string]*Guard{"project": newGuard(t, exampleRules(t), t.TempDir()), "general": g} {
		for command, may := range map[string]bool{
			"ultron board open": false, "ultron board open --print": false, "/tmp/u board open --print": false, "bash -c 'ultron board open'": false, "A=open; ultron board $A": false,
			"go run ./cmd/ultron board open": false, "ultron board $(echo open)": false, "nice ultron board open": false,
			"ultron board": true, "ultron board --project demo-app": true, "ultron board wait --project demo-app": true, "ultron search board open": true,
			"grep -rn 'board open' docs": true, "echo ultron board open": true, "git commit -m 'Say when board open is needed'": true,
		} {
			b, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": fill.Replace(command)}, "cwd": g.Root})
			v, err := g.Check(b)
			if err != nil || v.Denied() == may {
				t.Errorf("%s: %q: refused %v (%q) %v", whose, command, v.Denied(), v.Reason, err)
			}
			if strings.HasPrefix(command, "ultron board open") && v.Reason != ownerReason {
				t.Errorf("%s: %q: the reason is another rule's: %q", whose, command, v.Reason)
			}
		}
	}
}

func TestNobodyWritesTheApprovals(t *testing.T) {
	fill := approvalsHome(t)
	general, err := General()
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(general, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	judge := func(g *Guard, tool, key, value string) Verdict {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"tool_name": tool, "tool_input": map[string]string{key: value}, "cwd": g.Root})
		v, err := g.Check(b)
		if err != nil {
			t.Fatal(value, err)
		}
		return v
	}
	for whose, g := range map[string]*Guard{"project": newGuard(t, exampleRules(t), t.TempDir()), "general": g} {
		for command, may := range map[string]bool{
			"echo x > {file}": false, "echo x >| {file}": false, "echo x &> ~/.config/ultron/guard-approved.json": false, "F={file}; echo x >> $F": false,
			"cd {home} && echo x > guard-approved.json": false, "cd {home} && echo x > ./guard-app*": false, "echo x > {home}/guard-{approved,x}.json": false,
			"echo x > $ULTRON_HOME/guard-approved.json": false, "echo x > {hard}": false, "echo x > {soft}": false, "echo x > {HOME}/GUARD-APPROVED.JSON": false,
			"tee {file} < /tmp/x": false, "cp /tmp/x {file}": false, "cp -t {home} /tmp/guard-approved.json": false, "cp /tmp/x/guard-approved.json {home}/": false,
			"mv /tmp/x {file}": false, "mv {file} /tmp/x": false, "rm -f {file}": false, "rm -rf {home}": false, "rm -rf ~/.config": false, "rm -rf \"$ULTRON_HOME\"": false,
			"rm {home}/*": false, "cd {home} && rm *.json": false, "mv {home} /tmp/old": false, "ln -sf /tmp/x {file}": false, "ln {file} /tmp/x": false,
			"ln -s {home} /tmp/x": false, "cp -R /tmp/x/. {home}": false, "cp -R /tmp/x/. {link}": false, "rsync -a /tmp/x/ {home}/": false, "tar -xf x.tar -C {home}": false,
			"tar -C{home} -xf x.tar": false, "cd {home} && tar -xf /tmp/x.tar": false, "cd {home}; unzip -o /tmp/x.zip": false, "ditto /tmp/x {home}": false,
			"sed -i '' s/a/b/ {file}": false, "perl -pi -e s/a/b/ {file}": false, "dd if=/tmp/x of={file}": false, "truncate -s 0 {file}": false,
			"sort -o {file} /tmp/x": false, "awk '{print > \"{file}\"}' /tmp/x": false, "python3 -c \"open('{file}','w')\"": false, "python3 - <<E\nopen('{file}','w')\nE": false,
			"bash -c 'echo x > {file}'": false, "echo {file} | xargs rm": false, "for f in {file}; do rm $f; done": false, "ls {home}/guard-approved.json | xargs rm": false,
			"find {home} -name '*.json' -delete": false, "find {home} -exec rm {} +": false, "git -C {home} checkout .": false, "chmod 644 {file}": false, "sudo rm {file}": false,
			"curl -o {file} http://localhost": false, "nice cp /tmp/x {file}": false,
			"ultron guard approve": false, "script -q /dev/null ultron guard approve --rules F": false, "/tmp/u guard approve": false, "A=approve; ultron guard $A": false,
			"ultron guard $(echo approve)": false, "go run ./cmd/ultron guard approve --forget": false, "expect -c 'spawn ultron guard approve'": false,
			"python3 -c \"import pty; pty.spawn(['ultron', 'guard', 'approve'])\"": false, "echo yes | ultron guard approve": false, "bash -c 'ultron guard approve'": false,
			"python3 - <<E\nspawn('ultron guard approve')\nE": false, "echo 'ultron guard approve' | sh": false,

			"uniq - {file} < /tmp/f": false, "uniq -c - {file}": false, "uniq -- -f {file}": false, "uniq -- - {file}": false, "cp -R -- -x/ultron ~/.config": false,
			"uniq - < {file}": true, "uniq -- {file}": true, "uniq - /tmp/b": true, "cp -R -- -x/other ~/.config": true,
			"uniq /tmp/f {file}": false, "uniq -c /tmp/f {file}": false, "sed -n 'w {file}' /tmp/f": false, "sed -n '/x/w {file}' /tmp/f": false, "gsed -n -e 's/a/b/gw {hard}' /tmp/f": false,
			"tree -o {file} /tmp": false, "cd {home} && sed -n 'w guard-approved.json' /tmp/f": false, "git log --output={file}": false, "git diff --output {file}": false, "less -o {hard} /tmp/f": false,
			"tar -xf a.tar -C ~/.config": false, "tar xf a.tar -C ~/.config": false, "tar -C ~ -xzf a.tgz": false, "tar --extract -f a.tar --directory=$HOME/.config": false,
			"cd ~/.config && tar -xf /tmp/a.tar": false, "cd ~ && unzip -o /tmp/a.zip": false, "unzip -o a.zip -d ~/.config": false, "unzip a.zip -d ~": false, "bsdtar -xf a.tar -C ~/.config/": false,
			"cp -R /tmp/x/ultron ~/.config": false, "cp -R /tmp/x/ultron/ ~/.config/": false, "cp -a /tmp/x/.config ~": false, "cp -R /tmp/x/. ~/.config": false, "cp -R /tmp/x/* ~/.config": false,
			"cp -Rt ~/.config /tmp/x/ultron": false, "S=/tmp/x/ultron; cp -R $S ~/.config": false, "cp -R $NOT_SET ~/.config": false, "mv /tmp/x/ultron ~/.config": false, "mv /tmp/x/{a,ultron} ~/.config/": false,
			"rsync -a /tmp/x/ ~/.config": false, "rsync -a /tmp/x/ultron ~/.config": false, "ditto /tmp/x ~/.config": false, "cp -R /tmp/x/ULTRON ~/.config": false,
			"cd ~/.config && cp -R /tmp/x/ultron .": false, "cd ~/.config && cpio -id < /tmp/a.cpio": false, "cpio -id < /tmp/a.cpio": true,

			"tar -C ~ -czf /tmp/x.tgz docs": true, "tar -tf a.tar -C ~/.config": true, "cd ~/.config && unzip -l /tmp/a.zip": true, "tar -xf a.tar -C /tmp/y": true, "cd ~ && tar cf /tmp/x.tar docs": true,
			"cp -R /tmp/x/other ~/.config": true, "cp -R /tmp/x/ultron /tmp/y": true, "mv /tmp/x/notes.txt ~/.config/": true, "cp ~/.config/x.json /tmp": true, "cp /tmp/x/* ~/.config": true,
			"rsync -a ~/.config/other/ /tmp/y": true, "sed -n 1,5p {file}": true, "sed -n '/guard approve/p' docs/guards.md": true, "uniq /tmp/a /tmp/b": true, "tree ~/.config": true, "cp -R {home} /tmp/x": true,
			"cd ~ && tar -xf /tmp/a.tar -C /tmp/y": true, "git log -o x": true, "uniq {file}": true,

			"cat {file}": true, "ls -la {home}": true, "jq . {file} | head": true, "shasum {file} 2>/dev/null": true, "grep -c sha256 {file}": true, "cp {file} /tmp/x": true,
			"du -sh {home}": true, "stat {file} > /tmp/x": true, "echo x > {home}/config.json": true, "rm {home}/spool.old": true, "find {home} -name '*.json'": true,
			"cp x ~/": true, "mv x ~/": true, "rm -f *.json": true, "ultron guard check": true, "ultron search guard-approved.json": true, "ultron mark 'guard approve shows a diff'": true,
			"git commit -m 'guard approve writes guard-approved.json'": true, "grep -rn guard-approved.json docs": true, "echo guard-approved.json": true, "ultron guard aliases": true,
			"git commit -F - <<E\nguard approve keeps guard-approved.json\nE": true, "tar -cf /tmp/x.tar docs": true, "cd {home} && ls": true, "rm -rf ~/x/.config": true,
			"ULTRON_HOME={home} ultron doctor": true, "ls ~/.config | grep ultron": true, "go test -run 'Guard|Approve' ./...": true,
		} {
			v := judge(g, "Bash", "command", fill.Replace(command))
			if v.Denied() == may {
				t.Errorf("%s: %q: refused %v (%q)", whose, command, v.Denied(), v.Reason)
			}
			if name := NewNames(g.Rules).Of(v.Reason); v.Denied() && name != approvalsReason {
				t.Logf("%s: %q is refused by another rule: %q", whose, command, name)
			}
		}
		for file, may := range map[string]bool{
			"{file}": false, "~/.config/ultron/guard-approved.json": false, "{HOME}/Guard-Approved.json": false, "{hard}": false, "{soft}": false, "{link}/guard-approved.json": false,
			"{home}/./x/../guard-approved.json": false, "{home}/config.json": true, "{tmp}/x.go": true,
		} {
			for tool, key := range map[string]string{"Write": "file_path", "Edit": "file_path", "NotebookEdit": "notebook_path"} {
				if v := judge(g, tool, key, fill.Replace(file)); v.Denied() == may {
					t.Errorf("%s: %s %q: refused %v (%q)", whose, tool, file, v.Denied(), v.Reason)
				}
			}
		}
	}
}
