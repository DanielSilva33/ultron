# Ultron

Ultron runs on your own computer and records what your Claude Code sessions do in every project: the tasks, the agents, the tokens and what was learned. It shows them on one board.

It is for one person who runs several Claude Code sessions, in more than one project, and loses track of them. It is not a team tool: there are no accounts. Today it works with Claude Code; the aim is any coding agent.

<img src="docs/board.png" width="900" alt="The board of a sample project. Six columns, from Backlog to Done. Two cards in Blocked wait for an answer. On the left are the projects and how much of the 5-hour and 7-day plan limits is used.">

The board, with sample data.

## What it does

After the install:

- **Runs.** Every session and subagent is recorded by itself: project, model, start, end and tokens.
- **Board.** You add a task, or an agent proposes one and you approve it. A task becomes ready only with a goal, a way to check it and everything it depends on done. The web page shows, and once `ultron board open` made your browser yours it also takes your answer to a blocked task; its other buttons give you the command to copy.
- **Memory.** You store a lesson or a decision with its source. An agent can propose one. A memory is replaced, never edited, and the old one stays as history. All of them are plain files on your disk.
- **Search.** One command looks in memories, tasks and the documents you listed: `ultron search "how do we deploy"`.
- **Stop.** `ultron halt` refuses new agents in the projects Ultron records, also when the rest of Ultron is down. What already runs goes on; with `--hard`, what the lane started is killed too.

