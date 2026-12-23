# DA-18: Nightly encrypted backups

Status: accepted. Supersedes DA-09.

## Decision

The database is dumped every night at 03:00 UTC, encrypted with restic, and copied to a second machine. Restores are rehearsed monthly.
