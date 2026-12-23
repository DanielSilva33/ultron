package install

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// DockerReady is nil when the docker command, its engine and compose answer.
// The error is a sentence for the person at the terminal.
func DockerReady(ctx context.Context, docker func(context.Context, ...string) (string, error)) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	_, err := docker(ctx, "version", "--format", "{{.Server.Version}}")
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return errors.New("Docker is not installed: get Docker Desktop from https://docs.docker.com/get-docker/ and start it")
	case err != nil:
		return fmt.Errorf("Docker is not running: start it (`open -a Docker`) and wait until it is up. It said: %s", lastLine(err))
	}
	if _, err := docker(ctx, "compose", "version", "--short"); err != nil {
		return fmt.Errorf("`docker compose` does not work: Docker Desktop has it, and is the only engine Ultron was tried with. It said: %s", lastLine(err))
	}
	return nil
}

func lastLine(err error) string {
	s := strings.TrimSpace(err.Error())
	return s[strings.LastIndex(s, "\n")+1:]
}

// PortTaken reports whether a program of this machine listens on port. It
// dials too: macOS lets 127.0.0.1 be bound under a listener on every address.
func PortTaken(port int) bool {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		_ = c.Close()
		return true
	}
	l, err := net.Listen("tcp", addr)
	if err != nil {
		return true
	}
	_ = l.Close()
	return false
}

// PortError says who to ask about a taken port, and how to use another one.
func PortError(port int, other string) error {
	return fmt.Errorf("port %d is taken by another program: stop it (`lsof -nP -iTCP:%d -sTCP:LISTEN` names it), or %s", port, port, other)
}

// Up starts this home's brain: the first time it builds main of From and
// makes the volume; later it starts what is there. It never updates.
func (b Brain) Up(ctx context.Context) error {
	b.Yes = true
	release, err := b.lock("install.lock", 0)
	if err != nil {
		return err
	}
	defer release()
	if err := DockerReady(ctx, b.Docker); err != nil {
		return err
	}
	if err := b.OwnedBy(b.home()); err != nil {
		return fmt.Errorf("nothing was started: %w", err)
	}
	if err := b.owned(ctx); err != nil {
		return err
	}
	made, err := b.made(ctx)
	if err != nil {
		return err
	}
	if err := b.secrets(ctx); err != nil {
		return err
	}
	harvest, err := b.harvestWish()
	if err != nil {
		return fmt.Errorf("nothing was touched: %w", err)
	}
	brain, pg := made[b.container("brain")], made[b.container("pg")]
	harvestMoved := false
	if brain != "" {
		if harvestMoved, err = b.harvestMoves(ctx, harvest); err != nil {
			return err
		}
	}
	if brain == "running" && pg == "running" && !harvestMoved && !b.PortsMoved(ctx) {
		if v, err := b.Healthz(ctx); err == nil {
			fmt.Fprintf(b.Out, "the brain already runs (%s)\n", v)
			if file, err := os.ReadFile(b.composeFile(v)); err == nil && hasEmbedder(string(file)) {
				b.wakeEmbedder(ctx, v, made[b.container("embedder")])
			}
			return b.harvestIs(ctx, harvest, nil)
		}
	}
	name, file := "", "" // the version that is there, and its compose file
	if brain != "" {
		img, err := b.running(ctx)
		if err != nil {
			return err
		}
		kept, err := os.ReadFile(b.composeFile(img.name))
		if err != nil {
			return fmt.Errorf("%s was started by hand, its compose file is not kept: start it the same way, or put main in its place with `%s install --brain --from <the ultron repository> --yes`", b.container("brain"), b.ultron())
		}
		name, file = img.name, string(kept)
	}
	at := portsOf(file)
	var taken []error
	for _, s := range []struct {
		key, state string
		port, at   int
	}{{"port", brain, b.place().Port, at.Port}, {"postgres_port", pg, b.place().PostgresPort, at.PostgresPort}} {
		if (s.state != "running" || s.at != 0 && s.at != s.port) && b.PortTaken != nil && b.PortTaken(s.port) {
			taken = append(taken, PortError(s.port, "set brain."+s.key+" in "+config.ConfigPath(b.home())+" and run `"+b.ultron()+" brain up` again"))
		}
	}
	if err := errors.Join(taken...); err != nil {
		return fmt.Errorf("nothing was started: %w", err)
	}
	if err := b.sign(b.home()); err != nil {
		return fmt.Errorf("nothing was started: %w", err)
	}
	if brain == "" {
		there, err := b.volumeThere(ctx)
		if err != nil {
			return err
		}
		return b.harvestIs(ctx, harvest, b.firstStart(ctx, len(made) == 0 && !there))
	}
	moved := movePorts(file, b.place())
	if moved != file {
		fmt.Fprintf(b.Out, "the brain block has other ports now: the brain goes to %d, its Postgres to %d\n", b.place().Port, b.place().PostgresPort)
	}
	if moved = setHarvest(moved, b.place()); moved != file {
		if err := writeCompose(b.composeFile(name), moved); err != nil {
			return err
		}
	}
	return b.harvestIs(ctx, harvest, b.start(ctx, name))
}

