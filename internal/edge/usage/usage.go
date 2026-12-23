// Package usage tails Claude Code transcripts and ships per-API-call token
// usage. Only the fields of api.UsageRow leave a transcript: no text, no tool
// input or output, no path. Byte cursors per file live in a local state file
// (paths never leave the host); the brain dedups on message id, so a missing
// state file costs a rescan, never a double count. An unreadable one starts
// every transcript at its current size: no backfill.
package usage

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/DanielSilva33/ultron/internal/api"
	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/edge"
	"github.com/DanielSilva33/ultron/internal/edge/attr"
)

// Sender is the part of brainclient the adapter uses.
type Sender interface {
	SendUsage(ctx context.Context, rows []api.UsageRow) (api.UsageResponse, error)
}

type Adapter struct {
	Root       string // ~/.claude/projects
	StatePath  string // cursor file, 0600
	Client     Sender
	Log        *slog.Logger
	Poll       time.Duration // zero means 2 s
	MaxBackoff time.Duration // zero means 30 s
	MaxLine    int           // zero means 16 MiB
	// Policy returns the roots and tiers the hook applies (config.LoadHook),
	// read once per sweep. Nil or an error ships nothing.
	Policy func() (roots []string, pol domain.Policy, err error)

	cursors map[string]int64
	attrs   map[string]*attr.File // per-file attribution state, at most maxAttrFiles
	used    map[string]uint64     // last use of each attrs entry, for LRU eviction
	tick    uint64
	tails   map[string]int64  // file size when only a partial line was left
	cwds    map[string]string // last cwd seen per file, for lines without one
	off     map[string]bool   // touched an off project: cursor saved under offKey only
	hashed  map[string]int64  // off cursors read from disk, by offKey
	fresh   bool              // the state file was unreadable: skip what exists
}

// offKey names an off transcript's cursor in the state file without its
// path. A path is absolute, so it never collides with this prefix.
func offKey(path string) string {
	h := sha256.Sum256([]byte(path))
	return "sha256:" + hex.EncodeToString(h[:])
}

