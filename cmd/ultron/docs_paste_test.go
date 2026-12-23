package main

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

var (
	shellFence = regexp.MustCompile("^\\s*(?:```+|~~~+)\\s*(?:sh|bash|zsh|shell|console)\\b")
	quoted     = regexp.MustCompile(`'[^']*'|"(?:\\.|[^"\\])*"`)
	hashWord   = regexp.MustCompile(`(?:^|\s)#`)
)

// pastedComments names every line of a shell block that has a comment. The
// interactive zsh of macOS has no comments: "# ready" is two more arguments.
func pastedComments(name, doc string) (blocks int, bad []string) {
	fence := ""
	for i, l := range strings.Split(doc, "\n") {
		switch in := strings.TrimLeft(l, " \t"); {
		case fence == "" && shellFence.MatchString(l):
			fence = in[:3]
			blocks++
		case fence != "" && strings.HasPrefix(in, fence):
			fence = ""
		case fence != "" && hashWord.MatchString(quoted.ReplaceAllString(l, "q")):
			bad = append(bad, fmt.Sprintf("%s:%d: %s", name, i+1, in))
		}
	}
	return blocks, bad
}

func TestDocsHaveNoCommentToPaste(t *testing.T) {
	blocks := 0
	for _, f := range trackedFiles(t) {
		if !strings.HasSuffix(f.name, ".md") {
			continue
		}
		n, bad := pastedComments(f.name, f.text)
		blocks += n
		for _, b := range bad {
			t.Errorf("say it beside the block, not in it: %.160s", b)
		}
	}
	if blocks < 20 {
		t.Errorf("only %d shell blocks read", blocks)
	}
}

func TestDocsPastedCommentsAreSeen(t *testing.T) {
	const f = "```"
	for doc, want := range map[string]int{
		f + "sh\nultron runs  # wait\n" + f:                       1,
		f + "bash\n# first\nultron runs\n" + f:                    1,
		"- a list\n\n  ~~~zsh\n  ultron runs\t#1\n  ~~~\n# Title": 1,
		f + "sh\necho \"it's\" # one\n" + f:                       1,
		f + "sh\nultron get a.md#rotate\n" + f + "\n# Title":      0,
		f + "sh\necho \"# a heading\" '# b' $#\n" + f:             0,
		f + "markdown\n## Ultron\n" + f:                           0,
	} {
		if _, bad := pastedComments("x.md", doc); len(bad) != want {
			t.Errorf("%q: %q, want %d", doc, bad, want)
		}
	}
}
