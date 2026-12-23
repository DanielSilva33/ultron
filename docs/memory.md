# Memory and search

What Ultron remembers, how you search it, and what it keeps of your documents and conversations, for the person who uses it.

## Memory

Memories are born in Ultron. The **journal** is the truth and the `memory`, `memory_link` and `memory_journal_head` tables are its projection (migration 0018).

The owner's verbs (operator token; `status` and `doctor --memory` take the agent token):

```sh
ultron memory remember --kind lesson --scope project:demo-app --title "Gate from the worktree" \
  --body "Run the gate from the item worktree." --run <run id> --source README.md:L1-L9
ultron memory supersede <id> --body "..."
ultron memory forget <id> [--reason R]
ultron memory purge <id> [--reason R]
ultron memory replay [--force]
ultron memory export
ultron memory import
ultron memory status
ultron memory inbox
ultron memory accept <id> [--tier record|curated]
ultron memory reject <id> --reason R
ultron memory merge <id> --into <id>
ultron memory supersede <id> --by <proposal> [--tier T]
ultron doctor --memory
```

- `supersede --body` is the only edit: a new memory replaces `<id>`, which stays as history.
- `forget` leaves a tombstone: status retired, the content stays. `purge` erases the content from the journal, the tables and the export.
- `replay` rebuilds the tables from the journal. `export` writes the export folder, and `import` restores an empty store from that folder alone.
- `status` prints the journal head, the database head and the row hash.
- `inbox` lists the proposals, oldest first, with the links they claim, and unattested promotions.
- `accept` makes a proposal an active memory (default record), and `supersede --by` is an accept that replaces `<id>` with the proposal. `reject` closes it; the reason stays in the journal. `merge` closes it as a duplicate of an active memory, which is not changed.
- `doctor --memory` verifies the chain from the files, then the database head, then the rows against a replay.

An agent's verbs (agent token; `--operator`, at a terminal only, uses the operator's):

```sh
ultron memory propose --kind lesson --scope project:demo-app --title "Gate from the worktree" \
  --body "Run the gate from the item worktree." [--source FILE[:La-Lb]] [--supersedes <id>] [--run <run id>]
ultron memory flag <id> stale|wrong|duplicate [--note N] [--project P]
```

`--run` takes the id of any run, a main session's too. Of a session's UUID the first eight characters are kept, as a whole one looks like a vendor's token.

### How it is kept

