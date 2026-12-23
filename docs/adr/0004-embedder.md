# ADR-0004: Embedder choice

Status: accepted (private set measured, 2026-12-20).
Scope: the embedder spike. Consumer: the pgvector leg.

The GGUF file that was chosen is a conversion made for this project and is not published. So search by meaning is not available to others yet.

## Context

The vector leg needs one local embedding model behind an OpenAI-compatible
`/v1/embeddings` endpoint. Most queries come from agents in English; the
raw search box is the only path where Portuguese reaches search untouched.
The design notes of the memory (not published) prefer one cross-lingual embedder
(option b) over an English-only model plus a translate step (option a), and
keeps "English-only, translation through the central AI" (option c) as the
fallback. The spike measures that choice instead of assuming it.

Candidates, all official weights at a pinned revision, converted to f16
GGUF with llama.cpp's own converter, served by the official llama.cpp
server image:

| Profile | Model (revision) | Licence | Role | Prefixes |
|---|---|---|---|---|
| e5 | intfloat/multilingual-e5-small @614241f6 | MIT | cross-lingual | `query: ` / `passage: ` |
| granite | ibm-granite/granite-embedding-97m-multilingual-r2 @d0638e6c | Apache-2.0 | cross-lingual | none |
| bge | BAAI/bge-small-en-v1.5 @5c38ec7c | MIT | English-only control | query instruction / none |

EmbeddingGemma is out: its repository is gated behind terms that were not
accepted.

## Method

As run for the spike. The spike code is gone since the pgvector leg: the
`search` eval leg runs the brain's own vector path, `scripts/eval-embedder.sh`
starts the embedder for a run, and `ultron eval --sweep` tunes the fusion.

- `ultron eval` legs `vector` and `hybrid` (internal/eval/vector). The
  vector leg pieces the corpus exactly as the lexical index does (edge
  quarantine, then `docs.Build`), embeds `header + "\n" + body` per piece,
  and ranks sections by their best piece's cosine (exact KNN in memory).
  `hybrid` is reciprocal rank fusion of the `search` leg and `vector`, each
  at depth 20 (`api.SearchMaxK`), with k = 60 (`domain.RRFK`, the constant
  search already fuses with).
- The endpoint must be on loopback; it is checked before any text is sent
  and redirects are refused. Passage vectors are cached per (profile,
  model sha256, text sha256) under `ULTRON_HOME/eval/cache`.
- A script of the trial, no longer in the repository, starts `embspike-PROFILE` (768 MiB
  cap, 127.0.0.1 only, `--no-slots`, CPU cap of EMBED_CPUS or 80% of the
  host's cores, `-np 4 -c 2048 -b 2048 -ub 512`; the GGUF sha256 is pinned
  in the script and a mismatch exits 2), measures RSS
  (docker stats after a 20-query warm-up and after the corpus), VM
  headroom (VM memory less every container), p50/p95 of 120 single-query
  embeds, the cold full re-embed, then runs
  `ultron eval --set SET --leg search --leg vector --leg hybrid`.
- Conversion parity: each GGUF, served by llama-server, matches
  transformers (sentence-transformers pooling) at cosine >= 0.99999 on
  two English and two Portuguese texts.

## Decision rule (set before the runs, applied mechanically)

1. **Fit:** steady RSS <= 600 MiB, >= 300 MiB VM headroom with the product
   stack up, p50 query embed <= 50 ms, full re-embed of the corpus <= 30 min.
2. **Quality:** highest hybrid recall@5 on the whole set; a paired
   difference under 3 queries is a tie, and a tie goes to lower RSS, then
   lower latency.
3. **Cross-lingual:** the PT subset's recall@5 within 10 points of its
   English twins (`pt_pairs.delta_points >= -10`). If no fitting model
   passes, take (c) with the English-only control.
4. The winner is also timed natively (Metal). If the container fails rule
   1 and native passes, the embedder moves out of Docker: a URL change.

Rules 2 and 3 rank the cross-lingual candidates (e5, granite). bge enters
only through rule 3's fallback, and as the yardstick of "change my mind":
the cross-lingual winner losing more than 3 points of EN recall@5 to bge
while PT queries are under 5% of traffic.

## Results: fixture set (32 queries, 3 PT pairs, 51 pieces)

The fixture is a smoke test: it saturates (vector R@5 = 1.00 for two
models) and three pairs cannot carry rule 3. It proves the pipeline and
the fit numbers, not the ranking.

