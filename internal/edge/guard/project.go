package guard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var agentName = regexp.MustCompile(`(?m)^name:[ \t]*["']?([^"'\s]+)`)

// CheckProject compares the rules with the project folder. An agent without
// its role is judged as an agent of no role, so a reviewer whose name is
// misspelt could write; a rule about a checkout that is not there guards
// nothing.
func (g *Guard) CheckProject() error {
	var faults []error
	for _, c := range *g.Checkouts {
		if fi, err := os.Stat(g.top(c)); err != nil || !fi.IsDir() {
			faults = append(faults, fmt.Errorf("checkout %q is not a folder", c))
		}
	}
	files, err := filepath.Glob(filepath.Join(g.Root, ".claude", "agents", "*.md"))
	if err != nil {
		return err
	}
	agents := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		name := strings.TrimSuffix(filepath.Base(f), ".md")
		if m := agentName.FindSubmatch(b); m != nil {
			name = string(m[1])
		}
		agents[name] = true
		if _, ok := (*g.Roles)[name]; !ok {
			faults = append(faults, fmt.Errorf("agent %q (%s) has no role", name, filepath.Base(f)))
		}
	}
	for name := range *g.Roles {
		if len(files) > 0 && !agents[name] {
			faults = append(faults, fmt.Errorf("role %q has no agent file", name))
		}
	}
	return errors.Join(faults...)
}
