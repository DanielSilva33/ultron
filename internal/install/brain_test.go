package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DanielSilva33/ultron/migrations"
)

const marked = "-- ULT-X: a column.\n-- additive: yes\nALTER TABLE a ADD COLUMN b int;\n"

// host is a docker with one brain container. An image is its commit (or
// "hand" for a build by hand) plus the time it was built.
type host struct {
	t       *testing.T
	tags    map[string]string // ref -> id
	labels  map[string]string // id -> labels JSON
	version map[string]string // id -> what `version` and /healthz say
	order   []string          // ids, oldest build first
	running string            // the container's image
	down    bool
	applied string

	containers, volumes string // what `ps --all` and `volume ls` print
	embedder            bool   // the embedder runs
	exited              bool   // its container is there, stopped
	byWords             bool   // the running brain has no embedder address
	memory, data        string // what ultron-brain and ultron-pg have mounted

	noModel   bool // the embedder exits
	migrating bool // a migrate container runs, its client is gone

	broken  map[string]bool // versions whose container never gets healthy
	failAt  string          // a command holding this text fails
	dieAt   int             // from this call on nothing runs, as after a SIGKILL
	calls   []string
	compose []string // the compose file of each `up`
	started string   // the text the running brain was started from
}

func (h *host) addImage(id, labels, version string) {
	h.labels[id], h.version[id] = labels, version
	h.order = append(h.order, id)
}