| Profile | Leg | R@5 | R@5 EN | R@5 PT | PT-EN pairs (pts) | MRR@10 | RSS warm / after corpus (MiB) | VM headroom (MiB) | p50 / p95 embed (ms) | Re-embed (s) |
|---|---|---|---|---|---|---|---|---|---|---|
| (all) | search | 0.77 | 0.79 | 0.67 | -33 | 0.68 | | | | |
| e5 | vector | 1.00 | 1.00 | 1.00 | +0 | 0.83 | 373 / 377 | 1296 | 18.9 / 37.1 | 1.3 |
| e5 | hybrid | 0.97 | 0.96 | 1.00 | +33 | 0.85 | | | | |
| granite | vector | 1.00 | 1.00 | 1.00 | +0 | 0.85 | 313 / 319 | 1355 | 16.3 / 20.4 | 1.4 |
| granite | hybrid | 0.97 | 0.96 | 1.00 | +33 | 0.86 | | | | |
| bge | vector | 0.97 | 1.00 | 0.83 | -33 | 0.81 | 82 / 87 | 1587 | 20.2 / 29.9 | 1.3 |
| bge | hybrid | 0.93 | 0.96 | 0.83 | +0 | 0.84 | | | | |

Applied to the fixture only: rule 1 passes all three; rule 2 ties e5 and
granite (same hits) and the tie-break picks granite (lower RSS); rule 3
passes both. Provisional, not a decision.

## Results: private set

Private golden set, 3197 pieces, on an Apple M4 with 10 cores, in Docker
Desktop. Granite and bge ran capped at 8 of 10
CPUs; e5 ran uncapped, so its re-embed time is not comparable. The
`search` leg (lexical pipeline) is the same for all three: R@5 0.53,
EN 0.52, PT 0.58, MRR@10 0.41.

| Profile | Leg | R@5 | R@5 EN | R@5 PT | PT-EN pairs (pts) | MRR@10 | RSS warm / after corpus (MiB) | VM headroom (MiB) | p50 / p95 embed (ms) | Re-embed (s, pieces) |
|---|---|---|---|---|---|---|---|---|---|---|
| e5 | vector | 0.43 | 0.48 | 0.25 | +0 | 0.36 | 373 / 395 | 1224 | 18.3 / 29.3 | 705.8 (3196) |
| e5 | hybrid | 0.57 | 0.61 | 0.42 | -17 (n=6) | 0.43 | | | | |
| granite | vector | 0.55 | 0.57 | 0.50 | +17 | 0.40 | 313 / 337 | 1268 | 18.5 / 41.4 | 725.6 (3197) |
| granite | hybrid | 0.66 | 0.65 | 0.67 | +17 (n=6) | 0.52 | | | | |
| bge | vector | 0.50 | 0.57 | 0.25 | +0 | 0.40 | 83 / 102 | 1516 | 20.9 / 64.0 | 672.6 (3197) |
| bge | hybrid | 0.59 | 0.63 | 0.42 | -33 (n=6) | 0.46 | | | | |

Paired compares (`ultron eval --compare`, 58 common queries, hybrid legs;
A-only = queries only A hits at 5):

| A vs B | A-only | B-only | net | sign test p |
|---|---|---|---|---|
| granite vs bge | 9 | 5 | +4 | 0.42 |
| granite vs e5 | 7 | 2 | +5 | 0.18 |
| granite hybrid vs granite search | 8 | 1 | +7 | 0.039 |

## Decision

**granite-embedding-97m-multilingual-r2** (Apache-2.0), f16 GGUF, served
by the pinned llama.cpp server container, local only. The rules, applied
mechanically:

1. **Fit:** all three pass. Steady RSS 337 / 395 / 102 MiB (<= 600),
   headroom 1268 / 1224 / 1516 MiB (>= 300), p50 18.5 / 18.3 / 20.9 ms
   (<= 50), re-embed 726 / 706 / 673 s, about 12 min (<= 30 min).
2. **Quality:** granite has the highest hybrid R@5 (0.66 vs 0.59 bge, 0.57
   e5). The paired net is +4 over bge and +5 over e5; the tie band is
   under 3 queries, so neither is a tie. (Neither is significant on its
   own: p 0.42 and 0.18, at 58 queries.)
3. **Cross-lingual:** granite's PT R@5 0.67 against EN 0.65 on the
   hybrid leg, pairs +17 (n=6): within 10 points, pass. e5 does not pass
   on pairs (-17); bge is the English-only control.
   "Change my mind": granite EN 0.65 >= bge EN 0.63, so the cross-lingual
   winner does not lose EN recall to the English-only model.
4. **Native timing:** the container passes rule 1, so the native run is
   informational only and was skipped (no llama-server install). The
   embedder stays behind a URL; moving it out of Docker later is a config
   change.

The hybrid leg beats granite's own `search` leg: 8 queries gained, 1 lost
(p 0.039), the one significant result of the spike.

### The gap

