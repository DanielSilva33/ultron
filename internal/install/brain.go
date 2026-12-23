package install

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const (
	// The Dockerfile sets both labels; a build by hand leaves them unknown.
	revisionLabel = "org.opencontainers.image.revision"
	dirtyLabel    = "dev.ultron.dirty"
	additiveLine  = "-- additive: yes"
	goBackWait    = 10 * time.Minute
	backupFresh   = time.Hour // how old the dump behind an allowed migration may be
)

var commitID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Brain puts main of From in the brain container. Without Yes it runs only
// the reads, prints the rest, and builds nothing.
type Brain struct {
	Layout
	From   string
	Yes    bool
	Allow  []string // migrations to apply though not marked additive
	Docker func(ctx context.Context, args ...string) (string, error)
	// LastBackup is when the newest dump of the brain's database was taken.
	LastBackup func() (time.Time, error)
	// Healthz returns the version the brain's /healthz names, an error
	// unless it answers 200.
	Healthz func(ctx context.Context) (string, error)
	Out     io.Writer
	Place   config.Place // the zero one is config.DefaultPlace
	Home    string       // the Ultron home, "" for the default one
	Command string       // how messages name ultron, "" for just that
	// PortTaken is asked before a start; nil looks at no port.
	PortTaken func(port int) bool
	// AskVectors asks the person about search by meaning on the first start;
	// model says whether its file is here. nil takes that for the answer.
	AskVectors func(ctx context.Context, model bool) (bool, error)
}

func (b Brain) place() config.Place {
	if b.Place.Project == "" {
		return config.DefaultPlace
	}
	return b.Place
}

func (b Brain) ultron() string { return cmp.Or(b.Command, "ultron") }

func (b Brain) home() string {
	if b.Home != "" {
		return b.Home
	}
	d, _ := os.UserHomeDir()
	return filepath.Join(d, ".config", "ultron")
}

// repo is the image's name, live the tag compose.yaml runs, previous the one
// a red start goes back to.
func (b Brain) repo() string     { return b.place().Containers + "-brain" }
func (b Brain) live() string     { return b.repo() + ":dev" }
func (b Brain) previous() string { return b.repo() + ":previous" }
func (b Brain) container(service string) string {
	return b.place().Containers + "-" + service
}

type image struct{ id, name string }

// Run returns the installed sha. An error after the new container started
// says whether the old image answers again.
func (b Brain) Run(ctx context.Context) (string, error) {
	release, err := b.lock("install.lock", 0)
	if err != nil {
		return "", err
	}
	defer release()
	if err := b.owned(ctx); err != nil {
		return "", err
	}
	sha, err := mainSHA(ctx, b.From)
	if err != nil {
		return "", err
	}
	running, err := b.running(ctx)
	if err != nil {
		return "", err
	}
	version, sick := b.Healthz(ctx)
	fmt.Fprintf(b.Out, "running %s (%s)\n", running.name, or(errText(sick), "healthy"))
	harvest, err := b.harvestWish()
	if err != nil {
		return "", fmt.Errorf("nothing was touched: %w", err)
	}
	harvestMoved, err := b.harvestMoves(ctx, harvest)
	if err != nil {
		return "", err
	}
	vectors, err := b.vectors(ctx)
	if err != nil {
		return "", err
	}
	src, err := git(ctx, b.From, "show", sha+":deploy/compose.yaml")
	if err != nil {
		return "", err
	}
	compose, err := render(src+"\n", b.place(), b.home(), vectors)
	if err != nil {
		return "", err
	}
	was, err := os.ReadFile(b.composeFile(sha))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	// The same commit is installed again when it was started from another
	// compose file: a changed brain block, or an older ultron's install.
	moved := b.unsettled(sha) || err == nil && string(was) != compose
	if moved {
		fmt.Fprintln(b.Out, "its compose file is not the one the brain block asks for now")
	}
	moved = moved || harvestMoved
	if sick == nil && version == sha && running.name == sha && !moved {
		fmt.Fprintf(b.Out, "%s already runs\n", sha)
		b.dropNote()
		if err := b.harvestIs(ctx, harvest, nil); err != nil {
			return "", err
		}
		if vectors {
			state, err := b.embedderState(ctx)
			if err != nil {
				fmt.Fprintln(b.Out, err)
				return sha, nil
			}
			b.wakeEmbedder(ctx, sha, state)
		}
		return sha, nil
	}
	back := running
	if sick != nil {
		// An install cut before its health check leaves the bad image running
		// and the last good one under :previous.
		if back, err = b.previousOr(ctx, running); err != nil {
			return "", err
		}
	}
	if err := os.RemoveAll(b.src()); err != nil {
		return "", err
	}
	defer os.RemoveAll(b.src())
	if err := (Installer{Layout: b.Layout, From: b.From}).export(ctx, sha); err != nil {
		return "", err
	}
	if err := b.migrations(ctx); err != nil {
		return "", fmt.Errorf("%s is not installed: %w", sha, err)
	}
	err = b.replace(ctx, sha, compose, vectors, running, back)
	if b.Yes {
		err = b.harvestIs(ctx, harvest, err)
	}
	if err != nil || !b.Yes {
		return sha, err
	}
	if err := b.prune(ctx); err != nil {
		fmt.Fprintf(b.Out, "old images not removed: %v\n", err)
	}
	return sha, nil
}