// The lines of a kept compose file that have this machine's ports.
var (
	brainPort  = regexp.MustCompile(`("127\.0\.0\.1:)(\d+)(:7730")`)
	pgPort     = regexp.MustCompile(`("127\.0\.0\.1:)(\d+)(:5432")`)
	publicPort = regexp.MustCompile(`(ULTRON_PUBLIC_PORT: ")(\d+)(")`)
)

// portsOf are the ports a kept compose file has, 0 where it names none.
func portsOf(file string) (p config.Place) {
	port := func(re *regexp.Regexp) (n int) {
		if m := re.FindStringSubmatch(file); m != nil {
			n, _ = strconv.Atoi(m[2])
		}
		return n
	}
	p.Port, p.PostgresPort = port(brainPort), port(pgPort)
	return p
}

// movePorts gives a kept compose file the ports of p: a version starts from
// its own file, and no repository is needed to start one again.
func movePorts(file string, p config.Place) string {
	for re, port := range map[*regexp.Regexp]int{brainPort: p.Port, publicPort: p.Port, pgPort: p.PostgresPort} {
		file = re.ReplaceAllString(file, "${1}"+strconv.Itoa(port)+"${3}")
	}
	return file
}

// PortsMoved reports whether the brain was started on other ports than its
// config has now.
func (b Brain) PortsMoved(ctx context.Context) bool {
	img, err := b.running(ctx)
	if err != nil {
		return false
	}
	file, err := os.ReadFile(b.composeFile(img.name))
	return err == nil && movePorts(string(file), b.place()) != string(file)
}

// firstStart makes the brain's container. empty is a home with no data yet.
func (b Brain) firstStart(ctx context.Context, empty bool) error {
	sha, err := mainSHA(ctx, b.From)
	if err != nil {
		return fmt.Errorf("%w\nrun it in the folder you cloned ultron into, or name that folder with --from", err)
	}
	src, err := git(ctx, b.From, "show", sha+":deploy/compose.yaml")
	if err != nil {
		return err
	}
	vectors, err := b.firstVectors(ctx, empty)
	if err != nil {
		return fmt.Errorf("nothing was started: %w", err)
	}
	compose, err := render(src+"\n", b.place(), b.home(), vectors)
	if err != nil {
		return err
	}
	if have, err := b.image(ctx, b.repo()+":"+sha); err != nil || have.name != sha {
		fmt.Fprintln(b.Out, "building the brain with its board: some minutes the first time, and a word every two. Docker downloads what it needs, Node included.")
		if err := os.RemoveAll(b.src()); err != nil {
			return err
		}
		defer os.RemoveAll(b.src())
		if err := (Installer{Layout: b.Layout, From: b.From}).export(ctx, sha); err != nil {
			return err
		}
		if err := b.build(ctx, sha); err != nil {
			return fmt.Errorf("the brain was not built: %w\nmend what it says, then `%s brain up` tries again from where Docker got to", err, b.ultron())
		}
	}
	// Docker would make a missing folder itself, with its own owner.
	for _, d := range []string{"memory", "index"} {
		if err := os.MkdirAll(filepath.Join(b.home(), d), 0o700); err != nil {
			return err
		}
	}
	if err := b.keepCompose(sha, compose); err != nil {
		return err
	}
	if err := b.do(ctx, time.Minute, "tag", b.repo()+":"+sha, b.live()); err != nil {
		return err
	}
	return b.start(ctx, sha)
}

