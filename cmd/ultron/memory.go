package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/infra/brainclient"
	"github.com/DanielSilva33/ultron/internal/infra/config"
	"github.com/DanielSilva33/ultron/internal/infra/scanner"
	"github.com/DanielSilva33/ultron/internal/repository/journal"
)

const memoryUsage = `usage: ultron memory <verb>   (every verb but status, propose and flag needs the operator token)

  remember  --kind K --scope S --title T (--body TEXT | --body-file FILE|-) [--lang L] [--tag T]... [--path GLOB]...
            [--pinned] [--run ID] [--item ITEM] [--source FILE[:La-Lb]] [--evidence E]
  supersede <id> (--body TEXT | --body-file FILE|-) [the remember flags; empty ones are inherited]
  supersede <id> --by <proposal> [--tier T]   replace it with a proposal from the inbox
  inbox                         proposals (oldest first, with the links they claim) and unattested promotions
  accept    <id> [--tier record|curated]   make a proposal an active memory (default record)
  reject    <id> --reason R     close a proposal; the reason stays in the journal
  merge     <id> --into <id>    close a proposal as a duplicate of an active memory
  forget    <id> [--reason R]   retire it: a tombstone, the content stays
  purge     <id> [--reason R]   erase its content from the journal, the database and the export
  undo      [batch]             list what was harvested from your words, or take one batch back
  replay    [--force]           rebuild the tables from the journal
  export                        write MEMORY_DIR/export/<scope>/<kind>/<id>-<slug>.md
  import                        restore an empty store from MEMORY_DIR/export alone
  status                        journal head, database head, row hash (agent token)
  propose, flag                 agent verbs: see ` + "`ultron memory propose -h`" + `

  kinds: decision fact preference lesson procedure episode; scopes: project:<slug> shared:<group> global`

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func memoryCmd(args []string) error {
	if len(args) == 0 {
		return errors.New(memoryUsage)
	}
	home, err := config.Home()
	if err != nil {
		return err
	}
	return memoryRun(context.Background(), home, args, os.Stdin, os.Stdout)
}

