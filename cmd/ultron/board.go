package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const boardVerbsUsage = `usage: ultron board <verb>
  open  [--print]                                 your browser becomes yours: answer from the board (operator token)
  close                                           no browser is yours any more (operator token)
  wait  [--project P] [--timeout D] [--after N]   ends with one line per answer or idea of yours that comes; exit 3 after D (agent token)`

const boardPoll = 5 * time.Second

// errWaited: the time given to a wait is over and nothing came.
var errWaited = errors.New("nothing came in the time given")

func isBoardVerb(args []string) bool {
	return len(args) > 0 && (args[0] == "open" || args[0] == "close" || args[0] == "wait")
}

func boardMain(args []string) int {
	home, err := config.Home()
	if err == nil {
		ctx, stop := signalContext()
		defer stop()
		cwd, _ := os.Getwd()
		err = boardCmd(ctx, home, cwd, args, newWaiter(boardPoll, os.Stdout, os.Stderr), openPage)
	}
	if err == nil {
		return 0
	}
	fmt.Fprintln(os.Stderr, "ultron:", err)
	if errors.Is(err, errWaited) {
		return 3
	}
	return 1
}

func boardCmd(ctx context.Context, home, cwd string, args []string, w *waiter, show func(url string) error) error {
	verb := args[0]
	fl := flag.NewFlagSet("board "+verb, flag.ContinueOnError)
	fl.SetOutput(w.errw)
	brain := brainFlag(fl)
	var (
		printed            bool
		project, tokenFile string
		timeout            time.Duration
		after              int64
	)
	switch verb {
	case "open":
		fl.BoolVar(&printed, "print", false, "print the address instead of opening it: it opens one browser, once, for 5 minutes")
	case "wait":
		fl.StringVar(&project, "project", "", "project slug (default: the project of the working directory)")
		fl.DurationVar(&timeout, "timeout", 0, "end with exit 3 after this long (default: never)")
		fl.Int64Var(&after, "after", -1, "the line a wait before this one ended at (default: from now on)")
		fl.StringVar(&tokenFile, "token-file", agentTokenFile(home), "read-capable token file (default: the agent token)")
	}
	if err := fl.Parse(args[1:]); err != nil {
		return err
	}
	if fl.NArg() > 0 {
		return errors.New(boardVerbsUsage)
	}
	if err := brainclient.CheckURL(*brain); err != nil {
		return err
	}
	if verb == "wait" {
		if project = strings.ToLower(or(project, cwdProject(home, cwd))); !domain.IsItemProject(project) {
			return errors.New("board wait: this directory is in no project: pass --project")
		}
		tok, err := config.ReadSecret(tokenFile)
		if err != nil {
			return fmt.Errorf("token: %w", err)
		}
		return boardWait(ctx, &brainclient.Client{BaseURL: *brain, Token: tok, As: api.ClientWait}, project, after, timeout, w)
	}

	tok, err := operatorToken(home, "board "+verb)
	if err != nil {
		return err
	}
	c := &brainclient.Client{BaseURL: *brain, Token: tok}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if verb == "close" {
		res, err := c.OwnerClose(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(w.out, "%d browser(s) ended: the board only shows there now\n", res.Ended)
		return nil
	}
	code, err := c.OwnerCode(ctx)
	if err != nil {
		return err
	}
	url := strings.TrimRight(*brain, "/") + "/#/owner/" + code.Code // past the # nothing reaches a server
	if printed {
		fmt.Fprintln(w.out, url)
		return nil
	}
	if err := show(url); err != nil {
		return fmt.Errorf("no browser opened (%w): `ultron board open --print` shows the address", err)
	}
	fmt.Fprintf(w.out, "the board is open in your browser, and yours there for %d days; `ultron board close` ends it\n", int(domain.OwnerSessionTTL.Hours()/24))
	return nil
}

// openPage hands url to the browser. Its error does not carry it.
func openPage(url string) error {
	if runtime.GOOS != "darwin" {
		return errors.New("only macOS can be asked for one")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return openCommand(ctx, url).Run()
}

// openCommand has url on its stdin, not in its arguments, which any process
// reads. A file that redirects does not do: the brain refuses the page it
// opens as a cross-site call.
func openCommand(ctx context.Context, url string) *exec.Cmd {
	c := exec.CommandContext(ctx, "/usr/bin/osascript", "-")
	c.Stdin = strings.NewReader("open location " + strconv.Quote(url) + "\n")
	return c
}

// boardWait ends with the first answers and ideas past after, or past where
// the journal is now. A brain that restarts is waited for.
func boardWait(ctx context.Context, c *brainclient.Client, project string, after int64, timeout time.Duration, w *waiter) error {
	first := true
	end := w.now().Add(timeout)
	if timeout > 0 {
		w.poll = min(w.poll, timeout)
	}
	next := func() {
		fmt.Fprintf(w.errw, "next: ultron board wait --project %s --after %d\n", project, after)
	}
	err := w.until(ctx, func(now time.Time) (string, string, error) {
		state := "an answer or an idea for " + project
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		res, err := c.Answers(call, project, max(after, 0))
		cancel()
		refused := (*brainclient.StatusError)(nil)
		switch {
		case err != nil && (first || errors.As(err, &refused) && refused.Status < http.StatusInternalServerError):
			return "", "", err
		case err != nil:
			state = "the brain does not answer: " + err.Error()
		case after < 0:
			after = res.Head
		case len(res.Answers) > 0:
			lines := make([]string, len(res.Answers))
			for i, a := range res.Answers {
				lines[i] = a.ID + " " + a.Kind + " " + strconv.Quote(a.Text)
				if a.Kind == "idea" {
					fmt.Fprintf(w.errw, "to work on %s: ultron item claim %s --holder RUN, then each card: ultron item propose TITLE --parent %s --run RUN\n", a.ID, a.ID, a.ID)
				}
				after = max(after, a.Seq)
			}
			return strings.Join(lines, "\n"), "", nil
		}
		first = false
		if timeout > 0 && !now.Before(end) {
			return "", "", errWaited
		}
		return "", state, nil
	})
	if err == nil || errors.Is(err, errWaited) {
		next()
	}
	return err
}