// Run polls until ctx ends and returns nil on a clean shutdown. Brain errors
// are logged and retried with backoff.
func (a *Adapter) Run(ctx context.Context) error {
	if err := a.load(); err != nil {
		return err
	}
	poll, maxBackoff := a.Poll, a.MaxBackoff
	if poll == 0 {
		poll = 2 * time.Second
	}
	if maxBackoff == 0 {
		maxBackoff = 30 * time.Second
	}
	backoff, down := time.Duration(0), false
	for {
		err := a.Sweep(ctx)
		wait := poll
		switch {
		case ctx.Err() != nil:
			return nil
		case err != nil:
			backoff = min(max(2*backoff, poll), maxBackoff)
			wait = backoff
			if !down {
				a.Log.Warn("usage_ship_failed", "error", err.Error())
				down = true
			}
		default:
			if down {
				a.Log.Info("usage_caught_up")
			}
			backoff, down = 0, false
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// Sweep ships the new complete lines of every transcript once. A file that
// fails keeps its cursor and is retried next sweep; the others still ship.
func (a *Adapter) Sweep(ctx context.Context) error {
	if a.cursors == nil {
		if err := a.load(); err != nil {
			return err
		}
	}
	if a.Policy == nil {
		return errors.New("usage: no tier policy, nothing ships")
	}
	roots, pol, err := a.Policy()
	if err != nil {
		return fmt.Errorf("usage: tier policy: %w", err)
	}
	roots = edge.ExpandRoots(roots)
	tiers := map[string]domain.Tier{}
	tier := func(cwd string) domain.Tier {
		t, ok := tiers[cwd]
		if !ok {
			t = edge.ResolveProject(cwd, roots, pol).Tier
			tiers[cwd] = t
		}
		return t
	}
	var files []string
	partial := false
	err = filepath.WalkDir(a.Root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			partial = true // an absent Root is a partial walk too: nothing is pruned
			if p == a.Root && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return nil // a vanished or unreadable entry is skipped, not fatal
		}
		if d.Type().IsRegular() && strings.HasSuffix(p, ".jsonl") {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return err
	}
	var errs []error
	if a.reconcile(files, partial) {
		if err := a.save(); err != nil {
			errs = append(errs, err)
		}
	}
	for _, f := range files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := a.shipFile(ctx, f, tier); err != nil {
			errs = append(errs, err) // keep going: one stuck file must not stall the rest
		}
	}
	return errors.Join(errs...)
}

func (a *Adapter) shipFile(ctx context.Context, path string, tier func(cwd string) domain.Tier) error {
	fi, err := os.Stat(path)
	if err != nil {
		return nil
	}
	from, ok := a.cursors[path]
	if n, hashed := a.hashed[offKey(path)]; !ok && hashed {
		from = n
		a.off[path] = true // once off, the path stays out of the state file
	}
	if fi.Size() < from { // rewritten in place: start over, the brain dedups
		from = 0
	}
	if fi.Size() == from || fi.Size() == a.tails[path] {
		return nil
	}
	att := a.attrFor(path, tier)
	res, err := readUsage(path, from, cmp.Or(a.MaxLine, defaultMaxLine), a.cwds[path], tier, att)
	if err != nil {
		return pathless(err)
	}
	if res.openErr != nil { // the cursor stays; retried once the file grows
		a.Log.Warn("usage_transcript_unreadable", "error", res.openErr.Error())
	}
	if res.skipped > 0 {
		a.Log.Warn("usage_lines_skipped", "count", res.skipped)
	}
	if res.noCwd > 0 {
		a.Log.Warn("usage_rows_without_cwd", "count", res.noCwd)
	}
	logDegraded(a.Log, res)
	rows, dropped, noCtx := sendable(res.rows)
	if dropped > 0 {
		a.Log.Warn("usage_rows_dropped", "count", dropped)
	}
	if noCtx > 0 {
		a.Log.Warn("usage_ctx_dropped", "count", noCtx)
	}
	if _, err := sendRows(ctx, a.Client, rows, a.Log); err != nil {
		return err
	}
	if res.end == from { // only a partial line: do not look again until the file grows
		a.tails[path] = fi.Size()
		return nil
	}
	delete(a.tails, path)
	a.cursors[path] = res.end
	a.cwds[path] = res.cwd
	if res.off {
		a.off[path] = true
	}
	return a.save()
}

// sendRows ships rows in batches and returns how many the brain inserted.
func sendRows(ctx context.Context, c Sender, rows []api.UsageRow, log *slog.Logger) (int, error) {
	accepted := 0
	for len(rows) > 0 {
		n := min(len(rows), api.MaxUsageRows)
		out, err := c.SendUsage(ctx, rows[:n])
		if err != nil {
			return accepted, err
		}
		accepted += out.Accepted
		if len(out.Rejected) > 0 && log != nil {
			log.Warn("usage_rows_rejected", "count", len(out.Rejected), "reason", out.Rejected[0].Reason)
		}
		rows = rows[n:]
	}
	return accepted, nil
}

// ShipTranscript sends one whole transcript's usage once, through the reader
// Sweep uses, and keeps no cursor: the brain dedups on message id, so a file
// already shipped costs requests, never a double count. It returns the rows
// sent and how many of them the brain inserted.
func ShipTranscript(ctx context.Context, c Sender, path string, maxLine int, tier func(cwd string) domain.Tier, log *slog.Logger) (sent, accepted int, err error) {
	res, err := readUsage(path, 0, cmp.Or(maxLine, defaultMaxLine), "", tier, attr.New(tier))
	if err != nil {
		return 0, 0, pathless(err)
	}
	if res.openErr != nil {
		return 0, 0, res.openErr
	}
	if log != nil {
		logDegraded(log, res)
	}
	rows, _, _ := sendable(res.rows)
	accepted, err = sendRows(ctx, c, rows, log)
	return len(rows), accepted, err
}

// pathless drops the transcript path from a file error: Run logs it, and a
// path names the project.
func pathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("usage: transcript %s: %w", pe.Op, pe.Err)
	}
	return err
}

// maxTokens mirrors the brain's per-count bound.
const maxTokens = 1e12