// firstVectors is the person's answer about search by meaning. It is kept in
// config.json, a no included, so that a search by words reads as a choice.
// Over a database that is already there, silence does not turn it off.
func (b Brain) firstVectors(ctx context.Context, empty bool) (bool, error) {
	on, chosen := b.place().Vectors(b.home())
	if chosen {
		return on, nil
	}
	here, model := on, config.EmbedModelPath(b.home())
	if !here && !empty {
		return false, fmt.Errorf("this home has data and no model for the search by meaning: put %s back, or say what you want in the brain block of config.json: \"vector_search\": true, or false for a search by words", model)
	}
	if b.AskVectors != nil {
		var err error
		if on, err = b.AskVectors(ctx, here); err != nil {
			return false, err
		}
	}
	if err := ctx.Err(); err != nil { // no answer came, or it came with the Ctrl-C
		return false, err
	}
	if on && !here {
		return false, fmt.Errorf("search by meaning needs its model: put the model at %s and start again, or answer no", model)
	}
	if err := config.SetVectorSearch(b.home(), on); err != nil {
		return false, fmt.Errorf("the answer about search by meaning is not kept: %w", err)
	}
	what := "by words"
	if on {
		what = "by words and by meaning"
	}
	fmt.Fprintf(b.Out, "search answers %s: brain.vector_search is %v in %s\n", what, on, config.ConfigPath(b.home()))
	return on, nil
}

// start runs the kept compose file of a version: Postgres, migrate, the
// brain, then the embedder where that file has it on.
func (b Brain) start(ctx context.Context, name string) error {
	file, err := os.ReadFile(b.composeFile(name))
	if err != nil {
		return err
	}
	err = b.do(ctx, 20*time.Minute, b.compose(name, "up", "-d", "--no-build", "--wait", "brain")...)
	if err == nil {
		var v string
		if v, err = b.Healthz(ctx); err == nil && commitID.MatchString(name) && v != name {
			err = fmt.Errorf("/healthz names %s, not %s", v, name)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			err = errors.Join(err, b.stopMigrate(ctx))
		}
		return fmt.Errorf("the brain did not start: %w\n%s", err, b.wayOn(ctx))
	}
	if hasEmbedder(string(file)) {
		if err := b.do(ctx, 5*time.Minute, b.compose(name, "up", "-d", "--no-build", "embedder")...); err != nil {
			fmt.Fprintf(b.Out, "the embedder did not start, search answers by words: %v\n", err)
		}
	}
	return nil
}

// tablesWithRows counts the tables that have a row, but for the two that a
// migration writes into: a first start can fail after any of them.
const tablesWithRows = `SELECT count(*)::text FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p') AND c.relname NOT IN ('schema_migrations', 'memory_journal_head')
AND query_to_xml(format('SELECT 1 FROM %I.%I LIMIT 1', n.nspname, c.relname), false, true, '')::text <> ''`

