package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/DanielSilva33/ultron/internal/domain"
	"github.com/DanielSilva33/ultron/internal/ident"
)

// Projector writes spool batches into host, project, session, agent_run,
// run_event and ingest_cursor. Every statement is idempotent: replaying a
// batch changes no row count and no counter.
type Projector struct {
	Pool  *pgxpool.Pool
	Gauge domain.CtxGauge // the zero value raises no context notice
}

const (
	upsertHost = `INSERT INTO host (id, name, kind, last_seen) VALUES ($1, $1, $2, $3)
ON CONFLICT (id) DO UPDATE SET last_seen = GREATEST(host.last_seen, EXCLUDED.last_seen)`

	ensureCursor = `INSERT INTO ingest_cursor (host_id, file) VALUES ($1, $2) ON CONFLICT DO NOTHING`
	lockCursor   = `SELECT byte_offset FROM ingest_cursor WHERE host_id = $1 AND file = $2 FOR UPDATE`
	advance      = `UPDATE ingest_cursor SET byte_offset = $3, updated_at = now()
WHERE host_id = $1 AND file = $2 AND byte_offset < $3`

	// Discovery: the first event of a slug creates its row. tier mirrors the
	// user's config as of the latest event; a tie keeps the lower tier, so
	// arrival order never matters. An off project sends nothing, so the brain
	// keeps the last tier it saw.
	upsertProject = `INSERT INTO project AS p (slug, tier, host_id, first_seen, last_seen) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (slug) DO UPDATE SET first_seen = LEAST(p.first_seen, EXCLUDED.first_seen),
	last_seen = GREATEST(p.last_seen, EXCLUDED.last_seen),
	tier = CASE WHEN EXCLUDED.last_seen > p.last_seen
		OR (EXCLUDED.last_seen = p.last_seen AND array_position($6::text[], EXCLUDED.tier) < array_position($6::text[], p.tier))
		THEN EXCLUDED.tier ELSE p.tier END`

	projectTiersSQL = `SELECT slug, tier FROM project WHERE slug = ANY($1)`

	// Every writer of agent_run locks its runs in id order: this batch, an
	// item's create (itemRunsSQL) and the reaper. Two of them sharing runs
	// then wait for each other and never deadlock.
	lockRunsSQL = `SELECT FROM agent_run WHERE id = ANY($1) OR session_id = ANY($2) OR project_slug = ANY($3)
ORDER BY id FOR NO KEY UPDATE`

	// A project below the standard tier keeps nothing the standard tier adds
	// (03 tier table): paths, command heads and the scanned one-liners
	// (description, which holds the mark, commit subject, handback). A
	// downgrade (or an older standard event replayed after it) nulls them.
	// The keys go too, so an upgrade back refills the cwd from its next
	// event. The run_event predicate is run_event_standard_idx's.
	purgeProjectPaths = `WITH s AS (
	UPDATE session SET cwd = NULL, repo = NULL, item = NULL, cwd_key = NULL
	WHERE project_slug = $1 AND (cwd IS NOT NULL OR repo IS NOT NULL OR item IS NOT NULL OR cwd_key IS NOT NULL)
), r AS (
	UPDATE agent_run SET cwd = NULL, cwd_key = NULL, handback = NULL, item_ref = NULL, item_id = NULL, item_key = NULL, round = NULL
	WHERE project_slug = $1 AND (cwd IS NOT NULL OR cwd_key IS NOT NULL OR handback IS NOT NULL OR item_key IS NOT NULL)
), e AS (
	UPDATE run_event SET target = NULL, cmd_head = NULL, subject = NULL, description = NULL
	WHERE project_slug = $1 AND (target IS NOT NULL OR cmd_head IS NOT NULL OR subject IS NOT NULL OR description IS NOT NULL)
)
UPDATE project SET root_path = NULL WHERE slug = $1 AND root_path IS NOT NULL`

	// Each attribute moves only for an event whose key (see sessionKey) beats
	// the stored one: latest for model, effort and perm, earliest for source
	// and cwd (repo rides with cwd). SET expressions read the old row.
	// A session's harness is fixed by its first event; the first backend
	// label seen sticks.
	upsertSession = `INSERT INTO session AS s (id, project_slug, host_id, model, effort, perm, source, cwd, repo,
	end_reason, started_at, last_seen, ended_at, model_key, effort_key, perm_key, source_key, cwd_key, harness, backend)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $11, $12, $13, $14, $15, $16, $17, $18, $19)
ON CONFLICT (id) DO UPDATE SET
	backend = COALESCE(s.backend, EXCLUDED.backend),
	model = CASE WHEN EXCLUDED.model_key > COALESCE(s.model_key, '') THEN EXCLUDED.model ELSE s.model END,
	effort = CASE WHEN EXCLUDED.effort_key > COALESCE(s.effort_key, '') THEN EXCLUDED.effort ELSE s.effort END,
	perm = CASE WHEN EXCLUDED.perm_key > COALESCE(s.perm_key, '') THEN EXCLUDED.perm ELSE s.perm END,
	source = CASE WHEN EXCLUDED.source_key < COALESCE(s.source_key, EXCLUDED.source_key || '~') THEN EXCLUDED.source ELSE s.source END,
	cwd = CASE WHEN EXCLUDED.cwd_key < COALESCE(s.cwd_key, EXCLUDED.cwd_key || '~') THEN EXCLUDED.cwd ELSE s.cwd END,
	repo = CASE WHEN EXCLUDED.cwd_key < COALESCE(s.cwd_key, EXCLUDED.cwd_key || '~') THEN EXCLUDED.repo ELSE s.repo END,
	model_key = GREATEST(s.model_key, EXCLUDED.model_key),
	effort_key = GREATEST(s.effort_key, EXCLUDED.effort_key),
	perm_key = GREATEST(s.perm_key, EXCLUDED.perm_key),
	source_key = LEAST(s.source_key, EXCLUDED.source_key),
	cwd_key = LEAST(s.cwd_key, EXCLUDED.cwd_key),
	end_reason = COALESCE(EXCLUDED.end_reason, s.end_reason),
	started_at = LEAST(s.started_at, EXCLUDED.started_at),
	last_seen = GREATEST(s.last_seen, EXCLUDED.last_seen),
	ended_at = GREATEST(s.ended_at, EXCLUDED.ended_at)`

	// A subagent event can arrive before any main-run event; the placeholder
	// status at -infinity loses to every real one. Subagent activity is the
	// session's activity: it keeps the main run live and revives it from
	// killed (the reaper kills running runs only).
	ensureMainRun = `INSERT INTO agent_run AS r (id, session_id, project_slug, host_id, kind, status, status_at, status_event,
	started_at, last_seen, harness, backend)
VALUES ($1, $1, $2, $3, 'main', 'running', '-infinity', '', $4, $4, $5, $6)
ON CONFLICT (id) DO UPDATE SET started_at = LEAST(r.started_at, EXCLUDED.started_at),
	backend = COALESCE(r.backend, EXCLUDED.backend),
	last_seen = GREATEST(r.last_seen, EXCLUDED.last_seen),
	status = CASE WHEN r.status = 'killed' AND EXCLUDED.last_seen > r.last_seen THEN 'running' ELSE r.status END,
	ended_at = CASE WHEN r.status = 'killed' AND EXCLUDED.last_seen > r.last_seen THEN NULL ELSE r.ended_at END`

	// A fork stop needs its main run to exist (run_event FK) and must not
	// touch it: no revive, no status, no last_seen.
	forkMainRun = `INSERT INTO agent_run (id, session_id, project_slug, host_id, kind, status, status_at, status_event,
	started_at, last_seen, harness, backend)
VALUES ($1, $1, $2, $3, 'main', 'running', '-infinity', '', $4, $4, $5, $6)
ON CONFLICT (id) DO NOTHING`

	statusWins = `((EXCLUDED.status_at, EXCLUDED.status_event) > (r.status_at, r.status_event)
		AND NOT (r.status = 'killed' AND EXCLUDED.status = 'running' AND EXCLUDED.status_at <= r.last_seen))`

	// spawned: r is only what its Agent call said of it. The child's first
	// own event decides its project, and with it whether it may keep a label.
	spawned = `(r.kind = 'subagent' AND r.status_at = '-infinity')`

	// Counters move only for rows this statement inserted, so a replayed
	// event is a no-op.
	insertEvent = `WITH ins AS (
	INSERT INTO run_event (event_id, run_id, session_id, project_slug, host_id, ts, type, hook, tool, tool_use,
		subagent, model, effort, duration_ms, in_bytes, out_bytes, exit_code, interrupted, cmd_sha, cmd_len,
		cmd_head, commit_sha, subject, target, description, error_kind, err, hook_us)
	VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20,
		$21, $22, $23, $24, $25, $26, $27, $28)
	ON CONFLICT (event_id) DO NOTHING
	RETURNING run_id, type, hook
), upd AS (
	UPDATE agent_run r SET
		tool_calls = r.tool_calls + (ins.type IN ('tool_post', 'tool_fail', 'commit'))::int,
		tool_failures = r.tool_failures + (ins.type = 'tool_fail')::int,
		compactions = r.compactions + (ins.hook = 'PreCompact')::int
	FROM ins WHERE r.id = ins.run_id
	RETURNING 1
)
SELECT count(*) FROM ins`

	// A tool call still open when its turn (Stop) or run (SubagentStop,
	// SessionEnd) ends reads as denied: a hook deny, a rejected or interrupted
	// prompt, or a lost Post, which the hook cannot tell apart. Not on the
	// next PreToolUse: parallel calls interleave. The event id hashes (run, tool_use) in both
	// statements, so a replay or a PermissionDenied for the same call dedups;
	// the deny: prefix keeps it out of the spool ids (32 hex).
	denyOpenSQL = `WITH ins AS (
	INSERT INTO run_event (event_id, run_id, session_id, project_slug, host_id, ts, type, hook, tool, tool_use,
		subagent, cmd_sha, cmd_len, cmd_head, target, description)
	SELECT DISTINCT ON (p.run_id, p.tool_use) 'deny:' || md5(p.run_id || '/' || p.tool_use), p.run_id, p.session_id,
		p.project_slug, p.host_id, p.ts, $4, $3, p.tool, p.tool_use, p.subagent, p.cmd_sha, p.cmd_len, p.cmd_head, p.target, p.description
	FROM run_event p
	WHERE %s AND p.type = 'tool_pre' AND p.tool_use IS NOT NULL AND p.ts <= $2
		AND NOT EXISTS (SELECT 1 FROM run_event q WHERE q.run_id = p.run_id AND q.tool_use = p.tool_use
			AND q.type IN ('tool_post', 'tool_fail', 'commit', $4))
	ORDER BY p.run_id, p.tool_use, p.ts, p.event_id
	ON CONFLICT (event_id) DO NOTHING
	RETURNING run_id
)
UPDATE agent_run r SET tool_denied = r.tool_denied + c.n
FROM (SELECT run_id, count(*)::int AS n FROM ins GROUP BY run_id) c WHERE r.id = c.run_id`

	// PermissionDenied names the call it denied. The row takes the Pre ts, as
	// on the turn-end path, so the winning path does not move it.
	denyOne = `WITH ins AS (
	INSERT INTO run_event (event_id, run_id, session_id, project_slug, host_id, ts, type, hook, tool, tool_use,
		subagent, cmd_sha, cmd_len, cmd_head, target, description)
	VALUES ('deny:' || md5($1::text || '/' || $2::text), $1, $3, $4, $5,
		COALESCE((SELECT min(ts) FROM run_event WHERE run_id = $1 AND tool_use = $2 AND type = 'tool_pre'), $6),
		$15, $7, $8, $2, $9, $10, $11, $12, $13, $14)
	ON CONFLICT (event_id) DO NOTHING
	RETURNING run_id
)
UPDATE agent_run r SET tool_denied = r.tool_denied + 1 FROM ins WHERE r.id = ins.run_id`
)

