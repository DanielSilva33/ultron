# DA-07: Store sessions in MySQL

Status: superseded by DA-12.

## Decision

Login sessions live in the MySQL instance next to the orders table, expiring after 24 hours.

## Consequences

One more database engine to back up and patch.
