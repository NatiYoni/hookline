# ADR-0004: Retries, dead letters and replay

**Status:** Accepted · **Date:** 2026-12-16

## Context

Receivers fail in many ways: deploys, outages, expired certificates, rotated secrets, bugs. Most are fixed within
hours. Retrying too fast overloads a recovering receiver; giving up too early loses events.

## Decision

- **Backoff:** delay before retry *n* is `base × 2^(n-1)`, capped (default 5 s → 6 h), with *equal jitter*
  (uniform in [d/2, d]) so retries from many deliveries spread out but never collapse to zero.
- **Retry-After** on any response raises the next delay to at least that value (capped).
- **Budget:** at most 12 attempts within a 72-hour window from the first attempt (configurable).
- **What is retried:** every network error and every non-2xx except `410 Gone`, which means "stop".
  4xx is retried because receivers often return 401/404 during a bad deploy or secret rotation.
- **Dead letters:** when the budget or window runs out, the delivery's status becomes `dead` with the last error.
  Dead deliveries stay queryable.
- **Replay:** `POST /v1/deliveries/{id}/replay` re-queues a dead or succeeded delivery with a fresh budget and
  window. Attempt numbers keep counting, so history is never overwritten.
- Requests to blocked addresses (R7) and to disabled endpoints are not retried.

## Alternatives considered

- **Fixed schedule table** (e.g. 5 s, 5 min, 30 min, 2 h …). Easier to explain, but no jitter means synchronized
  retry storms after an outage.
- **Separate dead-letter table.** Moving rows between tables adds a failure point; a status value is enough.

## Consequences

- Up to 72 h of history per failing endpoint. A per-endpoint circuit breaker (milestone 3) will stop hammering
  endpoints that fail everything.
- Replay is safe to call repeatedly only on finished deliveries; replaying a pending one returns `409`.
