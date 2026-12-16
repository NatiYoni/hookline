# Reliability: what Hookline guarantees, and what backs each claim

> *"If I hand Hookline a message, will my customer's endpoint get it, exactly how many times, and how will I know if it didn't?"*

Short answer: **once Hookline answers `201`, the message is in Postgres and will be delivered at least once,
or end up in the dead-letter state where you can see why and replay it.** Nothing is held only in memory.

## Architecture in one paragraph

The API writes a message and one `deliveries` row per subscribed endpoint in a single transaction.
`deliveries` *is* the queue. Workers claim due rows with `FOR UPDATE SKIP LOCKED`, lease them, sign the
payload (Standard Webhooks), POST it, record the attempt, and either finish the row or schedule a retry.
A worker that dies simply lets its lease expire.

```mermaid
flowchart LR
  C[Your app] -- POST /v1/messages<br/>Idempotency-Key --> API[API<br/>stateless, N instances]
  API -- one transaction --> PG[(Postgres<br/>messages · deliveries · attempts)]
  W[Workers<br/>N instances] -- claim: SKIP LOCKED + lease --> PG
  W -- signed POST --> E[Customer endpoints]
  W -- attempt + outcome<br/>only if lease still held --> PG
  OPS[Uptime monitor] -- GET /v1/ops/health --> API
```

## The rules

| # | Rule | Backed by | Proved by |
|---|---|---|---|
| **R1** | A delivery is held by one worker at a time. Claims use `FOR UPDATE SKIP LOCKED` and a lease (`next_attempt_at` + `lease_token`). If the worker dies, the lease expires and another worker delivers it. A late result from the dead worker is discarded. | `store.ClaimDue`, `store.CompleteAttempt` | `TestConcurrentWorkersDeliverEachMessageOnce`, `TestCrashedWorkerLeaseExpiresAndMessageIsDelivered` |
| **R2** | Accepted means queued: the message and all its delivery rows are written in one transaction. | `store.CreateMessage` | `TestFanOutRespectsEventFilterAndDisabledEndpoints` |
| **R3** | Idempotency keys are a unique constraint per tenant. The same key with the same request returns the original message; with a different request it returns `409`. | `messages (tenant_id, idempotency_key)`, `request_hash` | `TestIdempotencyKey` |
| **R4** | Many instances can start at once: migrations run under a Postgres advisory lock. | `store.Migrate` | `TestMigrateIsIdempotent` |
| **R5** | Failures are retried with exponential backoff and jitter, honouring `Retry-After`, within an attempt budget and a retry window. Then the delivery is **dead** (the dead-letter state) and can be replayed with a fresh budget. `410 Gone` stops retries at once. | `delivery.Backoff`, `Worker.decide`, `store.ReplayDelivery` | `TestRetriesWithBackoffUntilSuccess`, `TestDeadLetterThenReplay`, `TestRetryWindowGivesUp`, `TestGoneIsNotRetried` |
| **R6** | Every attempt is recorded (status, error, duration, first 4 KB of the response). `/v1/ops/health` answers `503` when the due backlog or the oldest due delivery crosses a threshold. | `attempts` table, `api.opsHealth` | `TestOpsHealthDegradesWhenQueueFallsBehind` |
| **R7** | Hookline cannot be pointed at private networks: URLs are checked when saved, every connection is checked after DNS resolution, and redirects are not followed. | `netguard`, `delivery.NewWorker` | `TestPrivateAddressBlockedAtDialTime`, `netguard` unit tests |
| **R8** | Shutdown is graceful: on `SIGTERM` the API stops accepting, workers stop claiming and finish in-flight attempts. | `cmd/hookline`, `Worker.Run` | manual; automated chaos test planned (HL milestone 3) |

## Failure modes

| What fails | What happens | Rule |
|---|---|---|
| Endpoint returns 5xx, 4xx, times out or refuses connections | Retried: 5 s, 10 s, 20 s … capped at 6 h, with jitter, up to 12 attempts within 72 h (all configurable). Then dead, visible via the API, replayable. | R5 |
| Endpoint returns `429`/`503` with `Retry-After` | Next attempt waits at least that long (capped). | R5 |
| Endpoint returns `410 Gone` | Dead immediately. | R5 |
| Worker process is killed mid-delivery | Lease expires (default 60 s), another worker delivers. The receiver may see the message twice, so it should dedupe on `webhook-id`. | R1 |
| Two workers poll at once | `SKIP LOCKED`: they claim different rows. | R1 |
| Postgres restarts | API returns `500`/`503` (`/readyz` fails); workers log claim errors and keep polling. No accepted message is lost, because it was committed before `201`. | R2 |
| Client retries `POST /v1/messages` after a timeout | With an `Idempotency-Key`: no duplicate. Without one: a second message. | R3 |
| Endpoint disabled while deliveries are pending | Those deliveries go dead with `endpoint disabled` instead of being sent. | — |
| Endpoint URL resolves to a private address (DNS rebinding) | Blocked at dial time; delivery goes dead with a "not allowed" error. | R7 |
| Workers fall behind | `/v1/ops/health` returns `503` once ≥ 1000 deliveries are due or the oldest has waited ≥ 5 min. | R6 |

## Delivery semantics

**At-least-once.** Exactly-once delivery over HTTP is not possible: if the receiver processes a request and the
connection drops before Hookline reads the response, Hookline must retry. Every attempt for a message carries the
same `webhook-id`, so receivers dedupe on it. See [ADR-0002](adr/0002-at-least-once-delivery.md).

**No ordering guarantee** between messages to the same endpoint. Retries can reorder them. Receivers that need
order should use a sequence number or timestamp in the payload.

## Scale path

- **Now:** one Postgres, N stateless API and worker processes. Claiming is a single indexed `UPDATE … SKIP LOCKED`.
- **Next:** measure with k6 (milestone 4) and publish msgs/s and p99 here.
- **Later, if the numbers ask for it:** partition `deliveries` by time, add retention for finished rows, or move
  the hot queue to a log (Kafka/NATS) behind the same interface. That would be a new ADR.
