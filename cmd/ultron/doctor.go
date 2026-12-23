package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/governor"
	"github.com/DanielSilva33/ultron/internal/edge/limits"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/install"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/repository/sessionfile"
	"github.com/DanielSilva33/ultron/internal/repository/spool"
)

const hookP95Budget = install.HookP95Budget

// hookInProcP95Budget is what the hook may take inside its own process: it
// runs in under 1 ms, on a loaded machine too.
const hookInProcP95Budget = 3 * time.Millisecond

func doctor(args []string) error {
	fl := flag.NewFlagSet("doctor", flag.ContinueOnError)
	healthz := fl.Bool("healthz", false, "GET /healthz on the local brain; exit 1 unless 200")
	bench := fl.Int("hook-bench", 0, "spawn `ultron hook` N times on the fixtures; exit 1 if p95 inside the hook > 3 ms")
	canary := fl.Bool("canary", false, "run 12 planted fake secrets through `ultron hook`; exit 1 unless all are blocked")
	counts := fl.Bool("counts", false, "print row counts and run counters, read as ultron_ro (operator token)")
	cfg := fl.Bool("config", false, "validate config.json and refresh the hook cache; exit 1 if invalid")
	par := fl.String("parity", "", "compare a session's transcript token totals with the brain's; exit 1 if a field differs > 1%")
	transcripts := fl.String("transcripts", "", "transcripts root for --parity, --attribution --dry-run and --cost (default ~/.claude/projects)")
	attrib := fl.String("attribution", "", "compare a session's context classes with its total input in the brain; exit 1 if they differ > 5%")
	dry := fl.Bool("dry-run", false, "with --attribution: rebuild from the transcripts only, contact no brain")
	costs := fl.Bool("cost", false, "with --attribution: split the session's usage per run and model into billed categories at list price; exit 1 if a category differs > 1% from the usage totals")
	lim := fl.Bool("limits", false, "validate limits.sources in config.json and read each file; exit 1 if a source is invalid")
	mem := fl.Bool("memory", false, "verify the memory journal's hash chain and compare its head with the database; exit 1 on a truncated tail, a broken chain or a mismatch")
	items := fl.Bool("items", false, "fold the item journal and compare it with the rows, in the brain; exit 1 on a mismatch, naming the items")
	fit := fl.Bool("meter-fit", false, "fit the plan meter's weights per token category from the brain's 5h samples and usage; exit 1 when refused (under 20 usable windows)")
	sig := fl.String("signal", "", "with --healthz, --config, --memory, --items, --limits, --canary, --hook-bench, --index or --probe: report a failing check to the brain as a signal of this project; the check's own exit is unchanged")
	turnsFlag := fl.Bool("turns", false, "show the turn capture: switch, last pass, drops by reason; exit 1 when it is on and failing or stale")
	lanes := fl.Bool("lanes", false, "look at the loop of each project in lane.json; exit 1 when one has work and does not run, or stopped itself (agent token)")
	starts := fl.Bool("starts", false, "count the subagent runs that start more than 2 minutes before their first API call (agent token)")
	probe := fl.Bool("probe", false, "search for 5 pieces indexed yesterday (UTC) by their titles and keep the counts for the weekly report; exit 1 when under 3 of 5 are in the top 5 (operator token without --project)")
	mirror := fl.Bool("index", false, "compare the files under each enabled index root with the docs in the index, counts only; exit 1 on a file an index run left behind, or a root that cannot be read or is gone in 2 checks in a row")
	project := fl.String("project", "", "with --probe: this project's pieces only (agent token)")
	if err := fl.Parse(args); err != nil {
		return err
	}
	if err := cutBrainInstall(context.Background(), os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "the note of a cut brain install: %v\n", err)
	}
	if len(args) == 0 {
		return doctorAll(context.Background(), launchctl, os.Stdout)
	}
	if *lanes {
		return lanesCheck(context.Background(), brainURL(), os.Stdout)
	}
	err := doctorCheck(fl, starts, turnsFlag, fit, mem, items, healthz, bench, canary, counts, cfg, lim, attrib, costs, dry, transcripts, par, probe, mirror, project)
	if *sig != "" {
		signalDoctor(fl, *sig, err, os.Stdout, os.Stderr)
	}
	return err
}

