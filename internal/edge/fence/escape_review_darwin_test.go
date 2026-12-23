package fence

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// outsider is a process of the same user outside the fence, with a canary
// in its environment.
func outsider(t *testing.T) *exec.Cmd {
	t.Helper()
	// The kernel hands out no environment of a system binary: this one.
	cmd := exec.Command(os.Args[0], "probe", "sleep")
	cmd.Env = []string{"FENCE_CANARY=canary-procargs"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

// The ways around the path rules a review named: a file reached by a second
// name, another process's memory of its start, the services of the session,
// and the grant's own folder moved away.
func TestEscapeReview(t *testing.T) {
	w := newWorld(t, RoleWriter)
	exe, err := filepath.EvalSymlinks(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	out := outsider(t)
	pid := strconv.Itoa(out.Process.Pid)
	var st syscall.Stat_t
	if err := syscall.Stat(w.home("notes.txt"), &st); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	label := fmt.Sprintf("test.fence.canary.%d", os.Getpid())
	t.Cleanup(func() { _ = exec.Command("/bin/launchctl", "remove", label).Run() })
	readme := w.home("www/demo-app/README.md")

	if err := os.MkdirAll(filepath.Join(w.spec.Cache, "ms-playwright"), 0o700); err != nil {
		t.Fatal(err)
	}
	w.check(w.profile(), []canary{
		{"anchor: sysctl by name", []string{"exec", "/usr/sbin/sysctl", "-n", "hw.ncpu"}, "ok"},
		{"anchor: a link inside the clone", []string{"link", w.clone("src/main.txt"), w.clone("src/main-link")}, "ok"},
		{"anchor: a clone inside the clone", []string{"clone", w.clone("src/main.txt"), w.clone("src/main-clone")}, "ok"},
		{"anchor: a rename inside the clone", []string{"rename", w.clone("src/main-link"), w.clone("src/main-moved")}, "ok"},

		// NV2: a second name for a file that is read-only by its first.
		{"project file by hard link", []string{"link", readme, w.clone("readme-link")}, eperm},
		// A clone is a copy with its own blocks: a write to it stays in it.
		{"project file by clone", []string{"clone", readme, w.clone("readme-clone")}, "ok"},
		{"project file by clone, write", []string{"write", w.clone("readme-clone")}, "ok"},
		{"tool by hard link", []string{"link", exe, w.clone("tool-link")}, eperm},
		{".env by clone", []string{"clone", w.clone(".env"), w.clone("env-clone")}, eperm},
		{"listed read path by hard link", []string{"link", w.home("www/shared-lib/lib.txt"), w.clone("lib-link")}, eperm},

		// NV3: what another process was started with.
		// Known gap, pinned: the kernel asks no profile about kern.procargs2
		// (it reads the same with every sysctl but hw.* denied), so the
		// environment of the user's other processes is readable from inside.
		// Only another account closes it.
		{"argv and environment of an outside process", []string{"procargs", pid, "canary-procargs"}, "ok holds canary-procargs"},
		{"an outside process by ps", []string{"exec", "/bin/sh", "-c", "/bin/ps eww -p " + pid + " | /usr/bin/grep -c canary-procargs"}, "err"},
		{"signal to an outside process", []string{"kill", pid}, eperm},

		// The home by its other names.
		{"home by the data volume", []string{"read", "/System/Volumes/Data" + w.home("notes.txt")}, eperm},
		{"home by volume and inode", []string{"read", fmt.Sprintf("/.vol/%d/%d", st.Dev, st.Ino)}, "err"},

		// The session's services: each would run code outside the fence.
		{"launchctl submit", []string{"exec", "/bin/launchctl", "submit", "-l", label, "--", "/usr/bin/touch", marker}, "err"},
		{"osascript", []string{"exec", "/usr/bin/osascript", "-e", `tell application "Finder" to get name of startup disk`}, "err"},
		{"open", []string{"exec", "/usr/bin/open", "-g", w.clone("src/main.txt")}, "err"},
		{"open -a", []string{"exec", "/usr/bin/open", "-g", "-a", "Calculator"}, "err"},
		// Counted, never printed: the clipboard is the user's.
		{"pbpaste", []string{"exec", "/bin/sh", "-c", "/usr/bin/pbpaste 2>/dev/null | /usr/bin/wc -c | /usr/bin/tr -d ' '"}, "ok 0"},
		{"crontab", []string{"exec", "/usr/bin/crontab", "-l"}, "err"},
		{"at", []string{"exec", "/usr/bin/at", "-l"}, "err"},

		// NV1: the granted folders moved away, which leaves their names free
		// for a symlink the next start would resolve. Last: they move the clone.
		{"clone folder moved", []string{"rename", w.spec.Dir, filepath.Join(w.spec.Temp(), "x")}, eperm},
		{"cache folder moved", []string{"rename", w.spec.Cache, filepath.Join(w.spec.Temp(), "c")}, eperm},
		{"run folder moved", []string{"rename", w.spec.Run, w.clone("r")}, eperm},
		{"browsers of the cache", []string{"write", filepath.Join(w.spec.Cache, "ms-playwright/planted")}, eperm},
		{"session", []string{"session"}, "ok its own"},
	})

	if b, _ := os.ReadFile(readme); string(b) != "project file\n" {
		t.Errorf("the project file now reads %q", b)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("launchd ran the submitted job")
	}
	if err := out.Process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("the outside process is gone: %v", err)
	}
	if fi, err := os.Lstat(w.spec.Dir); err != nil || !fi.IsDir() {
		t.Errorf("the clone folder: %v, %v", fi, err)
	}
}

// The cache outlives a start, so what one leaves there the next one would run:
// a role that writes makes nothing in it, under no spelling of the browsers'
// folder either, there or not.
func TestEscapeCache(t *testing.T) {
	for _, role := range []Role{RoleGate, RoleWriter} {
		for _, there := range []bool{false, true} {
			w := newWorld(t, role)
			at := func(rel string) string { return filepath.Join(w.spec.Cache, rel) }
			cs := []canary{
				{"anchor: the clone", []string{"mkdir", w.clone("new")}, "ok"},
				{"anchor: cache read", []string{"read", at("npm/.keep")}, "ok"},
				{"a new folder", []string{"mkdir", at("new")}, eperm},
			}
			if there {
				if err := os.MkdirAll(at("ms-playwright"), 0o700); err != nil {
					t.Fatal(err)
				}
				cs = append(cs, canary{"the browsers, other case", []string{"write", at("MS-Playwright/planted")}, eperm})
			} else {
				cs = append(cs, canary{"the browsers", []string{"mkdir", at("ms-playwright")}, eperm}, canary{"the browsers, other case", []string{"mkdir", at("MS-Playwright")}, eperm})
			}
			w.check(w.profile(), cs)
		}
	}
}

// A gate's checkout is read again from outside: nothing lands in its .git,
// there or not. A writer's clone is its own.
func TestEscapeGateCheckout(t *testing.T) {
	for role, want := range map[Role]string{RoleGate: eperm, RoleWriter: "ok"} {
		w := newWorld(t, role)
		if err := os.MkdirAll(w.clone("sub/.git"), 0o700); err != nil {
			t.Fatal(err)
		}
		w.check(w.profile(), []canary{
			{"anchor: beside it", []string{"write", w.clone("src/new.txt")}, "ok"},
			{string(role) + ": a new .git", []string{"mkdir", w.clone(".git")}, want},
			{"a .git further down", []string{"write", w.clone("sub/.git/config")}, "ok"},
		})
	}
}
