package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// initCmd writes config.json (from flags, or by asking on a terminal), then
// the tokens and DB passwords. An existing config is kept unless --force.
func initCmd(args []string) error {
	st, _ := os.Stdin.Stat()
	tty := st != nil && st.Mode()&os.ModeCharDevice != 0
	return runInit(args, os.Stdin, tty, os.Stdout)
}

func runInit(args []string, in io.Reader, interactive bool, out io.Writer) error {
	fl := flag.NewFlagSet("init", flag.ContinueOnError)
	var roots, aliases multiFlag
	fl.Var(&roots, "root", "projects root, absolute or ~/... (repeatable)")
	host := fl.String("host", "", "this host's name (default: the short hostname)")
	kind := fl.String("host-kind", "", "mac | homelab | cloud (default: mac on macOS, else homelab)")
	def := fl.String("default-tier", "", "tier of a project with no override: off | telemetry | standard | full (default telemetry)")
	fl.Var(&aliases, "alias", "old-folder=project (repeatable)")
	var place config.Place
	fl.StringVar(&place.Project, "project", "", "a second Ultron on this machine: its own name for containers, volume and command; needs --subnet, --port and --postgres-port")
	fl.StringVar(&place.Subnet, "subnet", "", "with --project: a private network such as 10.221.0.16/28")
	fl.IntVar(&place.Port, "port", 0, "the brain's port (default 7730)")
	fl.IntVar(&place.PostgresPort, "postgres-port", 0, "its database's port (default 5440)")
	force := fl.Bool("force", false, "set the given values in a config.json that is there; the rest of it stays")
	drop := fl.Bool("drop-overrides", false, "with --force, discard the old tier overrides and aliases")
	if err := fl.Parse(args); err != nil {
		return err
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	path := config.ConfigPath(home)
	first := !config.Exists(path)
	var prev config.User
	var unread error
	if !first {
		prev, unread = config.LoadUser(home)
	}
	if unread != nil && !*force {
		return fmt.Errorf("%w (fix it, or rerun with --force)", unread)
	}
	if unread != nil && !*drop {
		return fmt.Errorf("%w: its tier overrides and aliases would be lost (fix it, or add --drop-overrides: then a copy of the file is kept, and the new one starts without them)", unread)
	}
	if *drop {
		prev.Tiers, prev.Aliases = nil, nil
	}
	brain, err := brainBlockOf(prev.Brain, place)
	if err != nil {
		return err
	}
	stop, notes := needs(context.Background(), home, brain, first)
	if first && len(stop) > 0 {
		msg := "nothing was written, this comes first:"
		for _, s := range stop {
			msg += "\n  - " + s.Error()
		}
		return errors.New(msg)
	}
	for _, n := range append(notes, stop...) {
		fmt.Fprintf(out, "note: %v\n", n)
	}
	used := prev.Roots
	if err := config.TightenHome(home); err != nil {
		return err
	}
	if !first && !*force {
		if err := config.CompileHook(home, prev); err != nil {
			return err
		}
		fmt.Fprintf(out, "config: %s exists, kept as it is\n", path)
		if err := notUsed(fl, prev, out); err != nil {
			return err
		}
	} else {
		if brain != nil {
			prev.Brain = brain
		}
		ask := prompter{r: bufio.NewReader(in), w: out, on: interactive && len(roots) == 0}
		u, err := buildUser(ask, roots, *host, *kind, *def, aliases, prev)
		if err != nil {
			return err
		}
		used = u.Roots
		for _, r := range used {
			if err := offerFolder(ask, r); err != nil {
				return err
			}
		}
		kept := ""
		if unread != nil {
			if kept, err = keepOldConfig(home); err != nil {
				return fmt.Errorf("%s was not touched, no copy of it could be made: %w", path, err)
			}
		}
		if err := config.SaveUser(home, u); err != nil {
			return err
		}
		fmt.Fprintf(out, "config: %s written: projects in %s, this machine is %s (%s), new projects at tier %s\n",
			path, strings.Join(u.Roots, ", "), u.Host.Name, u.Host.Kind, u.DefaultTier)
		if len(prev.Tiers)+len(prev.Aliases) > 0 {
			fmt.Fprintf(out, "kept %d tier overrides and %d aliases (--drop-overrides discards them)\n", len(prev.Tiers), len(prev.Aliases))
		}
		switch {
		case unread != nil:
			fmt.Fprintf(out, "the old file could not be read whole: %v\nit is kept as %s: look there for what the new one lacks. With a backup.database_url in it it may hold a password, and nothing deletes it: delete it when you are done\n", unread, kept)
		case !first:
			fmt.Fprintln(out, "everything else in the file stays as it was")
		}
		for _, r := range u.Roots {
			if !config.Exists(r) {
				fmt.Fprintf(out, "warning: root %s does not exist yet\n", r)
			}
		}
	}
	warnOfRepositories(used, out)
	made := 0
	for _, f := range secretFiles(home) {
		if !config.Exists(f) {
			made++
		}
	}
	if err := token([]string{"init"}); err != nil {
		return fmt.Errorf("%s is written, but the brain cannot start yet: %w", path, err)
	}
	fmt.Fprintf(out, "tokens and database passwords: %d written, %d were there and stay\nnext: %s install\n", made, len(secretFiles(home))-made, invoked())
	return nil
}

// warnOfRepositories names each root that is a repository: its subfolders would
// be the projects, and a session opened in it would belong to none.
func warnOfRepositories(roots []string, out io.Writer) {
	var again []string
	found := false
	for _, root := range roots {
		if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
			found = true
			fmt.Fprintf(out, "warning: %s is itself a repository. Every folder in it would count as a project of its own, and a session opened right in it for none (%s).\n", root, domain.OtherProject)
			root = filepath.Dir(root)
		}
		if !slices.Contains(again, root) {
			again = append(again, root)
		}
	}
	if !found {
		return
	}
	cmd := invoked() + " init --force"
	for _, r := range again {
		cmd += " --root " + shellWord(r)
	}
	fmt.Fprintf(out, "Name the folder that holds it: %s\n", cmd)
}