// stillSays is how often a command says that it goes on: a first build and
// the pull of Postgres take minutes.
var stillSays = 2 * time.Minute

// goesOn says so until quiet: what docker prints is kept for its error.
func (b Brain) goesOn(verb string) (quiet func()) {
	end, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		start, tick := time.Now(), time.NewTicker(stillSays)
		defer tick.Stop()
		for {
			select {
			case <-tick.C:
				fmt.Fprintf(b.Out, "docker %s goes on, %s\n", verb, time.Since(start).Round(time.Second))
			case <-end:
				return
			}
		}
	}()
	return func() { close(end); <-ended }
}

// build makes the image of the exported commit, with the board in it, and
// checks that it names that commit.
func (b Brain) build(ctx context.Context, sha string) error {
	built := time.Now().UTC().Format(time.RFC3339)
	img := b.repo() + ":" + sha
	if err := b.do(ctx, 30*time.Minute, "build", "--file", filepath.Join(b.src(), "deploy", "Dockerfile"),
		"--build-arg", "VERSION="+sha, "--build-arg", "DIRTY=false", "--build-arg", "BUILT="+built, "--build-arg", "TAGS=ui",
		"--tag", img, b.src()); err != nil || !b.Yes {
		return err
	}
	v, err := b.Docker(ctx, "run", "--rm", "--network", "none", img, "version")
	if err != nil {
		return fmt.Errorf("%s is not installed: %w", sha, err)
	}
	if want := sha + " dirty=false built=" + built; v != want {
		return fmt.Errorf("%s is not installed: `version` says %q, want %q", sha, v, want)
	}
	return nil
}

