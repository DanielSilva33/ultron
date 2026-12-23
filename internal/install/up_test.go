package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/repository/postgres"
	"github.com/DanielSilva33/ultron/internal/testutil/pgtest"
)

// daemon is a docker with nothing in it but what the commands made.
type daemon struct {
	t       *testing.T
	off     error             // what every command answers
	state   map[string]string // container -> state
	volumes []string
	nets    []string
	images  map[string]string // ref -> commit
	version map[string]string // commit -> what `version` prints
	home    string            // the label of what it makes
	labels  map[string]string // volume -> its project, its owner's home: "trial|/Users/alice/x"
	failUp  bool
	bare    bool     // a failed start makes no container
	rows    string   // what the count of the tables with rows answers
	noRows  error    // what it fails with
	calls   []string // the ones that change something
}

func (d *daemon) docker(_ context.Context, args ...string) (string, error) {
	if d.off != nil {
		return "", d.off
	}
	line, last := strings.Join(args, " "), args[len(args)-1]
	switch {
	case args[0] == "version", strings.HasPrefix(line, "compose version"):
		return "", nil
	case strings.HasPrefix(line, "network ls"):
		return strings.Join(d.nets, "\n"), nil
	case strings.HasPrefix(line, "ps --all --filter"):
		var out strings.Builder
		for n, s := range d.state {
			fmt.Fprintf(&out, "%s|%s\n", n, s)
		}
		return out.String(), nil
	case strings.HasPrefix(line, "ps --all"):
		var out strings.Builder
		for n := range d.state {
			fmt.Fprintf(&out, "%s|trial|%s|\n", n, d.home)
		}
		return out.String(), nil
	case line == "volume ls --format {{.Name}}":
		return strings.Join(d.volumes, "\n"), nil
	case strings.HasPrefix(line, "volume ls"):
		var out strings.Builder
		for _, v := range d.volumes {
			project, home, ok := strings.Cut(d.labels[v], "|")
			if !ok {
				project, home = "trial", d.home
			}
			if strings.Contains(line, "compose.volume") {
				fmt.Fprintf(&out, "%s|%s|%s|ultron-pgdata\n", v, home, project)
			} else {
				fmt.Fprintf(&out, "%s|%s\n", v, home)
			}
		}
		return out.String(), nil
	case strings.HasPrefix(line, "container inspect --format {{.State.Running}}"):
		return "", errors.New("no such container")
	case line == "container inspect --format "+mountFormat("/var/lib/postgresql/data", "Name")+" trial-pg":
		return "trial-pgdata", nil
	case line == "container inspect --format "+harvestFormat+" trial-brain":
		return "", nil
	case strings.HasPrefix(line, "container inspect"):
		return "trial-brain:dev", nil
	case strings.HasPrefix(line, "image inspect"):
		if d.images[last] == "" {
			return "", errors.New("no such image")
		}
		return fmt.Sprintf(`{%q:%q,%q:"false"}`, revisionLabel, d.images[last], dirtyLabel), nil
	case args[0] == "exec":
		if strings.Contains(last, "query_to_xml") {
			return d.rows, d.noRows
		}
		return "1\n2", nil
	case args[0] == "run":
		return d.version[d.images[args[len(args)-2]]], nil
	}
	d.calls = append(d.calls, line)
	switch {
	case args[0] == "build":
		arg := map[string]string{}
		for _, a := range args {
			if k, v, ok := strings.Cut(a, "="); ok {
				arg[k] = v
			}
		}
		if arg["TAGS"] != "ui" {
			d.t.Error("the image is built without the board")
		}
		d.images[args[slices.Index(args, "--tag")+1]] = arg["VERSION"]
		d.version[arg["VERSION"]] = arg["VERSION"] + " dirty=" + arg["DIRTY"] + " built=" + arg["BUILT"]
	case args[0] == "tag":
		d.images[args[2]] = d.images[args[1]]
	case args[0] == "compose" && d.bare:
		return "", errors.New("failed to create network trial_embed: Pool overlaps with other one on this address space")
	case args[0] == "compose":
		d.state["trial-pg"], d.state["trial-migrate"], d.state["trial-brain"] = "running", "exited", "created"
		d.nets = []string{"trial_default", "trial_embed"}
		if !slices.Contains(d.volumes, "trial-pgdata") {
			d.volumes = append(d.volumes, "trial-pgdata")
		}
		if d.failUp {
			return "", errors.New("service \"migrate\" didn't complete successfully: exit 1")
		}
		d.state["trial-brain"] = "running"
	case args[0] == "stop":
		d.state[last] = "exited"
	case args[0] == "rm":
		for _, c := range args[1:] {
			if d.state[c] == "running" {
				return "", errors.New("container is running")
			}
			delete(d.state, c)
		}
	case strings.HasPrefix(line, "volume rm"):
		d.volumes = slices.DeleteFunc(d.volumes, func(v string) bool { return v == last })
	case strings.HasPrefix(line, "network rm"):
		d.nets = slices.DeleteFunc(d.nets, func(v string) bool { return v == last })
	default:
		d.t.Errorf("unexpected docker %s", line)
	}
	return "", nil
}