// keepOldConfig copies config.json as it is, under a name no copy has.
func keepOldConfig(home string) (string, error) {
	b, err := os.ReadFile(config.ConfigPath(home))
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, oldConfigs)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, time.Now().Format("20060102-150405")+"-*.json") // 0600
	if err != nil {
		return "", err
	}
	_, err = f.Write(b)
	return f.Name(), errors.Join(err, f.Sync(), f.Close())
}

// oldConfigs is a folder of the home.
const oldConfigs = "config.old"

// notUsed names the flags that ask for something else than the config has.
func notUsed(fl *flag.FlagSet, u config.User, out io.Writer) error {
	place := placeOfUser(u)
	var names, again []string
	fl.Visit(func(f *flag.Flag) {
		v := f.Value.String()
		has := map[string]string{"host": u.Host.Name, "host-kind": u.Host.Kind, "default-tier": string(u.DefaultTier), "project": place.Project, "subnet": place.Subnet,
			"port": strconv.Itoa(place.Port), "postgres-port": strconv.Itoa(place.PostgresPort), "force": v, "drop-overrides": v}
		vals := []string{v}
		switch f.Name {
		case "root":
			vals = *f.Value.(*multiFlag)
			var abs []string
			for _, r := range vals {
				a, _ := expandRoot(r)
				abs = append(abs, a)
			}
			if slices.Equal(abs, u.Roots) {
				return
			}
		case "alias":
			vals = *f.Value.(*multiFlag)
			if !slices.ContainsFunc(vals, func(a string) bool { from, to, _ := strings.Cut(a, "="); return u.Aliases[from] != to }) {
				return
			}
		default:
			if has[f.Name] == v {
				return
			}
		}
		names = append(names, "--"+f.Name)
		for _, v := range vals {
			again = append(again, "--"+f.Name+" "+shellWord(v))
		}
	})
	if len(names) == 0 {
		return nil
	}
	_, err := fmt.Fprintf(out, "NOT used: %s. To set it: %s init --force %s\n", strings.Join(names, ", "), invoked(), strings.Join(again, " "))
	return err
}

func placeOfUser(u config.User) config.Place {
	p, err := u.Place()
	if err != nil {
		return nowhere
	}
	return p
}