func memoryRun(ctx context.Context, home string, args []string, in io.Reader, out io.Writer) error {
	verb, rest := args[0], args[1:]
	if verb == "propose" || verb == "flag" {
		return proposeRun(ctx, home, verb, rest, in, out)
	}
	if verb == "undo" {
		return undoRun(ctx, home, rest, out)
	}
	var id string
	switch verb {
	case "supersede", "forget", "purge", "accept", "reject", "merge":
		if len(rest) == 0 || !domain.ValidMemoryID(rest[0]) {
			return fmt.Errorf("memory %s: want a mem_<ULID> id\n%s", verb, memoryUsage)
		}
		id, rest = rest[0], rest[1:]
	case "remember", "replay", "export", "import", "status", "inbox":
	default:
		return errors.New(memoryUsage)
	}
	fl := flag.NewFlagSet("memory "+verb, flag.ContinueOnError)
	brain := brainFlag(fl)
	var (
		req      api.MemoryRequest
		act      api.MemoryAction
		bodyFile string
		source   string
		tags     multi
		paths    multi
		by       string
	)
	switch verb {
	case "remember", "supersede":
		fl.StringVar(&req.Kind, "kind", "", "decision, fact, preference, lesson, procedure or episode")
		fl.StringVar(&req.Scope, "scope", "", "project:<slug>, shared:<group> or global")
		fl.StringVar(&req.Title, "title", "", "up to 120 characters")
		fl.StringVar(&req.Body, "body", "", "the memory text")
		fl.StringVar(&bodyFile, "body-file", "", "read the body from a file, or - for stdin")
		fl.StringVar(&req.Lang, "lang", "", "language code (default en)")
		fl.Var(&tags, "tag", "area tag (repeatable)")
		fl.Var(&paths, "path", "glob the memory applies to (repeatable)")
		fl.BoolVar(&req.Pinned, "pinned", false, "pin it")
		fl.StringVar(&req.SourceRunID, "run", "", "run id it comes from")
		fl.StringVar(&req.SourceItem, "item", "", "item it comes from")
		fl.StringVar(&source, "source", "", "FILE[:La-Lb] in a git work tree; the brain derives the sha and the anchor")
		fl.StringVar(&req.Evidence, "evidence", "", "a pointer or short quote, up to 200 characters")
		if verb == "supersede" {
			fl.StringVar(&by, "by", "", "id of the proposal that replaces it; excludes the remember flags")
			fl.StringVar(&act.Tier, "tier", "", "with --by: record (default) or curated")
		}
	case "accept":
		fl.StringVar(&act.Tier, "tier", "", "record (default) or curated")
	case "reject":
		fl.StringVar(&act.Reason, "reason", "", "one line, kept in the journal (required)")
	case "merge":
		fl.StringVar(&act.Into, "into", "", "id of the active memory the proposal duplicates")
	case "forget", "purge":
		fl.StringVar(&act.Reason, "reason", "", "one line, kept in the journal")
	case "replay":
		fl.BoolVar(&act.Force, "force", false, "take the journal even when the database holds lines it lacks")
	}
	if err := fl.Parse(rest); err != nil {
		return err
	}
	if fl.NArg() != 0 {
		return fmt.Errorf("memory %s: unexpected argument %q", verb, fl.Arg(0))
	}
	req.SourceRunID = domain.RunName(req.SourceRunID)
	if err := inboxArgs(fl, verb, by, act); err != nil {
		return err
	}
	c := &brainclient.Client{BaseURL: *brain, HTTP: nil}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if verb == "status" {
		tok, err := config.ReadSecret(agentTokenFile(home))
		if err != nil {
			return err
		}
		c.Token = tok
		st, err := c.MemoryStatus(ctx)
		if err != nil {
			return err
		}
		printMemoryStatus(out, st)
		if st.State != "ok" && st.State != "behind" {
			return fmt.Errorf("memory store is %s", st.State)
		}
		return nil
	}
	// The operator token gates the verb, and the brain checks the class
	// again. It proves the file was readable, not that a human ran this.
	tok, err := operatorToken(home, "memory "+verb)
	if err != nil {
		return err
	}
	c.Token = tok
	var res api.MemoryResult
	if verb == "supersede" && by != "" {
		// An accept that names the memory replaced: the brain re-checks it.
		verb, id, act.Supersedes = "accept", by, id
	}
	switch verb {
	case "inbox":
		in, err := c.Inbox(ctx)
		if err != nil {
			return err
		}
		printInbox(out, in)
	case "accept":
		if res, err = c.MemoryAction(ctx, api.MemoryPath+"/"+id+"/accept", act); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s accepted (journal seq %d, tier %s, unattested)", id, res.Seq, res.Tier)
		if act.Supersedes != "" {
			fmt.Fprintf(out, "; %s superseded", act.Supersedes)
		}
		fmt.Fprintln(out)
	case "reject":
		if res, err = c.MemoryAction(ctx, api.MemoryPath+"/"+id+"/reject", act); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s rejected (journal seq %d)\n", id, res.Seq)
	case "merge":
		if res, err = c.MemoryAction(ctx, api.MemoryPath+"/"+id+"/merge", act); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s closed as a duplicate of %s (journal seq %d); %s is unchanged\n", id, act.Into, res.Seq, act.Into)
	case "remember", "supersede":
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
		req.Tags, req.Paths = tags, paths
		if source != "" {
			cwd, _ := os.Getwd()
			if req.Source, err = readSource(ctx, cwd, source); err != nil {
				return err
			}
		}
		if verb == "remember" {
			res, err = c.Remember(ctx, req)
		} else {
			res, err = c.Supersede(ctx, id, req)
		}
		if err != nil {
			return err
		}
		if res.Duplicate {
			fmt.Fprintf(out, "%s already holds this body; nothing written\n", res.ID)
			return nil
		}
		fmt.Fprintf(out, "%s (journal seq %d, tier record, unattested)\n", res.ID, res.Seq)
	case "forget":
		if res, err = c.MemoryAction(ctx, api.MemoryPath+"/"+id+"/forget", act); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s retired (journal seq %d); the content stays until `ultron memory purge`\n", id, res.Seq)
	case "purge":
		if res, err = c.MemoryAction(ctx, api.MemoryPath+"/"+id+"/purge", act); err != nil {
			return err
		}
		fmt.Fprintf(out, "%s purged (journal seq %d); rewritten: %s\n", id, res.Seq, or(strings.Join(res.Files, " "), "no file"))
		fmt.Fprintf(out, "backups: every snapshot of the memory folder taken before %s still holds it.\n"+
			"List them with `ultron backup status` and prune them by hand (docs/operations.md#prune-and-restore).\n",
			time.Now().UTC().Format(time.RFC3339))
	case "replay":
		if res, err = c.MemoryAction(ctx, api.MemoryReplayPath, act); err != nil {
			return err
		}
		fmt.Fprintf(out, "replayed %d journal lines; row hash %s\n", res.Count, res.RowHash)
	case "export":
		if res, err = c.MemoryAction(ctx, api.MemoryExportPath, act); err != nil {
			return err
		}
		fmt.Fprintf(out, "exported %d memories; row hash %s\n", res.Count, res.RowHash)
	case "import":
		if res, err = c.MemoryAction(ctx, api.MemoryImportPath, act); err != nil {
			return err
		}
		fmt.Fprintf(out, "imported %d memories; row hash %s\n", res.Count, res.RowHash)
	}
	return nil
}