var (
	// The status of the latest event by (ts, event_id) wins, whatever the
	// arrival order; model and effort follow the latest event carrying them
	// (keys as in sessionKey). The reaper's 'killed' keeps the last event's
	// (status_at, status_event), so a newer event revives the run; reviving to
	// running also needs ts past last_seen (subagent activity moves it), else
	// the next pass kills again. ended_at belongs to the status: the event
	// that wins sets or clears it, so a woken agent is live again.
	// cwd follows the earliest event carrying one, as session.cwd does.
	// SET expressions read the old row.
	upsertRun = `INSERT INTO agent_run AS r (id, session_id, project_slug, host_id, kind, agent_type, model, effort,
	status, status_at, status_event, handback, started_at, last_seen, ended_at, model_key, effort_key, harness, backend,
	cwd, cwd_key, item_ref, item_key, round, item_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $10, $10, $13, $14, $15, $16, $17, $18, $19,
	$20, $21, $22, (SELECT i.id FROM item i WHERE i.id = $20))
ON CONFLICT (id) DO UPDATE SET` + setRunItem(func(col string) string {
		return "(CASE WHEN " + spawned + " AND NOT " + standardTier("EXCLUDED") + " THEN NULL ELSE " + col + " END)"
	}) + `,
	project_slug = CASE WHEN ` + spawned + ` THEN EXCLUDED.project_slug ELSE r.project_slug END,
	cwd = CASE WHEN EXCLUDED.cwd_key < COALESCE(r.cwd_key, EXCLUDED.cwd_key || '~') THEN EXCLUDED.cwd ELSE r.cwd END,
	cwd_key = LEAST(r.cwd_key, EXCLUDED.cwd_key),
	backend = COALESCE(r.backend, EXCLUDED.backend),
	agent_type = COALESCE(r.agent_type, EXCLUDED.agent_type),
	model = CASE WHEN EXCLUDED.model_key > COALESCE(r.model_key, '') THEN EXCLUDED.model ELSE r.model END,
	effort = CASE WHEN EXCLUDED.effort_key > COALESCE(r.effort_key, '') THEN EXCLUDED.effort ELSE r.effort END,
	model_key = GREATEST(r.model_key, EXCLUDED.model_key),
	effort_key = GREATEST(r.effort_key, EXCLUDED.effort_key),
	status = CASE WHEN ` + statusWins + ` THEN EXCLUDED.status ELSE r.status END,
	status_event = CASE WHEN ` + statusWins + ` THEN EXCLUDED.status_event ELSE r.status_event END,
	status_at = CASE WHEN ` + statusWins + ` THEN EXCLUDED.status_at ELSE r.status_at END,
	handback = COALESCE(EXCLUDED.handback, r.handback),
	started_at = LEAST(r.started_at, EXCLUDED.started_at),
	last_seen = GREATEST(r.last_seen, EXCLUDED.last_seen),
	ended_at = CASE WHEN ` + statusWins + ` THEN EXCLUDED.ended_at ELSE r.ended_at END`

	// An Agent call names its child's item, before or after the child's own
	// first event; the placeholder status loses to every real one. The child
	// may sit in another project than its launcher, below standard. A call
	// that tells its child's end ($12) launches nothing: it only labels.
	spawnRun = `INSERT INTO agent_run AS r (id, session_id, project_slug, host_id, kind, agent_type, status, status_at, status_event,
	started_at, last_seen, harness, backend, item_ref, item_key, round, item_id)
SELECT $1, $2, $3, $4, 'subagent', $5, 'running', '-infinity', '', $6, $6, $7, $8, $9, $10, $11, (SELECT i.id FROM item i WHERE i.id = $9)
WHERE NOT $12::boolean OR EXISTS (SELECT 1 FROM agent_run c WHERE c.id = $1)
ON CONFLICT (id) DO UPDATE SET` + setRunItem(func(col string) string { return col }) + `
WHERE r.kind = 'subagent' AND r.session_id = EXCLUDED.session_id AND ` + standardTier("r")

	// The end of a foreground Agent call ends the child it names, as a
	// SubagentStop would: some never send one. The latest event by (ts, event
	// id) wins here too, so a later event of the child makes it live again.
	// Only a run of the same session and project with an event of its own is
	// ended; none is created. Returns whether there is such a run.
	endChild = `WITH named AS (
	SELECT r.id FROM agent_run r
	WHERE r.id = $1 AND r.session_id = $2 AND r.project_slug = $3 AND r.kind = 'subagent' AND NOT ` + spawned + `
), ended AS (
	UPDATE agent_run r SET status = $6, status_at = $4, status_event = $5, ended_at = $4, last_seen = GREATEST(r.last_seen, $4)
	FROM named WHERE r.id = named.id AND ($4::timestamptz, $5::text) > (r.status_at, r.status_event)
)
SELECT EXISTS (SELECT 1 FROM named)`

	// A child the API stopped is over for its caller too, which hears only
	// "completed": a run ended by its caller's word keeps the failure its own
	// latest event before that word tells. Asked again at each event of the
	// child, so a late one changes it either way.
	settleChild = `WITH told AS (
	SELECT r.id, r.status_at, r.status_event FROM agent_run r JOIN run_event t ON t.event_id = r.status_event
	WHERE r.id = $1 AND r.kind = 'subagent' AND r.status IN ('done', 'limit_hit', 'failed') AND t.run_id <> r.id
), own AS (
	SELECT told.id, CASE WHEN e.type <> $2 THEN 'done' WHEN e.error_kind = 'rate_limit' THEN 'limit_hit' ELSE 'failed' END AS status
	FROM told CROSS JOIN LATERAL (SELECT type, error_kind FROM run_event
		WHERE run_id = told.id AND (ts, event_id) < (told.status_at, told.status_event)
		ORDER BY ts DESC, event_id DESC LIMIT 1) e
)
UPDATE agent_run r SET status = own.status FROM own WHERE r.id = own.id AND r.status <> own.status`

	// A label names the item of a stored run and moves nothing else of it; a
	// run the brain does not hold stays unknown. Labels keep no run_event: it
	// would be a second start of the run, at a time read from a transcript.
	labelRun = `INSERT INTO agent_run AS r (id, session_id, project_slug, host_id, kind, status, status_at, status_event,
	started_at, last_seen, harness, item_ref, item_key, round, item_id)
SELECT s.id, s.session_id, s.project_slug, s.host_id, s.kind, s.status, s.status_at, s.status_event,
	s.started_at, s.last_seen, s.harness, $2, $3, $4, (SELECT i.id FROM item i WHERE i.id = $2)
FROM agent_run s WHERE s.id = $1
ON CONFLICT (id) DO UPDATE SET` + setRunItem(func(col string) string { return col }) + `
WHERE EXCLUDED.item_key < COALESCE(r.item_key, EXCLUDED.item_key || '~') AND ` + standardTier("r")
)

