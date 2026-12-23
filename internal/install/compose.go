package install

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/DanielSilva33/ultron/internal/infra/config"
)

// homeLabel names the Ultron home that owns a container, a volume or a
// network. What the default home makes carries none: compose offers to make a
// volume again, empty, when its definition changed.
const homeLabel = "dev.ultron.home"

// homeExpr is the home as deploy/compose.yaml writes it.
const homeExpr = "${ULTRON_HOME:-${HOME}/.config/ultron}"

// vectorValue is a value the file holds back until the embedder is asked for.
var vectorValue = regexp.MustCompile(`\$\{ULTRON_VECTOR_SEARCH:\+([^}]*)\}`)

// embedderProfile keeps the embedder out of a plain `up`.
const embedderProfile = "    profiles: [embedder]\n"

// render is deploy/compose.yaml with the names and ports of p. Each one is
// replaced where the file has it, and a file that does not have it the
// expected number of times is refused: half a rename would reach the first
// Ultron. The default place and home change nothing but the embedder's part.
func render(src string, p config.Place, home string, vectors bool) (string, error) {
	out, d := src, config.DefaultPlace
	var err error
	swap := func(n int, old, new string) {
		if got := strings.Count(out, old); got != n && err == nil {
			err = fmt.Errorf("deploy/compose.yaml has %q %d times, want %d: this version cannot be given other names", old, got, n)
		}
		out = strings.ReplaceAll(out, old, new)
	}
	if vectors {
		out = strings.Replace(vectorValue.ReplaceAllString(out, "$1"), embedderProfile, "", 1)
	} else {
		out = vectorValue.ReplaceAllString(out, `""`)
	}
	if p.Harvest == "on" {
		if n := len(harvestLine.FindAllString(out, -1)); n != 1 {
			return "", fmt.Errorf("deploy/compose.yaml has %s %d times, want 1: this version cannot have brain.harvest on", harvestVar, n)
		}
		out = setHarvest(out, p)
	}
	if !config.IsDefaultHome(home) {
		if strings.ContainsAny(home, "\"'\\:#$`") || strings.ContainsFunc(home, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return "", fmt.Errorf("the Ultron home %q has a character a compose file reads as its own: use another folder", home)
		}
		swap(7, homeExpr, home)
		label := "labels: {" + homeLabel + ": " + strconv.Quote(home) + "}\n"
		for _, s := range []string{"pg", "migrate", "brain", "embedder"} {
			line := "    container_name: " + d.Containers + "-" + s + "\n"
			swap(1, line, line+"    "+label)
		}
		swap(1, "    name: "+d.Volume+"\n", "    name: "+d.Volume+"\n    "+label)
		swap(1, "  default: {}\n", "  default:\n    "+label)
		swap(1, "    internal: true\n", "    internal: true\n    "+label)
	}
	if p.Project != d.Project {
		swap(1, "\nname: "+d.Project+"\n", "\nname: "+p.Project+"\n")
	}
	if p.Containers != d.Containers {
		swap(4, "container_name: "+d.Containers+"-", "container_name: "+p.Containers+"-")
		swap(2, "image: "+d.Containers+"-brain:dev\n", "image: "+p.Containers+"-brain:dev\n")
	}
	if p.Volume != d.Volume {
		swap(1, "    name: "+d.Volume+"\n", "    name: "+p.Volume+"\n")
	}
	if p.Subnet != d.Subnet {
		swap(1, "ULTRON_EMBED_NET: "+d.Subnet+"\n", "ULTRON_EMBED_NET: "+p.Subnet+"\n")
		swap(1, "- subnet: "+d.Subnet+"\n", "- subnet: "+p.Subnet+"\n")
	}
	if p.Port != d.Port {
		swap(1, fmt.Sprintf(`"127.0.0.1:%d:`, d.Port), fmt.Sprintf(`"127.0.0.1:%d:`, p.Port))
		swap(1, fmt.Sprintf("ULTRON_PUBLIC_PORT: \"%d\"\n", d.Port), fmt.Sprintf("ULTRON_PUBLIC_PORT: \"%d\"\n", p.Port))
	}
	if p.PostgresPort != d.PostgresPort {
		swap(1, fmt.Sprintf(`"127.0.0.1:%d:`, d.PostgresPort), fmt.Sprintf(`"127.0.0.1:%d:`, p.PostgresPort))
	}
	return out, err
}

// owned refuses names and ports another Ultron home holds. What has no home
// label is the default home's.
func (b Brain) owned(ctx context.Context) error { return b.mine(ctx, true) }

