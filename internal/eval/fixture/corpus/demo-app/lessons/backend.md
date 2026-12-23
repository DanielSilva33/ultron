# Backend lessons

## Build database URLs with net/url

Passwords can hold characters that break a hand-built connection string. Build it with net/url so every part is escaped.

## Never log a subject identifier

Logs leave the region. Log the request id and the tenant id, never the subject id, an email or a token.
