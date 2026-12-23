package edge

import (
	"strings"
	"testing"
	"time"
)

func TestHookCmdHead(t *testing.T) {
	cases := map[string]string{
		"go test ./... -race":                          "go test",
		"cd /x && FOO=1 /a/b/demo-env DEMO-1 2 go vet": "demo-env go vet",
		`demo-env "$ITEM" $SLOT go test ./...`:         "demo-env go test",
		"demo-env go test ./... -race":                 "demo-env",
		"demo-env HUNTER2 canary9 x":                   "demo-env",
		"demo-env hunter2 9 x":                         "demo-env",
		"load-env TOKEN 10 hunter2canary":              "load-env",
		"demo-env P 3 retries go test":                 "demo-env",
		"demo-env ULTRON-32 1 go test ./...":           "demo-env go test",
		"git commit -m \"fix && stuff\"":               "git commit",
		"API_KEY=sk-live-123 curl https://x":           "curl",
		"echo hunter2-canary":                          "echo",
		"timeout 30 npm run build":                     "npm run",
		"env -i PATH=/bin make test":                   "make test",
		"docker compose -f deploy/compose.yaml up":     "docker compose",
		"python3 -c 'print(1)'":                        "python3",
		"$(cat secret) --flag":                         "?",
		"ls -la | head -5":                             "ls",
		"":                                             "",
		"git -C /x/y commit -qm m":                     "git commit",
		"git -c user.name=x --no-pager commit -m m":    "git commit",
		"env -u HOME make test":                        "make test",
		"sudo -u deploy -g staff systemctl restart x":  "systemctl restart",
		"nice -n 10 go build ./...":                    "go build",
		"timeout -s KILL -k 5 30 npm test":             "npm test",
		"caffeinate -t 600 make bench":                 "make bench",
		"sk-live-Zq8XvR2mN4pL7tK9wY3bC6dF --x":         "?",
		"/opt/bin/AKIAQWERTYUIOPASDFGHJ run":           "?",
		"git --git-dir=/x/.git log -1":                 "git log",
	}
	for in, want := range cases {
		if got := CmdHead(in); got != want {
			t.Errorf("CmdHead(%q) = %q, want %q", in, got, want)
		}
	}
}

// Nested demo-env calls are bounded and the head never exceeds 80 bytes.
func TestHookCmdHeadBounded(t *testing.T) {
	deep := strings.Repeat("demo-env DEMO-1 2 ", 100000) + "go test"
	done := make(chan string, 1)
	go func() { done <- CmdHead(deep) }()
	select {
	case h := <-done:
		if len(h) > 80 || !strings.HasPrefix(h, "demo-env") {
			t.Errorf("CmdHead(deep) = %q (%d bytes)", h, len(h))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CmdHead(deep) did not return")
	}
	long := "x" + strings.Repeat("a", 38) + " "
	if h := CmdHead("demo-env A-1 1 demo-env A-1 1 " + long + "run"); len(h) > 80 {
		t.Errorf("head of %d bytes: %q", len(h), h)
	}
}

func TestCdDir(t *testing.T) {
	for cmd, want := range map[string]string{
		"cd /a/wt && python3 x.py":             "/a/wt",
		"cd '/a/wt' && make":                   "/a/wt",
		"cd \"/a/wt/\"; go test ./...":         "/a/wt",
		"git -C /a/wt status --porcelain":      "/a/wt",
		"git -c x=y -C /a/wt log -1":           "/a/wt",
		"FOO=1 go vet && cd /a/wt && ls":       "/a/wt",
		"cd /a/wt && cd /b":                    "/a/wt",
		"git -C /a/wt status && cd /b":         "/a/wt",
		"cd wt && ls":                          "",
		"cd ~/code/wt":                         "",
		"cd $WT && ls":                         "",
		"cd /a/../etc":                         "",
		"cd /a/*":                              "",
		"cd /a/wt extra":                       "",
		"cd -":                                 "",
		"x=$(cd /a/wt; pwd) && ls":             "",
		"python3 - <<'X'\ncd /a/wt\nX":         "",
		"echo `cd /a/wt` && cd /a/wt":          "",
		"(cd /a/wt && make)":                   "",
		"git commit -m 'cd /a/wt'":             "",
		"git status -C /a/wt":                  "",
		"go test ./... -race":                  "",
		"":                                     "",
		"cd /a/wt\\ x && ls":                   "",
		"cd '/a/wt\" && ls":                    "",
		"cd \"/a/wt' x\"":                      "",
		"sudo cd /a/wt":                        "",
		"git -C":                               "",
		"cd /":                                 "/",
		"cd /a/wt/.":                           "",
		"cd /a//wt":                            "",
		"ls; cd '/a/b c'":                      "",
		"git --git-dir /x -C /a/wt status":     "/a/wt",
		"git --git-dir -C /a/wt status":        "",
		"cd /a/wt | tee /dev/null":             "/a/wt",
		"true || cd /a/wt":                     "/a/wt",
		"cd /a/wt > /dev/null":                 "",
		"cd /a/wt 2>/dev/null && python3 x.py": "",
		"cd /a>/b":                             "",
		"cd /a</b && ls":                       "",
		"cd /a(b)":                             "",
		"cd /a&b":                              "",
		"cd '/a|b'":                            "",
		"cd /a#b":                              "",
		"git -C /a>/b status":                  "",
	} {
		if got := CdDir(cmd); got != want {
			t.Errorf("CdDir(%q) = %q, want %q", cmd, got, want)
		}
	}
}