// newHome is a second Ultron home, its folder's name with a space, as `init`
// leaves it, beside a clone of ultron.
func newHome(t *testing.T) (*daemon, Brain, *bytes.Buffer, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	home := filepath.Join(t.TempDir(), "My Ultron")
	place := trialPlace(t, home, trialBlock)
	if err := config.SaveUser(home, config.User{Version: 1, Roots: []string{"/Users/alice/code"}, Host: config.Host{Name: "mac-1", Kind: "mac"},
		DefaultTier: domain.TierTelemetry, Brain: []byte(trialBlock)}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{config.PGPasswordPath(home), config.AppPasswordPath(home), config.ROPasswordPath(home), config.TokenHashesPath(home)} {
		if err := config.WriteSecret(p, []byte("x\n")); err != nil {
			t.Fatal(err)
		}
	}
	r := newRepo(t)
	r.write("deploy/Dockerfile", "FROM scratch\n")
	r.write("deploy/compose.yaml", composeSource(t))
	sha := r.commit("")
	d := &daemon{t: t, state: map[string]string{}, images: map[string]string{}, version: map[string]string{}, home: home}
	var out bytes.Buffer
	b := Brain{Layout: Layout{Root: filepath.Join(t.TempDir(), "ultron trial")}, From: r.dir, Docker: d.docker, Out: &out, Place: place, Home: home,
		PortTaken: func(int) bool { return false },
		Healthz: func(context.Context) (string, error) {
			if d.state["trial-brain"] != "running" {
				return "", errors.New("connection refused")
			}
			return d.images["trial-brain:dev"], nil
		}}
	return d, b, &out, sha
}

func TestBrainUpTheFirstTime(t *testing.T) {
	d, b, out, sha := newHome(t)
	if err := b.Up(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := []string{"build", "tag trial-brain:" + sha + " trial-brain:dev", "compose -p trial -f " + b.composeFile(sha) + " up -d --no-build --wait brain"}
	if len(d.calls) != 3 || !strings.HasPrefix(d.calls[0], want[0]) || d.calls[1] != want[1] || d.calls[2] != want[2] {
		t.Fatalf("docker ran\n%s", strings.Join(d.calls, "\n"))
	}
	if !strings.Contains(out.String(), "some minutes the first time") {
		t.Errorf("no word on the wait:\n%s", out)
	}
	file, err := os.ReadFile(b.composeFile(sha))
	if err != nil || !strings.Contains(string(file), b.Home+"/memory:") || !strings.Contains(string(file), "127.0.0.1:7830:") {
		t.Errorf("the kept file is not this home's: %v", err)
	}
	for _, p := range []string{"memory", "index"} {
		if st, err := os.Stat(filepath.Join(b.Home, p)); err != nil || st.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v", p, err)
		}
	}

	d.calls = nil
	out.Reset()
	if err := b.Up(t.Context()); err != nil || len(d.calls) != 0 || !strings.Contains(out.String(), "already runs") {
		t.Errorf("the second up: %v, docker %q\n%s", err, d.calls, out)
	}
}

func TestBrainUpStoppedAtTheQuestion(t *testing.T) {
	d, b, _, _ := newHome(t)
	was, _ := os.ReadFile(config.ConfigPath(b.Home))
	ctx, stop := context.WithCancel(t.Context())
	b.AskVectors = func(context.Context, bool) (bool, error) { stop(); return false, nil } // Ctrl-C, then Enter
	if err := b.Up(ctx); !errors.Is(err, context.Canceled) || len(d.calls) != 0 {
		t.Errorf("%v, docker %q", err, d.calls)
	}
	if now, _ := os.ReadFile(config.ConfigPath(b.Home)); !bytes.Equal(now, was) {
		t.Errorf("it wrote\n%s", now)
	}
	release, err := b.Hold()
	if err != nil {
		t.Fatalf("the lock is held: %v", err)
	}
	release()
}

// A copied brain block gives two homes one command and one versions folder.
func TestBrainUpSignsItsNames(t *testing.T) {
	d, b, _, _ := newHome(t)
	b.Bin = filepath.Join(t.TempDir(), "ultron-trial")
	other := t.TempDir()
	if err := b.Claim(other); err != nil {
		t.Fatal(err)
	}
	if err := b.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "nothing was started") || !strings.Contains(err.Error(), "belongs to the Ultron home "+other) || len(d.calls) != 0 {
		t.Fatalf("on another home's names: %v, docker %q", err, d.calls)
	}
	if err := os.Remove(b.ownerPath()); err != nil {
		t.Fatal(err)
	}
	if err := b.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := b.OwnedBy(other); err == nil || !strings.Contains(err.Error(), "belongs to the Ultron home "+b.Home) {
		t.Fatalf("the first start left its names unsigned: %v", err)
	}
}

