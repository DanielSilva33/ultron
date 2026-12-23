Hook payloads built from the documented shapes (code.claude.com/docs/en/hooks,
2026-12-17), not captured. Real captures replace them, one set per Claude
Code version. The cwd root is `/Users/dev/www` (`edge.FixtureRoot`), project `demo-app`.

`real/` holds scrubbed captures from Claude Code 2.1.351; see SPIKE.md. The
top-level fixtures stay for events the spike did not trigger (cwd root `/Users/dev/www`);
real ones use `/Users/u/www` (`edge.RealRoot`).

`PermissionDenied.Bash.json` is inferred, not documented or captured: the PreToolUse
payload with the event renamed, so it names the same `tool_use_id`.
