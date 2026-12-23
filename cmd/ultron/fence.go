package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/edge/egress"
	"github.com/DanielSilva33/ultron/internal/edge/fence"
	"github.com/DanielSilva33/ultron/internal/edge/lane"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/gaterun"
)

// fenceResolve is the proxies' resolver, nil the system's: a test's own keeps
// its names on this machine.
var fenceResolve func(ctx context.Context, host string) ([]netip.Addr, error)

// fenceSite changes the site a relay goes to, nil for not: a test's own has
// it on this machine.
var fenceSite func(*egress.Site)

const fenceUsage = `usage: ultron fence run   --project P --role R --dir DIR [--npm-ci] [--lane FILE] -- COMMAND ARG...
       ultron fence print --project P --role R --dir DIR [--npm-ci] [--lane FILE]
  run starts the command under the kernel's fence (macOS): it reads the project, writes only DIR (below the
  project's folder of the lane or of the gate, or in lane.json's dirs, and no symlink), for the roles writer and gate, and its own run folder, and reaches only the role's hosts through a proxy
  that dies with this process; print shows the profile and starts nothing
  --npm-ci first runs npm ci --ignore-scripts in DIR, a start of its own that reaches only the npm registry;
  COMMAND never does (roles writer and gate)
  the role live is the check of the project's public site: SMOKE_URL is a relay on loopback that sends GET and
  HEAD to the host of the project's live block and nowhere else
  the role harvest is the memory harvest's engine and takes no --project: DIR is an empty folder of the harvest's
  own, and it reads that and the tools of config.json's harvest block
  roles: writer, gate, reviewer, research, live, harvest; lane.json (default: ULTRON_HOME) grants the paths and the ports
  exit: the command's own code (its 125 becomes 1), 128+N when signal N ended it, 125 when it was not started,
  1 when it was not because npm ran and refused the files of DIR; for the role live 124 when it failed and a
  request to the site had ended in the network (its own 124 becomes 1)`

// fenceExitError says the command was not started. The command cannot say
// it, or a worker's check could pass a red off as a fence that failed.
const fenceExitError = 125

// fenceExitCut says a live check ended with no word about the site: see
// liveEnd.
const fenceExitCut = 124

// smokeNoWord is what a check of the site ends with to say that it judged
// nothing: no browser, or a host that took it for an attack.
const smokeNoWord = 2

// fenceGrace is how long the command has to end after a signal. It is under
// the gate's own grace, or a timed-out gate would kill this process first.
const fenceGrace = 2 * time.Second

// fenceStall is how long output nobody reads holds this process once the
// command has ended; after a signal it is a second.
const fenceStall = 5 * time.Second

// liveMost is the time of a check of the public site: of the check alone,
// not of the packages before it.
var liveMost = 10 * time.Minute

func fenceMain(args []string) int {
	u, err := user.Current() // the account's home, whatever $HOME says
	if err == nil {
		var code int
		if code, err = fenceCmd(u.HomeDir, args, os.Stdin, os.Stdout, os.Stderr); err == nil {
			return code
		}
	}
	fmt.Fprintln(os.Stderr, "ultron fence:", err)
	return fenceExitError
}

func fenceCmd(userHome string, args []string, in, out, errw *os.File) (int, error) {
	if len(args) == 0 || args[0] != "run" && args[0] != "print" {
		return 0, errors.New(fenceUsage)
	}
	home, err := config.Home()
	if err != nil {
		return 0, err
	}
	fl := newFenceFlags(args[0], config.LanePath(home), errw)
	if err := fl.Parse(args[1:]); err != nil {
		return 0, err
	}
	role, err := fence.ParseRole(fl.role)
	if err != nil {
		return 0, err
	}
	lone := role == fence.RoleHarvest // of no project
	if lone && (fl.project != "" || fl.npmCI || fl.lane != config.LanePath(home)) {
		return 0, errors.New("the role harvest takes no --project, no --lane and no --npm-ci")
	}
	if (fl.project == "") != lone || (args[0] == "run") != (fl.NArg() > 0) {
		return 0, errors.New(fenceUsage)
	}
	if fl.dir == "" {
		return 0, errors.New("--dir is required: the folder the command may write")
	}
	if fl.npmCI && !role.Writes() {
		return 0, fmt.Errorf("--npm-ci writes to --dir, which the role %s only reads", role)
	}
	ctx := context.Background()
	var st fenceStart
	if lone {
		st, err = newHarvestStart(userHome, home, fl.dir)
	} else {
		st, err = newFenceStart(ctx, userHome, home, fl.lane, fl.project, role, fl.dir)
	}
	if err != nil {
		return 0, err
	}
	st.npmCI = fl.npmCI
	if args[0] == "print" {
		return 0, st.print(out)
	}
	argv := fl.Args()
	if len(st.env) > 0 {
		argv = slices.Concat([]string{"/usr/bin/env"}, st.env, argv)
	}
	return st.run(ctx, argv, in, out, errw)
}