// brainBlockOf is the brain block with what the flags ask for set in it, nil
// where they ask for nothing.
func brainBlockOf(was json.RawMessage, p config.Place) (json.RawMessage, error) {
	if p == (config.Place{}) {
		return nil, nil
	}
	var set config.Place // as typed, without the defaults
	if len(was) > 0 {
		if err := json.Unmarshal(was, &set); err != nil {
			return nil, fmt.Errorf("brain: %w", err)
		}
	}
	set.Project, set.Subnet = or(p.Project, set.Project), or(p.Subnet, set.Subnet)
	set.Port, set.PostgresPort = cmp.Or(p.Port, set.Port), cmp.Or(p.PostgresPort, set.PostgresPort)
	b, err := json.Marshal(set)
	if err == nil {
		_, err = config.User{Brain: b}.Place()
	}
	return b, err
}

// needs is what is missing on this machine: what stops a first init, and
// what is only worth knowing. The ports are looked at before the first one
// alone: later this home's own brain holds them.
func needs(ctx context.Context, home string, brain json.RawMessage, first bool) (stop, notes []error) {
	if _, err := lookPath("git"); err != nil {
		stop = append(stop, errors.New("git is not installed: run `xcode-select --install`"))
	}
	place := placeOf(home)
	if brain != nil {
		place, _ = config.User{Brain: brain}.Place()
	}
	// A home that was deleted under its brain: that brain has the ports.
	first = first && install.Brain{Place: place, Home: home, Docker: docker}.OldVolume(ctx) == nil
	if u := os.Getenv("ULTRON_BRAIN_URL"); u != "" && strings.TrimRight(u, "/") != place.URL() {
		notes = append(notes, fmt.Errorf("the brain is at %s (ULTRON_BRAIN_URL): Docker and the ports of this machine were not looked at", u))
	} else {
		if err := install.DockerReady(ctx, docker); err != nil {
			stop = append(stop, err)
		}
		for _, p := range []struct {
			flag string
			port int
		}{{"--port", place.Port}, {"--postgres-port", place.PostgresPort}} {
			if first && portTaken(p.port) {
				stop = append(stop, install.PortError(p.port, "choose another one with "+p.flag))
			}
		}
	}
	if userHome, err := os.UserHomeDir(); err == nil && !claudeThere(userHome) {
		notes = append(notes, errors.New("Claude Code is not on this Mac: Ultron records its sessions, so get it from https://claude.com/claude-code. The rest goes on without it"))
	}
	return stop, notes
}

// secretFiles are the tokens and passwords `token init` makes.
func secretFiles(home string) []string {
	files := []string{config.PGPasswordPath(home), config.AppPasswordPath(home), config.ROPasswordPath(home)}
	for _, c := range domain.Classes {
		files = append(files, config.TokenPath(home, c))
	}
	return files
}

// invoked is the command as the person typed it: `go run` leaves its binary
// in a folder that is gone afterwards.
func invoked() string {
	if exe, err := os.Executable(); err == nil && strings.Contains(exe, "go-build") {
		return "go run ./cmd/ultron"
	}
	return shellWord(os.Args[0])
}

// projectsGuess is the first usual projects folder there is, by the name the
// disk has.
func projectsGuess(userHome string) string {
	dirs, _ := os.ReadDir(userHome)
	for _, want := range []string{"code", "projects", "developer", "dev", "src", "repos", "git", "www", "workspace"} {
		for _, d := range dirs {
			if d.IsDir() && strings.EqualFold(d.Name(), want) {
				return "~/" + d.Name()
			}
		}
	}
	return "~/code"
}

type prompter struct {
	r  *bufio.Reader
	w  io.Writer
	on bool
}

// ask returns v when set, else asks (showing def) or falls back to def.
func (p prompter) ask(label, v, def string) (string, error) {
	if v != "" || !p.on {
		return or(v, def), nil
	}
	fmt.Fprintf(p.w, "%s [%s]: ", label, def)
	line, err := p.r.ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	return or(strings.TrimSpace(line), def), nil
}

