// Package fence builds the Seatbelt profile and the environment a lane
// process runs under: a worker session, or a gate's check command. The
// kernel holds the wall. The profile denies by default, and SBPL takes the
// last rule that matches, so the rules that must always win come last.
package fence

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Role is what the fenced process is there to do.
type Role string

const (
	RoleWriter   Role = "writer"
	RoleGate     Role = "gate"
	RoleReviewer Role = "reviewer"
	RoleResearch Role = "research"
	RolePlanner  Role = "planner"
	RoleLive     Role = "live" // the check of the public site, behind a relay to it
	// RoleHarvest is the memory harvest's engine: a model and no project. Its
	// Repo is an empty folder.
	RoleHarvest Role = "harvest"
)

// grant is what a role adds to the read-only base.
type grant struct {
	write bool     // the working folder
	login bool     // the lane's Claude login in the environment
	hosts []string // what the proxy lets it reach
	web   bool     // any public host besides
}

// HostNPM is the one host of the install that runs ahead of a command. No
// role reaches it: what a package or a worker wrote can read the environment
// of the user's other processes (sysctl kern.procargs2, which no profile
// closes), so a gate gets no host it could publish to. A role with a login
// has one: the API takes anyone's key, so also an account of someone else.
const HostNPM = "registry.npmjs.org"

const hostAPI = "api.anthropic.com"

var grants = map[Role]grant{
	RoleWriter:   {write: true, login: true, hosts: []string{hostAPI}},
	RoleGate:     {write: true},
	RoleReviewer: {login: true, hosts: []string{hostAPI}},
	RolePlanner:  {login: true, hosts: []string{hostAPI}},
	RoleResearch: {login: true, hosts: []string{hostAPI}, web: true},
	RoleLive:     {write: true},
	RoleHarvest:  {login: true, hosts: []string{hostAPI}},
}

// ParseRole refuses a role the table does not hold.
func ParseRole(s string) (Role, error) {
	if _, ok := grants[Role(s)]; !ok {
		return "", fmt.Errorf("fence: %q is not a role (writer, gate, reviewer, research, live, harvest)", s)
	}
	return Role(s), nil
}

// Egress is the role's proxy policy: the hosts it may CONNECT to, and
// whether any other public host passes too.
func (r Role) Egress() (hosts []string, anyPublic bool) {
	return slices.Clone(grants[r].hosts), grants[r].web
}

// Login says whether the role runs a session, which needs the lane's login.
func (r Role) Login() bool { return grants[r].login }

// Writes says whether the role may write its working folder.
func (r Role) Writes() bool { return grants[r].write }

// Ports is the run of loopback ports the process may bind and connect to.
type Ports struct{ First, Count int }

func (p Ports) String() string { return fmt.Sprintf("%d-%d", p.First, p.First+p.Count-1) }

// Author is the git identity of the commits a worker makes.
type Author struct{ Name, Email string }

// Spec is one start. Every path is absolute, clean and free of symlinks
// (Seatbelt matches the resolved path): the caller resolves, Validate checks
// how they relate.
type Spec struct {
	Role    Role
	Home    string   // the user's real home
	Deny    []string // the Ultron homes: closed whatever else is opened
	Repo    string   // the project folder: read-only for every role
	Dir     string   // where the command runs: writable for writer and gate
	Run     string   // this start's own folder: home/, tmp/, claude/
	Cache   string   // outlives the start, so read-only for every role: browsers installed from outside
	Tools   []string // toolchains: read and exec
	Path    []string // PATH entries, ahead of the system ones
	Read    []string // read-only extras
	Ports   Ports
	Own     []int  // the ports this home's brain and database are on
	Proxy   int    // the egress proxy's loopback port
	Browser string // folder of the headless shell a smoke may start
	Author  Author
}

// SystemPath closes every PATH. The command line tools come first:
// /usr/bin/git and its kind are xcrun shims that die under deny-default.
const SystemPath = "/Library/Developer/CommandLineTools/usr/bin:/usr/bin:/bin:/usr/sbin:/sbin"

var (
	systemRead = []string{"/bin", "/sbin", "/usr", "/System", "/Library/Developer/CommandLineTools",
		"/private/etc", "/private/var/db/timezone", "/private/var/select", "/dev/fd"}
	// Nodes a path lookup stats on its way: metadata only, never content.
	systemStat  = []string{"/dev", "/etc", "/tmp", "/var", "/private", "/private/tmp", "/private/var", "/private/var/db", "/Library", "/Library/Developer"}
	devices     = []string{"/dev/null", "/dev/zero", "/dev/random", "/dev/urandom", "/dev/dtracehelper"}
	browserPort = `^org\.chromium\.Chromium\.MachPortRendezvousServer\.[0-9]+$`
)

// ultronPorts are the first brain's, its database's and the test database's
// (deploy/compose.yaml, scripts/test-pg.sh); Spec.Own adds the home's. From ephemeral on, macOS picks
// a port for whoever asks for any, another start's proxy among them.
var ultronPorts = []int{7730, 5440, 5441}

const ephemeral = 49152

// browsersDir is Playwright's folder below the cache.
const browsersDir = "ms-playwright"