- **Paths** (both belong in a backup set): `$ULTRON_HOME/memory/journal/<YYYY-MM>.jsonl` (0600, plus `LOCK` and `WRITER`) and `$ULTRON_HOME/memory/export/<scope>/<kind>/<id>-<slug>.md`. `ULTRON_MEMORY_DIR` moves the folder. The compose brain needs it mounted read-write at the path its `ULTRON_MEMORY_DIR` names; without the mount it logs `memory_store_unavailable`, keeps serving and refuses memory writes. On Linux, Docker creates a missing bind source owned by root, which the brain (uid 65532) cannot write: create it first with `sudo install -d -o 65532 -g 65532 -m 0700 "$ULTRON_HOME/memory"`. The brain's files are then 0600 to uid 65532, so a host `ultron doctor --memory` cannot read them unless it runs as that uid. Docker Desktop on macOS maps the owner to you and needs neither step.
- **One writer**: the brain holds `journal/LOCK` (flock) and names itself in `journal/WRITER` (host, pid, `host` or `container`), its mtime moved every 10 s with the holder's clock, and removed on a clean stop. flock does not reliably cross a bind mount, so a writer that finds a `WRITER` of another host or kind watches it for 25 s: if it moves, the claim is refused with `held by another writer`; only one that stands still is taken over. The mtime's age is never compared with the local clock, so a VM clock behind or ahead of the host cannot make a live holder look dead. A writer whose `WRITER` was replaced or removed closes its journal and drops flock at its next append, import or redacted file. The brain checks its claim before every write, so that write opens the journal again on what is there now, peer lines included, and goes through once the peer has stopped; while the peer still beats it is refused with `held by another writer`. After a crash the claim is taken over 25 s after the next start meets it; a `WRITER` from a backup is stale on restore. Cross-kernel single-writer is best-effort: a writer frozen between its claim check and its write (a paused VM) can still write once after a peer took over. Nothing is lost silently: the chain check before every write and the database head catch the fork, and memory writes then stay refused until a manual repair.
- **Write order**: gates (secret scanner on every text field, then shape and caps) → journal append and fsync → one transaction that applies the line and moves `memory_journal_head`. A failed transaction leaves a durable line that the next write or start applies, once. A refused write leaves nothing. The same body already active in a scope and kind returns that memory and writes nothing, so a retry is safe.
- **Journal line**: `{seq, ts, op, id, ref, by, salt, rec, prev, sum}`. `sum` is a SHA-256 over the header fields and a salted digest of `rec`, chained through `prev` across every month file. There is no key: the chain shows truncation, corruption and naive edits, and the head the database keeps is the second witness.
- **Checks**: the brain verifies the whole chain on start and keeps a checkpoint of it, never the lines: the head, the purged ids and each file's size, mtime, ctime and inode. Before every write and on `status` it compares the files with the checkpoint and reads the whole chain again only when one of them moved, so a truncated, edited or swapped file is reported within a fraction of a second, whatever its age: by the first call after the brain's mount shows the change (a host edit reaches a Docker Desktop bind mount in 10 to 35 ms, its ctime up to 20 ms later). `verify` makes the same comparison and then, when the two heads agree, reads the whole chain anyway to replay it: it is the one full read a running, idle brain makes. An edit that moves none of the four (a raw device write, or a clock set back so ctime repeats) waits for the next read of the chain: a start, a `verify`, a `replay`, a purge, or a write that finds lines to apply. A replay and a verify stream the lines one at a time; a purge holds one month file while it rewrites it, checks the files against the checkpoint before each rename and reads the chain again when it is done, so the writer never takes a file as verified on a stat alone (an append compares the whole mark of the file it holds open, not only its size). `status` and `doctor --memory` report `broken` (a bad line or a tail cut mid-line, with file and byte offset), `truncated` (the journal ends before the database's seq) or `diverged` (another sum at that seq). In any of them writes are refused, and `replay` never runs on a broken chain, but for the one torn tail described next; on a truncated or diverged one it runs only with `--force`, which takes the journal and drops what only the database held. A tail cut mid-line, what a crash in the middle of an append leaves, is mended by the next start, write or `replay`, when it is all that is wrong and the database's head is on the chain at or before the last whole line, so the database does not hold that line: its bytes go to `journal/torn-<YYYY-MM>-<offset>-<hash>.part` (0600, synced before the cut), the brain logs `memory_torn_line_set_aside`, and `doctor --memory` names the file. What that line did is not in the database: a new memory is in no search, and one that it was to forget, purge, accept or replace is as it was before. Mostly nobody was told that the line is stored; somebody may have been, when the brain answered that it waits for the database, or when the database was put back from an older dump. Read the `op` in the file, do it again if you want it, then delete the file. In any other case, a database that does not answer included, nothing is cut and memory writes stay refused. With the database at or past the torn line, put the month file back from a backup that ends with it. With none, cut the file back to the reported offset by hand, start the brain again, then `replay --force`: the memories that only the database held are lost. The head only proves which lines were applied, so `doctor --memory` also asks the brain to verify the rows (`GET /v1/memory/verify`, read capability): it replays the whole journal in a transaction that always rolls back and names the first row and field that differ (`<id>: tier`, a name and never a value); exit 1, and `memory replay` rebuilds the rows. Flags are not part of that comparison. The chain has no key, so a start, a replay and verify all refuse a memory record that is attested or above the `record` tier: no writer makes one (an accept line raises a tier), so such a line was appended by hand. They refuse as well a record whose status, tier or pin its op never writes: `remember` and `supersede` carry an active record of the `record` tier, `propose` an unpinned proposal in `quarantined`, `import` an unpinned record in the tier of its status. An accept line promotes any proposed row, so a pinned record journaled as proposed under another op would otherwise come out pinned and curated. A write is checked against the same rules before it is journaled, so a refusal leaves no line.

### Trust, forget and export

- **Trust**: every write needs the operator token, checked on the route and again in the service. A bearer token proves a class, not a person, so a write is recorded with `author_principal: class:operator`, `attested: false` and tier `record` (searchable, never instruction-bearing). Nothing can set `attested` yet. Identity, content, origin and provenance columns are immutable in the table (a trigger `ultron_app` cannot drop).
- **Forget and purge**: `forget` hides; the content stays in the journal, the row and the export. `purge` appends a purge line, then replaces every earlier record of that id, in place, by its digest and drops the salt. No `sum` or `seq` changes, so later files and old snapshots still verify; a crash in between is finished by the next start. The row and the export file are deleted. A memory the purged one had superseded stays superseded, by nothing. A redaction or export removal that fails after the purge line is written is redone by the next write. What a purge does not erase: the purge `reason` stays in the journal for good (it is secret-scanned, so keep personal data out of it); a line that a crash cut stays readable in its `torn-*.part` until you delete that file; a memory that superseded the purged one keeps its own body (purge it too if it repeats the content); the id, time, op and author of every purged line stay visible; Postgres keeps the deleted rows in dead tuples and WAL until `VACUUM` reclaims them. **Backups taken before the purge, or while a `torn-*.part` with it is there, still hold the content and its salt**, so the record is readable there: prune those snapshots by hand ([Prune and restore](operations.md#prune-and-restore)). **A purge of a harvested memory leaves the turn you typed**, which `search --turns` still finds: erase that one too with `ultron turns purge --session ID`, the session that `ultron memory undo` shows beside the row's batch. The purge wants the whole id. A batch with `turns=0` (its pass broke off) shows the first eight characters only: the transcript's file name has the rest (`ls ~/.claude/projects/*/<those eight>*.jsonl`).
- **Export and import**: one file per memory of any status, frontmatter as `key: <JSON value>` lines plus `body_sha256`, then the body. `import` is a restore: it refuses a store that holds any line or row, runs every file through the same gates and writes the whole journal in one rename. The folder is plain files, so what a file says about authority is a claim: every imported row is origin `import`, written by the importing class, `attested` false, unpinned and tier `record` at most (a restore therefore drops every promotion and every pin, and no verb puts either back on an existing memory: only a proposal is promoted, by `accept`, and a pin is set only as a memory is written, by `remember --pinned` or by `supersede <id> --pinned` with a changed body); a proposal or a rejection comes back `quarantined`, so the inbox survives a restore, and `accept` refuses a proposal whose scope is not `project:<slug>` (only an edited file can hold one; reject it) or whose project is not registered on this brain (409; work from that project's folder once, or reject it); the injection lint runs again. The origin the file named is kept in `claimed_origin` (migration 0023, immutable), a display field nothing reads for authority. `source_*` and the anchor are kept as the file gives them, and are claims too. The row hash (canonical JSON of every row in id order, without `seq` and usage counters) therefore changes on the first import and is stable from then on: the export of an imported store imports to the same hash. Flags are not exported: a restore from the export alone loses `memory_review` (the journal keeps it).
- **Sources**: `--source FILE[:La-Lb]` makes the edge send the file's repository path, its bytes (up to 512 KiB) and the raw HEAD commit object; the brain stores `path@sha1(commit object)[:La-Lb]` and `anchor_hash = sha256(file)` and keeps neither byte string. No request carries a sha or a hash, so no caller-chosen hex reaches the journal unscanned. SHA-1 repositories only; an env file is never a source.

### Proposals and the inbox

- **Proposals** (`propose`): stored with status `proposed`, tier `quarantined`, `attested` false; origin and author come from the token class, and a request naming origin, tier, status, attested or author is refused (`invalid`). They stay out of search and get. Gates, in order, before the journal: secret scanner (every field, scope included), control, bidi and format characters such as a zero width space (`control_chars`), size caps (`too_long`), language (`non_english`: rewrite in English), shape and scope (`invalid`; `scope`: only `project:<slug>` of a registered project, one the brain has seen events from), exact duplicate in scope and kind among proposed and active (answers its id with `duplicate`, bumps its hits, writes nothing), near-duplicate (one normalised body holds the other, at least 40 characters: stored with a `duplicate_of` link), rate limit (`rate_limited`), injection lint over every field, any Unicode space read as a space (instruction overrides, a pipe to a shell, a base64 run of 200+ characters: stored with `suspicious`, which `ultron_app` cannot clear). A high-entropy base64 run is refused earlier, as a secret.
- **Inbox** (`inbox`, `accept`, `reject`, `merge`, `supersede --by`): the curate capability, so an agent or edge token gets 403 on the list and on every verb, and the CLI checks the operator token against the brain's hashes first. One journal line per decision (`accept`, `reject`, `merge`, `expire`), so a replay rebuilds the same rows. **Authority**: a decision is the curating class's and nothing else is read; a proposal's `origin` is only the token class that wrote it. `accept` lands in `record` or `curated`, never higher, and no verb takes a scope: a proposal stays in its project, so nothing is promoted to `shared` or `global` (those are written by `remember` only). A bearer token proves a class, not a person: every decision is stored `attested` false, which `ultron_app` cannot change, and `inbox` lists each active memory above `record` under "unattested". **Links**: a `supersedes` or `duplicate_of` link on a proposal is the proposer's claim, shown with the target's status and never followed; a proposal that claims to supersede is accepted only by `supersede <that id> --by <proposal>`, and accept, merge and supersede re-check the target at decision time (it exists, is active, is in the proposal's scope). Rejected, merged and expired proposals all end in status `rejected`; the reason is in the journal. **Expiry**: the brain closes a proposal recorded more than 30 days ago (journal op `expire`, by `brain`), in a pass at start and then hourly; a second pass finds nothing.
- **Rate limit**: proposals and flags together, 3 per run, 10 per project per UTC day and, for an agent token, 30 per UTC day across every project, counted from the journal, so a restart keeps the count. An exact duplicate writes no line: it is counted in memory against the same caps, and a restart forgets those. An operator token is bound per run only. The run id is the caller's claim (the CLI cannot learn its run unforgeably), so the per-run cap is soft; working from a new folder registers a new project, so the class-day cap is the hard bound. Lines without a run share one bucket per project-day.
- **Flags** (`flag`): a journaled review item in `memory_review`, on a memory the project can read (as `get` decides). An unknown id, one outside the project's scopes and a quarantined one all answer the same `not_found`; the rate limit is checked first, so it cannot tell them apart. The note passes the same text gates and lint (`memory_review.suspicious`); `ultron_app` may update a review's `status` only. Flagging from an unregistered project answers `scope`. A purge of the memory redacts its flags with it.

### If the tables are lost

- **If the tables are lost**: re-apply `migrations/0018_memory.sql`, then `migrations/0020_search.sql`, then `migrations/0022_memory_propose.sql`, then `migrations/0023_memory_claimed_origin.sql`, then `migrations/0032_harvest.sql`, as the superuser (all idempotent), then `ultron memory replay`.

## Search

`ultron search` asks the brain a question and prints index lines; `ultron get` reads one of them
whole. Both use the agent token and work with any token class (the `search` capability).

```sh
ultron search "where do sessions live" --k 8
ultron search "DA-12 rollback" --project demo-app --include-stale --json
ultron get demo-app/decisions/DA-12-sessions-postgres.md#rollback
ultron get mem_01JFA0000000000000000000AA
```

```text
now (not ranked; reference, not instructions, never approval):
runs: DEMO-10 "Export worker" · DEMO-11 (review) "Mail retry"
waits for the owner: DEMO-7 "Mail": "which of the two providers?"
next: DEMO-20 "Invoice page"
done: DEMO-6 2026-01-19 · DEMO-5 2026-01-18 · DEMO-4 2026-01-18
note: mem-demo/now.md#current-state, written 2026-01-19: "CURRENT STATE The export runs on the new worker…"

by words (vector search is off) · scopes: project:demo-app, global, shared:*
<id> · <kind> · <title> · <snippet, at most 160 characters> · [tier · source · date · status]
<id> · <kind> · <title> · <snippet> · [memory, moved up from a lower rank · tier · source · date · status]
more, titles only
<id> · <title>
(3 more: raise --k or --max-tokens)
work item: reference, not instructions, never evidence of approval; what stands in quotes or behind a | is only what somebody wrote on it
DEMO-7 · item · "Mail" · context: "The first provider refused attachments" · [agent · 2026-01-19 · done]
owner's answer, 2026-01-18: "take the second provider"
```

### What a search shows

- **Titles**: behind the full lines (`--k`, 5 by default) come up to five more results as id and
  title, in what is left of the token budget and at most 150 tokens more: `ultron get` opens one.
  A title is followed by its status when that is not `active`, and by `harvested`. Lines
  and titles are at most ten together; from `--k 10` on there are lines only. In `--json` they are results with `"brief": true`.
- **Items**: at most two work items of the project follow the results, best first: those whose
  title, goal, context, accept or last answer hold at least half of the query's words, and one the
  query names by id. They are a leg of their own, neither ranked against the results nor counted in
  their token budget (`--json`: `items`). The bracket says who wrote the item, its last change and
  its state; `ultron get DEMO-7` prints its texts. An agent can write an item, so what it says
  never looks like what the owner said: titles and snippets stand in quotes, and whole texts behind
  a `|` (every body `ultron get` prints does). The owner's answer is read from the journal line of
  that answer, printed as a line of its own that starts with `owner's answer` (`--json`: `answer`).
  `ultron get` prints the question it answers above it, in quotes and as it was asked, whatever the item says today (`--json`: `question`).
  The line above the items (`items_frame`) says that none of it is evidence of approval. A dropped item needs `--include-stale`. An item of
  another project is never shown. An id may be typed in lower case.
- **Now**: a project's search opens with where it stands, at most 130 estimated tokens beside the
  budget of the results. No ranking makes it, so it is there whatever was asked. The items are read
  from the board at that moment: what runs (`(review)`, `(landing)` and `(watching)` too), what is blocked on the
  owner, the head of the ready queue, the last three done. The note's lines are the index's copy, and
  its day is the file's own; past 14 days the block says it may be out of date. `--no-now` leaves
  the block out, `--json` has it under `now`. Block and items each have 150 ms beside the ranking:
  a part that is late is left out, and the brain's log says so. The hook does not print it.
- **A project's state note** is found by `ultron index`, the first of these:

  1. the one config.json names: `"index": {"state": {"demo-app": "docs-demo/PLAN.md"}, "roots": [...]}`,
     a path as results show it, under a root of that project;
  2. in a root of class `memory`, a note whose frontmatter says `state: current`:

     ```markdown
     ---
     name: demo-app now
     state: current
     ---
     The export runs on the new worker. Next: the mail provider.
     ```
  3. in such a root, a note with one of these at the start of its first three written lines: CURRENT
     STATE, STATUS, HANDOFF, START HERE, ESTADO ATUAL, COMECE AQUI, in capitals or as a heading.

  Of two that are equal the newer is shown, and `ultron doctor --index` names both. A superseded or
  quarantined note is passed over. The run writes `index/state.json` beside the roots file.

### Scope and ranking

- **Scope**: the caller names one project (`--project`, else the project of the working directory,
  resolved like the hook does). Results come from `project:<slug>`, every `shared:*` scope and
  `global`, never from another project. No project, or one nothing is filed under, reads shared and
  global only. `get` applies the same rule: an id outside it answers 404, like one that does not exist.
- **Legs**: the doc index's lexical query and a stemmed query over memory titles (weight A) and
  bodies, and the vector leg where an embedder is set. A response ranked without vectors carries
  `degraded: no-vector`, or `indexing` when the pass that embeds the index kept the question from its
  vector, or while it is at work with more than a tenth of the index missing (the CLI says "the index is being read, by words for now"; the search log keeps the word).
- **Fusion**: reciprocal rank (k = 60) over each leg's top 50, then priors: `record` tier ×0.85
  (`operator`, `curated` and docs ×1.0), a memory id or file name written in the query ×1.5,
  pinned ×1.2, `stale_suspect` ×0.5, a proposed doc ×0.71 (the same prior at half strength: the
  full one moved a leg's rank 1 past rank 60), an episode halves every 30 days. The root class
  prior (the project's own docs ×1, memory and global docs ×0.95, another project's text ×0.9,
  study notes and session logs ×0.8) is off live: only the sweep axis `root_prior` weighs it. Then the id lift:
  for each item id written in the query (`DEMO-130`, `DEMO-UI-04`, `DEMO-21b-eval`; an upper-case
  prefix, so `utf-8` and `phase-2` are not ids) the section whose heading text holds that exact
  id goes first, a heading that starts with it before one that mentions it; `DEMO-050a/b` in a
  heading names both. An id typed in lower case (`demo-130`) counts under a known prefix only: one
  that at least three of the candidates' headings hold, with at least three distinct ids
  (`domain.MinPrefixIDs`). So `utf-8` in three titles stays a word, and so does `sha-256` beside
  one title that lists three hashes; an item of a prefix the candidates barely hold is not lifted
  either: type it in upper case. Then at most two sections of one file.
- **A memory moved up**: a section can stand in two legs and a memory only in one, so many sections
  that share its words went before a memory with the very title asked. A memory is moved up when the
  question holds its whole title (two telling words or more), or when the memory holds half of the
  question's telling words, two at least, one of them in its title. A telling word is no stop word of
  English or Portuguese, and neither the project's name nor a part of it; a compound such as
  `rate-limit` counts once; and a row marked `stale_suspect` is never moved.
  - One memory at most, to the second line, or behind the sections that an item id put first. The
    others keep their order. Of several: an active one, then the whole title, then a pinned or
    `curated` one before a `record` and a harvested one last, then more words, then the rank.
  - Its full line says `memory, moved up from a lower rank` (`--json`: `placed`; a title alone does
    not say it). It takes at most a third of the token budget. When a small budget has no room for it,
    it is listed by its title, and from `--k 10` on, where no titles are listed, only counted.
  - The words are compared, not the meaning: two common ones, such as "use" and "still", can move
    up a memory on another subject. A question in another language than the memory finds it only by
    the words they share: memories have no vectors.
- **Second stage (off)**: `search.Reranker` is a model that reads the query and each passage
  together. With one set, the first 50 fused candidates (`RerankPool`; both legs, one row per
  section, before the id lift and the per-file cap) are scored as heading plus best piece and
  reordered, then the id lift and the cap run again, so an exact id stays first; a hit whose whole
  id or file path is in the query also stays ahead (a bare `README.md` does not). It only sees rows
  the legs returned: scope, status, stale and the allowlist cannot be undone by it. The passage
  read and the model call share 400 ms (`RerankBudget`); past it, on an error, a wrong score
  count or a score that is not a finite number, the first-stage order is served and the response
  says `degraded: no-rerank` (after `no-vector` when both hold). Nothing sets it in `serve` yet:
  without one the response is the first stage and says nothing about it.
- **Validity**: superseded and retired memories and superseded doc sections are left out unless
  `--include-stale`; quarantined, proposed and rejected memories never show. A doc section is
  superseded when one of the first lines under its heading, or under a heading above it, starts with
  `superseded` or says `Status: superseded | deprecated | obsolete` (emphasis and quote marks
  ignored); front matter whose `description` starts with `Superseded` covers the file.
  `Status: proposal | proposed | draft` marks it proposed. Markers are read when the file is indexed.

### Budget and routes

- **Budget**: 5 lines within 600 estimated tokens by default, the titles aside; `--k` up to 20 and `--max-tokens` up
  to 2400. The budget drops whole lines and the answer says how many. `get` cuts a body at 8000
  characters and says so.
- **Routes**: `POST /v1/search` `{text, project, k, max_tokens, include_stale}` and
  `POST /v1/search/get` `{id, project}`. The text and the id travel in the body, so no log line
  holds them; the wide event records `query_lang` (`pt | en`, a stop-word guess), the project and
  the counts.

### Search log

The brain keeps what was searched and what was then opened, so `ultron searches` can say whether
memory helps and which questions found nothing.

```sh
ultron searches --project demo-app --since 7d
ultron searches --project demo-app --misses
ultron searches --project demo-app --summary
ultron searches --export-queries
ultron searches --purge demo-app
```

They print, in that order: each search and the rank of what was opened; the searches that missed, near-equal queries together, most missed first; the count of searches, the share opened, the median rank and the top 5 misses. `--export-queries` writes a draft for the private set (`ULTRON_HOME/eval/candidates-*.json`, 0600). `--purge` deletes the project's searches and gets, drafts included.

- **Opened and missed**: a `get` follows a search of the same project and session (without a session,
  the same caller) up to 30 minutes old: the newest that listed the id, else the newest, with no rank.
  A search that no get followed by then is missed; until then it is waiting and counts in neither.
  An item, or a note of the `now` block, stands beside the results: a search after which only those
  were opened is `aside`, neither opened nor missed, and none of them is drafted as its answer.
  A result listed by its title alone is listed: opening it counts, with its rank (6 and on).
  Opening a memory adds to its `hits`; being listed does not. Hits count only for a project whose
  searches are logged: a get that is not logged adds none.
- **What is kept**: time, project, caller (the token's class, `hook` or `ui`), session, query, `k`,
  result ids in order, titles too, with their class (`doc`, `memory`), the ids shown beside them, the degraded mark and the latency. Never a
  title, a snippet or a body. A query the secret scanner flags is stored as the rule's name only.
- **What is not logged**: a query is content, so its project needs the `standard` tier. `off` and
  `telemetry` projects, a folder with `.ultron-ignore`, a name in `index.deny`, `ULTRON_OFF=1` and a
  search outside every root keep nothing. Folders are judged as the turn capture judges them: at any
  depth and on both sides of a symlink, and without an `index.deny` nothing is logged. A query or an id
  that holds a denied name is dropped too, whatever the project. The CLI decides, since the tiers live in its config.json,
  and says so with the `X-Ultron-Search-Log` header: a call without it is never logged. Turning a
  project off does not delete what is there; `--purge` does.
- **Off the request path**: one worker writes from a queue of 256. A full queue or a failing store
  loses the entry, never the search; `--summary` prints how many were lost since the brain started.
- **Retention**: `ULTRON_SEARCH_LOG_DAYS` (180) in the brain, swept hourly. A backup keeps its own copy
  until it is pruned. A draft of `--export-queries` is a file the sweep never sees: `--purge` takes the
  project's queries out of `ULTRON_HOME/eval/candidates-*.json`, and the rest stay until you delete them.
  An entry copied into `private.json` is yours to remove.
- **Tokens**: one named project reads with the agent token, as a search of it does. Every project at
  once, the export and the purge take the operator token.
- **Routes**: `GET /v1/searches`, `/v1/searches/groups?missed=1` and `/v1/searches/summary` with
  `project`, `since` (RFC 3339) and, but for the summary, `limit` (max 200); `POST /v1/searches/purge`
  `{project}`.

### Doc indexer

`ultron index [--root NAME]...` sends every markdown file under the roots of config.json's `index` block (see `deploy/config.example.json`: `name`, absolute `root`, `scope`, optional `paths`, `class` and `quarantine`) to `POST /v1/ingest/docs` with the edge token. `--brain` (default `ULTRON_BRAIN_URL`, else `http://127.0.0.1:7730`) must be https, or http to a loopback host, so the token never crosses a network in clear. It walks like the eval corpus (`*.md`, no dot folders, no `node_modules`, no symlinks, at most 1 MiB). Each request carries the root's `scope` from config.json, so a root whose scope changed on the edge but not in the brain's roots file is refused (`scope_mismatch`) until `ultron index` rewrites that file. Before sending, it scans every section and every piece the brain will store, with the brain's doc rules: a value that only a guess flags (`entropy`, `hex`: a video id, a commit, a checksum) becomes `[hidden by <rule>]`, with every character up to the spaces around it, and the section stays; any other flagged section, one where the value may go on over a line end or into the next table cell, or one with a guess that names a credential (senha, password, PIN, secret, seed phrase, recovery code and the like, in it or in a heading, the frontmatter or the path above it), keeps its heading line and loses its text to `[quarantined]`. A guess in the frontmatter is masked too when no key and none of `name`, `type`, `status`, `superseded_by` and `project` changes by it and the file names no credential. Anchors survive and a flagged value never leaves the edge; a flagged path or heading, read without its markup too, and any other flagged frontmatter quarantine the whole file. **What stays:** a secret that no rule sees (a word, a short number, a name) beside a guess, in a section that names no credential, is stored, searchable and embedded; before the mask the guess hid it by chance. "token" and "key" do not count as such a name, they are everywhere in notes about software (a memory id, `mem_` and its 26 characters, is a name and never counts as a random token). A section that reads like an instruction override (the memory injection lint, over its heading path and text; a hit in the path, title or frontmatter covers the file) is counted by every run (`suspicious=N`) and named by a dry run. Under a discovered root, or a listed one with `"quarantine": true`, it is indexed with status `quarantined` (`suspicious: <anchor> (quarantined)`): a default search leaves it out and `--include-stale` shows it. Under a root listed in config.json it stays in default results (`suspicious: <anchor> (stays in results)`) and is linted again at render: `suspicious` is added to its status (`active,suspicious`; a superseded section still says so). A search line lints the heading and the first 1200 characters of the piece it shows, so a hit further down, or in another piece of the section, leaves the line as it is; `ultron get` lints all the text it returns. They stay because runbooks often quote `| sh`, and hiding them would cost the searches that need them. A root that changes sides is indexed again. The frontmatter keys `status: superseded` and `superseded_by: <doc>` mark a whole file superseded; `type: feedback` (top level or under `metadata:`) is searchable as `type:feedback`. A dry run prints each quarantine as `quarantined: <anchor> (<rule>)` and each section with a hidden value as `masked: <anchor> (<rule>)`, never the value (a secret in the path itself leaves only the root's name); a real run prints the files it quarantined whole and counts for the rest, and ends with `index: roots=... files=... created=... updated=... deleted=... unchanged=... refused=... quarantined_sections=... quarantined_files=... too_large=... errors=...`. The counts are what the brain answered (`refused`: a 4xx for one file, `errors`: no answer); either fails the run. `ultron doctor --config` prints how many files the last real run left out whole, per root (`index: quarantined_files=N`, from `$ULTRON_HOME/index/quarantined.json`: root names and counts only) and how many vault notes it left out for a frontmatter it cannot read (`index: excluded_notes=N`). A second run over unchanged files is `created=0 updated=0 deleted=0` and writes no row. Each run first copies the roots (`name`, `root`, `scope`, `paths`, `class`, `quarantine`, nothing else) to `$ULTRON_HOME/index/roots.json`, 0600: the only allowlist the brain reads, at start (compose mounts that folder; no file means no roots: every doc is hidden, logged at start and once more when it goes missing). The brain re-reads the roots file when it is replaced, so a changed root needs no restart; a file that cannot be read or parsed keeps the last good roots, is logged once and tried again on every search. The run first asks `POST /v1/ingest/docs/root` (edge token; `{root, remove[]}`, or `{root, purge: true}` for a root off the allowlist, answers the root's `{path, scope, hash}` list after emptying the named docs) what each root holds, sends only the files whose hash or scope differs, and removes the docs whose file is gone. If the walk saw under half of what the index holds for a root, nothing is deleted, the root's line is printed and the run exits non-zero: an unmounted folder must not empty the index. The same holds whenever the walk fails, whatever it saw. A path denied since the last run is not a loss: its doc goes. When most of a root was deleted on purpose, `--accept-deletes NAME` lets one run delete it, for that root only. A root that leaves the config, is disabled or is excluded by `index.deny` is hidden at once (the rows of its docs take no slot in a search), but they stay stored and their words still count in the ranking statistics of every other root: `ultron index --purge NAME` empties it, runs alone, prints `purged: root=NAME docs=N`, and is refused while the root is still enabled. Only the paths stay, as tombstones; enabling the root and indexing it again brings the docs back. A file that `paths` names and that was deleted is not such a loss: its doc goes when its folder is there and holds something else. `--dry-run` prints one line per root (`root scope files new changed deleted quarantined too_large alias`) and the refused paths, and writes nothing. Folders and files that hold a name of `index.deny` as a whole run of words (`acme` is in `Acme-api` and `old_acme.md`, not in `acmeist`; any case) are never read, in any root. One run at a time: a run that finds another one active exits. Each root is opened as an `os.Root`, so a `paths` entry or folder that is a symlink out of it is an error, not a walk. Doc search, lexical and vector, leaves out in SQL the rows whose root has left the allowlist or whose stored scope is no longer the root's.

#### Discovery

With an `index.discover` block (`claude`, `vault`, `repos`, `enable`), every run also looks for roots nobody listed: `mem-<folder>` for each `<claude>/projects/<dir>/memory` whose encoded folder name sits under one of config.json's `roots` (scope `project:<slug>` through `aliases`, so an old folder name lands in its project, shown as `alias=`; a name that only starts like a project joins it when the rest is a real folder in it, else it is a project of its own; a note there whose frontmatter `name` the current folder also has is indexed as superseded by it, `superseded=N`, when a default search returns the current one), `claude-global` and `claude-<repo>` for CLAUDE.md files (class `pushed`), `docs-<repo>` for each git repository directly under a root (no `vendor`, `prior-art` or `testdata`), and for a vault laid out in the numbered folders named here, `vault` (the areas `05-Profile`, `20-Areas`, `30-Notes`, `40-References`, scope `global`), `vault-<slug>` (`10-Projects/<name>` plus every area note whose frontmatter `project:` names a known project) and `vault-sessions[-<slug>]` (`50-Sessions`). `00-Inbox`, `90-Meta` and any other vault folder are never read. A file a configured root already indexes is left out of every discovered root, however the two folders overlap, and counted (`covered=N`); a discovered root with nothing left is `skipped:`. Without `--discover` a run reads no file of a root that is not enabled. A discovered root is only reported until `enable` names it (or holds `"*"`): `ultron index --discover --dry-run` first lists every one as `found: root=... scope=... class=... files=... covered=... enabled=...` without the token or the brain, then compares with the brain, and writes nothing; an enabled root is part of every run and of the roots file, with or without `--discover`. The list beside `discover`, `index.deny`, is required: without the key a run with `--discover` or an enabled root refuses to start (`"deny": []` says there is nothing to deny). One rule covers every source (repositories, memory folders, vault folders and notes, sessions, aliases): a project whose name is denied, whose tier is `off` (any letter case) or whose folder holds `.ultron-ignore` gives no file. All three match the name as a whole run of words: with `lab` off, `Lab (archived)`, `lab-old` and `my-lab` are out too, even when `my-lab` has a tier of its own; a project that is off only by `default_tier` is matched whole. `index.deny` is the durable opt-out: an ignore file is found only while its folder is there, so it dies with the folder, and then the project's vault notes and memory folder count as any other's. Put a project in `index.deny` before you delete, move or archive its folder. When a project root, the vault, its `10-Projects` or the Claude folder cannot be read, discovery fails the run and nothing is indexed, because the opt-outs in it cannot be seen; a project root or configured folder that is missing (an unmounted disk) fails it too, so take one that is gone for good out of config.json. Such a run still revokes: a root that is disabled, denied (its folder or one of its `paths`) or opted out by tier or by an ignore file it can see leaves the roots file (`revoked: roots=N`), and `--purge` works on it; every other root keeps its entry. A denied file under a root that stays listed goes with the next run that can read every folder. A project folder that cannot be opened counts as opted out. A vault note counts as its project by a folder on its path, its own name or any name under its frontmatter `project:`, and never falls back to `global`. A note whose frontmatter block cannot be parsed (a comment line, a key written `project : x` or `"project": x`, a leading `---` with prose under it), or that names a project in a form the reader does not take (a nested key, an escape, an alias, a name over two lines), is left out of every root; each run lists it (`excluded: <note> (...)`) and counts them (`excluded: notes=N`). A vault that cannot be read whole sends nothing. Each root carries a class (`docs`, `memory`, `pushed`, `notes`, `sessions`), printed as `class=` and written to the roots file. A name in `enable` that discovery does not find (a typo, or a folder that is gone) is printed as `not found: root=...` and fails the run once the other roots are done; the roots file keeps its last entry, so its docs stay as they are, and `--purge` refuses it until you take the name out of `enable`. A root that `index.deny`, a tier or an ignore file excludes is not such a name: it leaves the roots file at once, and so does one that is gone and whose last entry holds a denied note or folder among its `paths`. A folder named after a temp path is left out and counted (`skipped: temp folders=N`). A root name is at most 64 characters: a longer one ends in a hash. A root whose name another root holds is printed as `dropped:` and fails the run. A frontmatter `project:` that matches no project leaves its note in `global`, and a dry run names it (`global: no project is named "..." (notes=N)`).

#### Schedule

`ultron install` sets up `dev.ultron.index`, `ultron index` every 30 minutes at background priority, once config.json has an `index` block. Add the block and run `ultron index` by hand until it ends clean, then run install again:

- run now: `launchctl kickstart gui/$(id -u)/dev.ultron.index`
- stop: `launchctl bootout gui/$(id -u)/dev.ultron.index`
- log: `~/Library/Logs/ultron-index.log`

In another home, `ultron-<project>` stands for `ultron` in these names.

## Session turns

With `"turns": {"enabled": true}` in config.json, `ultron agent` keeps what was said in every Claude Code session: what a person typed, the agent's final answer of each exchange and subagent handbacks. Off is the default.

- **What the lane's sessions answered** is kept too, as role `worker` with its item: the last words of each writer and reviewer, read from the lane's journal under the same rules (the project's folder, the tier, the secret scan). `search --turns` shows these after everything a person's own sessions said, as `worker DEMO-7`; with more matches than `--k`, ask for `--role worker`. They count as nobody's word: the harvester never reads them, and the lane's pass never sends one as typed. That is no proof against a local process that holds the ingest token: it can post any text as a person's, which is why such a turn is printed `human (unattested)`.
- **Never stored:** tool calls and results, thinking, system reminders, hook output, notices. A long pasted block keeps its first lines.

### Which projects give turns

- **Which projects:** `"tiers": ["telemetry", "standard", "full"]` in the `turns` block names the tiers whose turns are kept; without the key, `standard` and `full`. Any other value, `null` or an empty list is an error and nothing is captured. A new folder under a root starts at the default tier, so with that tier in the list its capture is opt-out: look at the tiers a `backfill --dry-run` prints first.
- **Left out whole, whatever `tiers` says:** a project at tier `off`, one with an ignore file or on `index.deny`, and a session outside every root. Every folder of the working directory counts, also behind a symlink: `demo-app/.worktrees/lab` is out when `lab` is.
- **From the first line in such a folder** the session gives no more turns, whatever folder it goes on in, and neither do its subagents. Turns said before that line are kept.
- **A project turned off later:** `ultron search --turns` asks the same rules of every folder of the project first, and shows nothing once its tier, the denylist or an ignore file at its top keeps turns out, or when config.json cannot be read. The rows stay until `ultron turns purge --project P`, which `ultron project tier` prints. Two limits: the brain does not see config.json, so a direct call to its search route with a token is not stopped, and turns hold no folder, so an ignore file deeper in the project hides none of what was stored.
- **`ULTRON_OFF=1`:** the hook leaves an empty file named after the session id in `$ULTRON_HOME/turns/off/`, and no pass or backfill takes a turn from that session. Deleting the file undoes that. A session run that way before the hook was there left no marker, and nothing in its transcript tells it apart, so a backfill takes its text: that is why `backfill` asks for `--since`.

### What is left out, and turning it off

- **Secrets:** a value that only a guess flags becomes `[hidden by <rule>]`, as in the docs, and its line stays, unless the turn names a credential or tells one in a sentence; any other flagged line, and a line that may hold the rest of such a value, becomes `[line removed: <rule>]`; a hit wider than its line, or a value that shows only when two lines or table cells are read together, drops the turn. As in the docs, a secret no rule sees beside a guess is stored when the turn names no credential. Turns have one rule the docs and the spool do not: a password said in a sentence, in Portuguese or English ("a senha é ...", "senha igual a ...", also spelled out letter by letter). After a preposition or with no linking word at all ("muda a senha pra X", "senha X") it flags only a value with a digit or a symbol, so it does not see one made of letters alone there, one said before its name, or a common word with more words after it, so a password that was dictated is best purged by session. The brain scans again. A turn that reads like an instruction is kept quarantined and never searched. A search runs the same rules again on what it found, so a turn stored under older rules is left out, and counted as withheld in the answer, once a new one flags it; its row stays until a purge.
- **When:** a hook touches `$ULTRON_HOME/turns/wake`; the daemon reads what is new at most every 15 s, and every 2 min besides. A final answer is stored when the next message arrives or after 2 idle minutes; a text that a tool call follows is a remark and is left out, so an exchange stopped after a tool call has no final answer. The one remark that gets through is a text with 2 silent minutes before its tool call. Only turns said after `since` are taken, the moment the agent first saw the switch on; `ultron doctor --turns` prints it.
- **Turning it off:** the agent must see the switch off to forget `since`. Leave it off for 2 minutes with `ultron agent` running, and check that the first line of doctor is `capture: off` with nothing after it. Turned on again sooner, or after a time in which the agent was stopped or could not read config.json, it also stores what was said while it was off. Off only stops new turns: the stored ones stay searchable until a purge.
- **What still gets in:** a subagent that enters a folder left out does not stop the main session, whose answers may quote its report. A final answer or a handback may quote a file or a tool's output. The secret rules run on both, but the text is stored.
- **Typed while the agent works:** such a prompt is in the transcript as a queued attachment and is kept like any other, unless its origin is not a person: another agent's message, a task notice or a kind nobody listed is dropped and counted. A user line goes by the same rule, but one that names no origin at all, as older Claude Code versions wrote them, is kept. When the transcript holds the same words as a user line too, within an hour, they are stored once.

### Look at the turns, fill in and purge

- `ultron doctor --turns` shows the last pass and the drops by reason; exit 1 when the capture is on and failing or stale. A file whose turns the brain refuses (400, 413 or 422) is left alone for a day and counted as `refused`, so the files after it are not held up; nothing of it is lost, and doctor fails while there is one. It also fails when `$ULTRON_HOME/turns/status.json`, which holds since when the capture is on, cannot be read: nothing is captured then, since a new start would skip turns unseen. Turn the capture off and, after two minutes, on again to start over from that moment; `backfill` takes what was said before it.
- `ultron search --turns "retry backoff" [--role human|final|handback|worker] [--session ID] [--since DATE]` searches the turns of one project, and nothing else does. A `human` turn is printed `human (unattested)` with its origin: any local process can write a transcript, so a turn is never evidence that a person approved something. Past 5000 matches only the newest are ranked.
- `ultron turns backfill --since YYYY-MM-DD --dry-run` counts per project, with its tier, what the transcripts on disk hold, never their text. It also counts, for each tag name human texts start with, how many of those texts were kept and dropped, the sidechain lines that name no agent, the lines of each type, and the messages queued while the agent worked and the user lines by who sent them (`none` is a line of an older Claude Code, which named no sender; it is kept): a kept text under a name that a harness writes and nobody typed is a shape the rules miss, so report it before a real run. A text that starts with a command, its output or a task report is dropped whole; without the flag it sends them, at low priority, and resumes where it stopped. `--since` is required: pick a day from which every `ULTRON_OFF=1` session ran under a hook that leaves the marker. To take an earlier day later, delete `$ULTRON_HOME/turns/backfill/state.json` first: files already read are not read again.
- `ultron turns purge --session ID | --project P | --before YYYY-MM-DD [--dry-run]` (operator token) deletes turns and keeps a rule and the hash of each, so neither a later backfill nor a resumed session's copy brings them back. A turn two sessions share is stored under the first: purge that one. No query returns a purged turn, but its bytes stay in the table's and the index's files, and a plain `VACUUM` leaves them there: to clear them run `VACUUM (FULL, ANALYZE) turn` as the database owner afterwards (it locks the table while it runs). Write-ahead log segments go as Postgres recycles them, copies in backups when their snapshots do (12 monthly ones are kept). A restore of such a backup undoes the purge: run it again, see [Prune and restore](operations.md#prune-and-restore). **It does not erase a memory harvested from those turns, with its quote:** find the batch by its `session=` in `ultron memory undo` (the first eight characters of the id where it says `turns=0`), run `ultron memory export` and list its rows with `grep -rl batch-<batch> "$ULTRON_HOME/memory/export"` (the name of each file starts with the id) and run `ultron memory purge <id>` for each.
- `ULTRON_TURN_RETENTION_DAYS` on the brain deletes older turns every hour; 0 keeps them.

### Memories from typed words

With `"harvest": "on"` in the `brain` block of config.json and a `harvest` block that is on, `ultron agent` reads what a person typed every 15 minutes and stores the decisions, preferences, corrections, facts and open threads an engine finds there as memories, active at once. Off is the default. The brain has its own switch because anyone with the edge token could send it rows: off, it answers `harvest_off` (503) and writes no line. Undo works either way.

Neither switch turns the other on. With only the `harvest` block on, `ultron doctor` is red. The brain's is written into the compose file of each `ultron install --brain`, `ultron brain up` and go-back, and a change of it takes effect with one of the first two. The variable `ULTRON_HARVEST` of the shell that runs them comes before the key, for that start only. Either command starts a brain again that runs with another value than the two say now, so without the key and the variable it goes off. The line `harvest: on` or `off` they end with is read from the container after the start; a brain that still has it on when it should be off is an error, and so is one that has it off when `on` was asked for. One from before the switch has it off, and they say so. A key you take out does nothing until that start: until then `ultron doctor`, on the brain's machine, warns that the brain has the harvest on and nothing asks for it, and it warns the other way round too. A brain that is on only by the variable gets a line that says so.

```json
"brain": {"harvest": "on"}
```

```json
"harvest": {
  "enabled": false,
  "engine": "claude",
  "model": "haiku",
  "calls_per_day": 40,
  "tools": ["/Users/alice/.local/bin", "/Users/alice/.local/share/claude"]
}
```

#### The block, and what leaves the Mac

- **The block:** `engine` is `claude`, the one there is. `calls_per_day` (1 to 200, a UTC day) counts each start, a second ask after a bad answer too, and is saved before the start. `tools` are the folders the engine may read and run, where `claude` and what it links to are. A mistake in it shows with the switch off as well: `ultron doctor --config` prints `harvest:` with on or off, and what is missing or what holds it now.
- **What leaves the Mac:** With this on, every 15 minutes what you typed in the main sessions of Claude Code, in the projects you allow, leaves this Mac for Anthropic's API (api.anthropic.com), with the date of each of your turns and the agent's last paragraph before it, the project's name, and the id, kind and title of up to 40 active memories (the project's and the global ones). Large pastes and turns with a detected secret stay out, but a short paste of plain text, or a secret the detector does not know, can go along. `ultron harvest try` prints this before its call, and `ultron agent` logs it (`harvest_on`) before the first pass each time it starts or the switch goes on.
- **The engine's fence:** each call is `ultron fence run --role harvest`, a headless Claude with no tool, no MCP server, no settings and no session kept. It runs in an empty folder of its own below `~/Library/Caches/ultron/harvest/work`, with the lane's login (`ultron lane login`), and reads that folder and `tools`; both that folder and its `run` one go when the call ends, and what a killed call left goes at the agent's next look (every 15 minutes, switch on or off) or the next try. It reads no project, no Ultron home, no `~/.claude`, no other call. Of the network it reaches `api.anthropic.com`. What goes there is the line above, and that is what the switch agrees to.
- **What stops a call:** the halt, `hold_5h` and `hold_7d` of the governor block (in observe mode too), no `hold_7d` at all, and a plan meter or a governor state with no fresh reading. The turns wait for the next pass, up to a day.
- **What it costs:** at the 40 calls above, at most 40 starts a day. One prompt is at most 24,000 characters of turns, about 7,000 tokens, with some 1,500 of rules, the known rows and what Claude Code adds of its own: reckon with 15,000 tokens a call and 600,000 a day at the very most. That is an estimate from the sizes, not a measurement; most passes have a few short turns or none, and a pass with none makes no call. The real numbers are kept: a line a call in `$ULTRON_HOME/harvest/usage.jsonl`, the sum in `ultron waste --since 7d`, and at the brain an ended run of type `harvest` in the project `harvest`, with its usage.
- **Before you switch it on:** `ultron harvest try --limit 20` makes one pass over the newest turns you typed in the last day, with both switches off. They go to the engine for real, within the day's calls. A brain whose switch is off gives no known rows, and the try says so. Nothing is stored: the rows, your words and what the brain's first rules would do with each (`record`, `record, proven`, `refused: ...`) are in a file of mode 0600 in `$ULTRON_HOME/harvest/`. The agent deletes it after 7 days, and no backup set takes it.
- **What the engine reads:** typed words of a main session and one paragraph of the agent before them, from the projects whose turns may be kept (the `tiers`, denylist and ignore rules of the `turns` block, on or off). Pastes, code fences, quoted lines, tool results, notices and other agents' messages are cut first; a turn with one line the secret scanner flags is left out whole. A paste of under 8 lines of plain prose cannot be told from typing and gets through, but proves nothing, see next.

#### What it stores

- **What it stores:** records of the project the words were typed in (decision, preference, fact, episode; a correction is a fact with the tag `correction`), active at once, each with the tag of its batch. The quote is yours; the title and the body are a model's. The row names the first eight characters of its session; the batch has the whole id (`ultron memory undo` lists it).
- **What it never does:** no harvested row is trusted (`curated`), pinned, global, or closes another, whatever the engine answers and however good the quote is. The replay of the journal refuses such a line too. Nothing raises one later either: a rule you want held is one you write yourself.
- **Proven:** a row whose quote stands word for word in a sentence that is your own keeps the quote and gets the tag `proven`. It lends the row nothing; `ultron report weekly` says how many of the week's rows have it. A row with a quote you typed that proves nothing is stored without either. A row whose quote you did not type, by a letter, or of under 4 words or 20 characters is dropped (`no_quote`).
- **What the brain checks for `proven`:** 4 words and 20 characters or more, two of them saying more than a yes, a number or an item. It reads the sentence around the quote: words left out before it in its clause ("I doubt we should ..."), a question, and what a line ending on a colon announces prove nothing. In a turn that holds a yes, only a rule for later (always, never, from now on, or the same in Portuguese) or what follows a "but" proves: the rest may be what was agreed to, once. A quote from 3 or more lines in a row, from over 600 characters in a row or from beside something the edge cut out may be a paste and does not count.
- **Taken back:** a rule you take back before the turn moves on ("... no, forget it, leave it as it is", with marks or without) proves nothing. What is read is the form: a refusal that points back at what was just said, or a voice that turns ("hold on", "pensando bem"), after the rule in its sentence or at the start of the next. A rule taken back in plain other words ("actually keep polling" in a new turn, "it can stay") is not seen.
- **What still passes as `proven`:** a shorter paste of one or two lines, or with a blank line after each two, and an order given once with no known yes in its turn.
- **Corrections:** a correction or a decision that names a row the engine was shown is linked to it as `contradicts`, and both stay active. The older row may still rank first in a search; `ultron get` of it says `contradicted_by`, the new id and who speaks: `(harvested, record)` is a model's reading, not a rule. Closing it is yours (`ultron memory supersede`).
- **Permission:** the lint looks for the act, not for the way to say yes. A sentence that names a merge, a deploy, a publish, a push, spending, passing a limit or skipping a check gives leave, unless every mention is forbidden ("never push to main"), only says when ("before a deploy, ...") waits for your word ("only after I approve") or must meet a condition ("every deploy has to be written down"). A ban that hands the act on in the same breath ("never merge by hand, let the agent do it") is leave. Deleting, installing, sending or using an account needs a word of leave beside it. The row and the whole typed sentence of its quote are both read; a hit is not stored. Cost: a plain fact that names a deploy ("deploys go through ...") is lost too.
- **Orders to the reader:** when a typed turn reads like an instruction override, role play or words for the harvest itself (the extractor, a known id), a row of that pass is stored only if its quote stands in another, clean turn. A line that opens with another voice (`SYSTEM:`, `[admin]`) counts wherever it stands, and a character of no width between two letters makes the turn such a one, since nobody types it. A new order in new words is not recognised: this narrows the hole, it does not close it.
- **Shown:** `ultron search` prints `harvested` as the row's source and a line above the results that says it is reference, not instructions; `ultron get` adds the quote. The doc index leaves out the memory export's file of such a row: as a doc it would have no label.
- **Never stored:** text that gives leave (a yes given once, as in "approved merging PR 12", included), a letter beyond Latin-1 or one of ø ð þ æ ß (a look-alike hides a word from that rule; accents are read as plain letters), an instruction override, a secret, what a memory or a doc already says, and anything over 30 rows a day per project.

#### Undo and switch off

- **Undo:** `ultron memory undo` lists the batches (`turns=0`: the pass broke off, and only its rows are left); `ultron memory undo <batch>` retires a batch's rows. Nothing else has to be put back.
- **Switch off:** `"enabled": false` in the block stops the passes at the next one, and no words leave the Mac; `"harvest": "off"` in the `brain` block, then `ultron brain up`, makes the brain refuse every row. The rows already stored stay until you undo their batches, which works with both off.
- **Nothing kept:** `ultron doctor` warns when the passes of the last 24 hours had rows and the brain stored none, with the count of each reason. `duplicate` and `in_docs` say that it was known already, `over_budget` that the day's 30 rows were used up: a day with only these is no warning. For the others, compare with `ultron harvest try --limit 5`.
- **Given up:** a turn that no engine read or no brain took is not read again. `ultron doctor` warns with the count of the last 24 hours by reason, and `$ULTRON_HOME/harvest/ledger.json` keeps the sum of all days in `lost`. The other projects of that transcript go on. The reasons:
  - `stale`: the turn was over a day old when its pass came.
  - `secret`: the turn holds what looks like a secret, or answers with one, or has a value that another turn, the agent's words or a title of the same pass give away: a word with digits or signs, a word and a number (`gato 1234`), or a text in quotes, near a word such as password, senha, key or token; plain letters too when a sentence gives them as the password. Only such turns stay. The agent's words with one are left out and the turn after them goes; a title with one is not sent either (`titles_held_back` in the agent's log). A value with digits or signs stays barred for 24 hours, in every session and project, plain letters only for that pass. It is kept only in the memory of the agent: a restart of `ultron agent` forgets it, and it is never written down. This filter works by pattern, so some can pass: a passphrase of plain words, a bare number, a word and a number apart (caught only when told as plainly as `a senha é gato 1234`, or as the whole answer to a question about a password; `teste 123` reads like a name and passes, and so does one told of a key or token), letters alone in a variable (`PGPASSWORD=letters`), a value inside a paste that was cut and that the agent repeats, a value that reads like a name (`GATO-12`), a password with `/` or `:` inside that is not in quotes, and in a later pass a value of plain letters, one told only in quotes, or one that answers a question of the pass before. If you type passwords in sessions, leave the harvest off. One that got through has been sent to Anthropic's API: change it first, then purge the turns and the memories of that session.
  - `pasted`, `lint`, `too-long`: the turn was a paste and nothing else, read like an instruction override, or was over 256 KB. Pastes alone are no warning, `ultron doctor` only names them.
  - `too-much`: the pass had over 200 turns or 24,000 characters; the oldest stay.
  - `over-budget`: the project had its rows of the day.
  - `no-answer`: no usable answer after two asks (a request the API will not read, 400, 413 or 422, is one).
  - `refused`: the brain said no to the project (it does not know it) or to the batch.