func (b Brain) replace(ctx context.Context, sha, compose string, vectors bool, running, back image) error {
	ends := before
	img := b.repo() + ":" + sha
	if err := b.build(ctx, sha); err != nil {
		return err
	}
	if b.Yes {
		if b.unsettled(sha) {
			ends = unknown // of the two files, the cut install left either running
		}
		defer func() { b.settle(sha, ends) }()
		if err := b.keepCompose(sha, compose); err != nil {
			return err
		}
	}
	if running.name != sha { // else the new build has just taken that tag
		if err := b.do(ctx, time.Minute, "tag", running.id, b.repo()+":"+running.name); err != nil {
			return err
		}
	}
	if err := b.do(ctx, time.Minute, "tag", back.id, b.previous()); err != nil {
		return err
	}
	// The brain runs without the embedder, and an unnamed --wait fails when
	// the embedder exits.
	up := []string{"up", "-d", "--no-build", "--wait", "brain"}
	embedder := b.compose(sha, "up", "-d", "--no-build", "embedder")
	if !b.Yes {
		for _, args := range [][]string{{"tag", img, b.live()}, b.compose(sha, "run", "--rm", "--no-deps", "migrate"), b.compose(sha, up...)} {
			b.say(args)
		}
		if vectors {
			b.say(embedder)
		}
		fmt.Fprintf(b.Out, "then /healthz must name %s; anything red goes back to %s\nnothing ran: add --yes\n", sha, back.name)
		return nil
	}

	from := back.name
	if from == sha {
		from = sha + replaced
	}
	if _, err := os.Stat(b.composeFile(from)); err != nil {
		from = sha // installed by hand: its compose file is not kept
	}
	if err := b.harvestBack(from); err != nil {
		return err
	}
	started := false
	err := func() error {
		if err := b.do(ctx, time.Minute, "tag", img, b.live()); err != nil {
			return err
		}
		if err := b.do(ctx, 10*time.Minute, b.compose(sha, "run", "--rm", "--no-deps", "migrate")...); err != nil {
			return errors.Join(err, b.stopMigrate(ctx))
		}
		if err := b.leaveNote(note{SHA: sha, Back: back.name, At: time.Now(),
			Repair: [][]string{{"tag", b.previous(), b.live()}, b.compose(from, up...)}}); err != nil {
			return err
		}
		started, ends = true, unknown
		if err := b.do(ctx, 5*time.Minute, b.compose(sha, up...)...); err != nil {
			return err
		}
		v, err := b.Healthz(ctx)
		if err == nil && v != sha {
			err = fmt.Errorf("/healthz names %s, not %s", v, sha)
		}
		return err
	}()
	if err == nil {
		ends = after
		b.dropNote()
		if !vectors {
			return b.stopEmbedder(ctx)
		}
		if err := b.do(ctx, 5*time.Minute, embedder...); err != nil {
			fmt.Fprintf(b.Out, "the embedder did not start, search answers without vectors: %v\n", err)
		}
		return nil
	}

	// A Ctrl-C must not leave the bad container up.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), goBackWait)
	defer cancel()
	bad := b.do(ctx, time.Minute, "tag", back.id, b.live())
	if !started {
		return errors.Join(fmt.Errorf("%s is not installed, the running container was not touched: %w", sha, err), bad)
	}
	if bad == nil {
		// compose can fail with the brain up: /healthz says which one answers.
		uerr := b.do(ctx, 5*time.Minute, b.compose(from, up...)...)
		v, herr := b.Healthz(ctx)
		switch {
		case herr != nil:
			bad = errors.Join(uerr, herr)
		case uerr != nil && v == sha:
			return fmt.Errorf("%s failed: %w\nand it still runs, going back to %s failed too: %w", sha, err, back.name, uerr)
		}
	}
	if bad != nil {
		return fmt.Errorf("%s failed: %w\nand %s DOES NOT answer either, the brain is down: %w", sha, err, back.name, bad)
	}
	ends = before
	b.dropNote()
	return fmt.Errorf("%s failed, %s runs again (its migrations stay applied): %w", sha, back.name, err)
}

// stopMigrate waits for a migrate container that outlives its client: a
// cancelled `compose run` returns before it. After this no migration is
// applied behind the back of "is not installed".
func (b Brain) stopMigrate(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	ids, err := b.Docker(ctx, "ps", "--quiet", "--filter", "label=com.docker.compose.project="+b.place().Project,
		"--filter", "label=com.docker.compose.service=migrate")
	if err == nil && ids != "" {
		_, err = b.Docker(ctx, append([]string{"stop"}, strings.Fields(ids)...)...)
	}
	if err != nil {
		return fmt.Errorf("migrate may still be running: %w", err)
	}
	return nil
}