// fenceFlags are the flags of run and print.
type fenceFlags struct {
	*flag.FlagSet
	lane, project, role, dir string
	npmCI                    bool
}

func newFenceFlags(verb, lane string, errw io.Writer) *fenceFlags {
	fl := &fenceFlags{FlagSet: flag.NewFlagSet("fence "+verb, flag.ContinueOnError)}
	fl.SetOutput(errw)
	fl.StringVar(&fl.lane, "lane", lane, "the lane file")
	fl.StringVar(&fl.project, "project", "", "a project of the lane file")
	fl.StringVar(&fl.role, "role", "", "writer, gate, reviewer, research, live or harvest")
	fl.StringVar(&fl.dir, "dir", "", "where the command runs")
	fl.BoolVar(&fl.npmCI, "npm-ci", false, "install the packages of --dir first")
	return fl
}

// isFenceRun says whether argv starts a command with `ultron fence run`.
func isFenceRun(argv []string) bool {
	return len(argv) > 3 && filepath.Base(argv[0]) == "ultron" && argv[1] == "fence" && argv[2] == "run"
}

// fencedCheck refuses the check of a project the lane works on unless it
// runs in that project's fence as the gate: its code is a worker's.
func fencedCheck(home, project string, argv []string) error {
	path := config.LanePath(home)
	l, err := config.LoadLane(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if slices.Contains(l.Refused(), project) { // its code is a worker's still
		return l.Takes(project)
	}
	if !l.Has(project) {
		return nil
	}
	if isFenceRun(argv) {
		// The check runs with a scratch Ultron home: it has to name the file.
		// It starts in the checkout of the commit: any other --dir is a tree
		// the worker still writes.
		fl := newFenceFlags("run", "", io.Discard)
		if fl.Parse(argv[3:]) == nil && fl.NArg() > 0 && fl.role == string(fence.RoleGate) && fl.project == project && fl.lane == path && fl.dir == "." {
			return nil
		}
	}
	return fmt.Errorf("%s is in lane.json: its check must be `ultron fence run --lane %s --project %s --role gate --dir . -- COMMAND` (gate.checks in config.json)", project, path, project)
}

// fenceStart is one start: the spec, and what stays outside the fence.
type fenceStart struct {
	spec    fence.Spec
	journal string   // the project's egress journal
	login   string   // file of the lane's Claude login
	env     []string // NAME=path, for whoever runs the check
	npmCI   bool     // install the packages first
	site    string   // the host of the live block, for the role live
}

// npmCI installs what the lock file names and runs none of it. A git
// dependency would run git, which the project's .npmrc may point at any
// file, and then the scripts of what it cloned: there is no git here. The
// registry is named, or a registry= in that .npmrc with a path of its own on
// the same host would go before the address of every tarball. An address in
// package.json, in its overrides or in what a locked package needs would go
// before the locked tarball too, and take its name: none installs. Then all
// that .npmrc could set to change what npm says, which NPMRefused reads: a flag
// goes before any file and any variable. With usage or dry-run npm ends with 0
// and has installed nothing. npm has no setting for a language. The third line
// is what could make it install less and end with 0: null is npm's word for
// this machine's own. A workspace= has no flag to take it back, so
// lane.NotInstalled looks at the disk after it.
var npmCI = []string{"npm", "ci", "--ignore-scripts", "--git=/usr/bin/false", "--allow-remote=none",
	"--heading=npm", "--color=false", "--loglevel=notice", "--json=false", "--usage=false", "--dry-run=false",
	"--timing=false", "--unicode=false", "--progress=false",
	"--package-lock-only=false", "--package-lock=true", "--include=prod", "--include=dev", "--include=optional", "--include=peer", "--os=null", "--cpu=null", "--libc=null",
	"--bin-links=true", "--install-strategy=hoisted", "--global=false", "--location=project", "--registry=https://" + fence.HostNPM + "/"}

// npmKnows runs its arguments with an npm that has --allow-remote: an older
// one warns of a flag it does not know, and goes on.
var npmKnows = []string{"/bin/sh", "-c", `case "$(npm ci --usage 2>/dev/null)" in *--allow-remote*) exec "$@" ;; esac
echo "this npm has no --allow-remote: name a newer one under tools and path in lane.json" >&2; exit 1`, "npm-ci"}

func newFenceStart(ctx context.Context, userHome, home, laneFile, project string, role fence.Role, dir string) (fenceStart, error) {
	var none fenceStart
	laneFile, err := filepath.Abs(laneFile)
	if err != nil {
		return none, err
	}
	l, err := config.LoadLane(laneFile)
	if err != nil {
		return none, err
	}
	p, err := l.Project(ctx, project, card.Remotes)
	if err != nil {
		return none, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return none, err
	}
	// A run before this one may have moved its folder away and left a link.
	if fi, err := os.Lstat(dir); err != nil {
		return none, err
	} else if fi.Mode()&fs.ModeSymlink != 0 {
		return none, fmt.Errorf("--dir %s is a symlink", dir)
	}
	site := ""
	if role == fence.RoleLive {
		live, err := l.Live(project)
		if err != nil {
			return none, err
		} else if live == nil {
			return none, fmt.Errorf("lane.json: %s has no live block: the role live has no site to look at", project)
		}
		site = live.Host()
	}
	place, err := config.LoadPlace(home) // unread, its ports could be handed out
	if err != nil {
		return none, err
	}
	s := fence.Spec{Role: role, Own: []int{place.Port, place.PostgresPort}, Home: userHome, Repo: p.Repo, Dir: dir, Browser: p.Browser,
		Ports: fence.Ports(p.Ports), Author: fence.Author(p.Author)}
	// The kernel matches real paths. A grant must exist to be resolved.
	for _, f := range []*string{&s.Home, &s.Repo, &s.Dir, &s.Browser} {
		if *f == "" {
			continue
		}
		if *f, err = filepath.EvalSymlinks(*f); err != nil {
			return none, err
		}
	}
	for _, list := range []struct {
		from []string
		to   *[]string
	}{{p.Tools, &s.Tools}, {p.Path, &s.Path}, {p.Read, &s.Read}} {
		for _, path := range list.from {
			if path, err = filepath.EvalSymlinks(path); err != nil {
				return none, err
			}
			*list.to = append(*list.to, path)
		}
	}
	for _, path := range []string{filepath.Join(userHome, ".config", "ultron"), home, filepath.Dir(laneFile)} {
		if path, err = realPath(path); err != nil {
			return none, err
		}
		s.Deny = append(s.Deny, path)
	}
	root, err := realPath(filepath.Join(l.Root, project))
	if err != nil {
		return none, err
	}
	if inside(root, s.Dir) {
		return none, fmt.Errorf("--dir %s holds the lane's own folder %s", s.Dir, root)
	}
	s.Cache = filepath.Join(root, "cache")
	for _, own := range []string{s.Cache, filepath.Join(root, "run")} {
		if inside(s.Dir, own) {
			return none, fmt.Errorf("--dir %s: %s is the fence's own", s.Dir, own)
		}
	}
	if err := checkDir(s, root, filepath.Dir(laneFile), project, p.Dirs); err != nil {
		return none, err
	}
	s.Run = filepath.Join(root, "run", fmt.Sprintf("%s-%d-%s", role, os.Getpid(), strings.ToLower(rand.Text()[:8])))
	var env []string
	if role.Writes() {
		for _, name := range slices.Sorted(maps.Keys(p.Env)) {
			env = append(env, name+"="+p.Env[name])
		}
	}
	return fenceStart{env: env, spec: s, site: site, journal: filepath.Join(root, "egress.jsonl"), login: config.LaneLoginPath(filepath.Dir(laneFile))}, nil
}

// checkDir refuses a folder nobody set aside for this project's runs: --dir
// is what the command may write, and the caller may be a script that got it
// wrong.
func checkDir(s fence.Spec, root, home, project string, dirs []string) error {
	below := []string{root}
	u, err := config.LoadUser(home)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if len(u.Gate) > 0 {
		g, err := u.GateConfig(home)
		if err != nil {
			return err
		}
		work, err := realPath(filepath.Join(g.Work, project))
		if err != nil {
			return err
		}
		below = append(below, work)
	}
	ok := false
	for _, d := range below {
		ok = ok || s.Dir != d && inside(s.Dir, d)
	}
	for _, d := range dirs {
		if d, err = realPath(d); err != nil {
			return err
		}
		if inside(s.Home, d) {
			return fmt.Errorf("lane.json: dirs: %s holds the home folder", d)
		}
		ok = ok || inside(s.Dir, d)
	}
	if !ok {
		return fmt.Errorf("--dir %s is not below %s, nor in the project's dirs of lane.json", s.Dir, strings.Join(below, " or "))
	}
	return nil
}

// inside reports whether path is dir or below it.
func inside(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// realPath resolves path as far as it exists.
func realPath(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if !errors.Is(err, fs.ErrNotExist) || path == "/" {
		return real, err
	}
	parent, err := realPath(filepath.Dir(path))
	return filepath.Join(parent, filepath.Base(path)), err
}

// print writes the profile, then what no profile says as comments of it.
func (st fenceStart) print(out io.Writer) error {
	st.spec.Proxy = 1 // run picks a free port
	profile, err := st.spec.Profile()
	if err != nil {
		return err
	}
	var names []string
	for _, kv := range append(st.spec.Env(""), st.env...) {
		name, _, _ := strings.Cut(kv, "=")
		names = append(names, name)
	}
	hosts, web := st.spec.Role.Egress()
	if web {
		hosts = append(hosts, "any public host")
	}
	if st.site != "" {
		hosts = append(hosts, st.site+", GET and HEAD through a relay")
	}
	first := ""
	if st.npmCI {
		first = "; npm ci runs first and reaches " + fence.HostNPM + "\n"
	}
	_, err = fmt.Fprintf(out, "%s; the proxy's port, 1 here, is picked at each start\n; proxy: %s\n%s; environment: %s\n",
		profile, or(strings.Join(hosts, ", "), "no host"), first, strings.Join(names, " "))
	if err == nil && st.spec.Role.Login() {
		_, err = fmt.Fprintln(out, "; and CLAUDE_CODE_OAUTH_TOKEN, from "+st.login)
	}
	return err
}

func (st fenceStart) run(ctx context.Context, argv []string, in, out, errw *os.File) (int, error) {
	login := ""
	if st.spec.Role.Login() {
		var err error
		if login, err = config.ReadSecret(st.login); errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(errw, "ultron fence: no lane login at %s: a Claude session will not start\n", st.login)
		} else if err != nil {
			return 0, err
		}
	}
	if err := portsFree(st.spec.Ports); err != nil {
		return 0, err
	}
	if st.npmCI {
		s := st.spec
		s.Run += "-npm-ci"
		// Its output is not the command's: stdout stays the command's own.
		said := &lastSaid{}
		code, err := st.start(ctx, fenced{spec: s, hosts: []string{fence.HostNPM}, argv: slices.Concat(npmKnows, npmCI), said: said}, errw, errw)
		if err != nil {
			return 0, fmt.Errorf("npm ci: %w", err)
		}
		// For the role live no refusal is a verdict: the site was not asked.
		if why := npmRefused(said.String(), os.Getenv(mainsLockEnv) != ""); code != 0 && why != "" && st.spec.Role != fence.RoleLive {
			// A verdict on DIR, as a red command's is.
			fmt.Fprintf(errw, "ultron fence: npm ci refused the files, so the command was not started: %s\n", why)
			return 1, nil
		}
		if code != 0 {
			return 0, fmt.Errorf("npm ci ended with %d: the command was not started", code)
		}
		if why := lane.NotInstalled(st.spec.Dir); why != "" {
			why = gaterun.Line(why)
			if st.spec.Role == fence.RoleLive {
				return 0, errors.New(why)
			}
			fmt.Fprintf(errw, "ultron fence: the packages are not what the lock file says, so the command was not started: %s\n", why)
			return 1, nil
		}
	}
	hosts, web := st.spec.Role.Egress()
	return st.start(ctx, fenced{spec: st.spec, hosts: hosts, web: web, login: login, argv: argv, in: in, site: st.site}, out, errw)
}

// portsFree refuses a run of ports somebody listens on: what an earlier run
// left behind in a session of its own would answer in this one's place. A
// listener on every interface and one on loopback do not clash, so both are
// tried.
func portsFree(p fence.Ports) error {
	for port := p.First; port < p.First+p.Count; port++ {
		for _, at := range [][2]string{{"tcp4", "127.0.0.1"}, {"tcp4", "0.0.0.0"}, {"tcp6", "::1"}, {"tcp6", "::"}} {
			l, err := net.Listen(at[0], net.JoinHostPort(at[1], strconv.Itoa(port)))
			switch {
			case err == nil:
				l.Close()
			case errors.Is(err, syscall.EADDRINUSE):
				return fmt.Errorf("port %d is taken on %s: a process of an earlier run may still be there (lsof -nP -iTCP:%d)", port, at[1], port)
			case !errors.Is(err, syscall.EADDRNOTAVAIL) && !errors.Is(err, syscall.EAFNOSUPPORT): // no IPv6 here
				return err
			}
		}
	}
	return nil
}

// fenced is one process under the fence, and what it alone is given.
type fenced struct {
	spec  fence.Spec
	hosts []string
	web   bool
	login string
	argv  []string
	in    *os.File  // nil is an empty stdin
	said  *lastSaid // keeps the end of its stderr, unless nil
	site  string    // a relay to it takes the proxy's place, unless ""
}

// lastSaid keeps the last 64 KB written: npm's word for what failed comes
// after its warnings, and before some pages of help.
type lastSaid struct {
	mu sync.Mutex
	b  []byte
}

func (l *lastSaid) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.b = append(l.b, p...)
	l.b = l.b[max(0, len(l.b)-64<<10):]
	return len(p), nil
}

