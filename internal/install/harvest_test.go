package install

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const harvestCompose = "name: ultron\n    environment:\n      ULTRON_HARVEST: ${ULTRON_HARVEST:-off}\n"

// harvests is a docker that gives a started brain the switch of its compose
// file, or of the shell, as compose does.
func harvests(t *testing.T, b *Brain, on *string) {
	t.Helper()
	next := b.Docker
	b.Docker = func(ctx context.Context, args ...string) (string, error) {
		line := strings.Join(args, " ")
		if strings.HasPrefix(line, "container inspect") && strings.Contains(line, "ULTRON_HARVEST") {
			return *on, nil
		}
		if args[0] == "compose" && args[1] == "-p" && args[len(args)-1] == "brain" {
			file, err := os.ReadFile(args[4])
			if err != nil {
				t.Fatal(err)
			}
			*on = ""
			if m := harvestLine.FindStringSubmatch(string(file)); m != nil {
				*on = or(os.Getenv("ULTRON_HARVEST"), m[2])
			}
		}
		return next(ctx, args...)
	}
}

func TestTheComposeFileHasOneHarvestSwitch(t *testing.T) {
	src := composeSource(t)
	for key, want := range map[string]string{"": "off", "off": "off", "on": "on"} {
		p := config.DefaultPlace
		p.Harvest = key
		got, err := render(src, p, Brain{}.home(), false)
		if err != nil || strings.Count(got, "ULTRON_HARVEST: ${ULTRON_HARVEST:-"+want+"}\n") != 1 {
			t.Errorf("brain.harvest %q: want %s, %v", key, want, err)
		}
	}
	p := config.DefaultPlace
	p.Harvest = "on"
	if _, err := render("name: ultron\n", p, Brain{}.home(), false); err == nil || !strings.Contains(err.Error(), "ULTRON_HARVEST") {
		t.Errorf("a version with no switch: %v", err)
	}
}

// said is the last line that states the switch, which has to come after the
// start. Any other line may name a wish.
func said(out string) (last string) {
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "harvest: ") {
			last = strings.TrimSpace(line)
		}
	}
	return last
}

// TestInstallSetsTheHarvest: what the key and the shell say now holds in each
// install and in a go-back, whoever switched it on before.
func TestInstallSetsTheHarvest(t *testing.T) {
	r, h, b, _ := newBrain(t)
	t.Setenv("ULTRON_HARVEST", "")
	runs, out := "", new(strings.Builder)
	b.Out = out
	harvests(t, &b, &runs)
	r.write("deploy/compose.yaml", harvestCompose)
	r.commit("")

	step := func(name, key, env, want, says string) {
		t.Helper()
		out.Reset()
		t.Setenv("ULTRON_HARVEST", env)
		b.Place = config.DefaultPlace
		b.Place.Harvest = key
		if _, err := b.Run(t.Context()); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := said(out.String()); got != says {
			t.Errorf("%s: it says %q, want %q:\n%s", name, got, says, out)
		}
		if runs != want {
			t.Errorf("%s: the brain runs with %q, want %q", name, runs, want)
		}
	}
	const (
		byKey   = "harvest: on (brain.harvest)"
		noKey   = "harvest: off (brain.harvest is not set)"
		byShell = "(ULTRON_HARVEST of this shell, for this start only: brain.harvest is "
	)
	step("no key", "", "", "off", noKey)
	step("the shell's, same commit", "", "on", "on", "harvest: on "+byShell+"not set)")
	step("the shell's is gone, same commit", "", "", "off", noKey)
	step("the key, same commit", "on", "", "on", byKey)
	step("again", "on", "", "on", byKey)
	b.Yes = false
	step("the plan with the key out", "", "", "on", "")
	if !strings.Contains(out.String(), "the brain has the harvest on; asked for is "+noKey) {
		t.Errorf("the plan does not say what changes:\n%s", out)
	}
	step("the plan that changes nothing", "on", "", "on", byKey)
	b.Yes = true
	step("the key is out, same commit", "", "", "off", noKey)
	step("the key is back", "on", "", "on", byKey)
	r.write("a", "2")
	r.commit("")
	step("the key is out, the next commit", "", "", "off", noKey)
	step("the key is back again", "on", "", "on", byKey)
	step("the shell comes before the key", "on", "off", "off", "harvest: off "+byShell+"on)")
	step("and the key is back", "on", "", "on", byKey)
	step("switched off", "off", "", "off", "harvest: off (brain.harvest)")
	step("and on", "on", "", "on", byKey)

	// A red install goes back to a version whose kept file is of another day.
	good := strings.Fields(h.version[h.running])[0]
	red := func(name, kept, key, want, says string) {
		t.Helper()
		out.Reset()
		b.Place.Harvest = key
		if err := os.WriteFile(b.composeFile(good), []byte(kept), 0o644); err != nil {
			t.Fatal(err)
		}
		r.write("a", name)
		h.broken[r.commit("")] = true
		if _, err := b.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "runs again") {
			t.Fatalf("%s: %v", name, err)
		}
		if got := said(out.String()); runs != want || !strings.HasPrefix(got, says) || h.compose[len(h.compose)-1] != b.composeFile(good) {
			t.Errorf("%s: after the go-back the brain runs with %q from %s, and it says %q", name, runs, h.compose[len(h.compose)-1], got)
		}
	}
	red("kept before the key", harvestCompose, "on", "on", byKey)
	red("kept with the key, which is out now", strings.Replace(harvestCompose, ":-off", ":-on", 1), "", "off", noKey)
	red("kept before the switch", "name: ultron\n", "on", "", "harvest: off, though on was asked for (brain.harvest)")

	t.Setenv("ULTRON_HARVEST", "yes")
	calls := len(h.calls)
	if _, err := b.Run(t.Context()); err == nil || !strings.Contains(err.Error(), `ULTRON_HARVEST is "yes"`) {
		t.Errorf("a wrong word in the shell: %v", err)
	}
	for _, c := range h.calls[calls:] {
		if !h.reads(c) {
			t.Errorf("a refused install ran docker %s", c)
		}
	}
}

