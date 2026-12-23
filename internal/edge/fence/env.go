package fence

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Folders of a start, below Run.
func (s Spec) FakeHome() string   { return filepath.Join(s.Run, "home") }
func (s Spec) Temp() string       { return filepath.Join(s.Run, "tmp") }
func (s Spec) ClaudeHome() string { return filepath.Join(s.Run, "claude") }

// Env is the whole environment of the fenced process, built from nothing:
// no variable of the caller reaches it. login is the lane's Claude token,
// given only to a role that runs a session.
func (s Spec) Env(login string) []string {
	proxy := fmt.Sprintf("http://127.0.0.1:%d", s.Proxy)
	env := []string{
		"PATH=" + strings.Join(append(append([]string{}, s.Path...), SystemPath), ":"),
		"HOME=" + s.FakeHome(),
		"TMPDIR=" + s.Temp(),
		"CLAUDE_CONFIG_DIR=" + s.ClaudeHome(),
		// Or Claude Code writes to /tmp/claude-<uid>, a folder every other
		// session of the user shares.
		"CLAUDE_CODE_TMPDIR=" + s.Temp(),
		"HTTPS_PROXY=" + proxy,
		"HTTP_PROXY=" + proxy,
		"NO_PROXY=127.0.0.1,localhost",
		// Of this start alone: npm takes a cache entry for a lock file that names
		// no integrity, and a package an earlier start ran could have left one.
		"npm_config_cache=" + filepath.Join(s.Run, "npm"),
		"PLAYWRIGHT_BROWSERS_PATH=" + filepath.Join(s.Cache, browsersDir),
		fmt.Sprintf("PORT=%d", s.Ports.First),
		"ULTRON_PORTS=" + s.Ports.String(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"ULTRON_OFF=1",
		"DISABLE_AUTOUPDATER=1",
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"CLAUDE_CODE_SUBPROCESS_ENV_SCRUB=1",
		"CI=1",
		"TERM=dumb",
	}
	author := s.Author
	if grants[s.Role].web { // it commits nothing, and what it knows it can send out
		author = Author{}
	}
	if author.Name != "" {
		env = append(env, "GIT_AUTHOR_NAME="+author.Name, "GIT_COMMITTER_NAME="+author.Name)
	}
	if author.Email != "" {
		env = append(env, "GIT_AUTHOR_EMAIL="+author.Email, "GIT_COMMITTER_EMAIL="+author.Email)
	}
	if s.Role == RoleLive { // the relay to the site: plain http, on the proxy's port
		env = append(env, "SMOKE_URL="+proxy+"/", "SMOKE_WALK=light")
	}
	if login != "" && grants[s.Role].login {
		env = append(env, "CLAUDE_CODE_OAUTH_TOKEN="+login)
	}
	return env
}

// EnvNames is every variable Env may set: the allowlist.
var EnvNames = []string{"PATH", "HOME", "TMPDIR", "CLAUDE_CONFIG_DIR", "CLAUDE_CODE_TMPDIR", "CLAUDE_CODE_OAUTH_TOKEN",
	"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "npm_config_cache", "PLAYWRIGHT_BROWSERS_PATH", "PORT", "ULTRON_PORTS",
	"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM",
	"ULTRON_OFF", "DISABLE_AUTOUPDATER", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "CLAUDE_CODE_SUBPROCESS_ENV_SCRUB", "CI", "TERM", "SMOKE_URL", "SMOKE_WALK"}