func doctorCheck(fl *flag.FlagSet, starts, turnsFlag, fit, mem, items, healthz *bool, bench *int, canary, counts, cfg, lim *bool, attrib *string, costs, dry *bool, transcripts, par *string, probe, mirror *bool, project *string) error {
	switch {
	case *starts:
		home, err := config.Home()
		if err != nil {
			return err
		}
		return startsCount(context.Background(), home, brainURL(), os.Stdout)
	case *turnsFlag:
		home, err := config.Home()
		if err != nil {
			return err
		}
		return checkTurns(home, time.Now(), os.Stdout)
	case *fit:
		home, err := config.Home()
		if err != nil {
			return err
		}
		return meterFitCheck(context.Background(), home, brainURL(), os.Stdout)
	case *mem:
		home, err := config.Home()
		if err != nil {
			return err
		}
		return memoryCheck(context.Background(), home, brainURL(), os.Stdout)
	case *items:
		home, err := config.Home()
		if err != nil {
			return err
		}
		return itemsCheck(context.Background(), home, brainURL(), os.Stdout)
	case *healthz:
		return checkHealth()
	case *bench > 0:
		return hookBench(*bench)
	case *canary:
		return canaryCheck()
	case *counts:
		return printCounts()
	case *cfg:
		return checkConfig(os.Stdout)
	case *lim:
		return checkLimits(os.Stdout)
	case *attrib != "" && *costs && *dry:
		root, err := transcriptsRoot(*transcripts)
		if err != nil {
			return err
		}
		return costDry(root, *attrib, os.Stdout)
	case *attrib != "" && *costs:
		home, err := config.Home()
		if err != nil {
			return err
		}
		root, err := transcriptsRoot(*transcripts)
		if err != nil {
			return err
		}
		return costCheck(context.Background(), home, brainURL(), root, *attrib, os.Stdout)
	case *attrib != "" && *dry:
		root, err := transcriptsRoot(*transcripts)
		if err != nil {
			return err
		}
		return attributionDry(root, *attrib, os.Stdout)
	case *attrib != "":
		home, err := config.Home()
		if err != nil {
			return err
		}
		return attributionCheck(context.Background(), home, brainURL(), *attrib, os.Stdout)
	case *par != "":
		home, err := config.Home()
		if err != nil {
			return err
		}
		if *transcripts, err = transcriptsRoot(*transcripts); err != nil {
			return err
		}
		return parityCheck(context.Background(), home, *transcripts, brainURL(), *par, os.Stdout)
	case *mirror:
		home, err := config.Home()
		if err != nil {
			return err
		}
		return mirrorCheck(context.Background(), home, brainURL(), time.Now, os.Stdout)
	case *probe:
		home, err := config.Home()
		if err != nil {
			return err
		}
		p := strings.ToLower(*project)
		c, err := reportClient(home, brainURL(), p, "a probe of every project")
		if err != nil {
			return err
		}
		return probeCheck(context.Background(), c, home, p, time.Now(), os.Stdout)
	}
	fl.Usage()
	return nil
}

// cutBrainInstall says how to repair a brain install that was cut; it never
// changes the doctor's verdict.
func cutBrainInstall(ctx context.Context, out io.Writer) error {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return nil // the brain's container has none, and no install either
	}
	home, err := config.Home()
	if err != nil {
		return nil // the check itself says so
	}
	place := placeOf(home)
	l := install.DefaultLayout(userHome, place.Slug())
	return l.CutBrainInstall(ctx, func(ctx context.Context) (string, error) {
		return healthVersion(ctx, healthzOf(place))
	}, commandOf(l), out)
}

