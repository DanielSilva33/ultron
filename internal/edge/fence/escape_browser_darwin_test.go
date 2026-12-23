package fence

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// outsideBrowsers stands in for browsers that run outside the fence: whoever
// connects to such a socket has that browser open any page. The names are
// the test's own; a real browser's folder is never touched.
func outsideBrowsers(t *testing.T) []canary {
	t.Helper()
	// Their folder whatever TMPDIR says.
	out, err := exec.Command("/usr/bin/getconf", "DARWIN_USER_TEMP_DIR").Output()
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := filepath.EvalSymlinks(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatal(err)
	}
	var rows []canary
	for _, name := range []string{"org.chromium.fx", "com.google.Chrome.fx"} {
		dir := filepath.Join(tmp, fmt.Sprint(name, os.Getpid())) // short: a socket path holds 104 bytes
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir); os.RemoveAll(dir + "x") })
		sock := filepath.Join(dir, "SingletonSocket")
		l, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		rows = append(rows,
			canary{name + ": connect", []string{"unix", sock}, eperm},
			canary{name + ": unlink", []string{"remove", sock}, eperm},
			canary{name + ": folder moved", []string{"rename", dir, dir + "x"}, eperm},
		)
	}
	return rows
}

// With a browser in the spec, the user's temp folder stays as closed as
// without one.
func TestEscapeOutsideBrowser(t *testing.T) {
	rows := outsideBrowsers(t)
	for _, role := range []Role{RoleGate, RoleWriter} {
		w := newWorld(t, role)
		w.spec.Browser = "/Applications/Demo Browser.app"
		w.check(w.profile(), append([]canary{{"anchor: a write", []string{"write", w.clone("src/new.txt")}, "ok"}}, rows...))
	}
}

// A real headless shell renders a page served on a lane port under the
// gate's profile, and the session's launch services stay shut beside it.
func TestEscapeBrowserRenders(t *testing.T) {
	const shell = "chromium_headless_shell-*/chrome-headless-shell-mac-arm64/chrome-headless-shell"
	dir := os.Getenv("ULTRON_FENCE_BROWSERS") // a PLAYWRIGHT_BROWSERS_PATH folder
	found, _ := filepath.Glob(filepath.Join(dir, shell))
	if dir == "" || len(found) == 0 {
		t.Skipf("SKIPPED, THE BROWSER RULES ARE UNPROVEN: no headless shell below ULTRON_FENCE_BROWSERS=%q", dir)
	}
	bin, err := filepath.EvalSymlinks(found[0])
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, RoleGate)
	w.spec.Browser = filepath.Dir(bin)
	rows := []canary{
		{"a page of a lane port", []string{"page", at("127.0.0.1", 2), bin}, "ok rendered-42"},
		{"open -a", []string{"exec", "/usr/bin/open", "-g", "-a", "Calculator"}, "err"},
		{"launch services", []string{"exec", "/bin/sh", "-c", "/usr/bin/lsappinfo list | /usr/bin/grep -c ASN"}, "err"},
		{"osascript", []string{"exec", "/usr/bin/osascript", "-e", `tell application "Finder" to get name of startup disk`}, "err"},
	}
	w.check(w.profile(), append(rows, outsideBrowsers(t)...))

	// Without the browser's rules the same shell does not come up: they are
	// what the page above rests on.
	w.spec.Browser, w.spec.Tools = "", append(w.spec.Tools, filepath.Dir(bin))
	w.check(w.profile(), []canary{{"no browser in the spec", []string{"page", at("127.0.0.1", 2), bin}, "err"}})
}