func TestClaimWaitsForTheInstallLock(t *testing.T) {
	l, home := Layout{Root: t.TempDir(), Bin: filepath.Join(t.TempDir(), "ultron-trial")}, t.TempDir()
	release, err := l.lock("install.lock", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Claim(home); err == nil || !strings.Contains(err.Error(), "install.lock") || config.Exists(l.ownerPath()) {
		t.Fatalf("signed beside another install: %v", err)
	}
	release()
	if err := l.Claim(home); err != nil {
		t.Fatal(err)
	}
	if release, err = l.lock("install.lock", 0); err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := l.Claim(home); err != nil {
		t.Fatalf("what is signed needs no lock: %v", err)
	}
}

// With no Postgres container only the volumes say where the data is.
func TestBrainUpDoesNotStartEmptyBesideTheData(t *testing.T) {
	for name, c := range map[string]struct {
		labels string
		same   bool // the volume of the config is there too
		want   string
	}{
		"the project's":             {"trial|HOME", false, "brain.volume is trial-pgdata, which is not there, and the volume old-pgdata has this home's data"},
		"this home's, renamed":      {"before|HOME", false, "the volume old-pgdata has this home's data"},
		"copied over":               {"trial|HOME", true, ""},
		"another project's, a home": {"other|/Users/alice/other", false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			d, b, _, _ := newHome(t)
			d.volumes, d.labels = []string{"old-pgdata"}, map[string]string{"old-pgdata": strings.ReplaceAll(c.labels, "HOME", d.home)}
			if c.same {
				d.volumes = append(d.volumes, "trial-pgdata")
				keepsVectorsOff(t, &b)
			}
			err := b.Up(t.Context())
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "nothing was touched") || !strings.Contains(err.Error(), c.want) || len(d.calls) != 0 {
				t.Errorf("%v\ndocker ran %q", err, d.calls)
			}
		})
	}
}

