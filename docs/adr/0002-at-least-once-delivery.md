# ADR-0002: At-least-once delivery with leases

**Status:** Accepted · **Date:** 2026-12-16

## Context

A worker can die at any point: before sending, mid-request, or after the receiver answered but before the result
was saved. Exactly-once delivery over HTTP is impossible, because a lost response is indistinguishable from a lost
request.

## Decision

- Deliver **at least once**. Every attempt for a message carries the same `webhook-id`; receivers dedupe on it.
- A claim sets a **lease**: `next_attempt_at = now() + lease` and a fresh random `lease_token`. While the lease is
  live, no other worker can claim the row (it is not due). If the worker dies, the row becomes due again.
- The worker saves its result with `WHERE id = $1 AND lease_token = $2`. If the lease was lost, nothing is
  written (`ErrLeaseLost`), so a slow worker can never overwrite a newer result.
- The lease (default 60 s) must exceed the HTTP timeout (default 15 s); config validation enforces it.
- Transactions are never held open across the HTTP call.

## Alternatives considered

- **Hold the row lock for the whole HTTP call.** Simple, but a slow endpoint pins a connection and a transaction
  per in-flight delivery, which limits concurrency to the pool size.
- **At-most-once (mark sent before sending).** Loses messages on crash. Not acceptable for payments callbacks.

## Consequences

- Receivers must be idempotent on `webhook-id`. The docs and the example receiver say so.
- After a crash, a delivery waits up to one lease before it is retried.
- No ordering guarantee between messages to one endpoint.
