package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/DanielSilva33/ultron/internal/edge/research"
	"github.com/DanielSilva33/ultron/internal/ident"
)

const researchUsage = `usage: ultron research check FILE [--item ID --dir DIR]

  reads a research session's answer from FILE (JSON), opens every link again and prints what a writer gets;
  with --item and --dir it writes DIR/research/<ID>.json instead. No brain, no token.`

func researchMain(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return researchCmd(ctx, args, os.Stdout, os.Stderr)
}

func researchCmd(ctx context.Context, args []string, out, info io.Writer) error {
	if len(args) < 2 || args[0] != "check" {
		return errors.New(researchUsage)
	}
	file := args[1]
	fl := flag.NewFlagSet("research check", flag.ContinueOnError)
	item := fl.String("item", "", "the item the links are for")
	dir := fl.String("dir", "", "the writer's clone")
	if err := fl.Parse(args[2:]); err != nil {
		return err
	}
	if fl.NArg() > 0 || (*item == "") != (*dir == "") {
		return errors.New(researchUsage)
	}
	if *item != "" && !ident.IsItemID(*item) {
		return errors.New("research: --item is no item id")
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	a, err := research.ReadAnswer(b)
	if err != nil {
		return fmt.Errorf("research: %w", err)
	}
	f, err := research.Build(ctx, &research.Checker{}, *item, a)
	if err != nil {
		return err
	}
	differ := 0
	for _, l := range f.Links {
		if l.TitleCheck == research.TitleDiffers {
			differ++
		}
	}
	fmt.Fprintf(info, "%d opened, %d of them with another title, %d dropped\n", len(f.Links), differ, len(f.Dropped))
	if *dir == "" {
		text, err := f.JSON()
		if err == nil {
			_, err = out.Write(text)
		}
		return err
	}
	name, err := f.Write(*dir)
	if err == nil {
		fmt.Fprintln(out, name)
	}
	return err
}