// keepsVectorsOff gives the home the answer already.
func keepsVectorsOff(t *testing.T, b *Brain) {
	t.Helper()
	off := false
	b.Place.VectorSearch = &off
}

// chosen is what config.json says of search by meaning, "" for nothing.
func chosen(t *testing.T, home string) string {
	t.Helper()
	p, err := config.LoadPlace(home)
	if err != nil {
		t.Fatal(err)
	}
	if p.VectorSearch == nil {
		return ""
	}
	return fmt.Sprint(*p.VectorSearch)
}

func TestTheFirstStartKeepsTheAnswerAboutVectors(t *testing.T) {
	for name, c := range map[string]struct {
		model  bool
		answer string // "" asks nobody, as without a terminal
		want   string
		err    string
	}{
		"nobody to ask, no model":  {want: "false"},
		"nobody to ask, the model": {model: true, want: "true"},
		"no":                       {model: true, answer: "false", want: "false"},
		"yes":                      {model: true, answer: "true", want: "true"},
		"yes without the model":    {answer: "true", err: "put the model at "},
		"no without the model":     {answer: "false", want: "false"},
	} {
		t.Run(name, func(t *testing.T) {
			d, b, out, sha := newHome(t)
			if c.model {
				putModel(t, b.Home)
			}
			if c.answer != "" {
				b.AskVectors = func(_ context.Context, model bool) (bool, error) {
					if model != c.model {
						t.Errorf("asked with model=%v", model)
					}
					return c.answer == "true", nil
				}
			}
			err := b.Up(t.Context())
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) || len(d.calls) != 0 || chosen(t, b.Home) != "" {
					t.Fatalf("%v, docker %q, wrote %q", err, d.calls, chosen(t, b.Home))
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := chosen(t, b.Home); got != c.want {
				t.Errorf("config.json says %q, want %q", got, c.want)
			}
			if !strings.Contains(out.String(), "brain.vector_search") {
				t.Errorf("not told where the answer is:\n%s", out)
			}
			file, err := os.ReadFile(b.composeFile(sha))
			if on := !strings.Contains(string(file), embedderProfile); err != nil || on != (c.want == "true") {
				t.Errorf("the compose file has the embedder on=%v: %v", on, err)
			}
			// It is asked once.
			b.AskVectors = func(context.Context, bool) (bool, error) { t.Error("asked again"); return false, nil }
			b.Place, err = config.LoadPlace(b.Home)
			if err != nil {
				t.Fatal(err)
			}
			d.state = map[string]string{}
			if err := b.Up(t.Context()); err != nil || chosen(t, b.Home) != c.want {
				t.Errorf("again: %v, %q", err, chosen(t, b.Home))
			}
		})
	}
}

// The brain answers without its embedder, so "already runs" must look at it.
func TestBrainUpStartsADeadEmbedder(t *testing.T) {
	d, b, out, sha := newHome(t)
	putModel(t, b.Home)
	if err := b.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	for state, starts := range map[string]bool{"running": false, "exited": true, "restarting": true, "": true} {
		d.calls = nil
		out.Reset()
		if d.state["trial-embedder"] = state; state == "" {
			delete(d.state, "trial-embedder")
		}
		if err := b.Up(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(d.calls) == 1 != starts || starts && !strings.HasSuffix(d.calls[0], sha+"/compose.yaml up -d --no-build embedder") {
			t.Errorf("%q: docker ran %q\n%s", state, d.calls, out)
		}
	}
}

// A home with data had an answer once: nobody's silence turns vectors off.
func TestAStartOverDataDoesNotDecideAboutVectors(t *testing.T) {
	d, b, _, _ := newHome(t)
	d.volumes = []string{"trial-pgdata"}
	if err := b.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "vector_search") || len(d.calls) != 0 || chosen(t, b.Home) != "" {
		t.Fatalf("%v, docker %q, wrote %q", err, d.calls, chosen(t, b.Home))
	}
}

