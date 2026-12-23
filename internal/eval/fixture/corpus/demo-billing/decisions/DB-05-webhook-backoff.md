# DB-05: Exponential webhook backoff

Status: accepted. Supersedes DB-02.

## Decision

A failed payment webhook is retried with exponential backoff, from 30 seconds up to 6 hours, for three days, then parked for the operator.