// migrations refuses a pending migration that neither says it is additive
// nor is allowed by name: the old image must run on the new schema.
func (b Brain) migrations(ctx context.Context) error {
	out, err := b.Docker(ctx, "exec", b.container("pg"), "psql", "-U", "ultron", "-d", "ultron", "-Atc", "SELECT version FROM schema_migrations")
	if err != nil {
		return fmt.Errorf("read the applied migrations: %w", err)
	}
	applied := map[int]bool{}
	for _, f := range strings.Fields(out) {
		v, err := strconv.Atoi(f)
		if err != nil {
			return fmt.Errorf("applied migration %q: %w", f, err)
		}
		applied[v] = true
	}
	files, err := filepath.Glob(filepath.Join(b.src(), "migrations", "*.sql"))
	if err != nil {
		return err
	}
	if len(files) == 0 || len(applied) == 0 {
		return fmt.Errorf("%d migration files and %d applied migrations: not a brain this can update", len(files), len(applied))
	}
	var unmarked, mislabelled, allowed []string
	for _, f := range files {
		name := filepath.Base(f)
		num, _, _ := strings.Cut(name, "_")
		v, err := strconv.Atoi(num)
		if err != nil {
			return fmt.Errorf("migration %q: %w", name, err)
		}
		if applied[v] {
			continue
		}
		sql, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		marked, breaks := additive(string(sql)), destructive(string(sql))
		switch {
		case marked && breaks == "":
			fmt.Fprintf(b.Out, "pending %s, additive\n", name)
			if revokes.MatchString(uncommented(string(sql))) {
				fmt.Fprintf(b.Out, "  it has a REVOKE: check that the old image does not use that grant\n")
			}
		case slices.Contains(b.Allow, name):
			allowed = append(allowed, name)
			fmt.Fprintf(b.Out, "pending %s, NOT additive, allowed: the old image may not run after it\n", name)
		case marked:
			mislabelled = append(mislabelled, name+" ("+breaks+")")
		default:
			unmarked = append(unmarked, name)
		}
	}
	const anyway = "(--allow-migration NAME applies one anyway)"
	if len(mislabelled) > 0 {
		return fmt.Errorf("pending migrations marked `%s` that are not: %s %s", additiveLine, strings.Join(mislabelled, ", "), anyway)
	}
	if len(unmarked) > 0 {
		return fmt.Errorf("pending migrations not marked `%s`: %s %s", additiveLine, strings.Join(unmarked, ", "), anyway)
	}
	if len(allowed) == 0 {
		return nil
	}
	at, err := b.LastBackup()
	if err != nil {
		return fmt.Errorf("%s may lose data, and no backup is found (`%s backup run`): %w", strings.Join(allowed, ", "), b.ultron(), err)
	}
	if age := time.Since(at); age > backupFresh {
		return fmt.Errorf("%s may lose data, and the last backup is %s old: `%s backup run` first", strings.Join(allowed, ", "), age.Round(time.Minute), b.ultron())
	}
	return nil
}

// breaking is what an old image does not survive. Any DROP counts: the
// COLUMN in ALTER TABLE ... DROP COLUMN is optional.
var breaking = regexp.MustCompile(`(?i)\b(DROP\s+\w+|RENAME|TRUNCATE|DELETE\s+FROM|SET\s+NOT\s+NULL|ALTER\s+(COLUMN\s+)?\S+\s+(SET\s+DATA\s+)?TYPE)\b`)