func TestBrainUpSetsTheHarvest(t *testing.T) {
	d, b, out, sha := newHome(t)
	t.Setenv("ULTRON_HARVEST", "")
	runs := ""
	harvests(t, &b, &runs)
	step := func(name, key, env, want string, starts bool, says string) {
		t.Helper()
		t.Setenv("ULTRON_HARVEST", env)
		b.Place.Harvest, d.calls = key, nil
		out.Reset()
		if err := b.Up(t.Context()); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		if got := said(out.String()); runs != want || !strings.HasPrefix(got, says) {
			t.Errorf("%s: runs with %q, want %q; it says %q, want %q:\n%s", name, runs, want, got, says, out)
		}
		if (len(d.calls) > 0) != starts {
			t.Errorf("%s: docker %q", name, d.calls)
		}
	}
	const (
		byKey = "harvest: on (brain.harvest)"
		noKey = "harvest: off (brain.harvest is not set)"
	)
	step("the first start", "on", "", "on", true, byKey)
	b.From = t.TempDir() // no repository is needed
	step("it runs", "on", "", "on", false, byKey)
	step("the key is out", "", "", "off", true, noKey)
	step("and stays out", "", "", "off", false, noKey)
	step("switched on", "on", "", "on", true, byKey)
	step("switched off", "off", "", "off", true, "harvest: off (brain.harvest)")
	step("on again", "on", "", "on", true, byKey)
	if err := b.Down(t.Context(), false, ""); err != nil {
		t.Fatal(err)
	}
	step("stopped and started", "on", "", "on", true, byKey)
	if err := b.Down(t.Context(), false, ""); err != nil {
		t.Fatal(err)
	}
	step("stopped, the key taken out, started", "", "", "off", true, noKey)
	step("the shell's, no key", "", "on", "on", true, "harvest: on (ULTRON_HARVEST of this shell")
	step("the shell's is gone", "", "", "off", true, noKey)

	file, err := os.ReadFile(b.composeFile(sha))
	if err != nil || !harvestLine.Match(file) {
		t.Fatalf("the kept file lost its switch: %v", err)
	}
	if err := os.WriteFile(b.composeFile(sha), harvestLine.ReplaceAll(file, nil), 0o644); err != nil {
		t.Fatal(err)
	}
	runs = ""
	step("a kept file from before the switch", "on", "", "", true, "harvest: off, though on was asked for (brain.harvest)")
	step("which has it off without the key", "", "", "", false, noKey)
}

