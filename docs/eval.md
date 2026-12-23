# Measure the search

How to prove that a change makes search better, for contributors.

## What the numbers can say

The README names 24 questions. The author wrote them about their own projects, and they are not published. With words alone the right place was among the first five answers for 7 of them; in the same run, with search by meaning, for 11. Two things made that set hard: 21 of the 24 questions are in Portuguese and most of the notes in English, where words alone find little; and it ran on an earlier build. On an older set of 58, words alone had the right place among the first five for 47% and with meaning for 57%. A set this small shows a large difference and no small one, and it says nothing about your notes. To know that, write a set of your own ([Set format](#set-format)) and run it with `--leg grep --leg lexical`: this puts search by words next to a plain grep.

## Eval

`ultron eval` scores retrieval legs on a golden set. The legs are `grep`, `lexical` and `search`, plus `lexical-bm25` and `search-bm25`, the same with the BM25 rescoring of ladder step 2 (off live: it lowered fused MRR on the private set). `search` is the fused
pipeline of `POST /v1/search` over the lexical leg's scratch index, given each query's own scope
list (the memory tables are empty there); its tokens are those of the index lines. It runs the
vector leg the brain runs (the same embed pass, store and KNN) when the run has an embedder:
`--embedder fake` (hashed-word vectors in process, for the gate; it measures the path, not a
model), or the server at `ULTRON_EMBED_URL` (the full `/v1/embeddings` endpoint, loopback only)
answering as `ULTRON_EMBED_MODEL`. With neither it scores the degraded answer and says so.
`search-degraded` never takes the vector leg; `vector` is the vector leg alone. A failed
embedder stops the run: a degraded answer is never scored as the fused one. Vectors of a real
model are cached in `ULTRON_HOME/eval/cache/<model>.json` by text sha256, so nothing is embedded
twice. `scripts/eval-embedder.sh run CMD...` starts the compose embedder's image and model on a
loopback port for one command (its header states the egress trade-off). Decision ([ADR 0004](adr/0004-embedder.md)):
granite-embedding-97m-multilingual-r2, f16 GGUF, llama.cpp container, local only.

### Sweep a grid

`ultron eval --set SET --sweep default|GRID.json` scores a config grid on one index and prints
one row per config (R@5 with its interval, found in the answer, R@10, R@20, MRR@10, the `pt` subset, tokens p50,
ms p95) and writes one result file per config, ungated; `--compare` reads them like any other.
Three reference rows lead (`degraded`, `vector-only`, `live`). A grid file names axes: `k`,
`depth`, `per_doc`, `w_lexical`, `w_vector`, `w_memory`, `header` (`full`, `title`, `heading`,
`none`: what an embedded piece carries before its body), `memory`, `bm25`. Each axis moves alone
around the live config; `"cross": true` runs the full product (at most 400 configs). Queries are
embedded once before the first row, so `MS p95` holds no embed time. After the rows, each
config's flips against `live` are listed: the labeled queries it gained and lost at R@5, by id.

Three more axes are grid-file only: `id_heading` (`false` switches the id lift off),
`doc_prior` (the strength of the proposed doc prior: 0.5 is live, 1 the full ×0.5) and `prior`
(an exponent on every live prior: 0 off, 1 live, 0.1 a tie-break). `root_prior` is the strength
of the root class prior (0 live, 1 full); it reads each corpus root's optional `class`. The first fusion
is `{"id_heading":[true,false],"doc_prior":[0.5,1],"cross":true}`: its last row,
`idhead=off,docprior=1`, next to `live`.

`drop_class` leaves a root class out of both doc legs: a control, never a setting. One trial had also a lift for memory notes, two
rules that weigh a word hit by the share of the question it holds, and one that scales it by the best cosine; none passed on the private set, and none was kept.

Three axes score the second stage: `reranker` (`none`, or the run's model id),
`rerank_n` (how many candidates the model reads, 1-200; 50 is the stage's default) and
`rerank_runes` (the most characters of a passage, its heading included, 50-2000; unset is the
whole passage, about 1200 plus the heading). Without `cross`, the last two move under the grid's
first model. The model is the server of
`ULTRON_RERANK_URL` (loopback only) answering as `ULTRON_RERANK_MODEL`, or `--reranker fake`
(word overlap in process: it exercises the path and measures no model).
`scripts/eval-reranker.sh run CMD...` starts the pinned llama.cpp image with one of two pinned
candidates in a container named `embtest-rerank` and sets both variables; it tells the model by
its sha256 and refuses any other file. A reranked row runs strict with a long wait, so a failed
reranker stops the run. The server refuses a request with one passage past the model's window
(512 tokens with the query, for the small one): the client halves the list until that passage
stands alone and cuts only it, to 3/4 until it fits, so its text never depends on the other
candidates. Scores are cached in `eval/cache/rerank-<model>.json` by the sha256 of the query and
of the text sent, so a grid reruns without the model. After the flips the run prints the model's
time per row (p50, p95, max, refused requests included, and how many were refused; the stage's
400 ms budget also covers the passage read). A list with one unseen passage is sent whole and timed, and that time
is kept with the scores; a list that was never sent as such (a smaller N after a larger one)
is counted as untimed: list N ascending under `cross`, or time a row against an empty cache file.

### Explain a miss

`ultron eval --set SET --misses` explains every labeled query whose answer the live search
does not return in the top 5: one row with the query id, its class (language, identifier or
prose), the answer's rank in each leg alone read to 200, its fused rank without priors and
per-file cap (`PRE`), with priors (`PRIOR`) and live (`POST`), and one reason code, the first
that holds of `not-indexed`, `out-of-scope`, `superseded` (or quarantined), `capped`, `prior`, `deep-memory`,
`split` (no single piece of the answer section holds every query word the section holds),
`deep-lexical`, `deep-vector`, `deep-both` (which leg does not hold it within the fusion depth)
and `outranked`. A summary counts each code with the R@5 and R@20 its fix could reach at most.
The output holds ids, ranks, codes and counts, never query or document text, and no result
file is written. A set with questions of the subset `now` ends, here and under `--sweep`, with a
line that counts them twice: by the ranked list alone, and with the block that opens a search
(it answers when it shows the expected section or that section's first lines). The ids only the
block answers are named, so the block never hides what the ranking misses. The scratch index
has no items and does not read `index.state`: only a note that declares itself is measured. The first line is the union pool: each leg's top 50, one entry per section,
with how many labeled answers it holds (the ceiling of a reranker over it); `POOL` is a miss's
position in it. `lexical`
indexes the set's documents into a scratch database `ultron_eval_<hex>` on the
`ULTRON_TEST_DATABASE_URL` server (utest-pg on port 5441 only, superuser, password from
`ULTRON_TEST_DATABASE_PASSWORD_FILE`), the way `ultron index` does (the edge quarantine, then the service behind
`POST /v1/ingest/docs`), and drops it when the run ends; without that variable it refuses to
run. Docs the route would refuse as too large, and what the scanner quarantines, are left out,
and the run prints how many. The query ranks sections, so each hit is one anchor.

```sh
ultron eval --set fixture --embedder fake --leg grep --leg lexical --leg search --leg search-degraded
EMBED_GGUF=/Users/alice/models/granite-f16.gguf scripts/eval-embedder.sh run ultron eval --set private --sweep default
RERANK_GGUF=/Users/alice/models/mmarco-minilm-f16.gguf scripts/eval-reranker.sh run ultron eval --set fixture --embedder fake --sweep GRID.json
ultron eval --set private --baseline grep
ultron eval --validate private
ultron eval --compare A.json B.json@grep
ultron eval --set private --snapshot 2026-12-22
```

In that order:

- the gate: exits 1 when a leg misses its thresholds;
- one tuning round on the real model;
- the same for a reranker; `GRID.json` is `{"reranker":["none","mmarco-minilm-f16-81fbeaea"],"rerank_n":[10,30]}`;
- the set in `ULTRON_HOME/eval/private.json`, with grep scored ungated;
- the checks of a set: schema, ids, subsets, pairs, scopes, anchors;
- a sign test on the R@5 hits of each query;
- a frozen copy of the private corpus: then add `--corpus 2026-12-22` to any run.

### Which set and corpus

`--set` takes `fixture` (embedded in the binary from `internal/eval/fixture/`), `private`
or a set file path. `--leg NAME` repeats (default: `grep`, the leg that needs no
server, unless it is the baseline); `--baseline NAME` adds that leg ungated. Results go to
`ULTRON_HOME/eval/results/<set>-<UTC stamp>.json` (0600; ids, ranks and anchors, never query
text) and a short table to stdout. `--compare` takes two result files (a bare name resolves in
the results folder; `FILE@ranker` picks a ranker, else the first) and prints the queries only
one side hit, the p-value and `better / worse / noise` for A (noise when p ≥ 0.05).

**Corpus.** A set's roots are live folders: the same build scored 0.64 and then 0.48 R@5 within
two hours because 13% new text had entered them. So a run names the files it read.
`ultron eval --set SET --snapshot NAME` copies the set's corpus to
`ULTRON_HOME/eval/corpus/NAME/` (0600; `manifest.json` with the date, the set's digest, each
file's sha256 and one digest over all of them) and never overwrites one. The copy is what the
index would store: the doc scanner runs first, a quarantined file is left out and a flagged
section keeps its heading and loses its text. `--corpus NAME` scores on that copy and `--corpus
live` (the default) on the roots as they are, behind the same scanner, so every leg (grep too)
reads what the digest covers; a label in a quarantined file is refused either way. A snapshot
whose file no longer hashes to its manifest entry, or whose set changed a root or scope, is
refused. Every run prints `corpus:
<name>, <files>, digest <12 hex>` and, when the set has a snapshot, a `drift:` row (files added,
removed and changed in the live roots since the newest snapshot, or since the one being scored,
and the change in text size). Each result file records `corpus` (name, digest, files, bytes,
`taken_at`), and `--compare` refuses two results whose digests differ (it only warns when a
result predates the record). The embedding cache is keyed by text, so a second run on a snapshot
embeds nothing. Tune on a snapshot; check the winner on `live` before shipping it.

### Set format

One JSON object, unknown keys rejected:

```json
{
  "version": 1,
  "name": "private",
  "corpus": [
    {"name": "demo-app", "root": "/Users/alice/code/demo-app", "scope": "project:demo-app", "paths": ["docs", "README.md"]}
  ],
  "subsets": ["lesson", "decision", "superseded", "paraphrase", "pt", "identifier", "cross_project"],
  "gates": {"*": {"recall_at_5_min": 0.7, "scope_leaks_max": 0}},
  "queries": [
    {"id": "stale-sessions", "query": "which database stores login sessions", "lang": "en", "caller": "agent",
     "scope": ["project:demo-app"], "expect": ["demo-app/decisions/DA-12.md"],
     "must_not": ["demo-app/decisions/DA-07.md"], "subset": "superseded"},
    {"id": "pt-sessions", "query": "onde ficam as sessões de login", "lang": "pt", "caller": "operator",
     "scope": ["project:demo-app"], "expect": ["demo-app/decisions/DA-12.md"], "subset": "pt", "pair": "stale-sessions"}
  ]
}
```

- **corpus**: the roots the set reads. Each `*.md` file under `root` (or under `paths`,
  relative to it) is split at ATX headings, skipping dot folders, `node_modules` and files over
  1 MiB. A relative `root` resolves against the set file's folder, so the private set, which
  lives untracked in `ULTRON_HOME/eval/`, names the real roots and nothing machine-specific is
  tracked. `scope` is `project:<slug>`, `shared:<slug>` or `global`.
- **Labels** (`expect`, `must_not`) are `<root name>/<path>#<heading slug>` (GitHub slugs,
  `-1` for a repeated heading) or a bare `<root name>/<path>` that any chunk of the file
  satisfies; heading anchors survive re-chunking. `mem_<id>` labels are only
  syntax-checked: the scratch index holds no memories.
- **scope** is what the caller may see; any returned hit from another scope, or an anchor the
  corpus cannot place, is a scope leak. An empty `expect` is a leak trap: it counts for leaks
  only and must hide at least one root.
- **lang** `en | pt`, **caller** `agent | operator`, **subset** from `subsets`.
- **pair** marks a translated query: it names an English twin with the same `expect`.
- **gates** key on the leg name, `*` for the rest: `recall_at_5_min`, `recall_at_10_min`, `recall_at_20_min`,
  `mrr_at_10_min`, `stale_hit_rate_max`, `scope_leaks_max`, `tokens_median_max`, `latency_p95_ms_max`,
  `pt_delta_points_min` (PT R@5 minus its twins', in points: `-10` lets PT trail by ten). A leg with its
  own entry does not inherit `*`. A baseline is never gated.

### Metrics

- **R@5, R@10, R@20**: share of labeled queries with an `expect` label in the top 5 / 10 / 20, with the
  Wilson 95% interval (retrieval is deterministic, so the only noise is sampling).
- **Found in the answer** (search legs): the same share for what `ultron search` prints by default,
  the five full lines and the titles behind them, with the median tokens of those lines. The gate's
  `tokens_median_max` holds for that median too.
- **MRR@10**: mean reciprocal rank of the first expected hit, 0 past rank 10.
- **Stale**: share of queries with `must_not` whose top 5 holds one of those labels.
- **Leaks**: queries with any out-of-scope hit in the top 20 (the gate wants 0).
- **Tokens**: tokens the leg reports for its top 5 hits, median and p95. The grep leg uses
  `ceil(bytes / 4)` over the chunk text, a stable yardstick across legs, not a tokenizer count.
- **Latency**: wall time of each `Rank` call (scoring excluded), p50 and p95 (grep scans text already in memory).
- **PT pairs**: R@5 of translated queries against their English twins, in points.
- **Calls to answer** (grep only): an agent greps one query term per call, most specific first
  (identifiers, then longer words; stopwords and words under three letters dropped), and reads
  the first 20 matching files of each call. The count is the first call whose file list holds
  an expected document; a query no call answers counts as unanswered (`answered/asked`).

A leg implements `Ranker`: `Rank(ctx, Request{Text, Lang, Caller, Scope}, k)` returns
`[]Hit{Anchor, Tokens, Scope}`. It never sees `expect` or `must_not`. The corpus places every
`path#slug` anchor; a `mem_` hit carries its own `Scope`, and an empty one counts as a leak.

The grep leg itself ranks the chunks of the visible scopes by how many distinct terms they
contain (case-insensitive substring, path included), then by total occurrences.

The lexical leg is the query of `POST /v1/ingest/docs`'s index (see [Ingest](reference.md#ingest)).

The fixture (`internal/eval/fixture/`) is a synthetic `demo-app` / `demo-billing` corpus with
a shared scope, superseded decisions and PT twins; its gate runs in `scripts/check.sh`, and a
test proves a shuffled ranker fails it.