func (h *host) docker(ctx context.Context, args ...string) (string, error) {
	line := strings.Join(args, " ")
	h.calls = append(h.calls, line)
	if h.dieAt > 0 && len(h.calls) >= h.dieAt {
		return "", errors.New("cut")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if h.failAt != "" && strings.Contains(line, h.failAt) {
		return "", errors.New("planted failure")
	}
	last := args[len(args)-1]
	id := h.tags[last]
	if id == "" {
		id = last
	}
	switch {
	case line == "ps --all --format {{.Names}}|{{.State}}":
		switch {
		case h.embedder:
			return "my-ultron-embedder|exited\nultron-embedder|running", nil
		case h.exited:
			return "my-ultron-embedder|running\nultron-embedder|exited", nil
		}
		return "my-ultron-embedder|running", nil
	case strings.HasPrefix(line, "ps --all"):
		return h.containers, nil
	case strings.HasPrefix(line, "volume ls") && strings.Contains(line, "compose.volume"):
		var out strings.Builder
		for v := range strings.Lines(h.volumes) {
			fmt.Fprintf(&out, "%s|ultron|ultron-pgdata\n", strings.TrimRight(v, "\n"))
		}
		return out.String(), nil
	case strings.HasPrefix(line, "volume ls"):
		return h.volumes, nil
	case line == "container inspect --format {{json .Config.Env}} ultron-brain":
		if h.byWords {
			return `["PATH=/usr/bin","ULTRON_EMBED_URL="]`, nil
		}
		return `["PATH=/usr/bin","ULTRON_EMBED_URL=http://embedder:8080/v1/embeddings"]`, nil
	case line == "container inspect --format "+mountFormat("/var/lib/ultron/memory", "Source")+" ultron-brain":
		return h.memory, nil
	case line == "container inspect --format "+mountFormat("/var/lib/postgresql/data", "Name")+" ultron-pg":
		return h.data, nil
	case line == "container inspect --format "+harvestFormat+" ultron-brain":
		return "", nil
	case line == "stop ultron-embedder":
		h.embedder = false
	case strings.HasPrefix(line, "container inspect"):
		return h.running, nil
	case strings.HasPrefix(line, "image ls") && last == brainRepo:
		var out strings.Builder
		for _, ref := range slices.Sorted(maps.Keys(h.tags)) {
			// The n-th image is n minutes old on the clock docker prints.
			at := slices.Index(h.order, h.tags[ref])
			fmt.Fprintf(&out, "%s\t%s\t2026-12-22 04:%02d:00 -0300 -03\n", strings.TrimPrefix(ref, brainRepo+":"), h.tags[ref], at)
		}
		return strings.TrimSpace(out.String()), nil
	case strings.HasPrefix(line, "image rm"):
		delete(h.tags, last)
		return "", nil
	case strings.HasPrefix(line, "image ls"):
		return h.tags[last], nil
	case strings.HasPrefix(line, "image inspect"):
		return h.labels[id], nil
	case strings.HasPrefix(line, "exec ultron-pg psql"):
		return h.applied, nil
	case args[0] == "build":
		arg := map[string]string{}
		for i, a := range args {
			if a == "--build-arg" {
				k, v, _ := strings.Cut(args[i+1], "=")
				arg[k] = v
			}
		}
		if _, err := os.Stat(args[2]); err != nil {
			h.t.Errorf("no Dockerfile in the build context: %v", err)
		}
		id := fmt.Sprintf("sha256:%012d%s", len(h.labels), arg["VERSION"])
		h.addImage(id, fmt.Sprintf(`{%q:%q,%q:%q}`, revisionLabel, arg["VERSION"], dirtyLabel, arg["DIRTY"]),
			arg["VERSION"]+" dirty="+arg["DIRTY"]+" built="+arg["BUILT"])
		h.tags[args[slices.Index(args, "--tag")+1]] = id
	case args[0] == "tag":
		id := args[1]
		if h.tags[id] != "" {
			id = h.tags[id]
		}
		if _, ok := h.labels[id]; !ok {
			return "", errors.New("no such image " + id)
		}
		h.tags[args[2]] = id
	case args[0] == "run":
		return h.version[h.tags[args[len(args)-2]]], nil
	case args[0] == "compose" && slices.Contains(args, "run"):
		h.applied += "\n2"
	case args[0] == "compose" && last == "embedder":
		if h.noModel {
			return "", errors.New("container ultron-embedder exited (2)")
		}
	case args[0] == "compose" && slices.Contains(args, "up"):
		file := args[slices.Index(args, "-f")+1]
		h.compose = append(h.compose, file)
		text, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		h.started = string(text)
		h.running = h.tags[brainLive]
		h.down = h.broken[strings.Fields(h.version[h.running])[0]]
		if h.down {
			return "", errors.New("container ultron-brain is unhealthy")
		}
		if h.noModel && last != "brain" { // measured: --wait fails when any service it covers exits
			return "", errors.New("container ultron-embedder exited (2)")
		}
	case line == "ps --quiet --filter label=com.docker.compose.project=ultron --filter label=com.docker.compose.service=migrate":
		if h.migrating {
			return "c1\nc2", nil
		}
	case line == "stop c1 c2":
		h.migrating = false
	default:
		h.t.Errorf("unexpected docker %s", line)
	}
	return "", nil
}

func (h *host) healthz(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if h.down || h.dieAt > 0 && len(h.calls) >= h.dieAt {
		return "", errors.New("healthz: 503")
	}
	return strings.Fields(h.version[h.running])[0], nil
}

func (h *host) reads(call string) bool {
	return strings.HasPrefix(call, "ps --all") || strings.HasPrefix(call, "volume ls") || strings.HasPrefix(call, "container inspect") || strings.HasPrefix(call, "image ls") || strings.HasPrefix(call, "image inspect") || strings.HasPrefix(call, "exec ultron-pg psql")
}

// The default home's names, which the live container and its images have.
const (
	brainRepo     = "ultron-brain"
	brainLive     = "ultron-brain:dev"
	brainPrevious = "ultron-brain:previous"
)

const handID = "sha256:abcdefabcdef0000"

// newBrain is a host that runs a build by hand, and a repo with one commit.
func newBrain(t *testing.T) (repo, *host, Brain, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	r := newRepo(t)
	r.write("deploy/Dockerfile", "FROM scratch\n")
	r.write("deploy/compose.yaml", "name: ultron\n# first\n")
	r.write("migrations/0001_init.sql", "CREATE TABLE a ();\n")
	sha := r.commit("")
	h := &host{t: t, tags: map[string]string{brainLive: handID}, labels: map[string]string{}, version: map[string]string{},
		running: handID, applied: "1", broken: map[string]bool{}, embedder: true,
		containers: "ultron-brain|ultron||127.0.0.1:7730->7730/tcp\nultron-pg|ultron||127.0.0.1:5440->5432/tcp", volumes: "ultron-pgdata|",
		memory: filepath.Join(Brain{}.home(), "memory"), data: "ultron-pgdata"}
	h.addImage(handID, "null", "dev dirty=unknown built=unknown")
	b := Brain{Layout: Layout{Root: t.TempDir()}, From: r.dir, Yes: true, Docker: h.docker, Healthz: h.healthz, Out: io.Discard,
		LastBackup: func() (time.Time, error) { return time.Now(), nil }}
	return r, h, b, sha
}

func (b Brain) must(t *testing.T, want string) {
	t.Helper()
	if sha, err := b.Run(t.Context()); err != nil || sha != want {
		t.Fatalf("installed %q, want %s: %v", sha, want, err)
	}
}

func TestBrainInstall(t *testing.T) {
	r, h, b, a := newBrain(t)
	b.must(t, a)
	if h.tags[brainRepo+":legacy-abcdefabcdef"] != handID || h.tags[brainPrevious] != handID {
		t.Fatalf("the replaced image is not kept: %v", h.tags)
	}
	calls := len(h.calls)
	b.must(t, a)
	if again := h.calls[calls:]; slices.ContainsFunc(again, func(c string) bool { return !h.reads(c) }) {
		t.Fatalf("the running version was installed again: %q", again)
	}
	r.write("migrations/0002_b.sql", marked)
	next := r.commit("")
	b.must(t, next)
	if h.tags[brainPrevious] != h.tags[brainRepo+":"+a] || h.running != h.tags[brainRepo+":"+next] {
		t.Fatalf("running %s, tags %v", h.running, h.tags)
	}
	var order []int
	for _, s := range []string{"build --file", "run --rm --network none", "tag " + brainRepo + ":" + next + " " + brainLive, "run --rm --no-deps migrate", "up -d"} {
		order = append(order, slices.IndexFunc(h.calls[calls+3:], func(c string) bool { return strings.Contains(c, s) }))
	}
	if order[0] < 0 || !slices.IsSorted(order) {
		t.Fatalf("order %v of %q", order, h.calls)
	}
}

// An embedder that exits is no reason to take a good brain back.
func TestBrainInstallWithoutTheEmbedder(t *testing.T) {
	_, h, b, sha := newBrain(t)
	h.noModel = true
	var out strings.Builder
	b.Out = &out
	b.must(t, sha)
	if h.running != h.tags[brainRepo+":"+sha] || !strings.Contains(out.String(), "the embedder did not start") {
		t.Fatalf("running %s\n%s", h.running, out.String())
	}
}

func TestBrainPlanChangesNothing(t *testing.T) {
	r, h, b, _ := newBrain(t)
	r.write("migrations/0002_b.sql", marked)
	sha := r.commit("")
	var out strings.Builder
	b.Yes, b.Out = false, &out
	b.must(t, sha)
	for _, c := range h.calls {
		if !h.reads(c) {
			t.Errorf("the plan ran docker %s", c)
		}
	}
	for _, want := range []string{"pending 0002_b.sql, additive", "docker build", "docker tag " + handID + " " + brainPrevious, "migrate", "--wait brain", "--no-build embedder", "add --yes"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the plan does not say %q:\n%s", want, out.String())
		}
	}
	if _, err := os.Stat(filepath.Join(b.Root, "brain")); err == nil {
		t.Error("the plan kept a compose file")
	}
}

