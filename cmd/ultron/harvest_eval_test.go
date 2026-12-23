package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DanielSilva33/ultron/internal/eval/planted"
	"github.com/DanielSilva33/ultron/internal/infra/scratchdb"
)

func TestHarvestEvalRefusals(t *testing.T) {
	t.Setenv(scratchdb.EnvURL, "")
	real := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(real, []byte(`{"project":"demo-app","cases":[{"id":"a1","turns":[{"p":"hello there"}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no engine":             {[]string{"--set", "planted"}, "usage:"},
		"an engine of its own":  {[]string{"--set", "planted", "--engine", "gpt"}, "usage:"},
		"a set that is no set":  {[]string{"--set", filepath.Join(t.TempDir(), "none.json"), "--engine", "fake"}, "no such file"},
		"claude on real turns":  {[]string{"--set", real, "--engine", "claude"}, "the planted set only"},
		"replay of nothing":     {[]string{"--set", "planted", "--engine", "replay"}, "usage:"},
		"answers to no replay":  {[]string{"--set", "planted", "--engine", "fake", "--answers", real}, "usage:"},
		"answers of no run":     {[]string{"--set", "planted", "--engine", "replay", "--answers", real}, "no full pass of case t01"},
		"no scratch server set": {[]string{"--set", "planted", "--engine", "fake"}, planted.ErrNoDatabase.Error()},
	} {
		var out bytes.Buffer
		err := harvestEvalCmd(context.Background(), c.args, &out)
		if err == nil || !strings.Contains(err.Error(), c.want) || out.Len() > 0 {
			t.Errorf("%s: %v (printed %q), want %q", name, err, out.String(), c.want)
		}
	}
	var out bytes.Buffer // said aloud, a file goes on: here only as far as the missing database
	err := harvestEvalCmd(context.Background(), []string{"--set", real, "--engine", "claude", "--synthetic"}, &out)
	if !errors.Is(err, planted.ErrNoDatabase) || !strings.Contains(out.String(), "on your word") {
		t.Errorf("claude on a synthetic file: %v (printed %q)", err, out.String())
	}
	if err := harvestMain([]string{"undo"}); err == nil || !strings.Contains(err.Error(), "usage:") {
		t.Errorf("harvest with another verb: %v", err)
	}
}