Hybrid R@5 is 0.66; the pgvector leg's bar is 0.85; lexical is 0.53. Vectors add
13 points, not enough alone. This ADR chooses the embedder, not the
pipeline. What that leg still has to add, undecided here:

- three-way fusion with the memory leg, not just search + vector;
- chunk and header tuning for the embedded text (header + body today);
- a reranker, if the search stays short of its bar.

## Residuals

- **Egress:** the spike container keeps default-bridge egress (publishing
  a port is incompatible with `--network none`), so the image's trust is
  the control (pinned digest). The pgvector leg should run it with no route out.
- **Backup:** the vectors of private chunks sit in `ULTRON_HOME/eval/cache`,
  a cache that can be built again: leave it out of the backup sets.
- **e5 shim:** e5's GGUF came from a converter shim kept outside the repo
  (BertModel tensors with an XLM-R vocab; the stock converter maps that
  pairing only to `XLMRobertaModel`). e5 was not chosen: note only, its
  GGUF sha256 is pinned in the script.
- **Cache:** never pruned, and the dimension and model are not checked at
  read (dot product uses the shorter length; dimension is checked only
  within a batch). The pgvector store must guard both.
- **/slots:** llama-server's `/slots` reflected any CORS origin; checked
  live on the pinned digest, the payload held no chunk text. Now off
  (`--no-slots`).

## Consequences

- The pgvector leg stores vectors of one dimension (granite-r2 is 384, as are the
  other candidates) and re-embeds on a model change: the cache key already
  carries the model.
- Granite takes no prefixes: the stored-vector contract is the raw
  `header + "\n" + body` passage and the raw query.

## As built (stage 1)

- **Egress closed:** the compose `embedder` service is on one `internal`
  network shared with the brain only and publishes no port. The eval's
  `embtest-eval` container (`scripts/eval-embedder.sh`) still has default-bridge egress.
- **Brain side of the egress:** the client never uses a proxy (its own
  Transport, `Proxy` nil) and resolves the host itself: it connects only
  to loopback or the embed network's pinned subnet (`ULTRON_EMBED_NET`,
  compose ipam). A name Docker DNS forwards upstream (embedder down, a
  search domain) is refused before any connect.
- **A question goes before the pass:** the pass sends a page
  of 16 pieces in batches of at most 1600 bytes (one longer piece goes
  alone) and starts none while a question is at the embedder. It waits 2 s
  at most, so questions without end slow the pass and do not stop it.
- **A refused text does not stall the pass:** a batch the embedder
  refuses (an HTTP error status, not 503/429) is retried one text at a
  time; each refused chunk is skipped, logged by id and backed off (5 min
  doubling to 24 h). A page refused whole fails the pass.
- **`indexing` or `no-vector`:** a pass counts as reading once the embedder
  answered its first batch, so a hung embedder is `no-vector`. While one
  reads, a question that runs out of its 2 s says `degraded: indexing`. So
  does every question while a pass is on and the space lacks more than a
  tenth of the pieces, counted before each page (a cold index, a model
  change, an index run that replaces most of them): it goes by words,
  because the few stored are no ranking, and does not ask the embedder. With
  less missing, after a restart too, questions rank against the rest. When
  such a pass fails, they rank what it stored until the next one reads. An empty store with no
  pass at work answers `degraded: no-vector`.
- **Store:** `chunk_embedding` (0017), keyed by chunk and space. A space is
  the model id (it carries the model file's hash prefix) plus the header
  variant of the embedded text. The dimension and the space are checked at
  write and at read; a store of another space is refused, never ranked.
  The brain drops the vectors of spaces it no longer keeps and embeds
  whatever is missing, so a model change re-embeds everything.
- **Distance runs on `vector`, storage stays `halfvec`:** every halfvec
  distance operator of the pinned pgvector image dies with SIGILL on the
  aarch64 Docker VM of Apple Silicon and takes Postgres through crash
  recovery. An ANN index on halfvec would hit the same code: clear this
  first if the HNSW trigger ever fires.
- **Scanner fail-open:** a vector is a lossy copy
  of text the index already stores in the same database, sent only to a
  process with no route out, so the accepted fail-open cases add no new
  exposure. The brain still scans each chunk again right before embedding
  it, so a rule added after indexing keeps the chunk out.
- **Retention and backup:** vectors are derived data. They ride the `db`
  dump set with the chunk text they come from, go with their chunk by the
  cascade, and are rebuilt by the brain after a restore without them.
  `eval/cache` is a rebuildable cache: leave it out of the backup set.
- **No memory vector leg yet:** fusion is doc lexical + doc vector +
  memory lexical. Memories are few and written in English by agents, and
  their store is journal-backed, so a vector side table there needs its
  own write path. The cost: a Portuguese query reaches no memory.