// setRunItem: the lowest item_key names the run's item; item_id follows it,
// and any later event links a row created since. old reads a stored column.
func setRunItem(old func(col string) string) string {
	wins := "EXCLUDED.item_key < COALESCE(" + old("r.item_key") + ", EXCLUDED.item_key || '~')"
	ref := "CASE WHEN " + wins + " THEN EXCLUDED.item_ref ELSE " + old("r.item_ref") + " END"
	return `
	item_ref = ` + ref + `,
	round = CASE WHEN ` + wins + ` THEN EXCLUDED.round ELSE ` + old("r.round") + ` END,
	item_id = (SELECT i.id FROM item i WHERE i.id = ` + ref + `),
	item_key = LEAST(` + old("r.item_key") + `, EXCLUDED.item_key)`
}

// standardTier: the project of row may keep labels and paths.
func standardTier(row string) string {
	return "EXISTS (SELECT 1 FROM project p WHERE p.slug = " + row + ".project_slug AND p.tier IN ('standard', 'full'))"
}

// denyOpen closes one run's open calls (Stop, SubagentStop); denyOpenSession
// closes those of every run of a session at SessionEnd, so a subagent killed
// before its SubagentStop is closed too.
var (
	denyOpen        = fmt.Sprintf(denyOpenSQL, "p.run_id = $1")
	denyOpenSession = fmt.Sprintf(denyOpenSQL, "p.run_id IN (SELECT id FROM agent_run WHERE session_id = $1)")
)

