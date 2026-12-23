# DA-12: Move sessions to Postgres

Status: accepted. Supersedes DA-07.

## Decision

Login sessions move to Postgres, in an unlogged table with a 24 hour expiry. MySQL is retired.

## Consequences

One database engine to operate. Session writes are not crash-safe, which is acceptable: a lost session means signing in again.