func TestBrainRefusesUnmarkedMigration(t *testing.T) {
	for name, sql := range map[string]string{
		"no header":        "-- ULT-X: a column.\nALTER TABLE a ADD COLUMN b int;\n",
		"says no":          "-- additive: no\nALTER TABLE a DROP COLUMN b;\n",
		"below the header": "ALTER TABLE a DROP COLUMN b;\n-- additive: yes\n",
		"inside a line":    "-- not -- additive: yes\nALTER TABLE a DROP COLUMN b;\n",
	} {
		t.Run(name, func(t *testing.T) {
			r, h, b, _ := newBrain(t)
			r.write("migrations/0002_b.sql", sql)
			sha := r.commit("")
			b.Allow = []string{"0003_c.sql"}
			_, err := b.Run(t.Context())
			if err == nil || !strings.Contains(err.Error(), "not marked `-- additive: yes`: 0002_b.sql") {
				t.Fatalf("err %v", err)
			}
			if i := slices.IndexFunc(h.calls, func(c string) bool { return !h.reads(c) }); i >= 0 {
				t.Fatalf("a refused install ran docker %s", h.calls[i])
			}
			b.Allow = append(b.Allow, "0002_b.sql")
			b.must(t, sha)
		})
	}
}

// ULT-C3 M4: the header is a promise; the statements are looked at too.
func TestBrainRefusesAMarkedDrop(t *testing.T) {
	r, h, b, _ := newBrain(t)
	r.write("migrations/0002_b.sql", "-- additive: yes\nALTER TABLE a DROP COLUMN b;\n")
	sha := r.commit("")
	refused := func(want string) {
		t.Helper()
		if _, err := b.Run(t.Context()); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err %v, want %q", err, want)
		}
		if i := slices.IndexFunc(h.calls, func(c string) bool { return !h.reads(c) }); i >= 0 {
			t.Fatalf("a refused install ran docker %s", h.calls[i])
		}
	}
	refused("that are not: 0002_b.sql (DROP COLUMN)")
	b.Allow = []string{"0002_b.sql"}
	b.LastBackup = func() (time.Time, error) { return time.Time{}, errors.New("no dump") }
	refused("no backup is found")
	b.LastBackup = func() (time.Time, error) { return time.Now().Add(-backupFresh - time.Minute), nil }
	refused("the last backup is 1h1m0s old")
	b.LastBackup = func() (time.Time, error) { return time.Now().Add(-backupFresh + time.Minute), nil }
	b.must(t, sha)
}