func (l *lastSaid) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return string(l.b)
}

// start runs f to its end and returns its exit code.
func (st fenceStart) start(ctx context.Context, f fenced, out, errw *os.File) (int, error) {
	s := f.spec
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	s.Proxy = l.Addr().(*net.TCPAddr).Port
	if err := s.Validate(); err != nil { // before a folder is made
		return 0, err
	}
	if err := os.MkdirAll(filepath.Dir(s.Run), 0o700); err != nil {
		return 0, err
	}
	journal, err := os.OpenFile(st.journal, os.O_WRONLY|os.O_APPEND|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return 0, err
	}
	defer journal.Close()

	// From here on a signal is the command's, and this process outlives it.
	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(sigs)
	// A reader that left is an error of the write, not the end of this
	// process: the copy then closes the command's pipe. Never stopped, or the
	// next line on stderr ends it.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	defer func() {
		if err := gaterun.Remove(s.Run); err != nil {
			fmt.Fprintf(errw, "ultron fence: %s is left behind: %v\n", s.Run, err)
		}
	}()
	cmd, err := s.Command(ctx, f.login, f.argv...)
	if err != nil {
		return 0, err
	}
	std, err := pipeStd(cmd, f.in, out, errw)
	if err != nil {
		return 0, err
	}
	defer std.close()
	std.said = f.said

	pctx, stop := context.WithCancel(ctx)
	served := make(chan error, 1)
	proxy := &egress.Proxy{Hosts: f.hosts, AnyPublic: f.web, Journal: journal, Run: filepath.Base(s.Run), Resolve: fenceResolve}
	if f.site != "" {
		proxy.Site = &egress.Site{Host: f.site, Resolve: fenceResolve}
		if fenceSite != nil {
			fenceSite(proxy.Site)
		}
	}
	go func() { served <- proxy.Serve(pctx, l) }()
	defer func() {
		stop()
		if err := <-served; err != nil {
			fmt.Fprintln(errw, "ultron fence: the proxy failed:", err)
		}
	}()

	if err := cmd.Start(); err != nil {
		return 0, err
	}
	std.begin()
	group := -cmd.Process.Pid
	release, err := watchGroup(cmd.Process.Pid)
	if err != nil {
		_ = syscall.Kill(group, syscall.SIGKILL)
		_ = cmd.Wait()
		return 0, err
	}
	defer release()
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait() // ProcessState has it all
		close(ended)
	}()
	stall := fenceStall
	end := liveEnd{}
	var late, over <-chan time.Time
	if f.site != "" {
		over = time.After(liveMost)
	}
	for {
		select {
		case <-over:
			if end.late = !end.stopped; end.late {
				_ = syscall.Kill(group, syscall.SIGTERM)
				late, stall = time.After(fenceGrace), time.Second
			}
		case sig := <-sigs:
			end.stopped = true
			_ = syscall.Kill(group, sig.(syscall.Signal))
			if late == nil {
				late, stall = time.After(fenceGrace), time.Second
			}
		case <-late:
			_ = syscall.Kill(group, syscall.SIGKILL)
		case <-ended:
			// What it left in the background goes with it.
			_ = syscall.Kill(group, syscall.SIGKILL)
			drained := std.drain(stall, sigs)
			if !drained {
				// In the background: it may be stderr that nobody reads.
				said := make(chan struct{})
				go func() {
					fmt.Fprintln(errw, "ultron fence: output is lost: nobody reads it")
					close(said)
				}()
				select {
				case <-said:
				case <-time.After(100 * time.Millisecond):
				}
			}
			ws := cmd.ProcessState.Sys().(syscall.WaitStatus)
			if f.site != "" {
				proxy.Settle(time.Second)
				end.stopped = end.stopped || ws.Signaled() && !end.late
				end.code, end.cut, end.answered = ws.ExitStatus(), proxy.Cut(), proxy.Answered()
				end.flooded, end.blocked = proxy.Flooded(), proxy.Blocked()
				code, why := end.exit()
				if why != "" && drained {
					fmt.Fprintln(errw, "ultron fence:", why)
				}
				return code, nil
			}
			if ws.Signaled() {
				return 128 + int(ws.Signal()), nil
			}
			code := cmd.ProcessState.ExitCode()
			if code == fenceExitError {
				if drained { // or this line may be one nobody reads
					fmt.Fprintf(errw, "ultron fence: the command's own %d is passed on as 1\n", code)
				}
				code = 1
			}
			return code, nil
		}
	}
}

