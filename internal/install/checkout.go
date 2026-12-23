package install

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/DanielSilva33/ultron/internal/card"
)

// git runs card.PrivateGit in dir: nothing the repository's writers keep
// outside the commit runs or changes a file, and a fetch is from local
// paths only.
func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd, err := card.PrivateGit(ctx, dir, "file", args...)
	if err != nil {
		return "", err
	}
	return output(grouped(cmd))
}

// checkout writes the files of commit sha to dst, a new folder. They come
// through a repository made here: the fetch names each object by the hash
// of the bytes it received, so they are the ones sha names or it fails. The
// writers' info/attributes, filter drivers, grafts and index stay behind.
func checkout(ctx context.Context, repo, sha, dst string) error {
	store, err := git(ctx, repo, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	if err := os.Mkdir(dst, 0o755); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"init", "-q", "--template=", "--initial-branch=main", "."},
		{"fetch", "-q", "--depth=1", "--no-tags", "--no-recurse-submodules", "--no-write-fetch-head", store, sha},
		{"checkout", "-q", "--detach", sha},
	} {
		if _, err := git(ctx, dst, args...); err != nil {
			return err
		}
	}
	return os.RemoveAll(filepath.Join(dst, ".git"))
}

// goBuild is `go build` with no setting from the caller's environment or
// `go env -w` but where the caches are: a -toolexec or -overlay there would
// put other code under the commit's name.
func goBuild(ctx context.Context, args ...string) *exec.Cmd {
	cmd := command(ctx, "go", append([]string{"build"}, args...)...)
	cmd.Env = append(without("GO", "CGO_", "CC=", "CXX="), "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=auto")
	for _, k := range []string{"GOPATH", "GOCACHE", "GOMODCACHE", "GOTMPDIR", "GOMAXPROCS"} {
		if v := os.Getenv(k); v != "" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	return cmd
}

// without is the environment minus the variables with one of the prefixes.
func without(prefixes ...string) []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(kv, p) })
	})
}