// ULT-C3 L7: a go-back whose `up` errors asks /healthz before it says down.
func TestBrainGoBackAsksHealthz(t *testing.T) {
	r, h, b, _ := newBrain(t)
	sha := r.commit("")
	h.failAt = " up -d" // the old container keeps running
	_, err := b.Run(t.Context())
	if err == nil || !strings.Contains(err.Error(), "runs again") || strings.Contains(err.Error(), "is down") {
		t.Fatalf("the old brain answers: %v", err)
	}
	b.Healthz = func(context.Context) (string, error) { return sha, nil }
	if _, err = b.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "still runs") {
		t.Fatalf("the new brain answers: %v", err)
	}
	b.Healthz = func(context.Context) (string, error) { return "", errors.New("refused") }
	if _, err = b.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "is down") {
		t.Fatalf("no brain answers: %v", err)
	}
}

func TestDestructive(t *testing.T) {
	for sql, want := range map[string]string{
		"ALTER TABLE a DROP COLUMN b;":                                                                "DROP COLUMN",
		"alter table a\n  drop b;":                                                                    "drop b",
		"ALTER TABLE a RENAME COLUMN b TO c;":                                                         "RENAME",
		"ALTER TABLE a ALTER COLUMN b SET NOT NULL;":                                                  "SET NOT NULL",
		"ALTER TABLE a ALTER b TYPE bigint;":                                                          "ALTER b TYPE",
		"ALTER TABLE a ALTER COLUMN b SET DATA TYPE bigint;":                                          "ALTER COLUMN b SET DATA TYPE",
		"ALTER TABLE a ADD COLUMN b int NOT NULL;":                                                    "ADD COLUMN b NOT NULL without a default",
		"alter table only a add if not exists b numeric(9, 2) not null;":                              "ADD COLUMN b NOT NULL without a default",
		"ALTER TABLE a ADD b int DEFAULT 1,\n ADD c text NOT NULL, -- DEFAULT later\n ADD d int;":     "ADD COLUMN c NOT NULL without a default",
		"ALTER TABLE a ADD b int NOT NULL CHECK (b <> 1 OR 'DEFAULT' = '');":                          "ADD COLUMN b NOT NULL without a default",
		"ALTER TABLE a ADD b text DEFAULT 'x;y', ADD c int NOT NULL;":                                 "ADD COLUMN c NOT NULL without a default",
		"ALTER TABLE a ADD b int NOT NULL DEFAULT 0 CHECK (b >= 0);":                                  "",
		"ALTER TABLE a ADD b bigint GENERATED ALWAYS AS IDENTITY NOT NULL, ADD c bigserial NOT NULL;": "",
		"ALTER TABLE a ADD b int CHECK (b IS NOT NULL);":                                              "",
		"ALTER TABLE a ADD CONSTRAINT k CHECK (b > 0);":                                               "ADD CHECK without NOT VALID",
		"ALTER TABLE IF EXISTS a ADD CHECK (b > 0);":                                                  "ADD CHECK without NOT VALID",
		"ALTER TABLE a ADD CONSTRAINT k CHECK (b > 0) NOT VALID;":                                     "",
		"ALTER TABLE a ADD CHECK (b <> 'NOT VALID'); ALTER TABLE a ADD c int;":                        "ADD CHECK without NOT VALID",
		"ALTER TABLE a ADD CONSTRAINT k UNIQUE (b);":                                                  "",
		"CREATE TABLE a (b int NOT NULL, CHECK (b > 0)); REVOKE ALL ON a FROM app;":                   "",
		"TRUNCATE a;":    "TRUNCATE",
		"DELETE FROM a;": "DELETE FROM",
		"  -- no DROP TABLE here\nCREATE TABLE a (b int);":                                          "",
		"CREATE TYPE m AS ENUM ('x'); ALTER TYPE m ADD VALUE 'y';":                                  "",
		"CREATE TABLE a (b int NOT NULL REFERENCES c ON DELETE CASCADE); GRANT DELETE ON a TO app;": "",
	} {
		if got := destructive(sql); got != want {
			t.Errorf("%s\n got %q, want %q", sql, got, want)
		}
	}
}