// envFile matches a path with a .env* component in any letter case (the
// volume folds case), .env.example apart.
const (
	envFile    = `/\.[eE][nN][vV][^/]*(/|$)`
	envExample = `/\.[eE][nN][vV]\.[eE][xX][aA][mM][pP][lL][eE]$`
)

// Validate refuses a spec whose paths would open what the fence closes.
// The profile's last rules hold without it; this says why, before a start.
func (s Spec) Validate() error {
	if _, ok := grants[s.Role]; !ok {
		return fmt.Errorf("fence: %q is not a role", s.Role)
	}
	named := []struct{ name, path string }{{"home", s.Home}, {"repo", s.Repo}, {"dir", s.Dir}, {"run", s.Run}, {"cache", s.Cache}}
	for _, p := range s.Deny {
		named = append(named, struct{ name, path string }{"deny", p})
	}
	for _, p := range s.Tools {
		named = append(named, struct{ name, path string }{"tools", p})
	}
	for _, p := range s.Path {
		named = append(named, struct{ name, path string }{"path", p})
	}
	for _, p := range s.Read {
		named = append(named, struct{ name, path string }{"read", p})
	}
	if s.Browser != "" {
		named = append(named, struct{ name, path string }{"browser", s.Browser})
	}
	for _, n := range named {
		if err := checkPath(n.path); err != nil {
			return fmt.Errorf("fence: %s: %w", n.name, err)
		}
	}
	if len(s.Deny) == 0 {
		return errors.New("fence: deny: no Ultron home to close")
	}
	closed := s.closed()
	projects := []string{filepath.Join(s.Home, "www"), filepath.Dir(s.Repo)}
	for _, n := range named[1:] {
		if n.name == "deny" || n.name == "path" {
			continue
		}
		open := n.name != "repo" && n.name != "tools" && n.name != "read" && n.name != "browser"
		switch {
		case within(s.Home, n.path):
			return fmt.Errorf("fence: %s %s holds the home folder", n.name, n.path)
		case open && within(n.path, s.Repo):
			return fmt.Errorf("fence: %s %s is inside the project folder %s, which stays read-only", n.name, n.path, s.Repo)
		case open && within(s.Repo, n.path):
			return fmt.Errorf("fence: %s %s holds the project folder %s, which stays read-only", n.name, n.path, s.Repo)
		}
		for _, all := range projects {
			if within(all, n.path) {
				return fmt.Errorf("fence: %s %s holds the folder of every project, %s", n.name, n.path, all)
			}
		}
		for _, c := range closed {
			if within(n.path, c) || within(c, n.path) {
				return fmt.Errorf("fence: %s %s overlaps %s, which is always closed", n.name, n.path, c)
			}
		}
		if rel, err := filepath.Rel(s.Home, n.path); err == nil && strings.HasPrefix(rel, ".claude") {
			return fmt.Errorf("fence: %s %s overlaps the Claude home, which is always closed", n.name, n.path)
		}
	}
	// What the command may write must not be a toolchain, or what it only reads.
	for _, n := range named {
		if n.name != "dir" && n.name != "run" && n.name != "cache" {
			continue
		}
		for _, g := range named {
			if (g.name == "tools" || g.name == "read" || g.name == "browser") && (within(n.path, g.path) || within(g.path, n.path)) {
				return fmt.Errorf("fence: %s %s overlaps %s %s, which stays read-only", n.name, n.path, g.name, g.path)
			}
		}
	}
	for _, p := range s.Path {
		if !slices.ContainsFunc(s.Tools, func(t string) bool { return within(p, t) }) {
			return fmt.Errorf("fence: path %s is in no tools folder", p)
		}
	}
	if s.Ports.First < 1024 || s.Ports.Count < 1 || s.Ports.Count > 100 || s.Ports.First+s.Ports.Count-1 > 65535 {
		return fmt.Errorf("fence: ports: want 1 to 100 ports from 1024 up, got %d from %d", s.Ports.Count, s.Ports.First)
	}
	for _, own := range slices.Concat(ultronPorts, s.Own) {
		if s.Ports.First <= own && own < s.Ports.First+s.Ports.Count {
			return fmt.Errorf("fence: ports: %s holds %d, a port of Ultron's own", s.Ports, own)
		}
	}
	if s.Ports.First+s.Ports.Count > ephemeral {
		return fmt.Errorf("fence: ports: %s reaches the range the system hands out, from %d", s.Ports, ephemeral)
	}
	if s.Proxy < 1 || s.Proxy > 65535 {
		return fmt.Errorf("fence: proxy port %d", s.Proxy)
	}
	return nil
}

// closed is what no grant opens, for reading or writing.
func (s Spec) closed() []string {
	return append(slices.Clone(s.Deny),
		filepath.Join(s.Home, ".ssh"),
		filepath.Join(s.Home, ".aws"),
		filepath.Join(s.Home, ".netrc"),
		filepath.Join(s.Home, ".config", "gh"),
		filepath.Join(s.Home, "Library", "Application Support"),
		filepath.Join(s.Home, "Library", "Keychains"),
		"/Library/Keychains",
		"/private/var/run/docker.sock",
		filepath.Join(s.Home, ".docker"))
}

