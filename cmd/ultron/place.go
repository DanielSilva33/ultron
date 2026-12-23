package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

// brainURL is where this home's brain answers: ULTRON_BRAIN_URL, else the
// port of its config.json.
func brainURL() string {
	if v := os.Getenv("ULTRON_BRAIN_URL"); v != "" {
		return v
	}
	home, err := config.Home()
	if err != nil {
		return config.DefaultPlace.URL() // the caller stops on the same error
	}
	return brainURLOf(home, os.Getenv)
}

// errBrainElsewhere is what --brain says to any other address.
var errBrainElsewhere = errors.New("--brain takes an address of this machine only (127.0.0.1, ::1 or localhost); ULTRON_BRAIN_URL names a brain on another one")

// brainFlag is the --brain of every verb. An allow line such as
// "Bash(ultron search:*)" passes any flag, so a flag never sends a token to
// a host that the environment did not name.
func brainFlag(fl *flag.FlagSet) *string {
	b := &brainAddr{url: brainURL()}
	b.home = b.url
	fl.Var(b, "brain", "base `URL` of a brain on this machine")
	return &b.url
}

type brainAddr struct{ url, home string }

func (b *brainAddr) String() string { return b.url }

func (b *brainAddr) Set(v string) error {
	if v != b.home && !brainclient.Loopback(v) {
		return errBrainElsewhere
	}
	b.url = v
	return nil
}

func brainURLOf(home string, getenv func(string) string) string {
	return or(getenv("ULTRON_BRAIN_URL"), placeOf(home).URL())
}

// nowhere is no brain at all: nothing listens on port 1 or 2.
var nowhere = config.Place{Project: "unreadable", Containers: "unreadable", Port: 1, PostgresPort: 2}

// placeOf is the home's place for the commands that go on without a config.
// With a block that cannot be read the default home stays where it always
// was; another home is nowhere, or its token would go to the first brain.
func placeOf(home string) config.Place {
	p, err := config.LoadPlace(home)
	if err == nil {
		return p
	}
	fmt.Fprintf(os.Stderr, "ultron: %v\n", err)
	if config.IsDefaultHome(home) {
		return config.DefaultPlace
	}
	return nowhere
}

// byWords is how a search without vectors reads where the config turns them off.
const byWords = "by words (vector search is off)"

// vectorChoice is what the files alone say of the search: a fault, or good.
// asks is whether an embedder should run.
func vectorChoice(p config.Place, home, command string) (good string, asks bool, bad *fault) {
	on, chosen := p.Vectors(home)
	model := config.EmbedModelPath(home)
	switch {
	case !on && !chosen: // nobody asked for an embedder, and nobody said no
		return "", false, &fault{"brain.vector_search is not set and " + model + " is missing: search answers by words",
			`put "vector_search": false in the brain block of ` + shellWord(config.ConfigPath(home)) + ", or the model in its place"}
	case !on:
		return "by words, a choice (brain.vector_search)", false, nil
	case !config.Exists(model):
		return "", true, &fault{model + " is missing: search answers by words", "put it back, or set brain.vector_search to false in " + shellWord(config.ConfigPath(home)) + " and run " + brainAgain(command)}
	}
	return "by meaning and by words, brain.vector_search and its model are there", true, nil
}

func brainAgain(command string) string {
	return command + " install --brain --from <the ultron repository> --yes"
}

// vectorState is vectorChoice, and what the embedder's container does.
// command is how the person calls ultron.
func vectorState(ctx context.Context, p config.Place, home, command string) (string, *fault) {
	good, asks, bad := vectorChoice(p, home, command)
	if bad != nil && !asks {
		return "", bad
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	state, err := install.Brain{Place: p, Home: home, Docker: docker}.Embedder(ctx)
	name, again := p.Containers+"-embedder", brainAgain(command)
	switch {
	case !asks && state == "running":
		return "", &fault{"brain.vector_search is false and the embedder still runs", again}
	case !asks || bad != nil:
		return good, bad
	case err != nil:
		return "", &fault{"docker does not say whether the embedder runs: " + strings.ReplaceAll(err.Error(), "\n", "; "), "docker logs --tail 20 " + name}
	case state == "running":
		return "by meaning and by words: the embedder runs", nil
	case state == "":
		return "", &fault{"the brain was started without the embedder: search answers by words", again}
	case state == "restarting":
		return "", &fault{"the embedder starts and ends again: search answers by words", "docker logs --tail 20 " + name}
	}
	return "", &fault{"the embedder does not run (" + state + "): search answers by words", command + " brain up   (its last words: docker logs --tail 20 " + name + ")"}
}

// vectorLine is vectorChoice for `doctor --config`, where no fault is a red.
// It asks no Docker: the watch of an install waits ten seconds for the check.
func vectorLine(p config.Place, home string) string {
	good, _, bad := vectorChoice(p, home, "ultron")
	if bad != nil {
		return "vector search: " + bad.what + " (warning)"
	}
	return "vector search: " + good
}

// withoutVectors reports whether degraded says no more than that choice.
func withoutVectors(home, degraded string) bool {
	if degraded != api.DegradedNoVector {
		return false
	}
	on, chosen := placeOf(home).Vectors(home)
	return chosen && !on
}