// Project writes one batch in one transaction. A batch that starts past the
// stored cursor is refused with *domain.CursorGapError; one that starts at or
// before it is projected (replay is harmless) and the cursor never moves back.
func (p Projector) Project(ctx context.Context, b domain.SpoolBatch) (domain.IngestResult, error) {
	if b.Labels {
		return p.label(ctx, b)
	}
	var res domain.IngestResult
	err := pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		var seen *time.Time
		for _, e := range b.Events {
			if seen == nil || e.TS.After(*seen) {
				ts := e.TS
				seen = &ts
			}
		}
		if _, err := tx.Exec(ctx, upsertHost, b.Host, b.HostKind, seen); err != nil {
			return fmt.Errorf("host: %w", err)
		}
		if _, err := tx.Exec(ctx, ensureCursor, b.Host, b.File); err != nil {
			return fmt.Errorf("cursor: %w", err)
		}
		var stored int64
		if err := tx.QueryRow(ctx, lockCursor, b.Host, b.File).Scan(&stored); err != nil {
			return fmt.Errorf("cursor: %w", err)
		}
		if b.Offset > stored {
			return &domain.CursorGapError{Cursor: stored}
		}

		touched := projects(b.Events)
		before, err := projectTiers(ctx, tx, touched)
		if err != nil {
			return err
		}
		batch := &pgx.Batch{}
		for _, pr := range touched {
			batch.Queue(upsertProject, pr.slug, string(pr.tier), b.Host, pr.first, pr.last, tierOrder)
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return fmt.Errorf("projects: %w", err)
		}
		downgraded, err := downgradedProjects(ctx, tx, touched, before)
		if err != nil {
			return err
		}
		if err := lockRuns(ctx, tx, b.Events, downgraded); err != nil {
			return err
		}
		batch = &pgx.Batch{}
		var counts []*int
		unknown := map[string]bool{}
		for _, e := range b.Events {
			queueEvent(batch, b.Host, e, &counts, unknown)
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return fmt.Errorf("project events: %w", err)
		}
		if err := purgeProjects(ctx, tx, downgraded); err != nil {
			return err
		}
		for i, c := range counts {
			if *c == 1 {
				res.Accepted++
				res.NewIDs = append(res.NewIDs, b.Events[i].ID)
				if unknown[b.Events[i].ID] {
					res.UnknownEnds++
				}
			} else {
				res.Duplicate++
			}
		}

		if _, err := tx.Exec(ctx, advance, b.Host, b.File, b.End); err != nil {
			return fmt.Errorf("advance cursor: %w", err)
		}
		res.Cursor = max(stored, b.End)
		return nil
	})
	var gap *domain.CursorGapError
	if errors.As(err, &gap) {
		return domain.IngestResult{Cursor: gap.Cursor}, gap
	}
	return res, err
}