func transcriptsRoot(flag string) (string, error) {
	if flag != "" {
		return flag, nil
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(userHome, ".claude", "projects"), nil
}

// checkConfig validates config.json and recompiles a stale hook cache. A
// missing root is a warning: init may run before the folder exists.
func checkConfig(out io.Writer) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	u, err := userConfig(home)
	if err != nil {
		return err
	}
	for _, r := range u.Roots {
		state := "ok"
		if !config.Exists(r) {
			state = "missing (warning)"
		}
		fmt.Fprintf(out, "root %s: %s\n", r, state)
	}
	fmt.Fprintf(out, "host %s (%s), default tier %s, %d tier overrides, %d aliases\n",
		u.Host.Name, u.Host.Kind, u.DefaultTier, len(u.Tiers), len(u.Aliases))
	if userHome, err := os.UserHomeDir(); err == nil {
		fmt.Fprintln(out, "harvest: "+harvestState(home, userHome, u, time.Now()))
	}
	if config.HookCacheFresh(home) {
		fmt.Fprintln(out, "hook cache: fresh")
	} else {
		if err := config.CompileHook(home, u); err != nil {
			return err
		}
		fmt.Fprintln(out, "hook cache: recompiled")
	}
	place, err := u.Place()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "brain: compose project %s on port %d, postgres on %d, volume %s\n", place.Project, place.Port, place.PostgresPort, place.Volume)
	fmt.Fprintln(out, vectorLine(place, home))
	if len(u.Index) > 0 {
		q, err := config.ReadQuarantines(config.QuarantinesPath(home))
		if err != nil {
			return fmt.Errorf("index quarantines: %w", err)
		}
		fmt.Fprintln(out, quarantineLine(q))
	}
	r, err := config.LoadRouting(config.RoutingFile(os.Getenv, home))
	if err != nil {
		return fmt.Errorf("routing: %w", err)
	}
	fmt.Fprintf(out, "routing: %d providers, %d roles\n", len(r.Providers), len(r.Routing.Roles))
	rules := governorRules(u.Governor)
	fmt.Fprintln(out, governorLine(rules))
	for _, w := range governorLowHolds(rules) {
		fmt.Fprintln(out, w)
	}
	fmt.Fprintln(out, neverPublishLine(home, u))
	if err := lanesStopped(home, out); err != nil {
		return err
	}
	if typos := governorTypos(u.Governor); len(typos) > 0 {
		return errors.New(strings.Join(typos, "\n"))
	}
	return nil
}

func neverPublishLine(home string, u config.User) string {
	if len(u.NeverPublish) == 0 {
		return "never_publish: not there, so nothing can be published"
	}
	owners, err := config.NeverPublish(home)
	if err != nil {
		return "never_publish: no good, so nothing can be published: " + err.Error()
	}
	return fmt.Sprintf("never_publish: %d owners", len(owners))
}

func quarantineLine(q config.Quarantines) string {
	if q.At.IsZero() {
		return "index: no run recorded"
	}
	total, by := 0, ""
	for _, name := range slices.Sorted(maps.Keys(q.Files)) {
		if n := q.Files[name]; n > 0 {
			total += n
			by += fmt.Sprintf(" %s=%d", name, n)
		}
	}
	line := fmt.Sprintf("index: quarantined_files=%d (run of %s)", total, q.At.Format(time.RFC3339))
	if total > 0 {
		line += ", left out whole (warning):" + by
	}
	line += fmt.Sprintf("\nindex: excluded_notes=%d", q.UnreadNotes)
	if q.UnreadNotes > 0 {
		line += ", their frontmatter cannot be read (warning)"
	}
	return line
}

// checkLimits is strict where the agent is tolerant: any bad source fails.
// A missing or unreadable file is a warning: the writer may not have run yet.
func checkLimits(out io.Writer) error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	u, err := userConfig(home)
	if err != nil {
		return err
	}
	srcs, bad := u.LimitSources(home)
	for _, s := range srcs {
		state := "ok"
		r, err := limits.ReadSource(limits.Source{Path: s.Path, Shape: s.Shape, Meter: s.Meter})
		switch {
		case errors.Is(err, fs.ErrNotExist):
			state = "missing (warning)"
		case err != nil:
			state = "unreadable (warning): " + err.Error()
		default:
			state = fmt.Sprintf("%s, %d windows, sampled %s", state, len(r.Windows), r.SampledAt.UTC().Format(time.RFC3339))
		}
		fmt.Fprintf(out, "limits %s %s %s: %s\n", s.Meter, s.Shape, s.Path, state)
	}
	if bad != nil {
		return bad
	}
	if len(srcs) == 0 {
		fmt.Fprintln(out, "limits: no sources (no limits shipped)")
	}
	return nil
}

