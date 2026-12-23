// Command ultron is one binary in several roles: the brain (serve), the hook,
// and operator verbs.
package main

import (
	"fmt"
	"os"
	"time"
)

const usage = `usage: ultron <command> [flags]

  init      check what Ultron needs, ask where the projects are and this Mac's name, write config.json, tokens and passwords; keeps what is there:
            init [--root DIR]... [--host H] [--host-kind K] [--default-tier T] [--alias OLD=NEW]... [--port N] [--postgres-port N] [--project P --subnet S] [--force]
  project   ls | tier <project> <off|telemetry|standard|full>
  runs      list agent runs: runs [--live | --stale] [--project P] [--limit N]
  card      a run's resume card, after a WIP snapshot: card <run> [--cwd DIR] [--no-snapshot]
            card prune [--older-than DUR] [--dry-run] [--cwd DIR]: drop refs/wip/<run> of runs ended over DUR (7d) ago
  mark      checkpoint for the hook: chain "ultron mark '<done> | next: <todo>' && <cmd>"; a no-op
  serve     run the brain (HTTP API on ULTRON_LISTEN, default 127.0.0.1:7730)
  migrate   apply pending migrations, set the ultron_app/ultron_ro passwords, exit
  gate      run an item's check at its head, one gate at a time, and post the result: gate <item> [--check NAME] [--worktree DIR | --sha SHA], or a project's main branch: gate --main PROJECT
  fence     run a command that cannot read the home, write the project or reach the network past its role's hosts (macOS):
            run --project P --role writer|gate|reviewer|research [--dir DIR] [--lane FILE] -- COMMAND...; print shows the profile
  agent     edge daemon: ship the spool and transcript usage to the brain until SIGTERM
  ingest    replay spool files into the brain: ingest [--brain URL] [--host H] FILE...
  index     send the allowlisted markdown (config.json index block) to the doc index: index [--brain URL] [--root NAME]...
  backfill  rebuild runs and usage from Claude Code transcripts: backfill [--root DIR] [--session ID]... [--items] [--dry-run];
            --starts (--dry-run | --expect ID) [--all] [--keep RUN]... [--doubtful] | --starts --undo FILE: correct the subagent runs
            stored with a copied start; the write (operator token) takes the id its dry run printed
  usage     brain side: usage reset-ctx --harness VERSION [--dry-run]: NULL the ctx of that harness's rows for a re-ship
  hook      Claude Code hook: read a payload on stdin, append one spool line, exit 0; prints the session
            brief to the main session of a project registered under orchestrator in config.json
  guard     Claude Code PreToolUse guard: exit 0 allows the call on stdin, 2 refuses it; the rules are the project's
            .claude/guard.json: guard [--rules FILE] [--root DIR] | guard check: validate the rules,
            compare them with the project and say whether the owner approved them | guard approve: the
            owner's yes to a rules file, at a terminal (operator token) | guard diff -- CMD...: print where another guard decides a shell or MCP call
            differently; always exits 0
  statusline  Claude Code's status line: read its JSON on stdin, print one line (model, context, 5-hour and 7-day limits, cost, agents)
            and keep the limits for the agent and the governor; always exits 0 (docs/install.md)
  limits    the 5-hour and 7-day plan limits and the age of the reading: limits [--json];
            wait [--5h PCT] [--7d PCT] [--stale DUR]: end with one line when one is that full (default: the governor's holds),
            exit 1 when the reading is old or a signal comes; wait --reset 5h|7d: end five minutes after that reset
  host      how strained this Mac is: memory pressure, swap, load for each core, heat and disk, each with its bound;
            wait: end with one line when a bound holds for its time, exit 1 on a signal; host -h lists the bounds and times
  session   brief [--project P] [--section S]: preview the brief the hook gives the orchestrator session
  halt      [--reason TEXT]: the halt switch (operator token); while set, the session brief is one line and no work
  resume    remove the halt switch (operator token)
  governor  status: the spawn governor's state and its age, what it would say now, and the last day's refusals;
            replay [--since D] [--set RULE=VALUE]...: what each rule would have refused in the recorded runs
  token     init | rotate <class>   manage bearer tokens under ULTRON_HOME
  backup    init | run | status [--max-age DUR] | drill [--local]: restic to a server of yours (docs/operations.md#backup)
  memory    the memory store (operator token): remember | supersede <id> | forget <id> | purge <id> | replay [--force] | export | import | inbox | accept <id> | reject <id> | merge <id>; status (agent token)
  item      work items: ls | next | show <id> | propose <title> | claim <id> | ask <id> <question> | block <id> (agent token);
            add <title> | approve <id> | unblock <id> | set <id> | drop <id> (operator token);
            review <id> --sha S --verdict approve|changes | land <id> (edge token)
  lane      approve <id>... [--for 72h] | revoke <id>... (operator token) | land <id>: your ok on an item, and its head on main by code
  research  check FILE [--item ID --dir DIR]: open every link of a research answer again, and write what a writer may use
  board     the work items by column: board [--project P|all] [--json]; open makes your browser yours, to answer from the board, close
            ends that (operator token); wait ends when you answer or send an idea
  search    ranked index lines from the docs and memories this project may read, then its work items that match: search <text> [--project P] [--k N] [--max-tokens N] [--include-stale] [--turns [--role R] [--session ID] [--since DATE]] [--json]
  get       one search result whole, by the id of its line: get <id> [--project P] [--json]
  searches  what was searched and what was opened: searches [--project P] [--since 7d] [--misses | --summary | --export-queries] [--json];
            --purge P; every project, the export and the purge take the operator token
  report    weekly [--project P] [--since 7d] [--json]: whether the memory helps, in one line and a short block;
            every project takes the operator token
  turns     captured session turns: purge --session ID | --project P | --before DATE [--dry-run] (operator token);
            backfill [--dry-run]: read the transcripts already on disk; counts only, resumable
  eval      golden-set retrieval eval: eval --set fixture|private|FILE [--leg L]... [--baseline L] [--embedder fake] | --set SET --sweep default|GRID | --set SET --misses | --validate SET | --compare A B
  harvest   measure a harvest engine on planted turns, in a scratch database: harvest eval --set planted|FILE --engine fm|claude|fake [--limit N];
            one real pass into a file, nothing stored: harvest try [--limit N]
  waste     token-waste findings from the local transcripts, ranked by estimated list-price cost (no brain):
            waste --session ID | --item ITEM | --since DUR [--transcripts DIR] [--top N] [--json]
  doctor    what a session needs to reach the board, first cause first, with the command that mends each red; exit 1 on a red. One check alone:
            --healthz | --hook-bench N | --canary | --counts | --config | --memory | --turns | --index | --starts | --probe [--project P] | --meter-fit | --parity SESSION [--transcripts DIR]
  install   build main and make it the installed binary once its checks pass (operator token): install [--from REPO] [--watch 30m] [--plan] [--yes]
            [--all-hooks] [--start JOB] [--force];
            it also puts the hooks into Claude Code's settings and sets up the launchd jobs, after a plan and a question: [--plan] [--yes] [--force]
            install --brain [--yes] [--allow-migration NAME]...: the same for the brain container; prints the steps without --yes
  uninstall take away what install and brain up put here, after a plan and a question: [--plan] [--yes]; the data stays, --data NAME deletes it too, once Docker shows its volume or --volume-gone VOLUME says it is gone
  brain     up [--from REPO]: start this home's brain with its board, the first time by building main; changes nothing when it runs
            down [--data VOLUME]: stop it and keep the data; --data also deletes the volume, whose name must be typed (operator token)
  rollback  go back to the previous installed binary; works with the brain down; one a watch found red needs --to-red
  watch     what install --watch runs with the previous binary: check the new one, go back when it is red
  versions  list the installed binaries and brain images: versions [--prune-legacy] removes the pre-* ones made by hand (operator token)
  version   print the commit, the dirty flag and the build time
`

