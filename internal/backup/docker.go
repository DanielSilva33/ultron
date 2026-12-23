// Package backup dumps the brain's database, sends the dumps and the
// configured file sets to a restic repository, and proves a restore.
// pg_dump and pg_restore run from the server's own pinned image, so they
// always match it and nothing is installed for them on the host.
package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	// RestServerImage is the one deploy/homelab/compose.yaml runs.
	RestServerImage = "restic/rest-server:0.14.0@sha256:d2aff06f47eb38637dff580c3e6bce4af98f386c396a25d32eb6727ec96214a5"
	// PGImage is the ultron-pg image of deploy/compose.yaml.
	PGImage = "pgvector/pgvector:pg17@sha256:5b07d56d9dff59b4dcfa6bb385f1870c9c4a2f30389bab4444e8d361e0739061"
)

// Mount is a bind mount; Container defaults to Host.
type Mount struct {
	Host, Container string
	RW              bool
}

// Secret is an environment variable fed on stdin, so its value is in no
// argv, no docker CLI environment and no container config (docker inspect).
type Secret struct{ Name, Value string }

// Container is one `docker run --rm` of a pinned image.
type Container struct {
	Name    string // optional; a named container is removed on cancel
	Image   string
	Mounts  []Mount
	Env     []string // NAME=value, never a secret
	Secrets []Secret
	Args    []string // program and arguments
}

// Argv is the docker command line, without the docker binary.
func (c Container) Argv() []string {
	argv := []string{"run", "--rm", "-i",
		"--cap-drop=ALL", "--security-opt=no-new-privileges", "--read-only", "--tmpfs=/tmp",
		"--add-host=host.docker.internal:host-gateway", "--label=dev.ultron.backup=1"}
	if c.Name != "" {
		argv = append(argv, "--name="+c.Name)
	}
	for _, m := range c.Mounts {
		v := m.Host + ":" + or(m.Container, m.Host)
		if !m.RW {
			v += ":ro"
		}
		argv = append(argv, "-v", v)
	}
	for _, e := range c.Env {
		argv = append(argv, "-e", e)
	}
	var script strings.Builder
	for _, s := range c.Secrets {
		fmt.Fprintf(&script, "IFS= read -r %s || exit 70; export %s; ", s.Name, s.Name)
	}
	script.WriteString(`exec "$@"`)
	argv = append(argv, "--entrypoint=/bin/sh", c.Image, "-c", script.String(), "sh")
	return append(argv, c.Args...)
}

func (c Container) stdin() (io.Reader, error) {
	var b bytes.Buffer
	for _, s := range c.Secrets {
		if !envName(s.Name) || s.Value == "" || strings.ContainsAny(s.Value, "\r\n\x00") {
			return nil, fmt.Errorf("secret %s: empty or not a single line", s.Name)
		}
		b.WriteString(s.Value + "\n")
	}
	return &b, nil
}

// Runner runs containers through the docker CLI.
type Runner struct {
	Docker string // absolute path of the docker binary
}

// Run streams the container's stdout to out. Its stderr is kept (capped)
// for the error, since a failing restic or pg tool says why only there.
func (r Runner) Run(ctx context.Context, c Container, out io.Writer) error {
	in, err := c.stdin()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, r.Docker, c.Argv()...)
	cmd.Stdin = in
	cmd.Stdout = out
	var stderr capped
	cmd.Stderr = &stderr
	// Killing the CLI leaves the container running: remove it first.
	if c.Name != "" {
		cmd.Cancel = func() error {
			rm, cancel := context.WithTimeout(context.Background(), RemoveTimeout)
			defer cancel()
			_ = exec.CommandContext(rm, r.Docker, "rm", "-f", c.Name).Run()
			return cmd.Process.Kill()
		}
	}
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", c.Args[0], err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// RemoveTimeout bounds the `docker rm -f` of a cancelled container.
const RemoveTimeout = 10 * time.Second

// RunName is a container name unique to this run, so a cancel removes
// only its own container.
func RunName(kind string) string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return fmt.Sprintf("ultron-backup-%s-%d-%s", kind, os.Getpid(), hex.EncodeToString(b))
}

// capped keeps the last 4 KB written.
type capped struct{ b []byte }

func (c *capped) Write(p []byte) (int, error) {
	c.b = append(c.b, p...)
	if len(c.b) > 4096 {
		c.b = c.b[len(c.b)-4096:]
	}
	return len(p), nil
}

func (c *capped) String() string { return string(c.b) }

func envName(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r == '_') {
			return false
		}
	}
	return true
}

func or(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