// printCounts reads with ultron_ro: a doctor never needs write access. It
// skips the brain's routes, so it is an operator verb.
func printCounts() error {
	home, err := config.Home()
	if err != nil {
		return err
	}
	if _, err := operatorToken(home, "doctor --counts"); err != nil {
		return err
	}
	pwFile := config.ROPasswordPath(home)
	if err := pinnedToHome("ULTRON_RO_PASSWORD_FILE", pwFile); err != nil {
		return err
	}
	url := or(os.Getenv("ULTRON_RO_DATABASE_URL"), placeOf(home).PostgresURL("ultron_ro"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := postgres.Open(ctx, url, pwFile)
	if err != nil {
		return err
	}
	defer pool.Close()
	cs, err := postgres.Counts(ctx, pool)
	if err != nil {
		return err
	}
	for _, c := range cs {
		fmt.Printf("%-14s %d\n", c.Name, c.N)
	}
	return nil
}

func checkHealth() error {
	_, port, err := net.SplitHostPort(or(os.Getenv("ULTRON_LISTEN"), config.DefaultListen))
	if err != nil {
		return fmt.Errorf("ULTRON_LISTEN: %w", err)
	}
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+port+"/healthz", nil)
	if err != nil {
		return err
	}
	// In the container the brain listens on one port and answers only to the
	// name of the published one.
	if public := os.Getenv("ULTRON_PUBLIC_PORT"); public != "" {
		req.Host = "127.0.0.1:" + public
	}
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: %s", resp.Status)
	}
	return nil
}

// hookBench measures what Claude Code pays: a fresh process per event, its
// stdin, the spool write and exit. Payloads cycle through the fixtures plus
// one 256 KiB Read response. The spool goes to a temp ULTRON_HOME.
func hookBench(n int) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	home, err := os.MkdirTemp("", "ultron-bench-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	payloads := edge.BenchPayloads()
	if err := writeFixtureConfig(home); err != nil {
		return err
	}
	env := append(os.Environ(), "ULTRON_HOME="+home, "ULTRON_OFF=")

	wall := make([]time.Duration, 0, n)
	for i := 0; i < n; i++ {
		cmd := exec.Command(self, "hook")
		cmd.Env = env
		cmd.Stdin = bytes.NewReader(payloads[i%len(payloads)])
		t0 := time.Now()
		err := cmd.Run()
		wall = append(wall, time.Since(t0))
		if err != nil {
			return fmt.Errorf("run %d: hook exited non-zero: %w", i, err)
		}
	}
	// The governed path on its own: one in twenty payloads would hide it.
	gov, err := benchGoverned(self, home, env, max(n/4, 20))
	if err != nil {
		return err
	}
	lines, inproc, hookErrors, err := readBenchSpool(config.SpoolDir(home))
	if err != nil {
		return err
	}
	fmt.Printf("hook-bench n=%d payloads=%d spool_lines=%d hook_errors=%d\n", n, len(payloads), lines, hookErrors)
	fmt.Printf("process wall: p50=%s p95=%s p99=%s max=%s\n", pct(wall, 50), pct(wall, 95), pct(wall, 99), pct(wall, 100))
	fmt.Printf("in-process (hook_us): p50=%s p95=%s max=%s\n", pct(inproc, 50), pct(inproc, 95), pct(inproc, 100))
	fmt.Printf("governed spawn (n=%d): p50=%s p95=%s max=%s\n", len(gov), pct(gov, 50), pct(gov, 95), pct(gov, 100))
	if lines != n+len(gov) || hookErrors != 0 {
		return fmt.Errorf("FAIL: %d spool lines and %d hook errors for %d runs", lines, hookErrors, n+len(gov))
	}
	warn, err := benchVerdict(wall, gov, inproc)
	for _, w := range warn {
		fmt.Println("WARN: " + w)
	}
	if err != nil {
		return err
	}
	fmt.Printf("PASS: in-process p95 %s <= %s\n", pct(inproc, 95), hookInProcP95Budget)
	return nil
}

// benchVerdict fails on what the hook itself costs. The wall time holds the
// start of a process, which a busy machine alone takes past its budget, so
// over that it only warns.
func benchVerdict(wall, gov, inproc []time.Duration) (warn []string, err error) {
	if p := pct(wall, 95); p > hookP95Budget {
		warn = append(warn, fmt.Sprintf("process wall p95 %s > %s: a slow start, or a busy machine", p, hookP95Budget))
	}
	if p := pct(gov, 95); p > hookP95Budget {
		warn = append(warn, fmt.Sprintf("governed spawn p95 %s > %s: a slow start, or a busy machine", p, hookP95Budget))
	}
	if len(inproc) < len(wall) {
		return warn, fmt.Errorf("FAIL: %d of %d runs say what the hook took", len(inproc), len(wall))
	}
	if p := pct(inproc, 95); p > hookInProcP95Budget {
		return warn, fmt.Errorf("FAIL: in-process p95 %s > budget %s", p, hookInProcP95Budget)
	}
	return warn, nil
}