// offerFolder makes a projects folder that is not there, when the person
// at the terminal does not say no. A file in its place is no root for anybody.
func offerFolder(p prompter, dir string) error {
	again := "`" + invoked() + " init` again and name another folder"
	fi, err := os.Stat(dir)
	if err == nil && !fi.IsDir() || errors.Is(err, syscall.ENOTDIR) {
		return fmt.Errorf("%s is not a folder: move the file that is there, or run %s", dir, again)
	}
	if err == nil || !p.on {
		return nil
	}
	if to, lerr := os.Readlink(dir); lerr == nil {
		return fmt.Errorf("%s is a link to %s, which is not there: make that folder or connect its disk, or run %s", dir, to, again)
	}
	a, err := p.ask(dir+" does not exist yet. Make it? yes or no", "", "yes")
	if err != nil || !strings.HasPrefix(strings.ToLower(a), "y") {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("%s cannot be made (%w): make it yourself, or run %s", dir, err, again)
	}
	return nil
}

// buildUser is prev with the asked fields set: a rebuild never turns an off
// project back on, and drops no block of the file.
func buildUser(p prompter, roots []string, host, kind, def string, aliases []string, prev config.User) (config.User, error) {
	u := prev
	u.Version, u.Aliases = 1, maps.Clone(prev.Aliases)
	if len(roots) == 0 && !p.on {
		roots = prev.Roots
	}
	if len(roots) == 0 {
		if !p.on {
			return u, fmt.Errorf("--root is required (or run `%s init` on a terminal)", invoked())
		}
		userHome, err := os.UserHomeDir()
		if err != nil {
			return u, err
		}
		r, err := p.ask("Which folder holds your project folders? One, or more with commas", "", or(strings.Join(prev.Roots, ","), projectsGuess(userHome)))
		if err != nil {
			return u, err
		}
		for _, s := range strings.Split(r, ",") {
			if s = strings.TrimSpace(s); s != "" {
				roots = append(roots, s)
			}
		}
	}
	u.Roots = nil
	for _, r := range roots {
		abs, err := expandRoot(r)
		if err != nil {
			return u, err
		}
		u.Roots = append(u.Roots, abs)
	}
	var err error
	if u.Host.Name, err = p.ask("A name for this Mac", host, or(prev.Host.Name, shortHostname())); err != nil {
		return u, err
	}
	u.Host.Kind = cmp.Or(kind, prev.Host.Kind, defaultHostKind())
	u.DefaultTier = domain.Tier(or(def, string(cmp.Or(prev.DefaultTier, domain.TierTelemetry))))
	for _, a := range aliases {
		from, to, ok := strings.Cut(a, "=")
		if !ok {
			return u, fmt.Errorf("--alias %q: want old-folder=project", a)
		}
		if u.Aliases == nil {
			u.Aliases = map[string]string{}
		}
		u.Aliases[from] = to
	}
	return u, u.Validate()
}

func expandRoot(r string) (string, error) {
	if r == "~" || strings.HasPrefix(r, "~/") {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		r = filepath.Join(h, r[1:])
	}
	if !filepath.IsAbs(r) {
		return "", fmt.Errorf("root %q: want an absolute path or ~/...", r)
	}
	return filepath.Clean(r), nil
}

// shortHostname is the first label of the hostname, reduced to the charset
// config.Validate accepts.
func shortHostname() string {
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(h, ".")
	h = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return -1
	}, h)
	if h == "" || len(h) > 64 {
		return "host-1"
	}
	return h
}

func defaultHostKind() string {
	if runtime.GOOS == "darwin" {
		return "mac"
	}
	return "homelab"
}

// writeFixtureConfig gives a temp ULTRON_HOME a config whose root holds the
// fixtures' cwd, so the bench and the canary run the real config path.
func writeFixtureConfig(home string) error {
	pol := edge.FixturePolicy()
	return config.SaveUser(home, config.User{
		Version: 1, Roots: []string{edge.FixtureRoot}, Host: config.Host{Name: "bench", Kind: "mac"},
		DefaultTier: pol.Default, Tiers: pol.Tiers,
	})
}

// userConfig loads config.json, pointing at `ultron init` when it is missing.
func userConfig(home string) (config.User, error) {
	u, err := config.LoadUser(home)
	if errors.Is(err, fs.ErrNotExist) {
		return u, fmt.Errorf("no %s: run `%s init` first", config.ConfigPath(home), invoked())
	}
	return u, err
}