// label counts as accepted the runs whose item it set.
func (p Projector) label(ctx context.Context, b domain.SpoolBatch) (domain.IngestResult, error) {
	res := domain.IngestResult{Cursor: b.End}
	err := pgx.BeginFunc(ctx, p.Pool, func(tx pgx.Tx) error {
		if err := lockRuns(ctx, tx, b.Events, nil); err != nil {
			return err
		}
		for _, e := range b.Events {
			item, key, round := runItem(e)
			if item == "" {
				res.Duplicate++
				continue
			}
			tag, err := tx.Exec(ctx, labelRun, e.RunID(), item, key, nz(round))
			if err != nil {
				return fmt.Errorf("label run: %w", err)
			}
			res.Accepted += int(tag.RowsAffected())
			res.Duplicate += 1 - int(tag.RowsAffected())
		}
		return nil
	})
	if err != nil {
		return domain.IngestResult{}, err
	}
	return res, nil
}

// queueEvent notes in unknown the events that told the end of no run.
func queueEvent(batch *pgx.Batch, host string, e domain.SpoolEvent, counts *[]*int, unknown map[string]bool) {
	run := e.RunID()
	if e.Session != "" {
		sub := e.Agent != ""
		var endedAt *time.Time
		var endReason string
		if e.Hook == "SessionEnd" {
			endedAt, endReason = &e.TS, e.Reason
		}
		main := func(s string) any {
			if sub {
				return nil
			}
			return nz(s)
		}
		key := func(vals ...string) any {
			for _, v := range vals {
				if v != "" && !sub {
					return sessionKey(e)
				}
			}
			return nil
		}
		batch.Queue(upsertSession, e.Session, e.Project, host, main(e.Model), main(e.Effort), main(e.Perm),
			main(e.Source), main(e.Cwd), main(e.Repo), nz(endReason), e.TS, endedAt,
			key(e.Model), key(e.Effort), key(e.Perm), key(e.Source), key(e.Cwd, e.Repo),
			harnessOf(e.Harness), nz(string(e.Backend)))
		fork := e.Type == domain.EventForkStop
		switch {
		case fork:
			batch.Queue(forkMainRun, e.Session, e.Project, host, e.TS, harnessOf(e.Harness), nz(string(e.Backend)))
		case sub:
			batch.Queue(ensureMainRun, e.Session, e.Project, host, e.TS, harnessOf(e.Harness), nz(string(e.Backend)))
		}
		kind := "main"
		if sub {
			kind = "subagent"
		}
		var runEnded *time.Time
		if e.Type == domain.EventStop || e.Type == domain.EventBackfillEnd {
			runEnded = &e.TS
		}
		runKey := func(v string) any {
			if v == "" {
				return nil
			}
			return sessionKey(e)
		}
		if !fork {
			item, itemKey, round := runItem(e)
			batch.Queue(upsertRun, run, e.Session, e.Project, host, kind, nz(e.AgentType), nz(e.Model), nz(e.Effort),
				string(domain.StatusAfter(e.Type, e.ErrorKind)), e.TS, e.ID, nz(e.Handback), runEnded,
				runKey(e.Model), runKey(e.Effort), harnessOf(e.Harness), nz(string(e.Backend)), nz(e.Cwd), runKey(e.Cwd),
				nz(item), nz(itemKey), nz(round))
			childItem, childRound := "", ""
			if e.Child != "" && e.Tier.AtLeast(domain.TierStandard) {
				childItem, childRound = ident.AgentItem(e.Desc)
			}
			if childItem != "" {
				batch.Queue(spawnRun, e.Child, e.Session, e.Project, host, nz(e.Subagent), e.TS, harnessOf(e.Harness),
					nz(string(e.Backend)), childItem, itemByAgent+sessionKey(e), nz(childRound), e.ChildDone)
			}
			if e.Child != "" && e.ChildDone {
				batch.Queue(endChild, e.Child, e.Session, e.Project, e.TS, e.ID, string(domain.RunDone)).QueryRow(func(row pgx.Row) error {
					var known bool
					err := row.Scan(&known)
					unknown[e.ID] = !known
					return err
				})
			}
		}
	}
	subagent := e.Subagent
	if e.Type == domain.EventForkStop {
		subagent = e.Agent
	}
	n := new(int)
	*counts = append(*counts, n)
	batch.Queue(insertEvent, e.ID, nz(run), nz(e.Session), nz(e.Project), host, e.TS, string(e.Type), e.Hook,
		nz(e.Tool), nz(e.ToolUse), nz(subagent), nz(e.Model), nz(e.Effort), e.DurationMS, e.InBytes, e.OutBytes,
		e.Exit, e.Interrupt, nz(e.CmdSHA), e.CmdLen, nz(e.CmdHead), nz(e.Commit), nz(e.Subject), nz(e.Target),
		nz(e.Desc), nz(e.ErrorKind), nz(e.Err), e.HookUS).QueryRow(func(row pgx.Row) error { return row.Scan(n) })
	if e.Child != "" && e.ChildDone {
		batch.Queue(settleChild, e.Child, string(domain.EventStopFail))
	}
	if e.Agent != "" {
		batch.Queue(settleChild, e.Agent, string(domain.EventStopFail))
	}
	if run == "" {
		return
	}
	switch {
	case e.Hook == "SessionEnd":
		batch.Queue(denyOpenSession, e.Session, e.TS, e.Hook, string(domain.EventToolDenied))
	case e.Type == domain.EventTurnEnd || e.Type == domain.EventStop:
		batch.Queue(denyOpen, run, e.TS, e.Hook, string(domain.EventToolDenied))
	case e.Hook == "PermissionDenied" && e.ToolUse != "":
		batch.Queue(denyOne, run, e.ToolUse, e.Session, nz(e.Project), host, e.TS, e.Hook, nz(e.Tool), nz(e.Subagent),
			nz(e.CmdSHA), e.CmdLen, nz(e.CmdHead), nz(e.Target), nz(e.Desc), string(domain.EventToolDenied))
	}
}

