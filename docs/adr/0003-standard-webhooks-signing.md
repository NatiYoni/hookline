# ADR-0003: Sign payloads with the Standard Webhooks scheme

**Status:** Accepted · **Date:** 2026-12-16

## Context

Receivers need to know a request came from Hookline and was not replayed. Inventing a signature format would
force every receiver to write custom verification code.

## Decision

Follow the open [Standard Webhooks](https://www.standardwebhooks.com/) specification:

- Headers `webhook-id` (the message id), `webhook-timestamp` (Unix seconds) and `webhook-signature`.
- Signature: `v1,` + base64(HMAC-SHA256(secret, "{id}.{timestamp}.{body}")).
- Secrets are 32 random bytes, shown as `whsec_<base64>`.
- `webhook-signature` may hold several space-separated signatures, so a secret can be rotated with an overlap window.
- Receivers reject timestamps more than 5 minutes from their clock (replay protection).
- Body: `{"type": ..., "timestamp": ..., "data": <your payload>}`.

`internal/signing` is tested against the specification's published test vector.

## Alternatives considered

- **Custom header scheme** (as many providers do). No interoperability, more docs to write.
- **Asymmetric signatures (ed25519, `v1a`).** Lets receivers verify without holding a secret. Worth adding later;
  the format already allows it.

## Consequences

- Receivers can use the official Standard Webhooks libraries in many languages.
- Secrets are stored in plaintext in Postgres because HMAC needs them. Encrypting them at rest with a key from
  the environment is a follow-up (see `docs/security.md`).