// sendable drops the rows the brain would reject, with the brain's own bounds
// (ident charset, 128/64 lengths, token range), so a bad row is never resent.
func sendable(rows []api.UsageRow) (ok []api.UsageRow, dropped, noCtx int) {
	ok = rows[:0:0]
	for _, r := range rows {
		if r.Ctx != nil && !CtxOf(*r.Ctx).Valid() {
			r.Ctx = nil // the brain would drop it too; the row still ships
			noCtx++
		}
		if !domain.ValidHarnessVersion(r.HarnessVersion) {
			r.HarnessVersion = ""
		}
		if !isIdent(r.MessageID, 128) || !isIdent(r.Model, 64) || !isIdent(r.Session, 128) ||
			r.Agent != "" && !isIdent(r.Agent, 128) {
			dropped++
			continue
		}
		bad := false
		for _, n := range []int64{r.Input, r.Output, r.CacheCreation, r.CacheRead} {
			bad = bad || n < 0 || n > maxTokens
		}
		if s := r.CacheSplit; s != nil && (s.W5m < 0 || s.W1h < 0 || s.W5m > maxTokens || s.W1h > maxTokens) {
			r.CacheSplit = nil // the brain would reject the row; its other counts still ship
		}
		if bad {
			dropped++
			continue
		}
		ok = append(ok, r)
	}
	return ok, dropped, noCtx
}

// wireCtx is the wire form of a domain.Ctx.
func wireCtx(c domain.Ctx) *api.UsageCtx {
	n := c.N
	return &api.UsageCtx{Method: string(c.Method), System: n[0], Tools: n[1], ClaudeMD: n[2], Skills: n[3], Lessons: n[4],
		FileRead: n[5], ToolOutput: n[6], Brief: n[7], Handback: n[8], Assistant: n[9], ResolvedPM: c.ResolvedPM}
}

// CtxOf reads a wire ctx back, the classes in domain.CtxClass order.
func CtxOf(c api.UsageCtx) domain.Ctx {
	return domain.Ctx{Method: domain.CtxMethod(c.Method), N: [...]int64{c.System, c.Tools, c.ClaudeMD, c.Skills,
		c.Lessons, c.FileRead, c.ToolOutput, c.Brief, c.Handback, c.Assistant}, ResolvedPM: c.ResolvedPM}
}

// logDegraded reports the fresh calls a file degraded to none, by reason:
// counts and the call's session/agent ids only.
func logDegraded(log *slog.Logger, res readResult) {
	for _, k := range slices.Sorted(maps.Keys(res.degraded)) {
		log.Warn("usage_attr_degraded", "session", res.degradedAt.Session, "agent", res.degradedAt.Agent, "reason", k, "count", res.degraded[k])
	}
}

// isIdent mirrors the brain's ident check (service/ingest.isIdent).
func isIdent(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._-:[]@/", r)) {
			return false
		}
	}
	return true
}

// line is the allowlist decoded from a transcript line; every other field,
// message content included, is never decoded.
type line struct {
	Type      string `json:"type"`
	Timestamp string `json:"timestamp"`
	SessionID string `json:"sessionId"`
	AgentID   string `json:"agentId"`
	Cwd       string `json:"cwd"`
	Version   string `json:"version"`
	Message   struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			Input         int64           `json:"input_tokens"`
			Output        int64           `json:"output_tokens"`
			CacheCreation int64           `json:"cache_creation_input_tokens"`
			CacheRead     int64           `json:"cache_read_input_tokens"`
			CacheSplit    *api.CacheSplit `json:"cache_creation"`
		} `json:"usage"`
	} `json:"message"`
}

var usageKey = []byte(`"usage"`)

// defaultMaxLine bounds one transcript line (edge.MaxTranscriptLine).
const defaultMaxLine = edge.MaxTranscriptLine

// readResult is what one pass over a file yields.
type readResult struct {
	rows    []api.UsageRow
	end     int64  // just past the last line consumed
	skipped int    // oversized lines
	cwd     string // last cwd seen
	off     bool   // a line resolved to an off project
	noCwd   int    // usage lines dropped with no cwd known
	openErr error  // the transcript could not be opened (a vanished file is not one)

	degraded   map[string]int // fresh calls attributed none, by reason
	degradedAt api.UsageRow   // the first of them, for its ids
}

// maxAttrFiles bounds the transcripts whose attribution state stays in memory.
const maxAttrFiles = 16

