# DA-15: Rate limits key on identity

Status: accepted.

## Decision

The edge proxy replaces the forwarded client address with a rotating egress address, so rate limits key on the site id, the account email or the API key, never on the IP.

## Measurement

Two requests from one laptop arrived with different forwarded addresses within a minute.
