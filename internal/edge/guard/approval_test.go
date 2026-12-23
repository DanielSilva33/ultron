package guard

import (
	"encoding/json"
	"testing"
)

// While the rules cannot be believed a call may look, and nothing that looks
// may start another program or write.
func TestLookOnly(t *testing.T) {
	r, err := lookOnly("locked")
	if err != nil {
		t.Fatal(err)
	}
	g, err := New(r, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for command, may := range map[string]bool{
		"ls -la && git status --short": true, "cd /tmp && git log -3 | head": true, "cat go.mod | grep x; wc -l go.sum": true,
		"grep -rn --exclude='.env*' x src 2>/dev/null": true, "/bin/ls": true, "find . -name '*.go'": true, "git -C /tmp/w diff HEAD~1": true,
		"cat .env": false, "echo x > y": false, "ls | tee y": false, "rm x": false, "git commit -m x": false, "git push origin feat": false,
		"git branch -D x": false, "git -c core.fsmonitor=/tmp/x status": false, "git --git-dir=/tmp/x log": false, "git diff --ext-diff": false,
		"git diff --output=x": false, "GIT_EXTERNAL_DIFF=/tmp/x git diff": false, "PATH=/tmp/x; ls": false, "export PATH=/tmp/x; ls": false,
		"/tmp/x/ls": false, "./ls": false, "find . -delete": false, "find . -exec rm {} +": false, "rg --pre /tmp/x y": false, "sort -o y x": false,
		"ls $(touch x)": false, "bash -c ls": true, "bash x.sh": false, "bash -c 'rm x'": false, "eval 'rm x'": false, "xargs rm < y": false, "ls() { touch x; }; ls": false,
		"trap 'rm x' EXIT": false, "sudo cat y": false, "ultron guard approve": false, "sed -i s/a/b/ y": false, "go test ./...": false, "$X y": false,
		"cat <(rm x)": false, "cat <<E\n$(rm x)\nE": false, "ls & rm x": false,
	} {
		b, _ := json.Marshal(map[string]any{"tool_name": "Bash", "tool_input": map[string]string{"command": command}, "cwd": g.Root})
		v, err := g.Check(b)
		if err != nil {
			t.Fatal(command, err)
		}
		if v.Denied() == may || v.Denied() && v.Reason != "locked" {
			t.Errorf("%q: refused %v (%q)", command, v.Denied(), v.Reason)
		}
	}
	for tool, may := range map[string]bool{"Read": true, "Grep": true, "Write": false, "Edit": false, "mcp__demo__list": false, "Unheard": false} {
		b, _ := json.Marshal(map[string]any{"tool_name": tool, "tool_input": map[string]string{"file_path": "/tmp/x"}})
		if v, err := g.Check(b); err != nil || v.Denied() == may {
			t.Errorf("%s: %v %v", tool, v, err)
		}
	}
	for _, input := range []string{`{}`, `{"command": 1}`, `{"Command": "ls"}`, `null`} {
		if _, err := g.Check([]byte(`{"tool_name":"Bash","tool_input":` + input + `}`)); err == nil {
			t.Errorf("%s was judged", input)
		}
	}
}