// A REVOKE is for a person to weigh: it is said, and stops nothing.
func TestBrainReportsARevoke(t *testing.T) {
	r, _, b, _ := newBrain(t)
	r.write("migrations/0002_b.sql", marked)
	r.write("migrations/0003_c.sql", "-- additive: yes\n-- no REVOKE here\nCREATE TABLE c ();\nREVOKE ALL ON c FROM app;\n")
	r.write("migrations/0004_d.sql", "-- additive: yes\n-- no REVOKE here\nCREATE TABLE d ();\n")
	var out strings.Builder
	b.Yes, b.Out = false, &out
	b.must(t, r.commit(""))
	if strings.Count(out.String(), "has a REVOKE") != 1 || !strings.Contains(out.String(), "pending 0003_c.sql, additive\n  it has a REVOKE") {
		t.Fatal(out.String())
	}
}

func TestMarkedMigrationsAreAdditive(t *testing.T) {
	names, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil || len(names) == 0 {
		t.Fatalf("%d migrations, %v", len(names), err)
	}
	for _, n := range names {
		sql, err := fs.ReadFile(migrations.FS, n)
		if err != nil {
			t.Fatal(err)
		}
		if s := destructive(string(sql)); s != "" && additive(string(sql)) {
			t.Errorf("%s is marked `%s` and has %s", n, additiveLine, s)
		}
	}
}

