package research

import (
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The hook links this package and never calls it, so its start must cost
// nothing: a pattern compiles at first use.
func TestPackageStartCompilesNothing(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "GODEBUG=inittrace=1")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "init ") {
		t.Fatalf("no init trace: %v\n%.500s", err, out)
	}
	m := regexp.MustCompile(`init github.com/DanielSilva33/ultron/internal/edge/research @.* (\d+) allocs`).FindSubmatch(out)
	if m == nil {
		return // nothing to run at start
	}
	if n, _ := strconv.Atoi(string(m[1])); n > 100 {
		t.Errorf("the package's start takes %d allocations", n)
	}
}
