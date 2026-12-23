package config

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// Orchestrator registers one project whose main session gets the session
// brief. StateFile is relative to the project folder; ProductionRepos are
// the repo names a merge, push or deploy line must never be lifted for.
type Orchestrator struct {
	StateFile       string   `json:"state_file"`
	ProductionRepos []string `json:"production_repos,omitempty"`
}

// Orchestrator finds slug's registration whatever its case: the hook's
// slug keeps the folder's case, and Validate refuses keys that fold together.
func (h Hook) Orchestrator(slug string) (string, Orchestrator, bool) {
	for k, o := range h.Orchestrators {
		if strings.EqualFold(k, slug) {
			return k, o, true
		}
	}
	return "", Orchestrator{}, false
}

var repoNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func validOrchestrators(m map[string]Orchestrator) []error {
	var errs []error
	for _, slug := range sortedKeys(m) {
		o := m[slug]
		if !ValidSlug(slug) {
			errs = append(errs, fmt.Errorf("orchestrator: bad project name %q", slug))
		}
		if !localPath(o.StateFile) {
			errs = append(errs, fmt.Errorf("orchestrator.%s.state_file: %q, want a path inside the project folder", slug, o.StateFile))
		}
		for _, r := range o.ProductionRepos {
			if !repoNameRe.MatchString(r) {
				errs = append(errs, fmt.Errorf("orchestrator.%s.production_repos: bad repo name %q", slug, r))
			}
		}
	}
	return append(errs, foldDuplicates("orchestrator", sortedKeys(m))...)
}

// localPath is a clean relative path that stays inside its base.
func localPath(p string) bool {
	return cacheSafe(p, 1024) && filepath.IsLocal(p) && filepath.Clean(p) == p
}