var (
	alterTable = regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+(IF\s+EXISTS\s+)?(ONLY\s+)?\S+\s`)
	addCheck   = regexp.MustCompile(`(?i)^ADD\s+(CONSTRAINT\s+\S+\s+)?CHECK\b`)
	addOther   = regexp.MustCompile(`(?i)^ADD\s+(CONSTRAINT|UNIQUE|PRIMARY|FOREIGN|EXCLUDE)\b`)
	addColumn  = regexp.MustCompile(`(?i)^ADD\s+(COLUMN\s+)?(IF\s+NOT\s+EXISTS\s+)?(\S+)`)
	notValid   = regexp.MustCompile(`(?i)\bNOT\s+VALID\b`)
	notNull    = regexp.MustCompile(`(?i)\bNOT\s+NULL\b`)
	hasDefault = regexp.MustCompile(`(?i)\b(DEFAULT|GENERATED|(SMALL|BIG)?SERIAL)\b`)
	revokes    = regexp.MustCompile(`(?i)\bREVOKE\s`)
)

// destructive returns the first breaking statement, "" for none. A column's
// own CHECK is not one: an old image does not write the column.
func destructive(sql string) string {
	code := uncommented(sql)
	if s := breaking.FindString(code); s != "" {
		return strings.Join(strings.Fields(s), " ")
	}
	for _, at := range alterTable.FindAllStringIndex(code, -1) {
		for _, a := range actions(code[at[1]:]) {
			switch {
			case addCheck.MatchString(a):
				if !notValid.MatchString(a) {
					return "ADD CHECK without NOT VALID"
				}
			case addOther.MatchString(a):
			case addColumn.MatchString(a) && notNull.MatchString(a) && !hasDefault.MatchString(a):
				return "ADD COLUMN " + addColumn.FindStringSubmatch(a)[3] + " NOT NULL without a default"
			}
		}
	}
	return ""
}

// uncommented drops the lines that are only a comment.
func uncommented(sql string) string {
	var code strings.Builder
	for line := range strings.Lines(sql) {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			code.WriteString(line)
		}
	}
	return code.String()
}

// actions splits what follows ALTER TABLE name, up to its semicolon, at the
// commas. Strings, comments and what is between parentheses are left out.
func actions(s string) []string {
	var all []string
	var cur strings.Builder
	depth := 0
	skip := func(i int, end string) int {
		n := strings.Index(s[i:], end)
		if n < 0 {
			return len(s)
		}
		return i + n + len(end) - 1
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\'':
			i = skip(i+1, "'")
		case strings.HasPrefix(s[i:], "--"):
			i = skip(i, "\n")
			cur.WriteByte(' ')
		case strings.HasPrefix(s[i:], "/*"):
			i = skip(i+2, "*/")
			cur.WriteByte(' ')
		case c == '(':
			depth++
			cur.WriteByte(' ')
		case c == ')':
			depth--
		case depth > 0:
		case c == ',' || c == ';':
			all = append(all, strings.TrimSpace(cur.String()))
			cur.Reset()
			if c == ';' {
				return all
			}
		default:
			cur.WriteByte(c)
		}
	}
	return append(all, strings.TrimSpace(cur.String()))
}

// additive reports whether the file's leading comment block has the line.
func additive(sql string) bool {
	for line := range strings.Lines(sql) {
		line = strings.TrimRight(line, "\r\n")
		if line == additiveLine {
			return true
		}
		if !strings.HasPrefix(line, "--") {
			return false
		}
	}
	return false
}

// running is the image of the brain container, up or not.
func (b Brain) running(ctx context.Context) (image, error) {
	id, err := b.Docker(ctx, "container", "inspect", "--format", "{{.Image}}", b.container("brain"))
	if err != nil {
		return image{}, fmt.Errorf("no container %s to replace, the first start is `%s brain up`: %w", b.container("brain"), b.ultron(), err)
	}
	return b.image(ctx, id)
}

func (b Brain) previousOr(ctx context.Context, def image) (image, error) {
	id, err := b.Docker(ctx, "image", "ls", "--no-trunc", "--quiet", b.previous())
	if err != nil || id == "" {
		return def, err
	}
	return b.image(ctx, id)
}

// image names an image by its commit, or legacy-<id> for a build by hand.
func (b Brain) image(ctx context.Context, id string) (image, error) {
	out, err := b.Docker(ctx, "image", "inspect", "--format", "{{json .Config.Labels}}", id)
	if err != nil {
		return image{}, err
	}
	var labels map[string]string
	if err := json.Unmarshal([]byte(out), &labels); err != nil {
		return image{}, fmt.Errorf("labels of %s: %w", id, err)
	}
	if rev := labels[revisionLabel]; commitID.MatchString(rev) && labels[dirtyLabel] == "false" {
		return image{id, rev}, nil
	}
	hash := strings.TrimPrefix(id, "sha256:")
	if len(hash) < 12 {
		return image{}, fmt.Errorf("image id %q", id)
	}
	return image{id, "legacy-" + hash[:12]}, nil
}

func (b Brain) composeFile(name string) string {
	return filepath.Join(b.Root, "brain", name, "compose.yaml")
}

// replaced ends the name of the folder with the compose file a version was
// started from before this install.
const replaced = "-replaced"

// The file the brain runs from when an install ends.
const (
	before = iota
	after
	unknown
)

// unsettled reports whether an install of sha ended with nobody knowing which
// of its two files the brain runs from: the next one must not take it for done.
func (b Brain) unsettled(sha string) bool { return config.Exists(b.composeFile(sha + replaced)) }

// settle leaves under sha the file the brain runs from. While that is unknown
// both stay, the older one for the way back.
func (b Brain) settle(sha string, ends int) {
	old := b.composeFile(sha + replaced)
	if ends == unknown || !b.unsettled(sha) {
		return
	}
	var err error
	if ends == before {
		err = os.Rename(old, b.composeFile(sha))
	}
	if err == nil {
		err = os.RemoveAll(filepath.Dir(old))
	}
	if err != nil {
		fmt.Fprintf(b.Out, "the next install of %s runs its steps again: %v\n", sha, err)
	}
}

// keepCompose keeps the version's compose file beside the edge versions: a
// later go-back starts the old image as it was started.
func (b Brain) keepCompose(sha, text string) error {
	dst := b.composeFile(sha)
	if was, err := os.ReadFile(dst); err == nil && string(was) != text && !b.unsettled(sha) {
		if err := writeCompose(b.composeFile(sha+replaced), string(was)); err != nil {
			return err
		}
	}
	return writeCompose(dst, text)
}

func writeCompose(dst, text string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".new"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := writeSynced(tmp, strings.NewReader(text), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// vectors reports whether this home runs the embedder. An install from
// before the key keeps the one it has. Only the config turns it off: where it
// ran and is gone, the person is asked.
func (b Brain) vectors(ctx context.Context) (bool, error) {
	on, chosen := b.place().Vectors(b.home())
	switch {
	case chosen && on:
		fmt.Fprintln(b.Out, "vector search: on (brain.vector_search)")
	case chosen:
		fmt.Fprintln(b.Out, "vector search: off (brain.vector_search), search answers by words")
	case on:
		fmt.Fprintln(b.Out, "vector search: stays on, this home has the model (brain.vector_search is not set)")
	default:
		had, err := b.hadVectors(ctx)
		if err != nil {
			return false, fmt.Errorf("nothing was touched: %w\nput %s back, or say what you want in the brain block of config.json: \"vector_search\": true, or false for a search by words",
				err, config.EmbedModelPath(b.home()))
		}
		if on = had; on {
			fmt.Fprintf(b.Out, "vector search: stays on, the embedder runs (brain.vector_search is not set), but %s is missing: it will not start again without it\n", config.EmbedModelPath(b.home()))
			break
		}
		fmt.Fprintln(b.Out, "vector search: not set up (no model, and brain.vector_search is not set), search answers by words")
	}
	return on, nil
}

// hadVectors looks at what runs in a home with no model and no key: true with
// a running embedder, false where there never was one, an error for the rest.
func (b Brain) hadVectors(ctx context.Context) (bool, error) {
	state, err := b.embedderState(ctx)
	if err != nil || state == "running" {
		return err == nil, err
	}
	if state != "" {
		return false, fmt.Errorf("vector search: %s is there and does not run (%s), and this home has no model", b.container("embedder"), state)
	}
	out, err := b.Docker(ctx, "container", "inspect", "--format", "{{json .Config.Env}}", b.container("brain"))
	if err != nil {
		return false, err
	}
	var env []string
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		return false, fmt.Errorf("environment of %s: %w", b.container("brain"), err)
	}
	if slices.ContainsFunc(env, func(v string) bool { return len(v) > len(embedURL) && strings.HasPrefix(v, embedURL) }) {
		return false, errors.New("vector search: the running brain asks an embedder, and this home has no model and no embedder")
	}
	return false, nil
}

// Embedder is what docker says of this home's embedder: "running", another
// state, or "" with no container.
func (b Brain) Embedder(ctx context.Context) (string, error) { return b.embedderState(ctx) }

const embedURL = "ULTRON_EMBED_URL="

// embedderState is docker's word for it, "" with no such container.
func (b Brain) embedderState(ctx context.Context) (string, error) {
	list, err := b.Docker(ctx, "ps", "--all", "--format", "{{.Names}}|{{.State}}")
	if err != nil {
		return "", fmt.Errorf("read whether the embedder runs: %w", err)
	}
	for line := range strings.Lines(list) {
		if name, state, _ := strings.Cut(strings.TrimSpace(line), "|"); name == b.container("embedder") {
			return or(state, "unknown"), nil
		}
	}
	return "", nil
}

// wakeEmbedder starts the embedder of a brain that already runs. Without it
// the brain is green and answers by words, so its error is only said.
func (b Brain) wakeEmbedder(ctx context.Context, name, state string) {
	if state == "running" {
		return
	}
	fmt.Fprintf(b.Out, "the embedder does not run (%s)\n", or(state, "no container"))
	if err := b.do(ctx, 5*time.Minute, b.compose(name, "up", "-d", "--no-build", "embedder")...); err != nil {
		fmt.Fprintf(b.Out, "the embedder did not start, search answers without vectors: %v\n", err)
	}
}

// stopEmbedder ends the one of before the choice. The vectors stay stored.
func (b Brain) stopEmbedder(ctx context.Context) error {
	state, err := b.embedderState(ctx)
	if err != nil {
		fmt.Fprintf(b.Out, "the embedder may still run: %v\n", err)
	}
	if state != "running" {
		return nil
	}
	if err := b.do(ctx, time.Minute, "stop", b.container("embedder")); err != nil {
		fmt.Fprintf(b.Out, "the embedder still runs: %v\n", err)
	}
	return nil
}

func (b Brain) compose(name string, args ...string) []string {
	return append([]string{"compose", "-p", b.place().Project, "-f", b.composeFile(name)}, args...)
}

func (b Brain) say(args []string) { fmt.Fprintf(b.Out, "docker %s\n", strings.Join(args, " ")) }

// do prints a command that changes something, and runs it only with Yes.
func (b Brain) do(ctx context.Context, wait time.Duration, args ...string) error {
	b.say(args)
	if !b.Yes {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	defer b.goesOn(args[0])()
	_, err := b.Docker(ctx, args...)
	return err
}

// Docker runs the docker command. A cancel asks the whole group to end and
// waits: a killed client leaves its build or container behind, and compose,
// a child of docker, passes the signal on only when it gets it itself.
func Docker(ctx context.Context, args ...string) (string, error) {
	cmd := command(ctx, "docker", args...)
	cmd.Cancel = func() error { return signalGroup(cmd, syscall.SIGTERM) }
	cmd.WaitDelay = 30 * time.Second
	return output(cmd)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