// checkPath refuses what cannot be written into an SBPL string as it is.
func checkPath(p string) error {
	if !filepath.IsAbs(p) || filepath.Clean(p) != p || p == "/" {
		return fmt.Errorf("%q is not a clean absolute path below /", p)
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' {
			return fmt.Errorf("%q holds a character a profile cannot carry", p)
		}
	}
	return nil
}

func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// Profile is the SBPL text of a valid spec.
func (s Spec) Profile() (string, error) {
	if err := s.Validate(); err != nil {
		return "", err
	}
	return s.profile(), nil
}

func (s Spec) profile() string {
	g := grants[s.Role]
	var b strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	sub := func(paths []string) string { return filters("subpath", paths) }

	line("(version 1)")
	line("(deny default)")
	line("(allow process-fork)")
	line("(allow process-info* (target same-sandbox))")
	line("(allow signal (target same-sandbox))")
	line("(allow sysctl-read)")

	line("; system")
	line(`(allow file-read* (literal "/"))`)
	line("(allow file-read-metadata %s)", filters("literal", systemStat))
	line("(allow file-read* process-exec %s)", sub(systemRead))
	line("(allow file-read* file-write* %s)", filters("literal", devices))

	open := []string{s.Repo, s.Dir, s.Run, s.Cache}
	read := slices.Concat(s.Tools, s.Read)
	if s.Browser != "" {
		read = append(read, s.Browser)
	}
	line("; the way to each grant: metadata only")
	if anc := ancestors(slices.Concat(open, read)); len(anc) > 0 {
		line("(allow file-read-metadata %s)", filters("literal", anc))
	}
	line("; grants")
	if len(s.Tools) > 0 || s.Browser != "" {
		line("(allow file-read* process-exec %s)", sub(sorted(read[:len(s.Tools)], read[len(s.Tools)+len(s.Read):])))
	}
	if len(s.Read) > 0 {
		line("(allow file-read* %s)", sub(sorted(s.Read)))
	}
	line("(allow file-read* process-exec %s)", sub(sorted(open)))
	writable := []string{s.Run}
	if g.write {
		writable = append(writable, s.Dir)
	}
	line("(allow file-write* %s)", sub(sorted(writable)))

	line("; network: loopback only, by port")
	line(`(allow network-outbound (remote ip "localhost:%d"))`, s.Proxy)
	for p := s.Ports.First; p < s.Ports.First+s.Ports.Count; p++ {
		line(`(allow network-bind network-inbound (local ip "localhost:%d"))`, p)
		line(`(allow network-outbound (remote ip "localhost:%d"))`, p)
	}

	if s.Browser != "" && g.write {
		line("; browser")
		// Its processes find each other by a port named after the pid, and it
		// asks the power manager not to nap. Nothing of the window server or
		// of launch services, and nothing of the user's temp folder, where the
		// sockets of the browsers outside are: whoever connects to one has that
		// browser open any page. A headless shell needs none of it.
		line(`(allow mach-register mach-lookup (global-name-regex #"%s"))`, browserPort)
		line(`(allow iokit-open-user-client (iokit-user-client-class "RootDomainUserClient"))`)
	}

	line("; always closed, whatever a grant above opened")
	line("(deny file-read* file-write* process-exec %s)", sub(sorted(s.closed())))
	line(`(deny file-read* file-write* process-exec (regex #"^%s/\.claude"))`, regexpQuote(s.Home))
	line(`(deny file-read* file-write* process-exec (require-all (regex #"%s") (require-not (regex #"%s"))))`, envFile, envExample)
	line("(deny file-write* (subpath %q))", s.Repo)
	// A granted folder moved away leaves its name to a symlink, which the
	// next start would resolve and grant.
	line("(deny file-write-create file-write-unlink %s)", filters("literal", []string{s.Dir, s.Run}))
	// Every item and role runs what is there.
	line("(deny file-write* (subpath %q))", s.Cache)
	if s.Role == RoleGate || s.Role == RoleLive {
		// A gate's checkout outlives it: a .git planted there (hooks,
		// fsmonitor) would run on the next git command of the user.
		line("(deny file-write* (subpath %q))", filepath.Join(s.Dir, ".git"))
	}
	return b.String()
}

func filters(kind string, paths []string) string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = fmt.Sprintf("(%s %q)", kind, p)
	}
	return strings.Join(out, " ")
}

func sorted(lists ...[]string) []string {
	all := slices.Concat(lists...)
	slices.Sort(all)
	return slices.Compact(all)
}

// ancestors lists every folder above the paths, below the root.
func ancestors(paths []string) []string {
	var out []string
	for _, p := range paths {
		for d := filepath.Dir(p); d != "/" && d != "."; d = filepath.Dir(d) {
			out = append(out, d)
		}
	}
	return sorted(out)
}

// regexpQuote escapes a checked path for an SBPL regex.
func regexpQuote(p string) string {
	var b strings.Builder
	for _, r := range p {
		if strings.ContainsRune(`.+*?()[]{}|^$`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
