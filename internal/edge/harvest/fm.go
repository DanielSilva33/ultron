package harvest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	FmBin = "/usr/bin/fm"
	// FmInput is the runes of turns one prompt may hold: the model reads
	// about 4k tokens, the instructions and the answer included.
	FmInput = 6000
	fmWall  = 60 * time.Second
)

// fmNoAnswer is what fm says when this prompt, and not the engine, is the
// trouble. Anything else stops the pass: the turns are read again later.
var fmNoAnswer = regexp.MustCompile(`(?i)context size|guardrail|unsafe|refus|unsupported language`)

// Fm is the engine `fm`: the Mac's own model, with no network, no login and
// no tool. The instructions go in as an argument and the turns on stdin, with
// no shell; the schema is a file it is held to.
type Fm struct {
	Bin  string
	Wall time.Duration // one call
}

func (f *Fm) Extract(ctx context.Context, prompt string, schema []byte) ([]byte, error) {
	bin, wall := or(f.Bin, FmBin), or(f.Wall, fmWall)
	if st, err := os.Stat(bin); err != nil || st.IsDir() {
		return nil, fmt.Errorf("%w: the fm engine needs %s, the Mac's own model", ErrNoEngine, bin)
	}
	ins, input, ok := strings.Cut(prompt, inputMark)
	if !ok {
		return nil, errors.New("harvest: fm: a prompt with no input")
	}
	dir, err := os.MkdirTemp("", "ultron-fm-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "schema.json")
	if err := os.WriteFile(file, schema, 0o600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, wall)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "respond", "--no-stream", "--greedy", "--schema", file, "-i", ins)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, []string{"HOME=" + os.Getenv("HOME"), "PATH=/usr/bin:/bin"}, 2*time.Second
	cmd.Stdin = strings.NewReader(input)
	var out, said bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &said
	err = cmd.Run()
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return nil, fmt.Errorf("%w: fm was still at it after %s", ErrAnswer, wall)
	case err != nil && fmNoAnswer.Match(said.Bytes()):
		return nil, fmt.Errorf("%w: fm refused the prompt", ErrAnswer)
	case err != nil:
		// What it printed may hold the turns: only the status is passed on.
		return nil, fmt.Errorf("harvest: fm: %w", err)
	}
	return bytes.TrimSpace(out.Bytes()), nil
}