// liveEnd is how a check of the public site ended.
type liveEnd struct {
	code     int
	stopped  bool // by a signal, which is no word of its own
	answered bool // the site gave a whole answer
	cut      bool // a request got none
	blocked  bool // the host answered in the site's place, and was asked no more
	flooded  bool // it asked for more than the relay lets through
	late     bool // it was not over in liveMost, and was ended here
}

// exit is the fence's code for it. Red needs proof that the site was asked
// and answered: a way back may start from it, and would take a good version
// down. All else is fenceExitCut, but for a green of a check nobody stopped.
func (e liveEnd) exit() (code int, why string) {
	switch {
	case e.blocked: // a green one too: it saw the host's pages, not the site's
		return fenceExitCut, "the host blocks this Mac's checks: that says nothing about the site"
	case e.stopped:
		return fenceExitCut, "a signal ended the check: it says nothing about the site"
	case e.code == 0 && !e.late && !e.flooded:
		return 0, ""
	case e.code == smokeNoWord:
		return fenceExitCut, "the check says that it did not judge the site"
	case e.cut:
		return fenceExitCut, "a request had no answer from the site: the check says nothing about it"
	case !e.answered:
		return fenceExitCut, "the site gave no answer: the check says nothing about it"
	case e.late:
		return fenceExitCut, fmt.Sprintf("the check was not over in %s: that says nothing about the site", liveMost)
	case e.flooded:
		return 1, fmt.Sprintf("the smoke asks too much of the site: over %d requests", egress.RelayMost)
	case e.code == fenceExitCut || e.code == fenceExitError: // the fence's own
		return 1, ""
	}
	return e.code, ""
}