// inboxArgs checks what an inbox verb needs before any token is read. Ids
// go into a URL path, so they are checked here and again by the brain.
func inboxArgs(fl *flag.FlagSet, verb, by string, act api.MemoryAction) error {
	switch verb {
	case "supersede":
		var other, tier bool
		fl.Visit(func(f *flag.Flag) {
			tier = tier || f.Name == "tier"
			other = other || (f.Name != "by" && f.Name != "tier" && f.Name != "brain")
		})
		switch {
		case by == "" && tier:
			return errors.New("memory supersede: --tier goes with --by")
		case by == "":
			return nil
		case other:
			return errors.New("memory supersede: --by takes the proposal as it is; drop the remember flags")
		case !domain.ValidMemoryID(by):
			return errors.New("memory supersede: --by wants a mem_<ULID> id")
		}
	case "reject":
		if strings.TrimSpace(act.Reason) == "" {
			return errors.New("memory reject: --reason is required")
		}
	case "merge":
		if !domain.ValidMemoryID(act.Into) {
			return errors.New("memory merge: --into wants a mem_<ULID> id")
		}
	}
	return nil
}

// printInbox prints one line per proposal and one per link it claims.
// Titles are a proposer's text: one line, controls spaced out.
func printInbox(out io.Writer, in api.Inbox) {
	fmt.Fprintf(out, "proposed (%d)\n", len(in.Proposals))
	for _, p := range in.Proposals {
		marks := ""
		if p.Suspicious {
			marks += " [suspicious]"
		}
		if p.NonEnglish {
			marks += " [non-english]"
		}
		fmt.Fprintf(out, "  %s  %s  %s  origin %s  %dd%s  %s\n", p.ID, p.Kind, p.Project, p.Origin, p.AgeDays, marks, scanner.OneLine(p.Title, 120))
		for _, l := range p.Links {
			where := "same scope"
			switch {
			case l.Status == "missing":
				where = "gone"
			case !l.SameScope:
				where = "another scope"
			}
			fmt.Fprintf(out, "      claims %s %s (%s, %s)\n", l.Kind, l.To, l.Status, where)
		}
	}
	fmt.Fprintf(out, "unattested above record (%d)\n", len(in.Unattested))
	for _, m := range in.Unattested {
		fmt.Fprintf(out, "  %s  %s  %s  tier %s  origin %s  %s\n", m.ID, m.Kind, m.Project, m.Tier, m.Origin, scanner.OneLine(m.Title, 120))
	}
}

func readBody(path string, stdin io.Reader) ([]byte, error) {
	const max = 64 << 10
	var r io.Reader = stdin
	if path != "-" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		r = f
	}
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err == nil && len(b) > max {
		err = errors.New("memory: body over 64 KiB")
	}
	return b, err
}