// wayOn is where to read more and what leads on after a start that failed.
// An install wants a brain that ran once, so a database with no row in it is
// made again, and where no container was made there is none to begin with.
func (b Brain) wayOn(ctx context.Context) string {
	logs := fmt.Sprintf("its words are in `docker logs %s` and `docker logs %s`; `%s brain up` tries again", b.container("migrate"), b.container("brain"), b.ultron())
	if ctx.Err() != nil {
		return logs
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if made, err := b.made(ctx); err == nil && made[b.container("pg")] == "" {
		return fmt.Sprintf("no container was made, so there are no logs: mend what it says, then `%s brain up` tries again.\nWhere it says that a network overlaps: set brain.subnet in %s to one that is free, such as 10.221.0.16/28", b.ultron(), config.ConfigPath(b.home()))
	}
	if n, err := b.Docker(ctx, "exec", b.container("pg"), "psql", "-U", "ultron", "-d", "ultron", "-Atc", tablesWithRows); err == nil && n == "0" {
		return fmt.Sprintf("%s.\nNothing is in the database yet. To begin again with a newer main: `git pull`, then `%s brain down --data %s`, then `%s brain up`, all in the folder you cloned ultron into", logs, b.ultron(), b.place().Volume, b.ultron())
	}
	return logs + ", and `" + b.ultron() + " install --brain --from <the ultron repository> --yes` puts a newer main in.\nWhere they say \"password authentication failed\": pg_password is not the one the volume " + b.place().Volume + " was made with, put that one back from your backup"
}

// hasEmbedder reports whether a kept compose file runs the embedder.
func hasEmbedder(file string) bool {
	return !strings.Contains(file, "\n"+embedderProfile) && strings.Contains(file, "\n  embedder:\n")
}

// Down stops this home's containers. With data it also removes them and the
// volume, once typed is the volume's name.
func (b Brain) Down(ctx context.Context, data bool, typed string) error {
	b.Yes = true
	volume := b.place().Volume
	if data && typed != volume {
		return fmt.Errorf("nothing was touched: --data deletes the volume %s for good, with every run, item and memory in it. To do that, type its name after --data", volume)
	}
	release, err := b.lock("install.lock", 0)
	if err != nil {
		return err
	}
	defer release()
	if err := DockerReady(ctx, b.Docker); err != nil {
		return err
	}
	if err := b.mine(ctx, false); err != nil {
		return err
	}
	made, err := b.made(ctx)
	if err != nil {
		return err
	}
	astray := b.dataHere(ctx, made[b.container("pg")] != "")
	if data && astray != nil {
		return fmt.Errorf("nothing was touched: %w", astray)
	}
	var all, up []string
	for _, s := range []string{"brain", "embedder", "migrate", "pg"} { // Postgres last
		c := b.container(s)
		if made[c] == "" {
			continue
		}
		all = append(all, c)
		if made[c] == "running" || made[c] == "restarting" {
			up = append(up, c)
		}
	}
	for _, c := range up {
		if err := b.do(ctx, 2*time.Minute, "stop", c); err != nil {
			return err
		}
	}
	if !data {
		if len(up) == 0 {
			fmt.Fprintln(b.Out, "nothing was running")
		}
		if astray != nil {
			fmt.Fprintf(b.Out, "stopped; the data stays, and the next start is refused: %v\n", astray)
			return nil
		}
		fmt.Fprintf(b.Out, "stopped; the data stays in the volume %s, `%s brain up` starts it again\n", volume, b.ultron())
		return nil
	}
	if len(all) > 0 {
		if err := b.do(ctx, time.Minute, append([]string{"rm"}, all...)...); err != nil {
			return err
		}
	}
	nets, err := b.networks(ctx)
	if err != nil {
		return err
	}
	for _, n := range nets {
		if err := b.do(ctx, time.Minute, "network", "rm", n); err != nil {
			return err
		}
	}
	there, err := b.volumeThere(ctx)
	if err != nil {
		return err
	}
	if there {
		if err := b.do(ctx, time.Minute, "volume", "rm", volume); err != nil {
			return err
		}
	}
	fmt.Fprintf(b.Out, "the volume %s is gone; the config, the tokens and the memory journal stay in %s\n", volume, b.home())
	return nil
}

// made is the state of each container of this home's project, by name.
func (b Brain) made(ctx context.Context) (map[string]string, error) {
	list, err := b.Docker(ctx, "ps", "--all", "--filter", b.projectLabel(), "--format", "{{.Names}}|{{.State}}")
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, line := range strings.Fields(list) {
		name, state, _ := strings.Cut(line, "|")
		m[name] = state
	}
	return m, nil
}

func (b Brain) volumeThere(ctx context.Context) (bool, error) {
	list, err := b.Docker(ctx, "volume", "ls", "--format", "{{.Name}}")
	if err != nil {
		return false, err
	}
	for _, v := range strings.Fields(list) {
		if v == b.place().Volume {
			return true, nil
		}
	}
	return false, nil
}

// OldVolume is the reason to write no superuser password: this home's volume
// is there and opens only with the one it was made with. nil with the
// password in its place, and on a machine that has no Docker.
func (b Brain) OldVolume(ctx context.Context) error {
	p := config.PGPasswordPath(b.home())
	if config.Exists(p) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	list, err := b.Docker(ctx, "volume", "ls", "--format", `{{.Name}}|{{.Label "`+homeLabel+`"}}`)
	if errors.Is(err, exec.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s is missing: Docker does not say whether there is a database that was made with it, start Docker and try again. It said: %s", p, lastLine(err))
	}
	for line := range strings.Lines(list) {
		name, owner, _ := strings.Cut(strings.TrimRight(line, "\r\n"), "|")
		if name == b.place().Volume && b.foreign("volume "+name, owner) == nil {
			return fmt.Errorf("%s is missing: %s", p, b.oldPassword())
		}
	}
	return nil
}

func (b Brain) oldPassword() string {
	v := b.place().Volume
	return fmt.Sprintf("the volume %s opens only with the password it was made with, put the file back from your backup. Without one the data is lost: `%s brain down --data %s` deletes it, then `%s init` makes a new password", v, b.ultron(), v, b.ultron())
}

// secrets refuses a start without the files compose mounts.
func (b Brain) secrets(ctx context.Context) error {
	h := b.home()
	for _, p := range []string{config.PGPasswordPath(h), config.AppPasswordPath(h), config.ROPasswordPath(h), config.TokenHashesPath(h)} {
		if config.Exists(p) {
			continue
		}
		if err := b.OldVolume(ctx); err != nil {
			return err
		}
		return fmt.Errorf("%s is missing: `%s init` writes it", p, b.ultron())
	}
	return nil
}
