package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// InDocker is what a home has in Docker beside its volume.
type InDocker struct {
	Containers, Networks, Images []string
	Volume                       bool
	Astray                       error // the data is in another volume than the config names
	running                      []string
}

// ErrDockerDown is a Docker that is there and does not answer.
var ErrDockerDown = errors.New("Docker does not answer")

// Find only reads. It fails with exec.ErrNotFound on a Mac without Docker,
// and refuses what another home holds.
func (b Brain) Find(ctx context.Context) (f InDocker, err error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if _, err := b.Docker(ctx, "version", "--format", "{{.Server.Version}}"); errors.Is(err, exec.ErrNotFound) {
		return f, err
	} else if err != nil {
		return f, fmt.Errorf("%w: %s", ErrDockerDown, lastLine(err))
	}
	if err := b.mine(ctx, false); err != nil {
		return f, err
	}
	made, err := b.made(ctx)
	if err != nil {
		return f, err
	}
	for c, state := range made {
		f.Containers = append(f.Containers, c)
		if state != "exited" && state != "created" && state != "dead" {
			f.running = append(f.running, c)
		}
	}
	slices.Sort(f.Containers)
	slices.Sort(f.running) // the brain before its Postgres
	nets, err := b.networks(ctx)
	if err != nil {
		return f, err
	}
	f.Networks = nets
	images, err := b.Docker(ctx, "image", "ls", "--format", "{{.Repository}}:{{.Tag}}", b.repo())
	if err != nil {
		return f, err
	}
	for _, i := range strings.Fields(images) {
		if !strings.Contains(i, "<none>") {
			f.Images = append(f.Images, i)
		}
	}
	if f.Volume, err = b.volumeThere(ctx); err != nil {
		return f, err
	}
	f.Astray = b.dataHere(ctx, slices.Contains(f.Containers, b.container("pg")))
	return f, nil
}

// Remove takes what Find found, all of it that can go, and names the rest.
// The volume stays.
func (b Brain) Remove(ctx context.Context, f InDocker) error {
	b.Yes = true
	var errs []error
	for _, c := range f.running {
		errs = append(errs, b.do(ctx, 2*time.Minute, "stop", c))
	}
	for _, l := range []struct {
		names []string
		verb  []string
	}{{f.Containers, []string{"rm"}}, {f.Networks, []string{"network", "rm"}}, {f.Images, []string{"image", "rm"}}} {
		for _, n := range l.names {
			if err := b.do(ctx, 2*time.Minute, append(slices.Clone(l.verb), n)...); err != nil {
				errs = append(errs, fmt.Errorf("%s stays: %w", n, err))
			}
		}
	}
	return errors.Join(errs...)
}

// Engine names the Docker that answers. Another one can have a volume of the
// same name.
func (b Brain) Engine(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	at, err := b.Docker(ctx, "context", "inspect", "--format", "{{.Name}} ({{.Endpoints.docker.Host}})")
	if err != nil {
		return "", fmt.Errorf("Docker does not say which context it uses: %w", err)
	}
	name, err := b.Docker(ctx, "info", "--format", "{{.Name}}, {{.OperatingSystem}}")
	if err != nil {
		return "", fmt.Errorf("Docker does not say which engine it is: %w", err)
	}
	return "context " + at + ", engine " + name, nil
}

// RemoveVolume deletes the database for good, in the engine it was seen in.
func (b Brain) RemoveVolume(ctx context.Context, engine string) error {
	if now, err := b.Engine(ctx); err != nil {
		return err
	} else if now != engine {
		return fmt.Errorf("Docker is another one now: %s, not %s", now, engine)
	}
	b.Yes = true
	return b.do(ctx, 2*time.Minute, "volume", "rm", b.place().Volume)
}

// ByHand is what takes the same things away without Ultron.
func (b Brain) ByHand() []string {
	return []string{
		"docker rm -f " + strings.Join([]string{b.container("brain"), b.container("embedder"), b.container("migrate"), b.container("pg")}, " "),
		"docker network rm $(docker network ls -q --filter " + b.projectLabel() + ")",
		"docker image rm $(docker image ls --format '{{.Repository}}:{{.Tag}}' " + b.repo() + ")",
	}
}

func (b Brain) projectLabel() string { return "label=com.docker.compose.project=" + b.place().Project }

func (b Brain) networks(ctx context.Context) ([]string, error) {
	nets, err := b.Docker(ctx, "network", "ls", "--filter", b.projectLabel(), "--format", "{{.Name}}")
	return strings.Fields(nets), err
}

// made by an install below Root; whatever else is there is not its own.
var layoutParts = []string{"versions", "current", "previous", "brain", ".src", "owner", "owner.new", "placed", "placed.new", "swap.lock", "install.lock"}

// Installed lists what an install made below Root, and what else is there: a
// lane's clones may hold work that has not landed.
func (l Layout) Installed() (parts, others []string, err error) {
	es, err := os.ReadDir(l.Root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	for _, e := range es {
		p := filepath.Join(l.Root, e.Name())
		if slices.Contains(layoutParts, e.Name()) {
			parts = append(parts, p)
		} else {
			others = append(others, p)
		}
	}
	return parts, others, nil
}

// BinIsOurs reports whether Bin is the link an install makes.
func (l Layout) BinIsOurs() bool {
	t, err := os.Readlink(l.Bin)
	return err == nil && t == l.target()
}

// HasBrain reports whether a brain was started from here once.
func (l Layout) HasBrain() bool {
	es, err := os.ReadDir(filepath.Join(l.Root, "brain"))
	return err == nil && len(es) > 0
}

// Hold keeps an install and a brain start away until release. It makes no
// folder where neither ever ran.
func (l Layout) Hold() (release func(), err error) {
	if _, err := os.Stat(l.Root); err != nil {
		return func() {}, nil
	}
	return l.lock("install.lock", 0)
}

// Remove takes the command and the versions. The binary that runs may be one
// of them: macOS and Linux keep it until it ends.
func (l Layout) Remove() error {
	var errs []error
	if l.BinIsOurs() {
		errs = append(errs, os.Remove(l.Bin))
	}
	parts, others, err := l.Installed()
	errs = append(errs, err)
	for _, p := range parts {
		errs = append(errs, os.RemoveAll(p))
	}
	if err := errors.Join(errs...); err != nil || len(others) > 0 || len(parts) == 0 {
		return err
	}
	return os.Remove(l.Root)
}