func putModel(t *testing.T, home string) {
	t.Helper()
	p := config.EmbedModelPath(home)
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o700), os.WriteFile(p, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
}

func TestBrainDownKeepsTheDataAndUpBuildsNothing(t *testing.T) {
	d, b, out, sha := newHome(t)
	if err := b.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.calls = nil
	if err := b.Down(t.Context(), false, ""); err != nil {
		t.Fatal(err)
	}
	if strings.Join(d.calls, "|") != "stop trial-brain|stop trial-pg" || !slices.Contains(d.volumes, "trial-pgdata") {
		t.Fatalf("down ran %q, volumes %q", d.calls, d.volumes)
	}
	if !strings.Contains(out.String(), "the data stays in the volume trial-pgdata") {
		t.Errorf("down says\n%s", out)
	}
	d.calls, b.From = nil, t.TempDir() // no repository is needed any more
	if err := b.Up(t.Context()); err != nil || len(d.calls) != 1 || !strings.Contains(d.calls[0], sha+"/compose.yaml up -d --no-build --wait brain") {
		t.Errorf("up after down: %v, docker %q", err, d.calls)
	}
}

func TestBrainDownDataWantsTheVolumesName(t *testing.T) {
	d, b, _, _ := newHome(t)
	if err := b.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	d.calls = nil
	for _, typed := range []string{"", "ultron-pgdata", "yes"} {
		if err := b.Down(t.Context(), true, typed); err == nil || !strings.Contains(err.Error(), "deletes the volume trial-pgdata for good") {
			t.Errorf("%q: %v", typed, err)
		}
	}
	if len(d.calls) != 0 {
		t.Fatalf("a refused --data ran %q", d.calls)
	}
	if err := b.Down(t.Context(), true, "trial-pgdata"); err != nil || len(d.volumes)+len(d.state)+len(d.nets) != 0 {
		t.Errorf("%v: left %v %v %v", err, d.volumes, d.state, d.nets)
	}
	if !config.Exists(config.PGPasswordPath(b.Home)) {
		t.Error("the home lost its password file")
	}
}

// Neither an edited volume nor a taken port is a reason to keep it running.
func TestBrainDownStopsWhatAStartWouldRefuse(t *testing.T) {
	d, b, out, _ := newHome(t)
	if err := b.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	b.Place.Volume = "new-pgdata"
	b.Docker = func(ctx context.Context, args ...string) (string, error) {
		s, err := d.docker(ctx, args...)
		if line := strings.Join(args, " "); strings.HasPrefix(line, "ps --all") && strings.Contains(line, "{{.Ports}}") {
			s += "proxy|web||127.0.0.1:7830->80/tcp\n"
		}
		return s, err
	}
	if err := b.Down(t.Context(), true, "new-pgdata"); err == nil || !strings.Contains(err.Error(), "nothing was touched") || d.state["trial-brain"] != "running" {
		t.Fatalf("--data of another volume: %v, %v", err, d.state)
	}
	out.Reset()
	if err := b.Down(t.Context(), false, ""); err != nil || d.state["trial-brain"] != "exited" || d.state["trial-pg"] != "exited" {
		t.Fatalf("%v, %v", err, d.state)
	}
	if !strings.Contains(out.String(), "keeps its data in the volume trial-pgdata") || strings.Contains(out.String(), "stays in the volume new-pgdata") {
		t.Errorf("it does not say where the data is:\n%s", out)
	}
}