// attrFor returns path's attribution state; a new one evicts the least
// recently used, which re-primes from byte 0 if it grows again.
func (a *Adapter) attrFor(path string, tier func(string) domain.Tier) *attr.File {
	a.tick++
	att := a.attrs[path]
	if att == nil {
		if len(a.attrs) >= maxAttrFiles {
			victim := ""
			for k := range a.attrs {
				if victim == "" || a.used[k] < a.used[victim] {
					victim = k
				}
			}
			delete(a.attrs, victim)
			delete(a.used, victim)
		}
		att = attr.New(tier)
		a.attrs[path] = att
	}
	a.used[path] = a.tick
	att.Tier = tier
	return att
}

// readUsage returns one row per message id from the complete lines after
// from. A message is logged once per content block; the largest counts win.
// Each line is judged by its own cwd, else the last one seen (starting at
// cwd): an off project's line is dropped, and so is a line with no cwd.
// att sees every line; one that has not consumed exactly up to from is reset
// and primed from byte 0, since a chain names messages of any age.
func readUsage(path string, from int64, maxLine int, cwd string, tier func(string) domain.Tier, att *attr.File) (readResult, error) {
	res := readResult{end: from, cwd: cwd}
	f, err := os.Open(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			res.openErr = pathless(err)
		}
		return res, nil
	}
	defer f.Close()
	start := from
	if att.Offset != from {
		*att = *attr.New(tier)
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return res, err
	}
	pos := start
	r := bufio.NewReaderSize(f, 64<<10)
	idx := map[string]int{}
	for {
		b, n, skipped, partial, err := edge.ReadLine(r, maxLine)
		if err != nil {
			return readResult{end: from}, err
		}
		if partial && !skipped {
			break // a short trailing partial line waits for its newline
		}
		pos += n
		fresh := pos > from // a priming line only feeds att
		if fresh {
			res.end += n
		}
		if skipped {
			att.Skip()
			att.Offset = pos
			if fresh {
				res.skipped++
			}
			if partial {
				break
			}
			continue
		}
		c := att.Feed(b)
		att.Offset = pos
		if !fresh || !bytes.Contains(b, usageKey) {
			continue
		}
		var l line
		if json.Unmarshal(b, &l) != nil || l.Type != "assistant" || l.Message.Usage == nil ||
			l.Message.ID == "" || l.SessionID == "" || strings.HasPrefix(l.Message.Model, "<") {
			continue
		}
		res.cwd = cmp.Or(l.Cwd, res.cwd)
		if !filepath.IsAbs(res.cwd) {
			res.noCwd++
			continue
		}
		if tier(res.cwd) == domain.TierOff {
			res.off = true
			continue
		}
		u := l.Message.Usage
		row := api.UsageRow{MessageID: l.Message.ID, Model: l.Message.Model, Session: l.SessionID, Agent: l.AgentID,
			TS: l.Timestamp, Input: u.Input, Output: u.Output, CacheCreation: u.CacheCreation, CacheRead: u.CacheRead, CacheSplit: u.CacheSplit}
		if domain.ValidHarnessVersion(l.Version) {
			row.HarnessVersion = l.Version
		}
		if c != nil {
			row.Ctx = wireCtx(*c)
		}
		if i, ok := idx[row.MessageID]; ok {
			p := &res.rows[i]
			p.Ctx = cmp.Or(p.Ctx, row.Ctx)
			p.Input, p.Output = max(p.Input, row.Input), max(p.Output, row.Output)
			p.CacheCreation, p.CacheRead = max(p.CacheCreation, row.CacheCreation), max(p.CacheRead, row.CacheRead)
			p.CacheSplit = maxSplit(p.CacheSplit, row.CacheSplit)
			continue
		}
		if c != nil && c.Method == domain.CtxNone {
			if res.degraded == nil {
				res.degraded, res.degradedAt = map[string]int{}, row
			}
			res.degraded[att.LastMiss()]++
		}
		idx[row.MessageID] = len(res.rows)
		res.rows = append(res.rows, row)
	}
	return res, nil
}

// maxSplit merges a message's block lines: each count only grows.
func maxSplit(a, b *api.CacheSplit) *api.CacheSplit {
	if a == nil || b == nil {
		return cmp.Or(a, b)
	}
	return &api.CacheSplit{W5m: max(a.W5m, b.W5m), W1h: max(a.W1h, b.W1h)}
}