// Where a run's item comes from, the first letter of its item_key.
const (
	itemByAgent    = "1 " // the Agent call's description
	itemByWorktree = "2 " // the run's own cwd
	itemByCd       = "3 " // the folder a Bash call cds into, for a run whose cwd never moves
)

// runItem is what one event says of its own run's item. A main run answers
// with the folder its session was opened in, an item or not: a later cd, or
// the cwd a compaction reports, is only where the orchestrator's shell sat.
func runItem(e domain.SpoolEvent) (item, key, round string) {
	if !e.Tier.AtLeast(domain.TierStandard) {
		return "", "", ""
	}
	cwdItem := e.Item
	if !ident.IsItemID(cwdItem) {
		cwdItem = ""
	}
	if e.Agent == "" {
		if e.Hook == "SessionStart" && domain.StartNamesItem(e.Source) {
			return cwdItem, itemByWorktree + sessionKey(e), ""
		}
		return "", "", ""
	}
	if e.Hook == "SubagentStart" { // a backfill puts the Agent call's description here
		if item, round = ident.AgentItem(e.Desc); item != "" {
			return item, itemByAgent + sessionKey(e), round
		}
	}
	if cwdItem != "" {
		return cwdItem, itemByWorktree + sessionKey(e), ""
	}
	if e.Tool == "Bash" && e.Cwd == "" {
		if _, item = ident.WorktreeItem(e.Target); item != "" {
			return item, itemByCd + sessionKey(e), ""
		}
	}
	return "", "", ""
}