func TestBrainUpAndDownTakeTheInstallLock(t *testing.T) {
	d, b, _, _ := newHome(t)
	release, err := b.lock("install.lock", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	d.off = errors.New("docker was asked")
	for name, run := range map[string]func() error{
		"up":          func() error { return b.Up(t.Context()) },
		"down":        func() error { return b.Down(t.Context(), false, "") },
		"down --data": func() error { return b.Down(t.Context(), true, "trial-pgdata") },
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "brain up or brain down holds "+filepath.Join(b.Root, "install.lock")) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestBrainUpWantsTheVersionItStarted(t *testing.T) {
	_, b, _, sha := newHome(t)
	other := strings.Repeat("0", 40)
	b.Healthz = func(context.Context) (string, error) { return other, nil }
	if err := b.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "/healthz names "+other+", not "+sha) {
		t.Fatal(err)
	}
}

// The first build takes minutes and docker's words are kept back.
func TestTheFirstBuildSaysThatItGoesOn(t *testing.T) {
	d, b, out, _ := newHome(t)
	was := stillSays
	t.Cleanup(func() { stillSays = was })
	stillSays = time.Millisecond
	b.Docker = func(ctx context.Context, args ...string) (string, error) {
		if args[0] == "build" {
			time.Sleep(100 * time.Millisecond)
			return "", errors.New("no space left on device")
		}
		return d.docker(ctx, args...)
	}
	err := b.Up(t.Context())
	if err == nil || !strings.Contains(err.Error(), "no space left on device") || !strings.Contains(err.Error(), "`ultron brain up` tries again") {
		t.Errorf("%v", err)
	}
	if !strings.Contains(out.String(), "docker build goes on, ") {
		t.Errorf("silence:\n%s", out)
	}
}

func TestBrainUpAfterAFailedStart(t *testing.T) {
	d, b, _, _ := newHome(t)
	d.failUp = true
	if err := b.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "docker logs trial-migrate") {
		t.Fatalf("a failed start: %v", err)
	}
	d.failUp, d.calls = false, nil
	if err := b.Up(t.Context()); err != nil || len(d.calls) != 1 || d.state["trial-brain"] != "running" {
		t.Errorf("up again: %v, docker %q", err, d.calls)
	}
}

func TestBrainUpRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*daemon, *Brain)
		want string
	}{
		"docker not running": {func(d *daemon, _ *Brain) {
			d.off = fmt.Errorf("docker: %w\nCannot connect to the Docker daemon", errors.New("exit status 1"))
		}, "Docker is not running: start it (`open -a Docker`) and wait until it is up. It said: Cannot connect to the Docker daemon"},
		"no docker": {func(d *daemon, _ *Brain) { d.off = &exec.Error{Name: "docker", Err: exec.ErrNotFound} }, "Docker is not installed: get Docker Desktop"},
		"port taken": {func(_ *daemon, b *Brain) { b.PortTaken = func(p int) bool { return p == 7830 } },
			"nothing was started: port 7830 is taken by another program: stop it (`lsof -nP -iTCP:7830 -sTCP:LISTEN` names it), or set brain.port in "},
		"another home's": {func(d *daemon, _ *Brain) { d.volumes, d.home = []string{"trial-pgdata"}, "/Users/alice/other" }, "volume trial-pgdata belongs to the Ultron home /Users/alice/other"},
		"no password":    {func(_ *daemon, b *Brain) { _ = os.Remove(config.AppPasswordPath(b.Home)) }, "`ultron init` writes it"},
		"password of an old volume": {func(d *daemon, b *Brain) {
			d.volumes = []string{"trial-pgdata"}
			_ = os.Remove(config.PGPasswordPath(b.Home))
		}, "put the file back from your backup"},
		"not the clone": {func(_ *daemon, b *Brain) { b.From = filepath.Dir(b.From) }, "run it in the folder you cloned ultron into"},
	} {
		t.Run(name, func(t *testing.T) {
			d, b, _, _ := newHome(t)
			c.set(d, &b)
			if err := b.Up(t.Context()); err == nil || !strings.Contains(err.Error(), c.want) || len(d.calls) != 0 {
				t.Errorf("got %v\nwant %s\ndocker ran %q", err, c.want, d.calls)
			}
		})
	}
}