// benchGoverned times a PreToolUse(Agent) against a state file that fires
// a rule: the hook reads the state, decides and logs. It checks the log,
// so a hook that skipped the governor cannot pass as a fast one.
func benchGoverned(self, home string, env []string, n int) ([]time.Duration, error) {
	now := time.Now()
	if _, err := (sessionfile.Store{Home: home}).SetHalt(now, "bench"); err != nil {
		return nil, err
	}
	st := governor.State{WrittenAt: now,
		Board: &governor.Board{Agents: []governor.Agent{{ID: "a1"}, {ID: "a2"}, {ID: "a3"}}, Items: []string{"DEMO-1"}, Projects: []string{edge.FixtureProject}}}
	if err := governor.Write(governor.StatePath(home), st); err != nil {
		return nil, err
	}
	payload := []byte(`{"session_id":"bench","cwd":"` + edge.FixtureRoot + "/" + edge.FixtureProject +
		`","hook_event_name":"PreToolUse","tool_name":"Agent","tool_input":{"subagent_type":"backend-dev","description":"Ada - backend-dev | DEMO-2"},"tool_use_id":"toolu_bench"}`)
	wall := make([]time.Duration, 0, n)
	for i := 0; i < n; i++ {
		cmd := exec.Command(self, "hook")
		cmd.Env = env
		cmd.Stdin = bytes.NewReader(payload)
		t0 := time.Now()
		err := cmd.Run()
		wall = append(wall, time.Since(t0))
		if err != nil {
			return nil, fmt.Errorf("governed run %d: hook exited non-zero: %w", i, err)
		}
	}
	if got := len(governor.ReadLog(governor.LogPath(home), now.Add(-time.Minute))); got != 3*n {
		return nil, fmt.Errorf("FAIL: the governor logged %d findings for %d spawns, want %d", got, n, 3*n)
	}
	return wall, nil
}

func readBenchSpool(dir string) (lines int, inproc []time.Duration, hookErrors int, err error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		return 0, nil, 0, err
	}
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			return 0, nil, 0, err
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, spool.MaxLine), spool.MaxLine)
		for sc.Scan() {
			var ev edge.Event
			if json.Unmarshal(sc.Bytes(), &ev) == nil {
				lines++
				inproc = append(inproc, time.Duration(ev.HookUS)*time.Microsecond)
				if ev.Event == "hook_error" {
					hookErrors++
				}
			}
		}
		fh.Close()
	}
	return lines, inproc, hookErrors, nil
}

func pct(ds []time.Duration, p int) time.Duration {
	if len(ds) == 0 {
		return 0
	}
	s := slices.Clone(ds)
	slices.Sort(s)
	i := (len(s)*p+99)/100 - 1
	if i < 0 {
		i = 0
	}
	return s[i].Round(10 * time.Microsecond)
}

// canaryCheck plants every canary in every free-text carrier, runs each
// payload through a fresh `ultron hook` into a temp spool, then greps the
// spool. Each carrier's control value must be found there first, or a
// carrier that stores nothing would pass vacuously.
func canaryCheck() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	home, err := os.MkdirTemp("", "ultron-canary-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(home)
	if err := writeFixtureConfig(home); err != nil {
		return err
	}
	env := append(os.Environ(), "ULTRON_HOME="+home, "ULTRON_OFF=")
	canaries := scanner.Canaries()
	carriers := edge.Carriers()
	run := func(payload []byte) error {
		cmd := exec.Command(self, "hook")
		cmd.Env, cmd.Dir, cmd.Stdin = env, home, bytes.NewReader(payload)
		return cmd.Run()
	}
	for _, c := range carriers {
		if err := run(c.Payload(edge.CanaryControl)); err != nil {
			return err
		}
		for _, k := range canaries {
			if err := run(c.Payload(k.Value)); err != nil {
				return err
			}
		}
	}
	// Reads only the 0700 temp home made above, which the child hook wrote;
	// the caller's ULTRON_HOME is overridden, so no user path or secret is read.
	files, err := filepath.Glob(filepath.Join(config.SpoolDir(home), "*.jsonl"))
	if err != nil {
		return err
	}
	var raw []byte
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		raw = append(raw, b...)
	}
	if err := checkCanaryControls(raw, carriers, len(canaries)); err != nil {
		return err
	}
	var leaked []string
	for _, k := range canaries {
		if edge.Leaked(raw, k.Needle) {
			leaked = append(leaked, k.Name)
			fmt.Printf("LEAKED  %-13s rule=%s\n", k.Name, k.Rule)
		} else {
			fmt.Printf("blocked %-13s rule=%s\n", k.Name, k.Rule)
		}
	}
	fmt.Printf("canary: %d/%d blocked across %d carriers\n", len(canaries)-len(leaked), len(canaries), len(carriers))
	if len(leaked) > 0 {
		return fmt.Errorf("FAIL: leaked %s", strings.Join(leaked, ", "))
	}
	return nil
}