func printMemoryStatus(out io.Writer, st api.MemoryStatus) {
	fmt.Fprintf(out, "state     %s", st.State)
	if st.Reason != "" {
		fmt.Fprintf(out, " (%s)", st.Reason)
	}
	fmt.Fprintf(out, "\njournal   seq %d  head %s\ndatabase  seq %d  head %s\nrows      %d  hash %s\n",
		st.JournalSeq, or(st.JournalSum, "-"), st.DBSeq, or(st.DBSum, "-"), st.Rows, st.RowHash)
}

// memoryCheck is `ultron doctor --memory`. It verifies the chain from the
// files itself, then holds it against the head the database keeps: the brain's
// own word for its journal is not taken.
func memoryCheck(ctx context.Context, home, brain string, out io.Writer) error {
	dir := filepath.Join(config.MemoryDir(os.Getenv, home), "journal")
	lines, err := journal.Read(dir)
	var tail *journal.TailError
	if errors.As(err, &tail) {
		// The brain may be mid-append: one more look before calling it torn.
		time.Sleep(250 * time.Millisecond)
		lines, err = journal.Read(dir)
	}
	var seq int64
	var sum string
	if n := len(lines); n > 0 {
		seq, sum = lines[n-1].Seq, lines[n-1].Sum
	}
	fmt.Fprintf(out, "journal   %d lines verified, head %s\n", seq, or(sum, "-"))
	if torn, _ := journal.Torn(dir); len(torn) > 0 {
		fmt.Fprintf(out, "torn      %d last line(s) a crash cut, not in the database and set aside: %s\n", len(torn), strings.Join(torn, ", "))
	}
	if err != nil {
		return err
	}
	tok, err := config.ReadSecret(agentTokenFile(home))
	if err != nil {
		return fmt.Errorf("chain ok, not compared with the database: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	st, err := (&brainclient.Client{BaseURL: brain, Token: tok}).MemoryStatus(ctx)
	if err != nil {
		return fmt.Errorf("chain ok, not compared with the database: %w", err)
	}
	fmt.Fprintf(out, "database  seq %d, head %s, %d rows, row hash %s\n", st.DBSeq, or(st.DBSum, "-"), st.Rows, st.RowHash)
	switch {
	case st.State == "unavailable":
		return errors.New("memory: " + st.Reason)
	case st.DBSeq > seq:
		return fmt.Errorf("memory: journal truncated: it ends at seq %d, the database is at seq %d", seq, st.DBSeq)
	case st.DBSeq > 0 && lines[st.DBSeq-1].Sum != st.DBSum:
		return fmt.Errorf("memory: journal diverged: the line at seq %d has another sum than the database's head", st.DBSeq)
	case st.JournalSeq != seq || st.JournalSum != sum:
		return fmt.Errorf("memory: the brain reads another journal (its head is seq %d); check ULTRON_MEMORY_DIR", st.JournalSeq)
	case st.DBSeq < seq:
		fmt.Fprintf(out, "behind    %d journal lines not yet in the database; the next write or start applies them\n", seq-st.DBSeq)
		fmt.Fprintln(out, "rows      not compared with the journal until the database has every line")
		fmt.Fprintln(out, "memory ok")
		return nil
	}
	// The heads agree; the rows may still not be what the journal makes.
	v, err := (&brainclient.Client{BaseURL: brain, Token: tok}).MemoryVerify(ctx)
	switch {
	case err != nil:
		return fmt.Errorf("heads agree, rows not compared with the journal: %w", err)
	case v.State == "diverged":
		return fmt.Errorf("memory: rows diverged from the journal, first at %s (journal row hash %s, database %s); `ultron memory replay` rebuilds the rows from the journal",
			or(v.First, "the row hash"), v.RowHash, v.DBRowHash)
	case v.State != "ok":
		return fmt.Errorf("memory: rows not compared with the journal (%s): %s", v.State, v.Reason)
	}
	fmt.Fprintf(out, "rows      %d rows match a replay of the journal\n", v.Rows)
	fmt.Fprintln(out, "memory ok")
	return nil
}
