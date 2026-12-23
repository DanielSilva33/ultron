package harvest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fmStub is a stand-in for /usr/bin/fm: it writes what it was given beside
// itself and answers as the script says.
func fmStub(t *testing.T, script string) (bin, dir string) {
	t.Helper()
	dir = t.TempDir()
	bin = filepath.Join(dir, "fm")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + dir + "/args\ncat > " + dir + "/stdin\ncat \"$5\" > " + dir + "/schema\n" + script + "\n"
	if err := os.WriteFile(bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, dir
}

func TestFmGetsInstructionsAsAnArgumentAndTheTurnsOnStdin(t *testing.T) {
	bin, dir := fmStub(t, `echo ' {"rows": []} '`)
	prompt, err := Prompt("demo-app", []said{{Text: "always $(touch " + dir + "/pwned) run `id` the tests; rm -rf"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := (&Fm{Bin: bin}).Extract(context.Background(), prompt, Schema)
	if err != nil || string(answer) != `{"rows": []}` {
		t.Fatalf("answer %q, %v", answer, err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	args, stdin := read("args"), read("stdin")
	if !strings.HasPrefix(args, "respond\n--no-stream\n--greedy\n--schema\n") || !strings.Contains(args, "\n-i\nYou read what one person typed") {
		t.Errorf("args: %q", args)
	}
	if strings.Contains(args, "rm -rf") || !strings.Contains(stdin, "rm -rf") || strings.Contains(stdin, "You read what") {
		t.Errorf("the turns belong on stdin alone: args %q, stdin %q", args, stdin)
	}
	if read("schema") != string(Schema) {
		t.Error("the schema file is not the schema")
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Error("a turn's text ran in a shell")
	}
}

func TestFmFailures(t *testing.T) {
	prompt, _ := Prompt("demo-app", []said{{Text: "hello there"}}, nil)
	if _, err := (&Fm{Bin: filepath.Join(t.TempDir(), "fm")}).Extract(context.Background(), prompt, Schema); !errors.Is(err, ErrNoEngine) ||
		!strings.Contains(err.Error(), "the fm engine needs") {
		t.Errorf("a missing binary: %v, want a clear refusal", err)
	}
	slow, _ := fmStub(t, "exec sleep 30")
	at := time.Now()
	if _, err := (&Fm{Bin: slow, Wall: 300 * time.Millisecond}).Extract(context.Background(), prompt, Schema); !errors.Is(err, ErrAnswer) || time.Since(at) > 10*time.Second {
		t.Errorf("a call past its time: %v after %s, want ErrAnswer at once", err, time.Since(at))
	}
	full, _ := fmStub(t, "echo \"Error: The session's transcript exceeded the model's context size.\" >&2; exit 1")
	if _, err := (&Fm{Bin: full}).Extract(context.Background(), prompt, Schema); !errors.Is(err, ErrAnswer) {
		t.Errorf("a prompt too long for the model: %v, want ErrAnswer (this prompt, not the engine)", err)
	}
	away, _ := fmStub(t, "echo 'Error: the model is not there: hello there' >&2; exit 1")
	_, err := (&Fm{Bin: away}).Extract(context.Background(), prompt, Schema)
	if err == nil || errors.Is(err, ErrAnswer) || strings.Contains(err.Error(), "hello there") {
		t.Errorf("an engine that is away: %v, want an error that stops the pass and holds no text of fm's", err)
	}
}
