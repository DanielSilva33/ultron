# Real hook payloads: what Claude Code sends

Claude Code 2.1.351, macOS, headless `claude -p --model haiku`, 2026-12-17.
Scratch project with a project-level `.claude/settings.json` registering a capture
command on all 35 documented events. Captures: `real/*.json` (home path -> `/Users/u`,
prompts, summaries, messages and long descriptions -> `<text>`/`<desc>`).
Mutation and kill runs have no fixture; their evidence is quoted below.

## Answers

| Question | Answer | Evidence |
|---|---|---|
| PostToolBatch exists | yes | `real/PostToolBatch.main.json`; fires after every tool batch, before the next model call. Has `tool_calls[]` (`tool_name`, `tool_input`, `tool_use_id`, `tool_response` as the model-visible string, not the structured PostToolUse object) |
| PostToolBatch carries `agent_id` | yes, in a subagent | `real/PostToolBatch.subagent.json` has `agent_id` + `agent_type`; `real/PostToolBatch.main.json` has neither |
| `effort`, `model` | on every tool event and Stop/SubagentStop, main and subagent. Not on SessionStart (only `model`, and only for `source=compact`; startup and resume have none), SessionEnd, UserPromptSubmit, SubagentStart, PreCompact/PostCompact | `effort` is `{"level":"medium"}`; `model` e.g. `claude-haiku-5-5`; also new `context_window.context_window_size`. Scan of every capture: PreToolUse/PostToolUse/PostToolUseFailure/PostToolBatch 100% with both; `real/SessionStart.startup.json` has neither, `real/SessionStart.compact.json` has `model` |
| SubagentStop on a killed subagent | no | SIGTERM to `claude -p` mid-subagent: only `SessionEnd` fires (`real/SessionEnd.sigterm.json`, `reason:"other"`), no SubagentStop. SIGKILL: no event at all (no SessionEnd either); the subagent's `sleep` Bash child is orphaned and keeps running |
| SessionEnd on kill | SIGTERM yes, SIGKILL no | above |
| `async: true` blocks the agent | no | async PostToolUse hook that sleeps 6 s: the next PostToolBatch arrived 47 ms after the hook started, Stop 2.4 s after; SessionEnd fired 2.6 s after the hook started, before its 6 s sleep ended, and the hook's "end" log line never appeared in the following 7 s: the hook is killed at session end |
| `async` ordering / output | `updatedToolOutput` ignored; `additionalContext` is kept and delivered late | async hook returning `updatedToolOutput` `ASYNC-REPLACED`: the model saw `hello` unchanged. With a 2 s async hook and a later 6 s tool call, the model reported `CTX-ASYNC-REPLACED` attached to a later call (delivery on a later turn, not the one that triggered it) |
| `updatedToolOutput`, main session, success | yes (works for built-in Bash, shape `{stdout,stderr,interrupted,isImage}`) | sync PostToolUse hook: model reported `echo hello` stdout as `SYNC-REPLACED` |
| `updatedToolOutput`, subagent, success | yes | same hook inside a general-purpose subagent: subagent reported stdout `SYNC-REPLACED` |
| `updatedToolOutput`, exit != 0 | no | the failing call (`false`) fires `PostToolUseFailure` (no `tool_response`, field `error:"Exit code 1"`), not PostToolUse. A hook returning `updatedToolOutput` there is ignored in both main and subagent: the model still saw `Exit code 1`. `additionalContext` on PostToolUseFailure is delivered |

## Shapes that differ from the inferred fixtures

- `SubagentStop` for an Agent-tool subagent has **no `last_assistant_message`** (foreground or background): `real/SubagentStop.background.json`, `real/SubagentStop.foreground.json`. It has `agent_transcript_path`, `background_tasks`, `session_crons`, `stop_hook_active`. The report text arrives as a `SubagentHandback` tool call inside the subagent: `real/PostToolUse.SubagentHandback.json` (`tool_input.message`). The hook now projects that as `handback`.
- A **compaction fires `SubagentStop`** with `agent_type:""` and the whole summary as `last_assistant_message` (`real/SubagentStop.compaction.json`). No SubagentStart precedes it. The hook now skips the handback for an empty `agent_type`.
- Agent tool defaults to background in `-p`: `PostToolUse` for tool `Agent` has `tool_response.status:"async_launched"` with `agentId`, `outputFile` (`real/PostToolUse.Agent.async.json`); Only with an explicit foreground request is it `status:"completed"` (`real/PostToolUse.Agent.completed.json`). The main session then gets a `UserPromptSubmit` carrying the hand-back as `<agent-message ...>` (`real/UserPromptSubmit.subagent-handback.json`).
- `Stop` has `background_tasks[]` (running subagents) and `session_crons`; a Stop with a running subagent fires before the subagent ends (`real/Stop.background-running.json`), and a second Stop follows.
- `Bash` `tool_response` gains `noOutputExpected`; `PostToolUseFailure` carries `error`, `is_interrupt`, `duration_ms`, no `tool_response`.
- `SessionStart` has `source`: `startup`, `resume` (extra: `seconds_since_last_response`, `context_tokens`, `prompt_cache_likely_expired`, `estimated_cache_write_usd`), `compact`.
- `PreCompact`: `trigger`, `custom_instructions`; `PostCompact`: `trigger`, `compact_summary`.
- `MessageDisplay` (streaming deltas) and `InstructionsLoaded` are new noise events; `prompt_id` is on most events. `SubagentStart` has no `effort`/`model`.
- `SessionEnd.reason` was `other` for a normal `-p` finish and for SIGTERM.

## Not covered

`StopFailure`, `PermissionDenied`, `Notification`, worktree, Elicitation and the other docs events were not triggered; their fixtures stay inferred. Interactive (non-`-p`) sessions were not run: `prompt_input_exit` and the foreground-subagent default there are unverified.
