# Architecture

## Request flow

A request passes the edge proxy, then the API middleware chain (request id, auth, rate limit), then the handler.

## Cache layer

Read-heavy settings are cached in Redis for 60 seconds. A write deletes the key; nothing refreshes it on a timer.