// checkCanaryControls checks the spool holds one line per run, in run order,
// and that each carrier's control value landed in that carrier's field.
func checkCanaryControls(raw []byte, carriers []edge.Carrier, canaries int) error {
	if want := len(carriers) * (canaries + 1); bytes.Count(raw, []byte("\n")) != want {
		return fmt.Errorf("FAIL: %d spool lines, want %d", bytes.Count(raw, []byte("\n")), want)
	}
	lines := bytes.Split(raw, []byte("\n"))
	for i, c := range carriers {
		var m map[string]any
		if json.Unmarshal(lines[i*(canaries+1)], &m) != nil || m[c.Field] != edge.CanaryControl {
			return fmt.Errorf("FAIL: the control value did not land in %s (%s)", c.Field, c.Name)
		}
	}
	return nil
}

// itemsCheck asks the brain to hold the item rows against their journal.
func itemsCheck(ctx context.Context, home, brain string, out io.Writer) error {
	if err := brainclient.CheckURL(brain); err != nil {
		return err
	}
	tok, err := config.ReadSecret(agentTokenFile(home))
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	v, err := (&brainclient.Client{BaseURL: brain, Token: tok}).ItemVerify(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("items: not compared with the journal: %w", err)
	case v.State == "ok":
		_, err = fmt.Fprintf(out, "items ok: %d rows match a fold of %d events\n", v.Items, v.Events)
		return err
	case v.StoppedAt > 0:
		return fmt.Errorf("items: the rules refuse the event at seq %d of %s; later events are not compared", v.StoppedAt, strings.Join(v.IDs, ", "))
	}
	more := ""
	if n := v.Drifted - len(v.IDs); n > 0 {
		more = fmt.Sprintf(" and %d more", n)
	}
	return fmt.Errorf("items: %d of %d differ from the journal: %s%s", v.Drifted, v.Items, strings.Join(v.IDs, ", "), more)
}

// doctorSignals are the checks a failure of which is a signal; the
// fingerprint is the flag's name, never anything a check printed.
var doctorSignals = []string{"healthz", "config", "memory", "items", "limits", "canary", "hook-bench", "index", "probe"}

// signalDoctor reports a failed check to the brain. It never changes what
// doctor returns: a report that fails is one line on errw.
func signalDoctor(fl *flag.FlagSet, project string, checkErr error, out, errw io.Writer) {
	check := ""
	fl.Visit(func(f *flag.Flag) {
		if check == "" && slices.Contains(doctorSignals, f.Name) {
			check = f.Name
		}
	})
	switch {
	case check == "":
		fmt.Fprintln(errw, "signal: not reported: --signal goes with one of --"+strings.Join(doctorSignals, ", --"))
		return
	case checkErr == nil, errors.Is(checkErr, errCheckBusy):
		return
	}
	home, err := config.Home()
	if err == nil {
		err = reportSignal(context.Background(), out, home, brainURL(),
			api.SignalRequest{Project: strings.ToLower(project), Kind: domain.SignalDoctor, Fingerprint: check})
	}
	if err != nil {
		fmt.Fprintln(errw, "signal: not reported:", err)
	}
}

func reportSignal(ctx context.Context, out io.Writer, home, brain string, req api.SignalRequest) error {
	if err := brainclient.CheckURL(brain); err != nil {
		return err
	}
	tok, err := config.ReadSecret(agentTokenFile(home))
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	res, err := (&brainclient.Client{BaseURL: brain, Token: tok}).Signal(ctx, req)
	if err != nil {
		return err
	}
	what := "held: " + res.Held
	if res.Filed {
		what = "filed " + res.ItemID
	} else if res.Held == domain.HeldOpen {
		what = "counted on " + res.ItemID
	}
	_, err = fmt.Fprintf(out, "signal: %s/%s seen %d time(s), %s\n", req.Kind, req.Fingerprint, res.Count, what)
	return err
}