func TestBrainGoesBack(t *testing.T) {
	for name, plant := range map[string]func(*host, string){
		"unhealthy":      func(h *host, bad string) { h.broken[bad] = true },
		"tag fails":      func(h *host, bad string) { h.failAt = "tag " + brainRepo + ":" + bad + " " + brainLive },
		"migrate fails":  func(h *host, _ string) { h.failAt = "--no-deps migrate" },
		"build fails":    func(h *host, _ string) { h.failAt = "build --file" },
		"does not start": func(h *host, _ string) { h.failAt = "--network none" },
	} {
		t.Run(name, func(t *testing.T) {
			r, h, b, good := newBrain(t)
			b.must(t, good)
			goodID := h.running
			r.write("deploy/compose.yaml", "name: ultron\n# second\n")
			bad := r.commit("")
			plant(h, bad)
			if _, err := b.Run(t.Context()); err == nil {
				t.Fatal("no error")
			} else if name == "unhealthy" && !strings.Contains(err.Error(), good+" runs again") {
				t.Fatal(err)
			}
			if h.running != goodID || h.down || h.tags[brainLive] != goodID {
				t.Fatalf("running %s down=%v live=%s, want %s", h.running, h.down, h.tags[brainLive], goodID)
			}
			if last := h.compose[len(h.compose)-1]; last != b.composeFile(good) {
				t.Fatalf("the old image was started with %s", last)
			}
		})
	}
}

// A brain that answers under another version is not the one just built.
func TestBrainHealthzMustNameTheBuild(t *testing.T) {
	_, h, b, _ := newBrain(t)
	b.Healthz = func(context.Context) (string, error) { return "dev", nil }
	if _, err := b.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "/healthz names dev") || h.running != handID {
		t.Fatalf("running %s: %v", h.running, err)
	}
}

func TestBrainCancelledStillGoesBack(t *testing.T) {
	_, h, b, _ := newBrain(t)
	ctx, cancel := context.WithCancel(t.Context())
	b.Docker = func(c context.Context, args ...string) (string, error) {
		out, err := h.docker(c, args...)
		if slices.Contains(args, "up") {
			cancel()
		}
		return out, err
	}
	if _, err := b.Run(ctx); err == nil || h.running != handID {
		t.Fatalf("running %s after a Ctrl-C: %v", h.running, err)
	}
}

// ULT-C3 L2: after "is not installed" nothing still migrates.
func TestBrainCancelStopsTheMigration(t *testing.T) {
	for _, stuck := range []bool{false, true} {
		_, h, b, _ := newBrain(t)
		ctx, cancel := context.WithCancel(t.Context())
		b.Docker = func(c context.Context, args ...string) (string, error) {
			if slices.Contains(args, "migrate") { // the client ends, its container does not
				h.migrating = true
				cancel()
				return "", errors.New("exit status 130")
			}
			if stuck && args[0] == "stop" {
				return "", errors.New("no answer")
			}
			return h.docker(c, args...)
		}
		_, err := b.Run(ctx)
		if err == nil || !strings.Contains(err.Error(), "is not installed") || h.running != handID || h.migrating != stuck ||
			strings.Contains(err.Error(), "migrate may still be running: no answer") != stuck {
			t.Fatalf("migrating %v, running %s: %v", h.migrating, h.running, err)
		}
	}
}

