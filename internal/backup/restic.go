package backup

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// EnvExcludes are on every backup, case-folded, and no config can lift them:
// an env file anywhere (one may hold production secrets) never leaves
// the host. They match the names config.IsEnvFile matches.
var EnvExcludes = []string{".env*", "*.env"}

// Secrets are the repository password and the rest-server password, read
// from the Keychain at run time.
type Secrets struct {
	Password     string
	RestPassword string
}

// Repo is one restic repository, driven through the host's restic binary.
// restic in a Docker Desktop container cannot read bind-mounted macOS files
// (every read fails with EIO, measured on 0.16.5-0.18.1), so it runs natively.
type Repo struct {
	Bin        string // absolute path of restic
	Repository string // rest:http://host:port/path/ or an absolute path
	RestUser   string
	Host       string // the snapshot host name, stable across renames
	Home       string // ULTRON_HOME; its tokens and pg passwords are never backed up
	CacheDir   string
	Secrets    Secrets
	// Timeout bounds every restic call; zero means BackupTimeout for a
	// backup and CallTimeout for any other call.
	Timeout time.Duration
	// ProbeTimeout bounds the rest-server probe; zero means ProbeTimeout.
	ProbeTimeout time.Duration
}

// A hung restic (an unreachable tailnet, a server that accepts and never
// answers) is killed, so a scheduled run ends before the next one starts.
const (
	BackupTimeout = 45 * time.Minute
	CallTimeout   = 10 * time.Minute
	ProbeTimeout  = 5 * time.Second
)

// ErrUnreachable is a rest-server that does not answer the probe.
var ErrUnreachable = errors.New("repository unreachable")

// Probe sends one unauthenticated request to a rest: repository and takes
// any HTTP answer as reachable; restic itself retries for minutes first.
func (r Repo) Probe(ctx context.Context) error {
	raw, ok := strings.CutPrefix(r.Repository, "rest:")
	if !ok {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("restic: bad repository URL")
	}
	addr := u.Host
	if u.Port() == "" {
		port := "80"
		if u.Scheme == "https" {
			port = "443"
		}
		addr = net.JoinHostPort(u.Hostname(), port)
	}
	d := r.ProbeTimeout
	if d <= 0 {
		d = ProbeTimeout
	}
	pctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	req, err := http.NewRequestWithContext(pctx, http.MethodHead, (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}).String(), nil)
	if err != nil {
		return fmt.Errorf("restic: bad repository URL")
	}
	c := http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("restic: probe cut short: %w", ctx.Err())
		}
		return fmt.Errorf("%w: %s", ErrUnreachable, addr)
	}
	res.Body.Close()
	return nil
}

