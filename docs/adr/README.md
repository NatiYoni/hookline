# Architecture decision records

| ADR | Decision | Status |
|---|---|---|
| [0001](0001-postgres-as-queue.md) | Postgres is the store and the queue | Accepted |
| [0002](0002-at-least-once-delivery.md) | At-least-once delivery with leases | Accepted |
| [0003](0003-standard-webhooks-signing.md) | Sign payloads with the Standard Webhooks scheme | Accepted |
| [0004](0004-retries-and-dead-letters.md) | Retries: backoff, budget, window, dead letters, replay | Accepted |
| [0005](0005-tenancy-and-auth.md) | Tenancy and API authentication | Accepted |

Format: Context, Decision, Alternatives considered, Consequences. To change a decision, add a new ADR that supersedes the old one.