// stdPipes stand between the command and this process's own files, which
// may be open both ways or be the operator's terminal. The copies end with the command,
// whoever else still holds a pipe and whether or not anyone reads.
type stdPipes struct {
	in      *os.File   // the caller's stdin, or nil
	inW     *os.File   // the end of the command's stdin written here
	child   []*os.File // the command's ends, closed once it has them
	out     []outPipe
	said    *lastSaid // gets a copy of what goes to stderr, or nil
	ended   chan struct{}
	copies  sync.WaitGroup
	touched atomic.Int64 // when a byte last went through, in ns
}

type outPipe struct{ from, to *os.File }

// pipeStd gives cmd its pipes: one for both outputs when both are the same
// file, or their lines would change places.
func pipeStd(cmd *exec.Cmd, in, out, errw *os.File) (*stdPipes, error) {
	p := &stdPipes{ended: make(chan struct{})}
	pipe := func(to *os.File) (*os.File, error) {
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		p.child, p.out = append(p.child, w), append(p.out, outPipe{r, to})
		return w, nil
	}
	w, err := pipe(out)
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = w, w
	a, aerr := out.Stat()
	b, berr := errw.Stat()
	if aerr != nil || berr != nil || !os.SameFile(a, b) {
		if w, err = pipe(errw); err != nil {
			p.close()
			return nil, err
		}
		cmd.Stderr = w
	}
	// A terminal stops a group in the background that reads from it.
	if in == nil {
		return p, nil
	}
	if fi, err := in.Stat(); err == nil && fi.Mode()&os.ModeCharDevice == 0 {
		r, w, err := os.Pipe()
		if err != nil {
			p.close()
			return nil, err
		}
		cmd.Stdin, p.in, p.inW = r, in, w
		p.child = append(p.child, r)
	}
	return p, nil
}

