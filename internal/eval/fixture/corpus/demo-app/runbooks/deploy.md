# Deploy runbook

## Roll back a bad release

Redeploy the previous image from the dashboard, then open an incident note. Do not revert the migration: migrations are additive.

## Rotate the signing key

Generate a new key, add it as the secondary, wait one token lifetime, then promote it and drop the old one.
