# Payment lessons

## Idempotency key on every charge

Every charge request carries an idempotency key derived from the invoice id, so a retried request never charges twice.

## Store amounts in cents

Amounts are integers in the smallest currency unit. Floats lose cents on rounding.