// A docker whose child, like compose, needs the signal itself, and time.
func TestDockerCancelWaitsForTheChild(t *testing.T) {
	dir := t.TempDir()
	child := filepath.Join(dir, "child")
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\ntrap 'wait; exit 130' TERM\n\""+child+"\" &\nwait\n"), 0o755),
		os.WriteFile(child, []byte("#!/bin/sh\ntrap 'sleep 0.5; touch \""+dir+"/ended\"; exit' TERM\ntouch \""+dir+"/up\"\nwhile :; do sleep 0.1; done\n"), 0o755)); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(filepath.Join(dir, "up")); err == nil {
				cancel()
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	if _, err := Docker(ctx, "compose"); err == nil {
		t.Fatal("a cancelled docker is no error")
	}
	if _, err := os.Stat(filepath.Join(dir, "ended")); err != nil {
		t.Fatalf("docker returned before its child ended: %v", err)
	}
}

// Cut after every docker call: the container is the old one or the new one,
// and the next install ends well. With a build that never gets healthy, the
// next one still knows the good image.
func TestBrainCutAtEveryStep(t *testing.T) {
	for _, sick := range []bool{false, true} {
		for at := 1; ; at++ {
			r, h, b, good := newBrain(t)
			b.must(t, good)
			goodID := h.running
			next := r.commit("")
			h.broken[next] = sick
			h.calls, h.dieAt = nil, at
			_, err := b.Run(t.Context())
			if err == nil || len(h.calls) < at {
				if at < 10 {
					t.Fatalf("only %d calls: %v", at, err)
				}
				break
			}
			// A cut from the new container's start on leaves the one command that
			// starts the good image again; an earlier one touched nothing.
			started := slices.ContainsFunc(h.calls, func(c string) bool { return strings.Contains(c, next+"/compose.yaml up") })
			// Cut after either end, while its switch was read: nothing to repair.
			over := strings.Contains(err.Error(), "the brain runs, but") || strings.Contains(err.Error(), " runs again ")
			noted, _ := os.ReadFile(b.notePath())
			if (started && !over) != (len(noted) > 0) {
				t.Fatalf("cut %d: started %v, over %v, note %q", at, started, over, noted)
			}
			if started && !over {
				var said strings.Builder
				if err := b.CutBrainInstall(t.Context(), h.healthz, "ultron", &said); err != nil {
					t.Fatal(err)
				}
				repair := *h
				repair.tags, repair.dieAt, repair.calls = maps.Clone(h.tags), 0, nil
				_, cmds, _ := strings.Cut(said.String(), "with:\n")
				cmds, up := strings.CutSuffix(cmds, " && ultron brain up\n")
				if !up {
					t.Fatalf("cut %d: the repair does not end with brain up: %q", at, cmds)
				}
				for _, c := range strings.Split(strings.TrimSpace(cmds), " && ") {
					// Of the switch: TestCutBrainInstallNote.
					if _, err := repair.docker(t.Context(), strings.Fields(strings.TrimPrefix(strings.TrimPrefix(c, "ULTRON_HARVEST=off "), "docker "))...); err != nil {
						t.Fatalf("cut %d: %s: %v", at, c, err)
					}
				}
				if repair.running != goodID || repair.down || repair.tags[brainLive] != goodID {
					t.Fatalf("cut %d: the repair runs %s (down=%v)", at, repair.running, repair.down)
				}
			}
			if h.running != goodID && h.version[h.running][:40] != next {
				t.Fatalf("cut %d: running %s", at, h.running)
			}
			h.calls, h.dieAt = nil, 0
			_, err = b.Run(t.Context())
			if sick && (err == nil || h.running != goodID || h.down) {
				t.Fatalf("cut %d: a second bad install left %s (down=%v): %v", at, h.running, h.down, err)
			}
			if !sick && (err != nil || h.version[h.running][:40] != next) {
				t.Fatalf("cut %d: the next install left %s: %v", at, h.running, err)
			}
			if _, err := os.Stat(b.notePath()); err == nil {
				t.Fatalf("cut %d: the note outlives the repair", at)
			}
		}
	}
}

func TestBrainAndEdgeInstallExclude(t *testing.T) {
	_, _, b, _ := newBrain(t)
	release, err := b.lock("install.lock", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := b.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "another ultron install") {
		t.Fatal(err)
	}
}