// harnessOf reads an unstamped event as Claude Code, the only harness that
// predates the field.
func harnessOf(h domain.Harness) string {
	if h == "" {
		return string(domain.HarnessClaudeCode)
	}
	return string(h)
}

func projectTiers(ctx context.Context, tx pgx.Tx, seen []projectSeen) (map[string]domain.Tier, error) {
	slugs := make([]string, len(seen))
	for i, pr := range seen {
		slugs[i] = pr.slug
	}
	rows, err := tx.Query(ctx, projectTiersSQL, slugs)
	if err != nil {
		return nil, fmt.Errorf("project tiers: %w", err)
	}
	out := map[string]domain.Tier{}
	for rows.Next() {
		var slug, tier string
		if err := rows.Scan(&slug, &tier); err != nil {
			return nil, err
		}
		out[slug] = domain.Tier(tier)
	}
	return out, rows.Err()
}

// downgradedProjects are those the batch leaves below standard that either
// were at least standard before it or carry a standard event in it. A steady
// telemetry project never pays the purge's scan.
func downgradedProjects(ctx context.Context, tx pgx.Tx, seen []projectSeen, before map[string]domain.Tier) (out []string, err error) {
	after, err := projectTiers(ctx, tx, seen)
	if err != nil {
		return nil, err
	}
	for _, pr := range seen {
		if !after[pr.slug].AtLeast(domain.TierStandard) && (before[pr.slug].AtLeast(domain.TierStandard) || pr.paths) {
			out = append(out, pr.slug)
		}
	}
	return out, nil
}

