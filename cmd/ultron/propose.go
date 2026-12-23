package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/card"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
)

const proposeUsage = `usage: ultron memory propose --kind K --scope project:<slug> --title T (--body TEXT | --body-file FILE|-)
            [--tag T]... [--path GLOB]... [--evidence E] [--source FILE[:La-Lb]] [--supersedes ID] [--run ID] [--item ITEM]
       ultron memory flag <id> stale|wrong|duplicate [--note N] [--project P] [--run ID]

  Agent verbs (the agent token; --operator, at a terminal only, uses the operator's). A proposal is stored quarantined
  and unattested and stays out of search and get until it is accepted. A refusal names its code:
  secret control_chars too_long non_english rate_limited invalid scope (duplicate is an answer).`

var sourceSpecRE = regexp.MustCompile(`^(.+?)(?::(L[0-9]+(?:-L[0-9]+)?))?$`)

// readSource reads what the brain derives a source from: the repository
// path of the file, its bytes and the raw HEAD commit object. The edge never
// sends a sha or a hash.
func readSource(ctx context.Context, cwd, spec string) (*api.MemorySource, error) {
	m := sourceSpecRE.FindStringSubmatch(spec)
	if m == nil {
		return nil, errors.New("memory: --source: want FILE[:La-Lb]")
	}
	p := m[1]
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	envFile := func(p string) bool {
		b := filepath.Base(p)
		return b == ".env" || strings.HasPrefix(b, ".env.")
	}
	if envFile(p) {
		return nil, errors.New("memory: --source: an env file is never a source")
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return nil, fmt.Errorf("memory: --source: %w", err)
	}
	if fi, err := os.Stat(real); err != nil || !fi.Mode().IsRegular() || envFile(real) {
		return nil, errors.New("memory: --source: want a regular file that is not an env file")
	}
	top, commit, err := card.HeadCommit(ctx, filepath.Dir(real))
	if err != nil {
		return nil, fmt.Errorf("memory: --source: %w", err)
	}
	rel, err := filepath.Rel(top, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("memory: --source: the file is outside its repository")
	}
	f, err := os.Open(real)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, api.SourceFileMax+1))
	if err == nil && len(b) > api.SourceFileMax {
		err = fmt.Errorf("memory: --source: the file is over %d KiB", api.SourceFileMax>>10)
	}
	if err != nil {
		return nil, err
	}
	return &api.MemorySource{Path: filepath.ToSlash(rel), Lines: m[2], Commit: commit, File: b}, nil
}

// hasTerminal is a variable so that a test can answer. Stdin does not tell:
// it may be the body, and /dev/null is a character device too.
var hasTerminal = func() bool {
	f, err := os.OpenFile("/dev/tty", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return false
	}
	return f.Close() == nil
}

// proposeRun is `ultron memory propose` and `ultron memory flag`.
func proposeRun(ctx context.Context, home, verb string, rest []string, in io.Reader, out io.Writer) error {
	var id, reason string
	if verb == "flag" {
		if len(rest) < 2 || !domain.ValidMemoryID(rest[0]) {
			return errors.New(proposeUsage)
		}
		id, reason, rest = rest[0], rest[1], rest[2:]
	}
	fl := flag.NewFlagSet("memory "+verb, flag.ContinueOnError)
	brain := brainFlag(fl)
	asOperator := operatorFlag(fl)
	var (
		req              api.ProposeRequest
		fr               api.FlagRequest
		bodyFile, source string
		tags, paths      multi
	)
	switch verb {
	case "propose":
		fl.StringVar(&req.Kind, "kind", "", "decision, fact, preference, lesson, procedure or episode")
		fl.StringVar(&req.Scope, "scope", "", "project:<slug>")
		fl.StringVar(&req.Title, "title", "", "up to 120 characters")
		fl.StringVar(&req.Body, "body", "", "the memory text, in English")
		fl.StringVar(&bodyFile, "body-file", "", "read the body from a file, or - for stdin")
		fl.Var(&tags, "tag", "area tag (repeatable)")
		fl.Var(&paths, "path", "glob the memory applies to (repeatable)")
		fl.StringVar(&req.Evidence, "evidence", "", "a pointer or short quote, up to 200 characters")
		fl.StringVar(&source, "source", "", "FILE[:La-Lb] in a git work tree; the brain derives the sha and the anchor")
		fl.StringVar(&req.Supersedes, "supersedes", "", "id of the memory it would replace")
		fl.StringVar(&req.SourceRunID, "run", "", "run id it comes from (a claim)")
		fl.StringVar(&req.SourceItem, "item", "", "item it comes from")
	case "flag":
		fl.StringVar(&fr.Note, "note", "", "one line, up to 200 characters")
		fl.StringVar(&fr.Project, "project", "", "project slug (default: the project of the working directory)")
		fl.StringVar(&fr.SourceRunID, "run", "", "run id it comes from (a claim)")
	}
	if err := fl.Parse(rest); err != nil {
		return err
	}
	if fl.NArg() != 0 {
		return fmt.Errorf("memory %s: unexpected argument %q\n%s", verb, fl.Arg(0), proposeUsage)
	}
	req.SourceRunID, fr.SourceRunID = domain.RunName(req.SourceRunID), domain.RunName(fr.SourceRunID)
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cwd, _ := os.Getwd()
	if *asOperator && !hasTerminal() {
		return fmt.Errorf("memory %s: --operator needs a terminal: a command that a session runs has none", verb)
	}
	var tok string
	var err error
	if *asOperator {
		tok, err = operatorToken(home, "memory "+verb+" --operator")
	} else {
		tok, err = config.ReadSecret(agentTokenFile(home))
	}
	if err != nil {
		return err
	}
	c := &brainclient.Client{BaseURL: *brain, Token: tok}
	if verb == "flag" {
		fr.Reason = reason
		set := false
		fl.Visit(func(f *flag.Flag) { set = set || f.Name == "project" })
		if !set {
			fr.Project = cwdProject(home, cwd)
		}
		fr.Project = strings.ToLower(fr.Project)
		res, err := c.Flag(ctx, id, fr)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s flagged %s on %s (journal seq %d)\n", res.ID, reason, id, res.Seq)
		return nil
	}
	if bodyFile != "" {
		if req.Body != "" {
			return errors.New("memory: --body and --body-file are exclusive")
		}
		b, err := readBody(bodyFile, in)
		if err != nil {
			return err
		}
		req.Body = strings.TrimRight(string(b), "\n")
	}
	req.Scope = strings.ToLower(req.Scope)
	req.Tags, req.Paths = tags, paths
	if source != "" {
		if req.Source, err = readSource(ctx, cwd, source); err != nil {
			return err
		}
	}
	res, err := c.Propose(ctx, req)
	if err != nil {
		return err
	}
	if res.Reason == domain.ReasonDuplicate {
		fmt.Fprintf(out, "%s already holds this content (duplicate); its hits went up, nothing written\n", res.ID)
		return nil
	}
	fmt.Fprintf(out, "%s proposed (quarantined, unattested, journal seq %d)", res.ID, res.Seq)
	if res.DuplicateOf != "" {
		fmt.Fprintf(out, "; near-duplicate of %s", res.DuplicateOf)
	}
	if res.Suspicious {
		fmt.Fprint(out, "; marked suspicious by the injection lint")
	}
	fmt.Fprintln(out)
	return nil
}