// TestTheHarvestIsReadFromTheContainer: a brain that keeps the switch on, or
// does not tell, never passes for one that has it off.
func TestTheHarvestIsReadFromTheContainer(t *testing.T) {
	t.Setenv("ULTRON_HARVEST", "")
	for name, c := range map[string]struct {
		home func() Brain
		run  func(Brain) error
	}{
		"brain up": {func() Brain { _, b, _, _ := newHome(t); return b }, func(b Brain) error { return b.Up(t.Context()) }},
		"install --brain": {func() Brain {
			r, _, b, _ := newBrain(t)
			r.write("deploy/compose.yaml", harvestCompose)
			r.commit("")
			return b
		}, func(b Brain) error { _, err := b.Run(t.Context()); return err }},
	} {
		runs, broken := "", error(nil)
		b, out := c.home(), new(strings.Builder)
		next := b.Docker
		b.Out = out
		b.Docker = func(ctx context.Context, args ...string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "ULTRON_HARVEST") {
				return runs, broken
			}
			return next(ctx, args...)
		}
		if err := c.run(b); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		for _, runs = range []string{"on", "sha256:0"} {
			out.Reset()
			if err := c.run(b); err == nil || !strings.Contains(err.Error(), "the harvest on") || said(out.String()) != "" {
				t.Errorf("%s, the container says %q: %v\n%s", name, runs, err, out)
			}
		}
		runs, broken = "off", errors.New("the engine is away")
		out.Reset()
		if err := c.run(b); err == nil || !strings.Contains(err.Error(), "nothing was touched") || !strings.Contains(err.Error(), "the engine is away") || said(out.String()) != "" {
			t.Errorf("%s, docker does not say: %v\n%s", name, err, out)
		}
		runs, broken = "off", nil
		t.Setenv("ULTRON_HARVEST", "yes")
		if err := c.run(b); err == nil || !strings.Contains(err.Error(), `nothing was touched: ULTRON_HARVEST is "yes"`) {
			t.Errorf("%s, the variable is mistyped: %v", name, err)
		}
		t.Setenv("ULTRON_HARVEST", "")
	}
}

// TestTheRepairOfACutInstallSetsTheHarvest: the file it starts has the switch
// of the day of the cut, and the key can be out since then.
func TestTheRepairOfACutInstallSetsTheHarvest(t *testing.T) {
	d, b, out, sha := newHome(t)
	t.Setenv("ULTRON_HARVEST", "")
	runs := ""
	harvests(t, &b, &runs)
	b.Place.Harvest = "on"
	if err := b.Up(t.Context()); err != nil || runs != "on" {
		t.Fatalf("%v, the brain runs with %q", err, runs)
	}
	start := b.compose(sha, "up", "-d", "--no-build", "--wait", "brain")
	if err := b.leaveNote(note{SHA: "abc", Back: sha, At: time.Now(), Repair: [][]string{start}}); err != nil {
		t.Fatal(err)
	}
	d.state["trial-brain"], b.Place.Harvest = "exited", ""
	var printed strings.Builder
	if err := b.CutBrainInstall(t.Context(), b.Healthz, "'/opt/my ultron'", &printed); err != nil {
		t.Fatal(err)
	}
	if want := "docker " + shellLine(start) + " && '/opt/my ultron' brain up\n"; !strings.HasSuffix(printed.String(), want) {
		t.Fatalf("it prints %q, want at its end %q", printed.String(), want)
	}
	if _, err := b.Docker(t.Context(), start...); err != nil || runs != "on" {
		t.Fatalf("%v, compose alone gives it %q: this test proves nothing", err, runs)
	}
	out.Reset()
	if err := b.Up(t.Context()); err != nil || runs != "off" || said(out.String()) != "harvest: off (brain.harvest is not set)" {
		t.Errorf("%v, after the repair the brain runs with %q:\n%s", err, runs, out)
	}
}

// TestAStartThatMissesTheHarvestNamesTheWayOn: only a brain that has it on
// against what was asked for is to be stopped.
func TestAStartThatMissesTheHarvestNamesTheWayOn(t *testing.T) {
	_, b, out, _ := newHome(t)
	runs := ""
	b.Docker = func(context.Context, ...string) (string, error) { return runs, nil }
	failed := errors.New("the start failed")
	for _, c := range []struct{ runs, want, advice, not string }{
		{"on", "off", "`ultron brain down` stops it", "brain up"},
		{"off", "on", "`ultron brain up` starts it again with it on", "brain down"},
	} {
		for _, before := range []error{nil, failed} {
			runs = c.runs
			out.Reset()
			err := b.harvestIs(t.Context(), harvestWish{c.want, "brain.harvest"}, before)
			if err == nil || !strings.Contains(err.Error(), c.advice) || strings.Contains(err.Error(), c.not) || before != nil && !errors.Is(err, before) || said(out.String()) != "" {
				t.Errorf("%s, asked for %s, after %v: %v\n%s", c.runs, c.want, before, err, out)
			}
		}
	}
}