func (a *Adapter) load() error {
	if a.Log == nil {
		a.Log = slog.New(slog.DiscardHandler)
	}
	a.cursors, a.tails, a.cwds, a.off = map[string]int64{}, map[string]int64{}, map[string]string{}, map[string]bool{}
	a.attrs, a.used = map[string]*attr.File{}, map[string]uint64{}
	a.hashed, a.fresh = map[string]int64{}, false
	b, err := os.ReadFile(a.StatePath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // first run: backfill every transcript
	}
	var disk map[string]int64
	if err == nil {
		err = json.Unmarshal(b, &disk)
	}
	if err == nil && disk == nil {
		err = errors.New("not a cursor map")
	}
	for _, n := range disk {
		if err == nil && n < 0 {
			err = fmt.Errorf("negative cursor %d", n)
		}
	}
	if err != nil {
		// Without cursors a rescan would backfill months of transcripts: start
		// every file found at the next sweep at its current size instead.
		a.Log.Warn("usage_state_unreadable", "error", err.Error())
		a.fresh = true
		return nil
	}
	for k, n := range disk {
		if strings.HasPrefix(k, "sha256:") {
			a.hashed[k] = n
		} else {
			a.cursors[k] = n
		}
	}
	return nil
}

// reconcile runs after each walk: after an unreadable state it starts every
// file found at its current size, under offKey since its tier is unknown; it
// then drops the cursors of transcripts gone from a complete walk. It reports
// whether the state changed.
func (a *Adapter) reconcile(files []string, partial bool) bool {
	changed := false
	if a.fresh {
		for _, f := range files {
			if fi, err := os.Stat(f); err == nil {
				a.hashed[offKey(f)] = fi.Size()
			}
		}
		a.fresh, changed = false, true
	}
	if partial {
		return changed
	}
	seen := make(map[string]bool, 2*len(files))
	for _, f := range files {
		seen[f], seen[offKey(f)] = true, true
	}
	pruned := 0
	for _, m := range []map[string]int64{a.cursors, a.hashed, a.tails} {
		for k := range m {
			if !seen[k] {
				delete(m, k)
				pruned++
			}
		}
	}
	for k := range a.cwds {
		if !seen[k] {
			delete(a.cwds, k)
		}
	}
	for k := range a.off {
		if !seen[k] {
			delete(a.off, k)
		}
	}
	for k := range a.attrs {
		if !seen[k] {
			delete(a.attrs, k)
			delete(a.used, k)
		}
	}
	if pruned > 0 {
		a.Log.Info("usage_cursors_pruned", "count", pruned)
	}
	return changed || pruned > 0
}

// save writes the cursors atomically; an off transcript's cursor goes under
// offKey, so the file names no off path and a restart never re-reads it.
func (a *Adapter) save() error {
	keep := make(map[string]int64, len(a.cursors)+len(a.hashed))
	for k, n := range a.hashed {
		keep[k] = n
	}
	for p, n := range a.cursors {
		if a.off[p] {
			keep[offKey(p)] = n
		} else {
			keep[p] = n
		}
	}
	b, err := json.Marshal(keep)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(a.StatePath), 0o700); err != nil {
		return err
	}
	// Chmod resets a .tmp left wider by anything else; Sync makes the rename
	// publish written bytes, never an empty file after a crash.
	tmp := a.StatePath + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	err = f.Chmod(0o600)
	if err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, a.StatePath)
}

// AttributeTranscript reads one whole transcript through the reader Sweep
// uses and returns its rows with their attribution, and the attribution
// state (misses, resolved histogram). Nothing is sent: it backs `ultron doctor --attribution
// --dry-run`.
func AttributeTranscript(path string, maxLine int, tier func(cwd string) domain.Tier) ([]api.UsageRow, *attr.File, error) {
	att := attr.New(tier)
	res, err := readUsage(path, 0, cmp.Or(maxLine, defaultMaxLine), "", tier, att)
	if err != nil {
		return nil, nil, pathless(err)
	}
	if res.openErr != nil {
		return nil, nil, res.openErr
	}
	rows, _, _ := sendable(res.rows)
	return rows, att, nil
}