// Until ~/.local/bin is on the PATH, a bare `ultron` is not found.
func TestBrainNamesTheCommandThatWorks(t *testing.T) {
	const bin = "'/Users/alice/my home/.local/bin/ultron-trial'"
	for name, c := range map[string]struct {
		set  func(d *daemon, b *Brain)
		want string
	}{
		"port taken":  {func(_ *daemon, b *Brain) { b.PortTaken = func(p int) bool { return p == 7830 } }, "and run `" + bin + " brain up` again"},
		"no password": {func(_ *daemon, b *Brain) { _ = os.Remove(config.AppPasswordPath(b.Home)) }, "`" + bin + " init` writes it"},
		"password of an old volume": {func(d *daemon, b *Brain) {
			d.volumes = []string{"trial-pgdata"}
			_ = os.Remove(config.PGPasswordPath(b.Home))
		}, "`" + bin + " brain down --data trial-pgdata` deletes it, then `" + bin + " init`"},
	} {
		d, b, _, _ := newHome(t)
		b.Command = bin
		c.set(d, &b)
		if err := b.Up(t.Context()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v\nwant %s", name, err, c.want)
		}
	}
	// No message of the brain spells the name out.
	for _, f := range []string{"up.go", "brain.go"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, l := range strings.Split(string(src), "\n") {
			if strings.Contains(l, "`ultron ") && !strings.HasPrefix(strings.TrimSpace(l), "//") {
				t.Errorf("%s:%d names a bare ultron: %s", f, i+1, strings.TrimSpace(l))
			}
		}
	}
}

func TestPortTaken(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:0", ":0"} {
		l, err := net.Listen("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		if !PortTaken(port) {
			t.Errorf("%s: a listener on every address or this one is not seen", addr)
		}
		_ = l.Close()
		if PortTaken(port) {
			t.Errorf("%s: a free port is taken", addr)
		}
	}
}

// A brain that is made starts from its kept compose file: a new port in the
// config must reach that file, or the sentence about a taken port leads nowhere.
func TestBrainUpTakesTheNewPorts(t *testing.T) {
	for _, running := range []bool{false, true} {
		d, b, out, sha := newHome(t)
		healthz, on := b.Healthz, 0
		b.Healthz = func(ctx context.Context) (string, error) { // on the port it was started on
			if on != b.Place.Port {
				return "", errors.New("connection refused")
			}
			return healthz(ctx)
		}
		docker := b.Docker
		b.Docker = func(ctx context.Context, args ...string) (string, error) {
			if args[0] == "compose" && args[1] == "-p" {
				file, err := os.ReadFile(b.composeFile(sha))
				if err != nil {
					t.Fatal(err)
				}
				on = portsOf(string(file)).Port
			}
			return docker(ctx, args...)
		}
		if err := b.Up(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !running {
			if err := b.Down(t.Context(), false, ""); err != nil {
				t.Fatal(err)
			}
		}
		b.From = t.TempDir() // no repository is needed
		b.PortTaken = func(p int) bool { return p == 7830 || p == 7831 }
		if !running {
			if err := b.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "brain up` again") {
				t.Errorf("the old port is taken: %v", err)
			}
		}
		b.Place.Port = 7831
		if err := b.Up(t.Context()); err == nil || !strings.Contains(err.Error(), "port 7831 is taken") {
			t.Errorf("the new port is taken too, running %v: %v", running, err)
		}
		b.Place.Port, b.Place.PostgresPort = 7930, 5640
		if !b.PortsMoved(t.Context()) {
			t.Error("nobody sees that the ports moved")
		}
		if err := b.Up(t.Context()); err != nil {
			t.Fatalf("running %v: %v\n%s", running, err, out)
		}
		file, _ := os.ReadFile(b.composeFile(sha))
		want, err := render(composeSource(t), b.Place, b.Home, false)
		if err != nil || string(file) != want {
			t.Errorf("running %v: the kept file is not the one of the new ports: %v", running, err)
		}
		d.calls, b.Place.PostgresPort = nil, 5641 // the brain answers where it did
		if err := b.Up(t.Context()); err != nil || len(d.calls) != 1 {
			t.Errorf("running %v: a new postgres_port alone: %v, docker %q", running, err, d.calls)
		}
		if b.PortsMoved(t.Context()) || b.unsettled(sha) || d.state["trial-brain"] != "running" {
			t.Errorf("running %v: not settled on the new ports", running)
		}
	}
}