// begin starts the copies, once the command holds its ends.
func (p *stdPipes) begin() {
	p.closeChild()
	if p.inW != nil {
		go func() { // not waited for: a read of stdin may never return
			_, _ = io.Copy(p.inW, p.in)
			p.inW.Close()
		}()
	}
	for _, o := range p.out {
		p.copies.Add(1)
		go func() { defer p.copies.Done(); p.copy(o) }()
	}
}

func (p *stdPipes) copy(o outPipe) {
	defer o.from.Close() // the command's next write fails, as it would on the file
	buf := make([]byte, 4<<10)
	for left := 64 << 10; left > 0; { // all a pipe holds when the command ends
		over := false
		select {
		case <-p.ended:
			over = true
			_ = o.from.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		default:
		}
		n, err := o.from.Read(buf)
		if p.said != nil {
			_, _ = p.said.Write(buf[:n])
		}
		if _, werr := o.to.Write(buf[:n]); werr != nil {
			return
		}
		p.touched.Store(time.Now().UnixNano())
		if over {
			left -= n
		}
		if err != nil && (over || !errors.Is(err, os.ErrDeadlineExceeded)) {
			return
		}
	}
}

// drain waits for what the ended command left in the pipes, and reports
// whether it was all passed on: it gives up when no byte moves for stall.
func (p *stdPipes) drain(stall time.Duration, sigs <-chan os.Signal) bool {
	p.touched.Store(time.Now().UnixNano())
	for _, o := range p.out {
		_ = o.from.SetReadDeadline(time.Now()) // wakes a read; before ended, or it cuts a later one
	}
	close(p.ended)
	done := make(chan struct{})
	go func() { p.copies.Wait(); close(done) }()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return true
		case <-sigs:
			stall = min(stall, time.Second)
		case <-tick.C:
			if time.Since(time.Unix(0, p.touched.Load())) > stall {
				return false
			}
		}
	}
}

func (p *stdPipes) closeChild() {
	for _, f := range p.child {
		f.Close()
	}
	p.child = nil
}

// close is for the way out: the copies of a command that ran have ended, or
// are stuck in a write and end with this process.
func (p *stdPipes) close() {
	p.closeChild()
	if p.inW != nil {
		p.inW.Close()
	}
	for _, o := range p.out {
		o.from.Close()
	}
}

// watchGroup kills the group when this process is gone, however it went: a
// shell in a group of its own reads a pipe that only this process holds.
func watchGroup(pgid int) (release func(), err error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	cmd := exec.Command("/bin/sh", "-c", `read _; kill -KILL -- "-$1"`, "sh", fmt.Sprint(pgid))
	cmd.Stdin, cmd.Env = r, []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		w.Close()
		return nil, err
	}
	return func() {
		_ = cmd.Process.Kill() // first, or the closed pipe wakes it
		_ = cmd.Wait()
		w.Close()
	}, nil
}