Off until you turn it on in the config file. Two need more: picking memories out of what you typed also has a switch on the brain, and the lane has a file and a login of its own. The page of each in [the manual](#the-manual) says how.

- **Documents.** The markdown files of the folders you name go into the search.
- **Conversations.** What you typed and the final answers are kept and can be searched. Claude can also pick memories out of what you typed.
- **Limits.** The board shows how much of your plan's 5-hour and 7-day limits is used, once `ultron statusline` is your status line in Claude Code ([one line in its settings](docs/install.md#set-the-status-line)).
- **The lane.** Ultron opens Claude Code sessions by itself, only for the tasks you gave your ok. Its own sessions are fenced and cannot give that ok; a session that you open yourself could. One session writes, your check runs, another session reviews, and the result lands on your main branch.
- **Backup.** A dump of the database and the folders you name go to a restic server of yours, encrypted before they leave your Mac.

## What it needs

- A Mac, for now. The aim is any computer. Today it also builds on Linux, but there is no background service there and the lane does not start; on Windows it does not build yet.
- [Claude Code](https://code.claude.com/docs) and git.
- Docker Desktop, with about 1 GB of its memory free while the brain is built. Other engines were not tried.
- Go 1.21 or newer. The first line below lets it fetch the version this project uses, in that terminal only: the Go from Homebrew does not do that by itself. `install` and every update build with that setting too, whatever your own `go env` says, and change nothing in it.

| Part | Weight |
|---|---|
| Postgres, in Docker | 66 MB of memory and 0.2% of one core; at most 512 MB |
| The brain and its board, in Docker | 13 MB of memory and 0.1% of one core; at most 128 MB |
| The agent, in the background | 25 MB of memory and 0.1% of one core; on a Mac at work, 36 MB and 2% |
| The hook, on each Claude Code event | at most 3 ms for 95 of 100 events, plus the start of the process |
| The program | 27 MB of disk for each version; the newest 5 stay |
| The Docker images | 711 MB of disk for Postgres, 26 MB for the brain |
| The database, new | 66 MB of disk |
| Docker's build cache, which you can delete | 2.3 GB of disk |
| Go's modules, toolchain and build cache, which you can delete | 850 MB of disk |
| Search by meaning, if you choose it | 337 MB of memory measured, at most 768 MB |

One reading each. Those of a new install are from `scripts/first-install.sh --measure`, without search by meaning, after ten idle minutes.

## Install

```sh
export GOTOOLCHAIN=auto
git clone https://github.com/DanielSilva33/ultron.git && cd ultron
go run ./cmd/ultron init
go run ./cmd/ultron install
~/.local/bin/ultron brain up
~/.local/bin/ultron doctor
```

- `init` looks for what is missing and asks two things. One is the folder that holds your project folders: `~/code`, not `~/code/my-app`. Each folder right inside it is one project. The other is a name for this Mac.
- `install` shows what it will change and asks before it does.
- `brain up` asks whether search should also go by meaning. Say no: that is not available to others yet, since the model file it needs is not published ([which model it is](docs/adr/0004-embedder.md)). You get search by words. The first build took 40 seconds with 4 cores and a fast line, without the download of Postgres.
- `doctor` says what is right, what is wrong and the command that mends it. `RED` is something broken; `warn` is a missing detail that nothing depends on, and keeps the exit code 0. Its last line has the board's address and the file with the token to sign in.

Each command names the next one. Then put `~/.local/bin` on your `PATH` and start a Claude Code session in one of your projects: it shows under Runs. The board is empty until its first task: `ultron item add "Write the changelog"`, in the project's folder. A task reaches Done only on proof: a check you configured, your approval and the merge ([a first task, step by step](docs/board.md#a-first-task)). One that you finished yourself you close with `ultron item drop <id>`.

Claude does not use Ultron until you tell it to: [a few lines for your CLAUDE.md](docs/install.md#make-claude-use-it). For a newer version, see [Update](docs/install.md#update).

## What it does on your computer

**It adds** these, and needs no `sudo`:

- 12 hook entries in `~/.claude/settings.json`; a copy of the file as it was stays beside it;
- one background service, `dev.ultron.agent`, that starts at login, and its log in `~/Library/Logs`;
- the program in `~/.local/share/ultron` and the link `~/.local/bin/ultron`;
- `~/.config/ultron`: config, tokens, passwords, the record of events and the memories;
- in Docker: two containers that keep running, two networks, one volume and the images.

**It reads** the events that Claude Code hands to its hooks, and the session transcripts in `~/.claude/projects`, for the token counts. The first start also reads your old sessions' token counts: every transcript that is still on disk. With Conversations on it reads the text of the transcripts too.

**It keeps** nothing that you or Claude wrote, for a new project. It keeps the names of the project, this Mac, the model, the tools and the kinds of agent; ids, those of commits and transcripts too; times, sizes, counts, settings such as the permission mode, exit codes, and a fingerprint of each command.

For each project you can choose more. `ultron project tier demo-app standard` also keeps, each text cut to one short line:

- the folder a session works in, the path of its transcript, the repository and the task it is for;
- the files and folders its tools touch, and the site of each page it fetches;
- the program and subcommand of each command (`go test`), and the subject of each commit;
- the description each agent was started with, the marks it leaves (`ultron mark`) and the start of its final report.

With Conversations on, what you typed and the final answers of such a project are kept too. To keep nothing more of a project: `ultron project tier demo-app off`; what is stored stays. A file named `.ultron-ignore` in a project also keeps it out.

**As installed, it does not:**

- start a session or change your code;
- refuse anything Claude Code does, except new agents while you have it halted;
- answer other machines: the board and the database listen on `127.0.0.1` only;
- keep a text that looks like a password or a key. This is a filter by pattern: it can miss one.

**What leaves the machine.** Ultron sends no usage data to anybody. The build downloads images and packages from Docker Hub, the Go module proxy and npm; search by meaning adds one image from ghcr.io. These send more, once you turn them on:

- the lane's sessions talk to Claude with your login and use your plan; they read the web for research tasks; the lane sends code only to a repository that you name;
- picking memories out of what you typed sends to Claude, every 15 minutes, what you typed in the projects you allow, the date of each of your turns and the agent's last paragraph before it, the project's name, and the id, kind and title of up to 40 active memories, the project's and the global ones. Large pastes and turns where the filter finds a secret stay out, but a short paste, or a secret the filter does not know, can go along;
- the backup goes to the server you name;
- the lane also asks `api.anthropic.com` whether it is reachable, npm for packages, the pages that a research task links, and your own site after a send. A brain you put on another machine (`ULTRON_BRAIN_URL`) gets all that Ultron keeps.

## Take it off

```sh
~/.local/bin/ultron uninstall
```

It shows what goes and what stays, and asks. The hooks, the service, the containers and the program go. The database and `~/.config/ultron` stay. To delete these too, memories included, for good, run this in the folder you cloned, since the command is gone by then:

```sh
GOTOOLCHAIN=auto go run ./cmd/ultron uninstall --data ultron
```

The image of Postgres and the caches of Docker and Go stay, since other programs may use them. The uninstall names the command that clears each cache.

## State of the project

Young. One person made it for their own work and uses it on one Mac. Before you try it, know that:

- no first install by somebody else has been seen yet: `scripts/first-install.sh` walks the whole path for real, in an empty home on the author's Mac;
- it records Claude Code and no other coding agent;
- there is no ready-made download: it is built from source;
- search by meaning is not available to others yet, because its model file is not published. You get search by words, which finds less: on 24 questions of the author's, the right place was among the first five answers for 7, and with meaning for 11. Of the 24, 21 were in Portuguese over mostly English notes, and it was an earlier build ([what that says](docs/eval.md#what-the-numbers-can-say));
- a memory proposed in Portuguese is refused: memories are kept in English;
- memories do not reach a session by themselves: an agent has to search;
- nobody has measured whether the memories make later work better;
- commands and config keys can still change.

## The manual

- [Install, set up and remove](docs/install.md): the settings, another version, a way back.
- [The board](docs/board.md): how a task moves, the gate and the review.
- [Memory and search](docs/memory.md): what is remembered, how to search it, documents and conversations.
- [The lane](docs/lane.md): sessions that Ultron opens by itself, and what they may publish.
- [Hook, halt, governor and fence](docs/guards.md): what runs inside your sessions and what holds a command back.
- [Operations](docs/operations.md): the background agent, a killed run, old sessions, waste, backup.
- [Reference](docs/reference.md): the main variables, and the HTTP routes to read runs and tasks and to send events.
- [Measure the search](docs/eval.md) and [Contributing](docs/contributing.md): for whoever changes the code.

## Licence and credits

[MIT](LICENSE). The look of the panel and the board come from [harnaissance](https://github.com/lucianodiisouza/harnaissance), also under MIT. [THIRD_PARTY.md](THIRD_PARTY.md) lists what was taken and the licence of each part.
