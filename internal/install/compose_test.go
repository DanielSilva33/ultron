package install

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/deploy/launchd"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

func composeSource(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../deploy/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// bare is the file as compose reads it: no comment, no empty line.
func bare(s string) string {
	var out strings.Builder
	for l := range strings.Lines(s) {
		if f := strings.TrimSpace(l); f != "" && !strings.HasPrefix(f, "#") {
			out.WriteString(l)
		}
	}
	return out.String()
}

// testdata/compose.default.yaml is the file the first Macs run. A change of
// their volume, networks or ultron-pg makes compose create those again: it
// goes in there only when that is meant.
func TestRenderDefaultIsTheFileAlreadyRunning(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	home := Brain{}.home()
	got, err := render(composeSource(t), config.DefaultPlace, home, true)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/compose.default.yaml")
	if err != nil {
		t.Fatal(err)
	}
	a, b := strings.Split(bare(got), "\n"), strings.Split(string(want), "\n")
	for i := range max(len(a), len(b)) {
		if i >= len(a) || i >= len(b) || a[i] != b[i] {
			t.Fatalf("line %d differs, %d lines, want %d:\n%q\n%q", i, len(a), len(b), a[min(i, len(a)-1)], b[min(i, len(b)-1)])
		}
	}

	off, err := render(composeSource(t), config.DefaultPlace, home, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"\n      ULTRON_EMBED_URL: \"\"\n", "\n      ULTRON_EMBED_MODEL: \"\"\n", "\n  embedder:\n    profiles: [embedder]\n"} {
		if !strings.Contains(off, want) {
			t.Errorf("without the embedder the file has no %q", want)
		}
	}
	// By hand, with no variable set, the file is the same choice.
	if n := len(vectorValue.FindAllString(composeSource(t), -1)); n != 2 {
		t.Errorf("%d values wait for ULTRON_VECTOR_SEARCH, want the url and the model", n)
	}
}

// madeNames is all that a rendered file and the templates put on the machine.
func madeNames(t *testing.T, p config.Place, user, home string) []string {
	t.Helper()
	text, err := render(composeSource(t), p, home, true)
	if err != nil {
		t.Fatal(err)
	}
	text = bare(strings.ReplaceAll(strings.ReplaceAll(text, homeExpr, home), "${HOME}", user))
	var all []string
	for _, re := range []string{`(?m)^(name: .+)$`, `(?m)container_name: (.+)$`, `(?m)image: (\S+-brain:\S+)$`, `(?m)^    (name: .+)$`,
		`"127\.0\.0\.1:(\d+):`, `ULTRON_PUBLIC_PORT: "(\d+)"`, `(?m)subnet: (.+)$`, `ULTRON_EMBED_NET: (.+)`, `(?m)(?:- |file: )(/[^:\n]+)`, `dev\.ultron\.home: "([^"]+)"`} {
		found := regexp.MustCompile(re).FindAllStringSubmatch(text, -1)
		if len(found) == 0 && !strings.Contains(re, "home") {
			t.Fatalf("nothing in the file matches %s", re)
		}
		for _, m := range found {
			all = append(all, m[1])
		}
	}
	l := DefaultLayout(user, p.Slug())
	all = append(all, l.Root, l.Bin)
	for _, name := range []string{"agent", "index", "backup", "lane"} {
		b, err := os.ReadFile("../../deploy/launchd/dev.ultron." + name + ".plist")
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		if name == "lane" {
			src = launchd.WithHome(src)
		}
		out, err := launchd.Fill(src, map[string]string{"__ULTRON_BIN__": l.Bin, "__HOME__": user, "__NAME__": p.Slug(), "__ULTRON_HOME__": home, "__PATH__": "/usr/bin",
			"__LABEL__": "dev." + p.Slug() + ".lane.demo-app", "__PROJECT__": "demo-app", "__LOG__": filepath.Join(user, p.Slug()+"-lane.log")})
		if err != nil {
			t.Fatal(err)
		}
		plist := string(out)
		if !strings.Contains(plist, "<key>ULTRON_HOME</key>\n\t\t<string>"+home+"</string>") || strings.Contains(regexp.MustCompile(`(?s)<!--.*?-->`).ReplaceAllString(plist, ""), "__") {
			t.Errorf("the %s service is not told its home, or keeps a key:\n%s", name, plist)
		}
		for _, re := range []string{`<key>Label</key>\s*<string>([^<]+)`, `<key>ULTRON_HOME</key>\s*<string>([^<]+)`, `<string>([^<]+\.log)</string>`, `<array>\s*<string>([^<]+)`} {
			m := regexp.MustCompile(re).FindStringSubmatch(plist)
			if m == nil {
				t.Fatalf("%s: nothing matches %s", name, re)
			}
			all = append(all, m[1])
		}
	}
	return all
}

func trialPlace(t *testing.T, home, block string) config.Place {
	t.Helper()
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.ConfigPath(home), []byte(`{"brain": `+block+`}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := config.LoadPlace(home)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

const trialBlock = `{"project": "trial", "subnet": "10.221.0.16/28", "port": 7830, "postgres_port": 5540}`

func TestTwoHomesShareNothing(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	first, second := Brain{}.home(), filepath.Join(user, "trial-home")
	a := madeNames(t, config.DefaultPlace, user, first)
	b := madeNames(t, trialPlace(t, second, trialBlock), user, second)
	if len(a) < 30 || len(b) < 30 {
		t.Fatalf("%d and %d names: the reader missed some", len(a), len(b))
	}
	for _, n := range b {
		if slices.Contains(a, n) {
			t.Errorf("both homes have %q", n)
		}
	}
	if text, _ := render(composeSource(t), trialPlace(t, second, trialBlock), second, true); strings.Count(text, homeLabel+`: "`+second+`"`) != 7 {
		t.Error("the four containers, two networks and the volume do not all name their home")
	}
	// A file that lost one of the places is refused, not half renamed.
	broken := strings.Replace(composeSource(t), "container_name: ultron-pg", "container_name: other-pg", 1)
	if _, err := render(broken, trialPlace(t, second, trialBlock), second, true); err == nil || !strings.Contains(err.Error(), "cannot be given other names") {
		t.Errorf("a file it does not know was rendered: %v", err)
	}
}

func TestInstallRefusesWhatAnotherHomeOwns(t *testing.T) {
	const live = "ultron-brain|ultron||127.0.0.1:7730->7730/tcp\nultron-pg|ultron||127.0.0.1:5440->5432/tcp"
	for name, c := range map[string]struct{ block, containers, volumes, want string }{
		"the default names, while the first runs":  {`{}`, live, "ultron-pgdata|", "container ultron-brain belongs to the default Ultron home"},
		"the default names, only the volume left":  {`{}`, "", "ultron-pgdata|", "volume ultron-pgdata belongs to the default Ultron home"},
		"its names, held by a third home":          {trialBlock, "trial-brain|trial|/Users/alice/other|", "", "container trial-brain belongs to the Ultron home /Users/alice/other"},
		"a project of a third home, another name":  {trialBlock, "x-web|trial|/Users/alice/other|", "", "container x-web belongs to the Ultron home /Users/alice/other"},
		"its volume, held by a third home":         {trialBlock, live, "ultron-pgdata|\ntrial-pgdata|/Users/alice/other", "volume trial-pgdata belongs to"},
		"its port, held by a container of no home": {trialBlock, live + "\nweb|shop||127.0.0.1:7830->80/tcp", "", "port 7830 is held by container web"},
	} {
		t.Run(name, func(t *testing.T) {
			_, h, b, _ := newBrain(t)
			b.Home = filepath.Join(t.TempDir(), "second")
			b.Place = trialPlace(t, b.Home, c.block)
			h.containers, h.volumes = c.containers, c.volumes
			_, err := b.Run(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "nothing was touched") {
				t.Fatalf("want %q, got %v", c.want, err)
			}
			if i := slices.IndexFunc(h.calls, func(c string) bool { return !h.reads(c) }); i >= 0 {
				t.Errorf("a refused install ran docker %s", h.calls[i])
			}
		})
	}
	// The default home does not take what a second home made either.
	_, h, b, _ := newBrain(t)
	h.volumes = "ultron-pgdata|/Users/alice/other"
	if _, err := b.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "volume ultron-pgdata belongs to the Ultron home /Users/alice/other") {
		t.Errorf("the default home: %v", err)
	}
	// Beside the first one, with its own names, it goes on to its own container.
	b.Home = filepath.Join(t.TempDir(), "second")
	b.Place, h.containers, h.volumes = trialPlace(t, b.Home, trialBlock), live, "ultron-pgdata|"
	h.failAt = "container inspect --format {{.Image}} trial-brain"
	if _, err := b.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "no container trial-brain to replace") {
		t.Errorf("beside the first one: %v", err)
	}
}

// The Mac that has the model keeps its vectors with no key in its config.
func TestInstallKeepsTheEmbedderItFinds(t *testing.T) {
	on, off := true, false
	for name, c := range map[string]struct {
		model, runs bool
		byWords     bool
		key         *bool
		want        bool
		says        string
	}{
		"the model is there":   {true, false, false, nil, true, "stays on, this home has the model"},
		"the embedder runs":    {false, true, false, nil, true, "stays on, the embedder runs"},
		"a new home":           {false, false, true, nil, false, "vector search: not set up (no model, and brain.vector_search is not set)"},
		"asked for":            {false, false, false, &on, true, "on (brain.vector_search)"},
		"turned off, it stops": {true, true, false, &off, false, "off (brain.vector_search)"},
	} {
		t.Run(name, func(t *testing.T) {
			r, h, b, _ := newBrain(t)
			r.write("deploy/compose.yaml", composeSource(t))
			sha := r.commit("")
			var out strings.Builder
			b.Out, h.embedder, h.byWords, b.Place = &out, c.runs, c.byWords, config.DefaultPlace
			b.Place.VectorSearch = c.key
			if c.model {
				if err := os.MkdirAll(filepath.Dir(config.EmbedModelPath(b.home())), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(config.EmbedModelPath(b.home()), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			b.must(t, sha)
			kept, err := os.ReadFile(b.composeFile(sha))
			if err != nil {
				t.Fatal(err)
			}
			addressed := strings.Contains(string(kept), "\n      ULTRON_EMBED_URL: http://embedder:8080/v1/embeddings\n")
			started := slices.ContainsFunc(h.calls, func(c string) bool { return strings.HasSuffix(c, "--no-build embedder") })
			if addressed != c.want || started != c.want || !strings.Contains(out.String(), c.says) {
				t.Fatalf("address %v, started %v, want %v and %q:\n%s", addressed, started, c.want, c.says, out.String())
			}
			if !c.want && h.embedder {
				t.Error("the embedder still runs after the choice")
			}
		})
	}
}

// The brain is green without its embedder: the same install again is what the
// person tries, so it must look at it.
func TestTheSameInstallStartsADeadEmbedder(t *testing.T) {
	r, h, b, _ := newBrain(t)
	r.write("deploy/compose.yaml", composeSource(t))
	sha := r.commit("")
	putModel(t, b.home())
	b.must(t, sha)
	again := func() (string, []string) {
		t.Helper()
		var out strings.Builder
		b.Out, h.calls = &out, nil
		b.must(t, sha)
		if !strings.Contains(out.String(), sha+" already runs") {
			t.Fatalf("installed again:\n%s", out.String())
		}
		return out.String(), slices.DeleteFunc(slices.Clone(h.calls), h.reads)
	}
	if out, ran := again(); len(ran) != 0 || strings.Contains(out, "embedder") {
		t.Fatalf("with a good embedder it ran %q\n%s", ran, out)
	}
	want := "compose -p ultron -f " + b.composeFile(sha) + " up -d --no-build embedder"
	for _, exited := range []bool{true, false} {
		h.embedder, h.exited = false, exited
		if out, ran := again(); !slices.Equal(ran, []string{want}) || !strings.Contains(out, "the embedder does not run") {
			t.Fatalf("exited=%v: ran %q\n%s", exited, ran, out)
		}
	}
	h.noModel = true
	if out, _ := again(); !strings.Contains(out, "search answers without vectors: container ultron-embedder exited (2)") {
		t.Fatalf("its error is not said:\n%s", out)
	}
	h.failAt = "{{.State}}"
	if out, ran := again(); len(ran) != 0 || !strings.Contains(out, "planted failure") {
		t.Fatalf("docker did not say: ran %q\n%s", ran, out)
	}
}

// Its own names do not help where docker failed or the path is not known.
func TestTheHintAboutNamesIsForOwners(t *testing.T) {
	const hint = "its own names and ports"
	theirs := t.TempDir()
	for name, c := range map[string]struct {
		plant func(*host)
		want  string
		hint  bool
	}{
		"docker fails":          {func(h *host) { h.failAt = "/var/lib/ultron/memory" }, "planted failure", false},
		"an unknown path":       {func(h *host) { h.memory = "/run/desktop/mnt" + h.memory }, "is no folder of this machine", false},
		"no memory mounted":     {func(h *host) { h.memory = "" }, "memory", false},
		"another home's memory": {func(h *host) { h.memory = theirs }, "not this home's", true},
		"another home's volume": {func(h *host) { h.volumes = "ultron-pgdata|/Users/alice/other" }, "belongs to", true},
	} {
		_, h, b, _ := newBrain(t)
		c.plant(h)
		_, err := b.Run(t.Context())
		if err == nil || !strings.Contains(err.Error(), "nothing was touched") || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), hint) != c.hint {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// An older ultron installs the new brain with the file as it is, without
// vectors; the next install puts them back though the commit is the same.
func TestInstallRepairsAnOlderInstallersFile(t *testing.T) {
	r, h, b, _ := newBrain(t)
	r.write("deploy/compose.yaml", composeSource(t))
	sha := r.commit("")
	b.must(t, sha)
	if err := os.WriteFile(b.composeFile(sha), []byte(composeSource(t)), 0o644); err != nil {
		t.Fatal(err)
	}
	h.calls = nil
	b.must(t, sha)
	kept, _ := os.ReadFile(b.composeFile(sha))
	if !strings.Contains(string(kept), "ULTRON_EMBED_URL: http://embedder") || !slices.ContainsFunc(h.calls, func(c string) bool { return strings.HasSuffix(c, "--wait brain") }) {
		t.Fatalf("the brain keeps the file without an address: %q", h.calls)
	}
	if _, err := os.Stat(b.composeFile(sha + replaced)); err == nil {
		t.Error("a green install left the file of before: a later go-back would start it")
	}
	h.calls = nil
	b.must(t, sha)
	if i := slices.IndexFunc(h.calls, func(c string) bool { return !h.reads(c) }); i >= 0 {
		t.Errorf("a third install ran docker %s", h.calls[i])
	}
}

// The brain went back to its old file, so the next install of the same
// commit must not read the new one as what runs.
func TestARedInstallOfTheSameCommitIsDoneAgain(t *testing.T) {
	old := composeSource(t) + "# of before\n"
	moved := func(t *testing.T) (*host, Brain, string) {
		r, h, b, _ := newBrain(t)
		r.write("deploy/compose.yaml", composeSource(t))
		sha := r.commit("")
		b.must(t, sha)
		if err := os.WriteFile(b.composeFile(sha), []byte(old), 0o644); err != nil {
			t.Fatal(err)
		}
		h.started, h.calls = old, nil
		return h, b, sha
	}
	again := func(t *testing.T, h *host, b Brain, sha string) {
		t.Helper()
		b.must(t, sha)
		kept, _ := os.ReadFile(b.composeFile(sha))
		if h.started != string(kept) || !strings.Contains(h.started, "ULTRON_EMBED_URL: http://embedder") {
			t.Fatalf("the next install took the red one for done: the brain runs from %d bytes, %d are kept", len(h.started), len(kept))
		}
		if _, err := os.Stat(b.composeFile(sha + replaced)); err == nil {
			t.Error("the file of before outlives a green install")
		}
	}
	for name, c := range map[string]struct {
		failAt string // SHA is the commit
		back   bool   // the old file is known to run
	}{
		"migrate fails":            {"--no-deps migrate", true},
		"the tag fails":            {brainPrevious, true},
		"the start fails":          {"SHA/compose.yaml up", true},
		"the way back fails, too":  {"--wait brain", false},
		"the live tag fails first": {" " + brainLive, true},
	} {
		t.Run(name, func(t *testing.T) {
			h, b, sha := moved(t)
			h.failAt = strings.ReplaceAll(c.failAt, "SHA", sha)
			if _, err := b.Run(t.Context()); err == nil {
				t.Fatal("no error")
			}
			if kept, _ := os.ReadFile(b.composeFile(sha)); c.back && (string(kept) != old || h.started != old) {
				t.Errorf("the kept file (%d bytes) is not the one of before (%d), which runs", len(kept), len(old))
			}
			h.failAt = ""
			again(t, h, b, sha)
		})
	}
	t.Run("cut at every step", func(t *testing.T) {
		for at := 1; ; at++ {
			h, b, sha := moved(t)
			h.dieAt = at
			_, err := b.Run(t.Context())
			if err == nil || len(h.calls) < at {
				if at < 10 {
					t.Fatalf("only %d calls: %v", at, err)
				}
				return
			}
			h.dieAt = 0
			again(t, h, b, sha)
		}
	})
}

// One moved models folder takes both the model and the embedder away. That is
// a fault, and only the config can turn it into a choice.
func TestInstallAsksWhenTheVectorsAreGone(t *testing.T) {
	for name, c := range map[string]struct {
		plant func(*host)
		want  string
	}{
		"the running brain asks an embedder": {func(h *host) {}, "the running brain asks an embedder"},
		"a stopped embedder is there":        {func(h *host) { h.byWords, h.exited = true, true }, "ultron-embedder is there and does not run"},
		"docker does not say what runs":      {func(h *host) { h.failAt = "{{.State}}" }, "planted failure"},
		"docker does not show the brain":     {func(h *host) { h.failAt = "{{json .Config.Env}}" }, "planted failure"},
	} {
		for _, yes := range []bool{false, true} {
			r, h, b, _ := newBrain(t)
			r.write("deploy/compose.yaml", composeSource(t))
			sha := r.commit("")
			h.embedder, b.Yes = false, yes
			c.plant(h)
			_, err := b.Run(t.Context())
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "nothing was touched") || !strings.Contains(err.Error(), "vector_search") {
				t.Errorf("%s, yes=%v: %v", name, yes, err)
			}
			if i := slices.IndexFunc(h.calls, func(c string) bool { return !h.reads(c) }); i >= 0 {
				t.Errorf("%s: a stopped install ran docker %s", name, h.calls[i])
			}
			// The person says it, and it goes on.
			off := false
			h.failAt, b.Yes, b.Place = "", true, config.DefaultPlace
			b.Place.VectorSearch = &off
			b.must(t, sha)
		}
	}
}

// HOME=/other makes /other/.config/ultron the default home, and so does a
// copied home folder: what has no label is then told by the memory it mounts.
func TestInstallRefusesTheBrainOfAnotherDefaultHome(t *testing.T) {
	for name, memory := range map[string]string{"another home's": "/Users/alice/.config/ultron/memory", "none": ""} {
		r, h, b, _ := newBrain(t)
		r.write("deploy/compose.yaml", composeSource(t))
		r.commit("")
		h.memory = memory
		_, err := b.Run(t.Context())
		if err == nil || !strings.Contains(err.Error(), "nothing was touched: container ultron-brain") || !strings.Contains(err.Error(), "memory") {
			t.Errorf("%s: %v", name, err)
		}
		if i := slices.IndexFunc(h.calls, func(c string) bool { return !h.reads(c) }); i >= 0 {
			t.Errorf("%s: a refused install ran docker %s", name, h.calls[i])
		}
	}
}

// The first Macs: no brain block, no label, no owner, the model in its place.
// Docker Desktop may name the shared folder below /host_mnt.
func TestInstallOnAMacFromBeforeTheBlock(t *testing.T) {
	for _, at := range []string{"", "/host_mnt"} {
		r, h, b, _ := newBrain(t)
		r.write("deploy/compose.yaml", composeSource(t))
		sha := r.commit("")
		var out strings.Builder
		b.Out, h.memory = &out, at+h.memory
		model := config.EmbedModelPath(b.home())
		if err := errors.Join(os.MkdirAll(filepath.Dir(model), 0o700), os.WriteFile(model, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
		b.must(t, sha)
		kept, err := os.ReadFile(b.composeFile(sha))
		want, werr := os.ReadFile("testdata/compose.default.yaml")
		if err != nil || werr != nil || strings.TrimSpace(bare(string(kept))) != strings.TrimSpace(string(want)) {
			t.Fatalf("the file is not the one it runs: %v %v", err, werr)
		}
		if h.started != string(kept) || !strings.Contains(out.String(), "vector search: stays on, this home has the model") {
			t.Fatalf("not started as it was:\n%s", out.String())
		}
		file := b.composeFile(sha)
		steps := []string{"build --file ", "run --rm --network none ", "tag " + handID, "tag " + handID, "tag " + brainRepo + ":" + sha + " " + brainLive,
			"compose -p ultron -f " + file + " run --rm --no-deps migrate", "compose -p ultron -f " + file + " up -d --no-build --wait brain",
			"compose -p ultron -f " + file + " up -d --no-build embedder"}
		ran := slices.DeleteFunc(slices.Clone(h.calls), h.reads)
		if len(ran) != len(steps) || !slices.EqualFunc(ran, steps, strings.HasPrefix) {
			t.Fatalf("ran %q", ran)
		}
	}
}

// Another volume name is an empty database, and every check after it is green.
func TestInstallRefusesToLeaveTheData(t *testing.T) {
	for name, c := range map[string]struct{ data, volume, want string }{
		"the config names another": {"ultron-pgdata", "new-pgdata", "brain.volume is new-pgdata, and ultron-pg keeps its data in the volume ultron-pgdata"},
		"the data is in no volume": {"", "ultron-pgdata", "in no volume"},
		"docker does not say":      {"ultron-pgdata", "ultron-pgdata", "planted failure"},
	} {
		r, h, b, _ := newBrain(t)
		r.write("deploy/compose.yaml", composeSource(t))
		r.commit("")
		h.data, b.Place = c.data, config.DefaultPlace
		b.Place.Volume = c.volume
		if strings.HasPrefix(name, "docker") {
			h.failAt = "/var/lib/postgresql/data"
		}
		_, err := b.Run(t.Context())
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "nothing was touched") {
			t.Errorf("%s: %v", name, err)
		}
		if i := slices.IndexFunc(h.calls, func(c string) bool { return !h.reads(c) }); i >= 0 {
			t.Errorf("%s: a refused install ran docker %s", name, h.calls[i])
		}
	}
}
