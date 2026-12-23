package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/deploy/launchd"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

// service is one launchd job of this home.
type service struct {
	label, plist, log string
	launchctl         func(...string) error

	want     []byte // the plist install writes
	edited   bool   // by somebody else
	homeless bool   // an older install wrote it without the HOME it needs
	older    bool   // or before the job ran at a login
	disabled bool
	off      bool // somebody stopped it, and nobody asks for it
	unsure   error
	write    bool
	start    bool
	enable   bool   // it runs, and the next login would leave it out
	unset    bool   // config.json has no block for it
	gone     bool   // an install put it here and somebody took its plist away
	named    bool   // by the owner, so a disabled one is enabled too
	reason   string // what the plan says of it
}

// waitFor is a variable so that no test waits for launchd.
var waitFor = time.Sleep

// jobNames are the jobs of every home; a lane has its own verb.
var jobNames = []string{"agent", "index", "backup"}

// loginHome is the home launchd gives a job, "" when nobody knows it. It is a
// variable so that a test can have another one.
var loginHome = func() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	return u.HomeDir
}

// inUserHome names the HOME of the install in a job that launchd would start
// in another one.
func inUserHome(job, userHome string) string {
	if login := loginHome(); login != "" && !config.SameDir(login, userHome) {
		return launchd.WithUserHome(job)
	}
	return job
}

func guiDomain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// disabledJobs is what launchd says of the jobs that somebody disabled. It is
// a variable so that no test reads this machine's.
var disabledJobs = func() (string, error) {
	out, err := exec.Command("/bin/launchctl", "print-disabled", guiDomain()).Output()
	return string(out), err
}

func serviceOf(userHome, slug, name string, launchctl func(...string) error) service {
	label := "dev." + slug + "." + name
	return service{label: label, launchctl: launchctl,
		plist: filepath.Join(userHome, "Library", "LaunchAgents", label+".plist"),
		log:   filepath.Join(userHome, "Library", "Logs", slug+"-"+strings.ReplaceAll(name, ".", "-")+".log")}
}

func (s service) target() string { return guiDomain() + "/" + s.label }

// loaded has an error where launchctl does not say it: a job may run then.
func (s service) loaded() (bool, error) { return isLoaded(s.launchctl, s.target()) }

func isLoaded(launchctl func(...string) error, target string) (bool, error) {
	err := launchctl("print", target)
	if notLoaded(err) || errors.Is(err, fs.ErrNotExist) { // no launchctl, no launchd
		return false, nil
	}
	return err == nil, err
}

func notLoaded(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == 113
}

// isDisabled reads `launchctl print-disabled`; before macOS 13 it says true.
func isDisabled(list, label string) bool {
	return regexp.MustCompile(`(?m)^\s*"` + regexp.QuoteMeta(label) + `" => (disabled|true)$`).MatchString(list)
}

// planServices looks at the three jobs of a home. A job that has nothing to
// do without its block of config.json is not set up without it. A job that is
// off was stopped by somebody: only a --start that names it starts it.
func planServices(home, userHome string, l install.Layout, launchctl func(...string) error, ask asked) ([]service, error) {
	u, uerr := config.LoadUser(home)
	list, lerr := disabledJobs() // unread, launchd refuses the start of one and the error says so
	placed := l.Placed()
	var all []service
	for _, j := range []struct {
		name, template, block string
		set                   bool
		when                  string
	}{
		{"agent", launchd.Agent, "", true, "runs from now on and after every login"},
		{"index", launchd.Index, "index", len(u.Index) > 0, "runs every 30 minutes"},
		{"backup", launchd.Backup, "backup", len(u.Backup) > 0, "runs now, at a login and every 6 hours, when a copy is due"},
	} {
		s := serviceOf(userHome, placeOf(home).Slug(), j.name, launchctl)
		var err error
		s.want, err = launchd.Fill(inUserHome(j.template, userHome), map[string]string{"__ULTRON_BIN__": l.Bin, "__HOME__": userHome, "__NAME__": placeOf(home).Slug(), "__ULTRON_HOME__": home,
			"__PATH__": filepath.Join(userHome, ".local", "bin") + ":/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin"})
		if err != nil {
			return nil, err
		}
		was, err := os.ReadFile(s.plist)
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		there := err == nil
		old := s.want
		if j.name == "backup" {
			old = atInterval(s.want)
		}
		s.homeless = there && (lacksHome(was, s.want) || lacksHome(was, old))
		s.older = there && samePlist(was, old) && !samePlist(was, s.want)
		s.edited = there && !s.homeless && !s.older && !samePlist(was, s.want)
		s.disabled, s.named = isDisabled(list, s.label), slices.Contains(ask.start, j.name)
		loaded, err := s.loaded()
		s.unsure = err
		off := "you stopped it"
		if s.disabled {
			off = "you disabled it"
		}
		off += ", it stays off; --start " + j.name + " starts it"
		switch {
		case !there && uerr != nil && j.block != "":
			s.reason = "not looked at: " + strings.ReplaceAll(uerr.Error(), "\n", "; ")
		case !there && !j.set:
			s.unset, s.reason = true, "not set up, config.json has no `"+j.block+"` block"
		case err != nil:
			s.reason = fmt.Sprintf("launchctl does not say whether it runs, it stays as it is: %v", err)
		case !s.named && (there && !loaded || !there && s.disabled):
			s.off, s.reason = true, off
			if s.homeless || s.older {
				s.write, s.reason = true, s.plist+s.olderWhy()+"; "+off
			} else if s.edited && ask.force {
				s.write, s.reason = true, s.plist+" is written again, what somebody changed in it is lost; "+off
			} else if s.edited {
				s.reason += ". Somebody changed " + s.plist + ", --force writes it again"
			}
		case !there && !s.named && slices.Contains(placed, j.name):
			s.off, s.gone = true, true
			s.reason = "you took " + s.plist + " away, it stays out; --start " + j.name + " puts it back"
		case !there:
			s.write, s.start, s.reason = true, true, "new, "+j.when
		case s.homeless || s.older:
			s.write, s.start, s.reason = true, true, s.plist+s.olderWhy()
			if s.disabled && !s.named { // as below
				s.off, s.start, s.reason = true, false, s.reason+"; "+off
			}
		case !s.edited && loaded:
			s.reason = "runs, it stays as it is"
		case !s.edited:
			s.start, s.reason = true, "you stopped it and --start names it, it "+j.when
		case ask.force:
			s.write, s.start, s.reason = true, true, s.plist+" is written again, what somebody changed in it is lost"
			if s.disabled && !s.named { // it runs until the write, and launchd takes it no more
				s.off, s.start, s.reason = true, false, s.reason+"; "+off
			}
		default:
			s.reason = "somebody changed " + s.plist + ", it stays as it is; --force writes it again"
			if s.start = !loaded; s.start {
				s.reason += ". You stopped it and --start names it, it " + j.when
			}
		}
		if s.enable = s.named && (s.disabled || lerr != nil) && loaded && !s.write; s.enable {
			why := "You disabled it"
			if lerr != nil {
				why = "launchctl does not say whether you disabled it"
			}
			s.reason += ". " + why + " and --start names it: it is enabled, so the next login starts it too"
		}
		all = append(all, s)
	}
	return all, nil
}