func main() {
	start := time.Now()
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	switch cmd {
	case "mark":
		os.Exit(0) // the hook records it from the command line
	case "guard":
		os.Exit(guardMain(args, os.Stdin, os.Stdout, os.Stderr))
	case "statusline":
		statuslineMain(os.Stdin, os.Stdout) // always exits 0
	case "hook":
		runHook(start) // always exits 0
	case "serve":
		exit(serve(args))
	case "migrate":
		exit(migrate(args))
	case "agent":
		exit(agent(args))
	case "ingest":
		exit(ingest(args))
	case "index":
		exit(indexCmd(args))
	case "backfill":
		exit(backfillMain(args))
	case "usage":
		exit(usageCmd(args))
	case "token":
		exit(token(args))
	case "init":
		exit(initCmd(args))
	case "project":
		exit(project(args))
	case "runs":
		exit(runs(args))
	case "session":
		exit(sessionMain(args))
	case "limits":
		exit(limitsMain(args))
	case "host":
		exit(hostMain(args))
	case "halt":
		exit(haltMain(args))
	case "resume":
		exit(haltMain(append([]string{"--clear"}, args...)))
	case "governor":
		exit(governorMain(args))
	case "card":
		exit(cardMain(args))
	case "backup":
		exit(backupCmd(args))
	case "memory":
		exit(memoryCmd(args))
	case "item", "board":
		if cmd == "board" && isBoardVerb(args) {
			os.Exit(boardMain(args))
		}
		exit(itemMain(cmd, args))
	case "lane":
		exit(laneMain(args))
	case "research":
		exit(researchMain(args))
	case "search", "get":
		exit(searchMain(cmd, args))
	case "searches":
		exit(searchesMain(args))
	case "report":
		exit(reportMain(args))
	case "turns":
		exit(turnsMain(args))
	case "eval":
		exit(evalMain(args))
	case "harvest":
		exit(harvestMain(args))
	case "waste":
		os.Exit(wasteMain(args, time.Now(), os.Stdout, os.Stderr))
	case "gate":
		os.Exit(gateMain(args))
	case "fence":
		os.Exit(fenceMain(args))
	case "install":
		exit(installMain(args))
	case "uninstall":
		exit(uninstallMain(args))
	case "brain":
		exit(brainMain(args))
	case "rollback":
		exit(rollbackCmd(args, launchctl, os.Stdout))
	case "watch":
		exit(watchMain(args))
	case "versions":
		exit(versionsMain(args))
	case "doctor":
		exit(doctor(args))
	case "version":
		fmt.Println(build())
	case "-h", "--help", "help":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "ultron: unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
}

func exit(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "ultron:", err)
		os.Exit(1)
	}
}