// run passes the repository password on fd 3, so it is in no environment
// another process can read; restic takes the rest-server password only from
// its environment, which is the child's alone.
func (r Repo) run(ctx context.Context, out io.Writer, args []string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("restic %s: not started: %w", args[0], err)
	}
	if err := r.Probe(ctx); err != nil {
		return err
	}
	d := r.Timeout
	if d <= 0 {
		d = CallTimeout
		if args[0] == "backup" {
			d = BackupTimeout
		}
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	if err := os.MkdirAll(r.CacheDir, 0o700); err != nil {
		return err
	}
	if r.Secrets.Password == "" || strings.ContainsAny(r.Secrets.Password+r.Secrets.RestPassword, "\r\n\x00") {
		return errors.New("restic: the repository password is empty or not a single line")
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	defer pr.Close()
	go func() {
		_, _ = io.WriteString(pw, r.Secrets.Password)
		pw.Close()
	}()
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Env = []string{"HOME=" + os.Getenv("HOME"), "TMPDIR=" + os.TempDir(), "RESTIC_REPOSITORY=" + r.Repository,
		"RESTIC_CACHE_DIR=" + r.CacheDir, "RESTIC_PASSWORD_FILE=/dev/fd/3"}
	if r.RestUser != "" {
		cmd.Env = append(cmd.Env, "RESTIC_REST_USERNAME="+r.RestUser, "RESTIC_REST_PASSWORD="+r.Secrets.RestPassword)
	}
	cmd.ExtraFiles = []*os.File{pr}
	cmd.Stdout = out
	var stderr capped
	cmd.Stderr = &stderr
	// SIGINT lets restic release its repository lock; WaitDelay then kills.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("restic %s: killed on timeout: %w", args[0], ctx.Err())
		}
		return fmt.Errorf("restic %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// Init creates the repository.
func (r Repo) Init(ctx context.Context) error {
	return r.run(ctx, io.Discard, []string{"init"})
}

// SecretExcludes are the ULTRON_HOME files no set may ship, whatever its
// paths: the hook tokens, the Postgres password files and the typed turns of
// a harvest try, by absolute path and, for a set that reaches the home through another symlink, by the
// home's name (restic matches a relative pattern at any depth).
func SecretExcludes(home string) []string {
	return []string{filepath.Join(home, "tokens"), filepath.Join(home, "pg_*password*"), filepath.Join(filepath.Base(home), "tokens"),
		filepath.Join(config.HarvestDir(home), config.HarvestTries), filepath.Join(config.HarvestDir(filepath.Base(home)), config.HarvestTries)}
}

// PasswordExclude drops a Postgres password file by name anywhere, so a
// copy or hardlink outside the home is dropped too.
const PasswordExclude = "pg_*password*"

// BackupArgs is the restic command line of one set. The always-on excludes
// come first and the paths after "--", so no path is read as a flag. homes
// is ULTRON_HOME as configured and, when it differs, as resolved.
func BackupArgs(set, host string, homes, exclude, paths []string) []string {
	args := []string{"backup", "--json", "--quiet", "--host", host, "--tag", set}
	for _, x := range EnvExcludes {
		args = append(args, "--iexclude", x)
	}
	args = append(args, "--iexclude", PasswordExclude)
	for _, h := range homes {
		for _, x := range SecretExcludes(h) {
			args = append(args, "--iexclude", x)
		}
	}
	for _, x := range exclude {
		args = append(args, "--exclude", x)
	}
	return append(append(args, "--"), paths...)
}

// Summary is restic's closing backup message.
type Summary struct {
	SnapshotID   string `json:"snapshot_id"`
	FilesNew     int64  `json:"files_new"`
	FilesChanged int64  `json:"files_changed"`
	FilesTotal   int64  `json:"total_files_processed"`
	BytesTotal   int64  `json:"total_bytes_processed"`
	DataAdded    int64  `json:"data_added"`
}

// Backup snapshots paths (each must exist) under the set's tag.
func (r Repo) Backup(ctx context.Context, set string, exclude, paths []string) (Summary, error) {
	homes, err := r.homes()
	if err != nil {
		return Summary{}, err
	}
	for _, p := range paths {
		if _, err := os.Lstat(p); err != nil {
			return Summary{}, err
		}
		if err := underHomeAsWritten(p, homes); err != nil {
			return Summary{}, err
		}
	}
	var out bytes.Buffer
	if err := r.run(ctx, &out, BackupArgs(set, r.Host, homes, exclude, paths)); err != nil {
		return Summary{}, err
	}
	sc := bufio.NewScanner(&out)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var m struct {
			Type string `json:"message_type"`
			Summary
		}
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.Type == "summary" && m.SnapshotID != "" {
			return m.Summary, nil
		}
	}
	return Summary{}, errors.New("restic backup: no summary")
}

// homes fails closed: a home restic would read as a pattern, or one that
// does not resolve, could leave its secrets unmatched.
func (r Repo) homes() ([]string, error) {
	if !filepath.IsAbs(r.Home) || filepath.Clean(r.Home) != r.Home || strings.ContainsAny(r.Home, "*?[\\") {
		return nil, fmt.Errorf("restic backup: ULTRON_HOME %q is not a clean absolute path free of pattern characters", r.Home)
	}
	real, err := filepath.EvalSymlinks(r.Home)
	if err != nil {
		return nil, fmt.Errorf("restic backup: ULTRON_HOME does not resolve: %w", err)
	}
	if strings.ContainsAny(real, "*?[\\") {
		return nil, fmt.Errorf("restic backup: ULTRON_HOME resolves to %q, which holds pattern characters", real)
	}
	if real != r.Home {
		return []string{r.Home, real}, nil
	}
	return []string{r.Home}, nil
}

// underHomeAsWritten refuses a path that resolves inside the home but is
// not written under it (`~/h -> $ULTRON_HOME`, then `~/h/tokens`): restic
// keeps the path as given, so the absolute excludes would miss it. Case is
// folded like --iexclude folds it. homes ends with the resolved home.
// "Inside" is by file identity, so a firmlink spelling
// (/System/Volumes/Data/Users/...) or another Unicode normalization of the
// home is caught too.
func underHomeAsWritten(p string, homes []string) error {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return err
	}
	hi, err := os.Stat(homes[len(homes)-1])
	if err != nil {
		return err
	}
	rel, ok := "", false
	for d := real; ; d = filepath.Dir(d) {
		if fi, err := os.Stat(d); err == nil && os.SameFile(fi, hi) {
			rel, ok = real[len(d):], true
			break
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	if !ok {
		return nil
	}
	for _, h := range homes {
		if r, ok := cutDirFold(filepath.Clean(p), h); ok && r == strings.ToLower(rel) {
			return nil
		}
	}
	return fmt.Errorf("restic backup: %s reaches ULTRON_HOME through another spelling (symlink, firmlink or Unicode form); list it under ULTRON_HOME as written", p)
}

// cutDirFold is p relative to dir ("" for dir itself) when p is dir or
// inside it, lowercased the way restic's --iexclude lowercases (not Go's
// simple folding, which equates U+00B5 and U+03BC). The rest is lowercase.
func cutDirFold(p, dir string) (string, bool) {
	p, dir = strings.ToLower(p), strings.ToLower(dir)
	if !strings.HasPrefix(p, dir) {
		return "", false
	}
	rest := p[len(dir):]
	if rest != "" && rest[0] != filepath.Separator {
		return "", false
	}
	return rest, true
}

// Snapshot is one entry of `restic snapshots --json`.
type Snapshot struct {
	ID    string    `json:"id"`
	Short string    `json:"short_id"`
	Time  time.Time `json:"time"`
	Tags  []string  `json:"tags"`
	Paths []string  `json:"paths"`
}

// Snapshots lists this host's snapshots, oldest first.
func (r Repo) Snapshots(ctx context.Context) ([]Snapshot, error) {
	var out bytes.Buffer
	if err := r.run(ctx, &out, []string{"snapshots", "--json", "--host", r.Host}); err != nil {
		return nil, err
	}
	var s []Snapshot
	if err := json.Unmarshal(out.Bytes(), &s); err != nil {
		return nil, fmt.Errorf("restic snapshots: %w", err)
	}
	slices.SortStableFunc(s, func(a, b Snapshot) int { return a.Time.Compare(b.Time) })
	return s, nil
}

// LatestBySet is the newest snapshot of each tag.
func LatestBySet(snaps []Snapshot) map[string]Snapshot {
	out := map[string]Snapshot{}
	for _, s := range snaps {
		for _, t := range s.Tags {
			if cur, ok := out[t]; !ok || s.Time.After(cur.Time) {
				out[t] = s
			}
		}
	}
	return out
}

// DumpFile writes one file of a snapshot to dst (0600).
func (r Repo) DumpFile(ctx context.Context, snapshot, path, dst string) error {
	if !filepath.IsAbs(path) || strings.HasPrefix(snapshot, "-") {
		return fmt.Errorf("restic dump: bad snapshot %q or path", snapshot)
	}
	_, err := writeFile(dst, func(f *os.File) error {
		return r.run(ctx, f, []string{"dump", snapshot, path})
	})
	return err
}
