package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/install"
)

const brainUsage = "usage: ultron brain up [--from REPO] | down [--data VOLUME]"

// portTaken is a variable so that no test looks at this machine's ports.
var portTaken = install.PortTaken

func brainMain(args []string) error {
	ctx, stop := untilStopped()
	defer stop()
	if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		askVectors = vectorQuestion(os.Stdin, os.Stdout)
	}
	return brainCmd(ctx, args, os.Stdout)
}

// askVectors is nil where nobody is there to answer.
var askVectors func(ctx context.Context, model bool) (bool, error)

// vectorQuestion is the one thing `brain up` asks, on the first start. The end
// of the input is the answer it proposes: /dev/null passes for a terminal.
func vectorQuestion(in io.Reader, out io.Writer) func(context.Context, bool) (bool, error) {
	r := bufio.NewReader(in)
	return func(ctx context.Context, model bool) (bool, error) {
		label, def := "Search by meaning too? Its model file is not here and Ultron does not bring it, so the usual answer is no. yes or no", "no"
		if model {
			label, def = "Search by meaning too? The model is here, and it takes up to 768 MB of memory. yes or no", "yes"
		}
		for {
			fmt.Fprintf(out, "%s [%s]: ", label, def)
			s, err := readLine(ctx, r)
			if err == io.EOF && s == "" {
				fmt.Fprintln(out, def)
			} else if err != nil && err != io.EOF {
				return false, err
			}
			switch strings.ToLower(or(strings.TrimSpace(s), def)) {
			case "y", "yes":
				return true, nil
			case "n", "no":
				return false, nil
			}
		}
	}
}

// brainCmd starts and stops the brain of this home. Updating it is
// `install --brain`.
func brainCmd(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "up" && args[0] != "down" {
		return errors.New(brainUsage)
	}
	fl := flag.NewFlagSet("brain "+args[0], flag.ContinueOnError)
	from, data := new(string), new(bool)
	if args[0] == "up" {
		from = fl.String("from", ".", "the ultron repository; the first start builds its main branch")
	} else {
		data = fl.Bool("data", false, "also delete the database; the volume's name must follow")
	}
	if err := fl.Parse(args[1:]); err != nil {
		return err
	}
	if fl.NArg() > 1 || fl.NArg() == 1 && !*data {
		return errors.New(brainUsage)
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	if !config.Exists(config.ConfigPath(home)) {
		return fmt.Errorf("no %s: run `%s init` first", config.ConfigPath(home), invoked())
	}
	place, err := config.LoadPlace(home) // a mistake in another block stops no brain
	if err != nil {
		return err
	}
	if _, err := operatorToken(home, "brain "+args[0]); err != nil {
		return err
	}
	userHome, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	b := install.Brain{Layout: install.DefaultLayout(userHome, place.Slug()), Place: place, Home: home, From: *from, Docker: docker, Command: invoked(),
		PortTaken: portTaken, AskVectors: askVectors, Out: out,
		Healthz: func(ctx context.Context) (string, error) { return brainVersion(ctx, healthzOf(place)) }}
	if args[0] == "down" {
		return b.Down(ctx, *data, fl.Arg(0))
	}
	if err := b.Up(ctx); err != nil {
		return err
	}
	fmt.Fprintf(out, "next: %s doctor\n", commandOf(b.Layout))
	fmt.Fprintf(out, "the board: %s (sign in with the token in %s)\n", place.URL(), config.TokenPath(home, domain.ClassAgent))
	return nil
}