// mine is owned, and looks at the ports and at where the data is only for a
// start: neither is a reason to keep what an uninstall takes away.
func (b Brain) mine(ctx context.Context, start bool) error {
	p := b.place()
	list, err := b.Docker(ctx, "ps", "--all", "--format",
		`{{.Names}}|{{.Label "com.docker.compose.project"}}|{{.Label "`+homeLabel+`"}}|{{.Ports}}`)
	if err != nil {
		return fmt.Errorf("read who owns the containers: %w", err)
	}
	names := map[string]bool{}
	for _, s := range []string{"-pg", "-migrate", "-brain", "-embedder"} {
		names[p.Containers+s] = true
	}
	unsigned, hasPg := false, false
	var errs []error
	for line := range strings.Lines(list) {
		f := strings.SplitN(strings.TrimRight(line, "\r\n"), "|", 4)
		if len(f) != 4 {
			return fmt.Errorf("docker ps printed %q", line)
		}
		if names[f[0]] || f[1] == p.Project {
			unsigned = unsigned || f[0] == b.container("brain") && f[2] == ""
			hasPg = hasPg || f[0] == b.container("pg")
			if err := b.foreign("container "+f[0], f[2]); err != nil {
				errs = append(errs, err)
			}
			continue
		}
		for _, port := range []int{p.Port, p.PostgresPort} {
			if start && strings.Contains(f[3], ":"+strconv.Itoa(port)+"->") {
				errs = append(errs, fmt.Errorf("port %d is held by container %s", port, f[0]))
			}
		}
	}
	list, err = b.Docker(ctx, "volume", "ls", "--format", `{{.Name}}|{{.Label "`+homeLabel+`"}}`)
	if err != nil {
		return fmt.Errorf("read who owns the volume: %w", err)
	}
	for line := range strings.Lines(list) {
		if name, label, _ := strings.Cut(strings.TrimRight(line, "\r\n"), "|"); name == p.Volume {
			if err := b.foreign("volume "+name, label); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if len(errs) == 0 && unsigned {
		theirs, err := b.sameMemory(ctx)
		if err != nil && !theirs { // other names do not mend this
			return fmt.Errorf("nothing was touched: %w", err)
		}
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("nothing was touched: %w\ngive the home %s its own names and ports in the brain block of its config.json", err, b.Home)
	}
	if !start {
		return nil
	}
	if err := b.dataHere(ctx, hasPg); err != nil {
		return fmt.Errorf("nothing was touched: %w", err)
	}
	return nil
}

// dataHere refuses a brain.volume that is not the one with this home's data.
func (b Brain) dataHere(ctx context.Context, hasPg bool) error {
	if hasPg {
		return b.sameVolume(ctx)
	}
	return b.dataElsewhere(ctx)
}

// dataElsewhere is sameVolume with no Postgres container to ask: it refuses to
// make a new volume beside one that has this home's database.
func (b Brain) dataElsewhere(ctx context.Context) error {
	p := b.place()
	list, err := b.Docker(ctx, "volume", "ls", "--format",
		`{{.Name}}|{{.Label "`+homeLabel+`"}}|{{.Label "com.docker.compose.project"}}|{{.Label "com.docker.compose.volume"}}`)
	if err != nil {
		return fmt.Errorf("read which volumes there are: %w", err)
	}
	other := ""
	for line := range strings.Lines(list) {
		f := strings.SplitN(strings.TrimRight(line, "\r\n"), "|", 4)
		if len(f) != 4 {
			return fmt.Errorf("docker volume ls printed %q", line)
		}
		if f[0] == p.Volume {
			return nil
		}
		ours := f[2] == p.Project || f[1] != ""
		if ours && f[3] == config.DefaultPlace.Volume && b.foreign("volume "+f[0], f[1]) == nil {
			other = f[0]
		}
	}
	if other == "" {
		return nil
	}
	return fmt.Errorf("brain.volume is %s, which is not there, and the volume %s has this home's data: the brain would start empty\nset brain.volume back to %s, or copy its data into %s first", p.Volume, other, other, p.Volume)
}

// mountFormat prints one field of the mount a container has at dir.
func mountFormat(dir, field string) string {
	return `{{range .Mounts}}{{if eq .Destination "` + dir + `"}}{{.` + field + `}}{{end}}{{end}}`
}

// sameMemory refuses a brain with no label that runs on another home's
// memory: under another HOME, or in a copy, any home is the default one.
// theirs is false where docker failed or named no folder of this machine.
func (b Brain) sameMemory(ctx context.Context) (theirs bool, err error) {
	name, want := b.container("brain"), filepath.Join(b.home(), "memory")
	at, err := b.Docker(ctx, "container", "inspect", "--format", mountFormat("/var/lib/ultron/memory", "Source"), name)
	if err != nil {
		return false, fmt.Errorf("container %s, read whose memory it has: %w", name, err)
	}
	at = strings.TrimPrefix(at, "/host_mnt") // Docker Desktop's name for the Mac's disk
	switch {
	case at != "" && config.SameDir(at, want):
		return false, nil
	case at == "" || !config.Exists(at):
		return false, fmt.Errorf("container %s has the memory %q, which is no folder of this machine; this home's is %s", name, at, want)
	}
	return true, fmt.Errorf("container %s has the memory %q, not this home's %s", name, at, want)
}

// sameVolume refuses to start pg on another volume than its data is in: that
// is an empty database, and its dumps would take the place of the good ones.
func (b Brain) sameVolume(ctx context.Context) error {
	name, want := b.container("pg"), b.place().Volume
	at, err := b.Docker(ctx, "container", "inspect", "--format", mountFormat("/var/lib/postgresql/data", "Name"), name)
	switch {
	case err != nil:
		return fmt.Errorf("container %s, read where its data is: %w", name, err)
	case at == "":
		return fmt.Errorf("container %s has its data in no volume, brain.volume is %s: it would start empty", name, want)
	case at != want:
		return fmt.Errorf("brain.volume is %s, and %s keeps its data in the volume %s: it would start empty\nset brain.volume back to %s, or copy the data over and remove the container first", want, name, at, at)
	}
	return nil
}

// foreign is nil for what this home owns.
func (b Brain) foreign(what, owner string) error {
	switch {
	case owner == "" && config.IsDefaultHome(b.home()):
		return nil
	case owner == "":
		return fmt.Errorf("%s belongs to the default Ultron home", what)
	case !config.SameDir(owner, b.home()):
		return fmt.Errorf("%s belongs to the Ultron home %s", what, owner)
	}
	return nil
}
