# Ultron web

The operator UI: a static SPA (Vite + React + TypeScript) built to `web/dist`. The brain embeds it with `go:embed` (`go build -tags ui`) and serves it with the API on `127.0.0.1:7730`, so the app only ever calls `/v1/*` on its own origin.

## Run

Node 24. `npm ci`, then:

| Command | What |
|---|---|
| `npm run dev:mock` | dev server on mock data (no brain needed) |
| `npm run dev` | dev server; `/v1` proxied to `127.0.0.1:7730`; asks for the agent token, unless the browser is the owner's |
| `npm run typecheck` · `npm run lint` · `npm test` | checks (vitest: formatters, SSE parser, adapters, reducer, router, the item model, the board and its cards, the task panel and its commands) |
| `npm run build` | production build to `dist/` (real API), then `check:bundle` |
| `npm run build:mock` | mock-data build to `dist-mock/`, so `dist/` (what Go embeds) stays the real build |
| `npm run check:bundle` | `dist/` holds none of the mock seed; the markers are read from `src/api/mock.ts` on every run, so no mock build is needed |
| `ULTRON_PLAYWRIGHT=<path to playwright> npm run smoke` | after `build:mock` (serves `dist-mock/`): home answers its five questions with 0 console errors, the phone menu opens and closes and no page overflows 390 px, the board draws its six columns, opens a card's run, filters, narrows to a project and shows one column on a phone, runs filter holds. The page is served under the brain's CSP and the run wants 0 violations. `SHOT_DIR=<dir>` saves screenshots. Uses the local Chrome. |
| `ULTRON_PLAYWRIGHT=<path to playwright> node scripts/readme-picture.mjs [FILE]` | after `build:mock`: draws `docs/board.png`, the picture of the README, from the mock data with the clock stopped, 1800 px wide and at most 300 KB. Run it again when the board changes. Uses the local Chrome. |
| `ULTRON_PLAYWRIGHT=<path to playwright> go test -tags ui -run TestRealBrainUI ./internal/e2e/` (repo root) | after `build`, with the `ULTRON_TEST_DATABASE_*` env: the real brain serves the embedded `dist/` over a throwaway utest-pg database and a replayed session; `e2e/real.mjs` checks its project, 2 agents with their token totals, the login form, each meter's limits (window and what is left), the provider column and 0 console errors; `TestRealBrainUITimeoutKillsChrome` proves a timed-out run leaves no Chrome. `scripts/check.sh` runs both as `e2e-real`. |

`VITE_ULTRON_MOCK=1` selects the mock adapter at build time; the http build tree-shakes the mock out, and `check:bundle` proves it after every build.

## Layout

- `src/api/`: wire types (mirror `internal/api/read.go`; null = no source yet, rendered as an em dash), the `UltronAdapter` interface, the http adapter (Bearer: the owner's from localStorage, else the agent's from sessionStorage; `X-Ultron-Client` header, SSE over fetch because EventSource cannot send `Authorization`), and the seeded mock.
- `src/lib/`: pure logic: formatters, the live-stream reducer, run filtering, hash router, and `sync.ts` (snapshot, then stream; every stream reopen refetches the snapshot because the brain does not replay frame ids).
- `src/components/`: the shell (Shell, Sidebar, LimitBar), the face (Sphere), the run list and the run drawer. Both drawers are `ui/Drawer`, the native `<dialog>`: Radix Dialog injects a `<style>` element, which the CSP refuses.
- The sphere: `lib/sphere.ts` turns what the brain reports into one state (a pure function), `lib/orb.ts` holds its look, its clock and the 2D engine, `lib/orbgl.ts` draws it on WebGL2 from 100 px up. `Sphere.tsx` runs the loop at 30 fps, stops it in a hidden tab, off screen and under reduced motion, keeps one WebGL context a page, and turns to 2D when that context is missing or lost.
- `src/views/`: Home (`Overview.tsx`; its rules are in `lib/home.ts`), Runs, Project detail, Ultron, Login. Cost is shown in tokens and as the share of a plan window, never as money.
- `src/board/`: the Kanban. `BoardView` loads `/v1/board` every 5 s (`#/kanban` is every project, `#/kanban/<slug>` one), `Board` is the six columns with search, filters, sort and grouping by epic, `Card` is one item: the agent of its newest run (it opens that run, and pulses only while the run is at work) and the tokens of all its runs; with no run it shows neither. The card's title opens `TaskPanel` (`#/kanban/<slug or all>/<ID>`): the item and its journal from `/v1/items/{id}`, its runs from `/v1/runs?q=<ID>`, and the tasks around it as far as the board has loaded them. `story.ts` puts the journal in words; text from an item is never markup, only `http(s)` addresses in it are links, and what a person did not write is marked. In the owner's browser (`ultron board open`, traded by `views/OwnerLink.tsx` for a token) `Answer.tsx` answers a question and `NewIdea.tsx` files an idea; what he types lives in `state/drafts.ts`, in memory only, until the brain confirmed it. Those requests go by that token and never carry the agent's. Every other action (approve, priority, drop) is the `ultron item` command to paste in a terminal, quoted by `lib/shell.ts`. `src/api/board.ts` turns a wire row into an `Item` (ten states folded into six columns) and nothing else reads the wire shape. Cards do not drag: the brain has no verb that moves an item.
- `src/ui/`, `src/components/ui/`, `src/index.css`: the design base ported from harnaissance (see Credits). `ui/tokens.css` is the one token file; a screen wraps itself in `<div className="ds">`. Tailwind utilities are generated only from these two folders.
- No inline styles (lint-enforced); dynamic geometry goes through SVG attributes. `lib/visible.ts` drives every refresh, so a hidden tab polls nothing; the live stream stays open.

## Dependencies

| Package | Why |
|---|---|
| `react`, `react-dom` | UI runtime |
| `@fontsource/ibm-plex-mono` | self-hosted data font (latin subset only): the UI works offline and the binary never calls a font CDN |
| `class-variance-authority`, `clsx`, `tailwind-merge` | variants and class merging of the ported components |
| dev: `tailwindcss`, `@tailwindcss/vite` | utilities for the ported components, without preflight |
| dev: `vite`, `@vitejs/plugin-react`, `typescript` | build and types (TS pinned to 6.0.x: typescript-eslint supports < 6.1) |
| dev: `vitest` | unit tests on the same transform as the build |
| dev: `eslint`, `@eslint/js`, `typescript-eslint`, `eslint-plugin-react-hooks` | lint |
| dev: `@types/react`, `@types/react-dom`, `@types/node` | types |

No router (a 40-line hash router: the Go server needs no rewrite rules), no chart library (gauges and bars are hand-rolled SVG), no state library.

## Design rules

- Dark field only; one accent (`--accent`) for what is active; amber (`--warn`) from 80% of a limit, red (`--bad`) from 90%.
- Status is never colour alone: every state has its word, and a choice pill carries `aria-pressed`.
- All motion sits under `prefers-reduced-motion: no-preference`.

## Credits

The design base (`src/ui/`, `src/components/ui/`, `src/index.css`, `src/lib/utils.ts`) the board (`src/board/`), the sidebar (`src/components/Sidebar.*`), Home (`src/views/Overview.*`) and the login page (`src/views/Login.tsx`) are ported from [harnaissance](https://github.com/lucianodiisouza/harnaissance), used under its MIT licence: `THIRD_PARTY/harnaissance/LICENSE`. Every ported file names its origin and what changed in its first line.