// Where no migration is applied an install refuses, so only a new volume leads on.
func TestAFirstStartThatFailsNamesTheWayOut(t *testing.T) {
	const again, install, subnet = "`ultron brain down --data trial-pgdata`", "ultron install --brain", "brain.subnet"
	for name, c := range map[string]struct {
		set  func(*daemon)
		want string
	}{
		"no row, whatever was applied": {func(d *daemon) { d.rows = "0" }, again},
		"data there":                   {func(d *daemon) { d.rows = "3" }, install},
		"nobody knows":                 {func(d *daemon) { d.noRows = errors.New("container is not running") }, install},
		"an answer that is no count":   {func(d *daemon) { d.rows = "" }, install},
		"no container was made":        {func(d *daemon) { d.bare = true }, subnet},
	} {
		d, b, _, _ := newHome(t)
		d.failUp = true
		c.set(d)
		err := b.Up(t.Context())
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		for _, way := range []string{again, install, subnet} {
			if strings.Contains(err.Error(), way) != (way == c.want) {
				t.Errorf("%s: want the way %q alone: %v", name, c.want, err)
			}
		}
		switch c.want {
		case again:
			err = b.Down(t.Context(), true, "trial-pgdata")
		case subnet:
			if strings.Contains(err.Error(), "docker logs") {
				t.Errorf("%s: it names logs of no container: %v", name, err)
			}
			err = nil
			if b.Place.Subnet == "10.221.0.0/28" {
				t.Fatal("the home has that subnet already")
			}
			b.Place.Subnet = "10.221.0.0/28"
		default:
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		d.failUp, d.bare = false, false
		if err := b.Up(t.Context()); err != nil {
			t.Errorf("%s, the way it names: %v", name, err)
		}
		if file, _ := os.ReadFile(b.composeFile(b.brainName(t))); c.want == subnet && !strings.Contains(string(file), "10.221.0.0/28") {
			t.Errorf("the new subnet is not in the file that starts")
		}
	}
}

func (b Brain) brainName(t *testing.T) string {
	t.Helper()
	img, err := b.running(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return img.name
}

// The count is the leave to name a delete, so a real Postgres answers it.
func TestTheCountOfTablesWithRows(t *testing.T) {
	pool := pgtest.New(t).Pool(t, "")
	count := func(want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(t.Context(), tablesWithRows).Scan(&got); err != nil || got != want {
			t.Fatalf("%q, want %q: %v", got, want, err)
		}
	}
	count("0") // not even schema_migrations
	all := os.DirFS("../../migrations")
	names, err := fs.Glob(all, "*.sql")
	if err != nil || len(names) < 8 {
		t.Fatal(names, err)
	}
	seven := fstest.MapFS{}
	for _, n := range names[:7] {
		b, err := fs.ReadFile(all, n)
		if err != nil {
			t.Fatal(err)
		}
		seven[n] = &fstest.MapFile{Data: b}
	}
	for _, set := range []fs.FS{seven, all} {
		if _, err := postgres.Migrate(t.Context(), pool, set); err != nil {
			t.Fatal(err)
		}
		count("0")
	}
	if _, err := pool.Exec(t.Context(), "CREATE TABLE \"One's own\" (a xml); INSERT INTO \"One's own\" VALUES (NULL)"); err != nil {
		t.Fatal(err)
	}
	count("1")
}