func purgeProjects(ctx context.Context, tx pgx.Tx, slugs []string) error {
	for _, slug := range slugs {
		if _, err := tx.Exec(ctx, purgeProjectPaths, slug); err != nil {
			return fmt.Errorf("purge %s paths: %w", slug, err)
		}
	}
	return nil
}

// lockRuns locks the stored runs the batch may write: those its events name,
// every run of a session that ends, every run of a project it purges.
func lockRuns(ctx context.Context, tx pgx.Tx, evs []domain.SpoolEvent, purged []string) error {
	var ids, ended []string
	for _, e := range evs {
		for _, id := range []string{e.Session, e.Agent, e.Child} {
			if id != "" {
				ids = append(ids, id)
			}
		}
		if e.Hook == "SessionEnd" {
			ended = append(ended, e.Session)
		}
	}
	if _, err := tx.Exec(ctx, lockRunsSQL, ids, ended, purged); err != nil {
		return fmt.Errorf("lock runs: %w", err)
	}
	return nil
}

// tierOrder ranks tiers for the tie-break in upsertProject.
var tierOrder = []string{string(domain.TierOff), string(domain.TierTelemetry), string(domain.TierStandard), string(domain.TierFull)}

// sessionKey orders events by (ts, id) as a "C"-collated string: fixed-width
// UTC time, then the event id.
func sessionKey(e domain.SpoolEvent) string {
	return e.TS.UTC().Format("2006-01-02T15:04:05.000000000") + " " + e.ID
}

type projectSeen struct {
	slug        string
	tier        domain.Tier
	first, last time.Time
	paths       bool // an event of the batch was at least standard
}

// projects returns one row per slug, sorted by slug: every transaction locks
// project rows in the same order, so concurrent hosts cannot deadlock.
func projects(evs []domain.SpoolEvent) []projectSeen {
	idx := map[string]int{}
	var out []projectSeen
	for _, e := range evs {
		if e.Project == "" {
			continue
		}
		i, ok := idx[e.Project]
		if !ok {
			idx[e.Project] = len(out)
			out = append(out, projectSeen{e.Project, e.Tier, e.TS, e.TS, e.Tier.AtLeast(domain.TierStandard)})
			continue
		}
		out[i].paths = out[i].paths || e.Tier.AtLeast(domain.TierStandard)
		if e.TS.Before(out[i].first) {
			out[i].first = e.TS
		}
		if e.TS.After(out[i].last) || e.TS.Equal(out[i].last) && !e.Tier.AtLeast(out[i].tier) {
			out[i].last, out[i].tier = e.TS, e.Tier
		}
	}
	slices.SortFunc(out, func(a, b projectSeen) int { return strings.Compare(a.slug, b.slug) })
	return out
}

func nz(s string) any {
	if s == "" {
		return nil
	}
	return s
}