var (
	xmlComment = regexp.MustCompile(`(?s)<!--.*?-->`)
	xmlBlank   = regexp.MustCompile(`>\s+<`)
)

func (s service) olderWhy() string {
	if s.older {
		return ", of an older install, starts nothing at a login: it is written again"
	}
	return " does not name this home, an older install wrote it: it is written again"
}

var (
	plistHome  = regexp.MustCompile(`<key>HOME</key>\s*<string>[^<]*</string>`)
	plistLoad  = regexp.MustCompile(`<key>RunAtLoad</key>\s*<true/>`)
	plistIfDue = regexp.MustCompile(`<key>` + backupIfDue + `</key>\s*<string>1</string>`)
	plistEnv   = regexp.MustCompile(`<key>EnvironmentVariables</key>\s*<dict>\s*</dict>`)
)

// lacksHome says that was is want but for the HOME that want names.
func lacksHome(was, want []byte) bool {
	return plistHome.Match(want) && samePlist(was, plistEnv.ReplaceAll(plistHome.ReplaceAll(want, nil), nil))
}

// atInterval is the backup job of want as installs wrote it while it ran at
// its interval only.
func atInterval(want []byte) []byte {
	return plistLoad.ReplaceAll(plistIfDue.ReplaceAll(want, nil), []byte("<key>RunAtLoad</key><false/>"))
}

func samePlist(a, b []byte) bool {
	bare := func(b []byte) []byte {
		return bytes.TrimSpace(xmlBlank.ReplaceAll(xmlComment.ReplaceAll(b, nil), []byte("><")))
	}
	return bytes.Equal(bare(a), bare(b))
}

func (s service) apply(out io.Writer) error {
	if s.write {
		if err := s.end(); err != nil { // an older one of this label
			return err
		}
		for _, d := range []string{filepath.Dir(s.plist), filepath.Dir(s.log)} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				return err
			}
		}
		if err := os.WriteFile(s.plist+".new", s.want, 0o644); err != nil {
			return err
		}
		if err := os.Rename(s.plist+".new", s.plist); err != nil {
			return err
		}
	}
	if s.enable {
		if err := s.launchctl("enable", s.target()); err != nil {
			return fmt.Errorf("%s runs, and the next login does not start it: launchctl enable %s: %w", s.label, s.target(), err)
		}
		fmt.Fprintf(out, "service %s is enabled\n", s.label)
	}
	if !s.start {
		return nil
	}
	// launchd refuses a job that was disabled. It keeps every enable for good,
	// so one that never was is not enabled, nor one that nobody named.
	boot := []string{"bootstrap", guiDomain(), s.plist}
	err := s.launchctl(boot...)
	if err != nil && s.named && s.launchctl("enable", s.target()) == nil {
		err = s.launchctl(boot...)
	}
	if err != nil {
		hint := ""
		if !s.named {
			hint = "; if somebody disabled it, --start " + s.label[strings.LastIndex(s.label, ".")+1:] + " enables it"
		}
		return fmt.Errorf("%s does not run: launchctl %s: %w%s", s.label, strings.Join(boot, " "), err, hint)
	}
	fmt.Fprintf(out, "service %s runs, its log is %s\n", s.label, s.log)
	return nil
}

// end stops the job and waits until launchd has it no more: a bootstrap that
// comes too early fails.
func (s service) end() error {
	on, err := s.loaded()
	if err != nil {
		return s.unsaid(err)
	}
	if !on {
		return nil
	}
	err = s.launchctl("bootout", s.target()) // it fails too while the job takes its time
	for left := serviceEnds; ; left -= time.Second {
		if on, lerr := s.loaded(); !on && lerr == nil {
			return nil
		}
		if left <= 0 {
			return errors.Join(fmt.Errorf("%s still runs after %s: launchctl bootout %s", s.label, serviceEnds, s.target()), err)
		}
		waitFor(time.Second)
	}
}

func (s service) unsaid(err error) error { return unsaid(s.label, err) }

func unsaid(label string, err error) error {
	return fmt.Errorf("launchctl does not say whether %s runs: %w", label, err)
}
