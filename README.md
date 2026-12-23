# Hookline

**Self-hostable webhook delivery for apps and AI agents: signed, retried, observable, and never silently lost.**

[![CI](https://github.com/NatiYoni/hookline/actions/workflows/ci.yml/badge.svg)](https://github.com/NatiYoni/hookline/actions/workflows/ci.yml)

Your app hands Hookline an event once. Hookline signs it, delivers it to every subscribed endpoint, retries with
backoff when an endpoint is down, and keeps a record of every attempt so you can see what failed and replay it.

> **Status:** early development. Core delivery works and is integration-tested (milestones 1–2 below).
> Not production-ready yet.

**[Live demo](https://hookline-demo.onrender.com):** send an event and watch Hookline retry a flaky endpoint, dead-letter a down one and replay it:
see [docs/demo.md](docs/demo.md) for what it runs and how to deploy your own.

## Why

Sending webhooks looks like one `POST`. Doing it reliably means idempotent intake, a durable queue, retries that
don't stampede, signatures receivers can verify, protection against being used for SSRF, and a way to find out
what happened to event #48213. Hookline does those things in one small Go service on top of Postgres.

## Architecture

```mermaid
flowchart LR
  C[Your app] -- POST /v1/messages<br/>Idempotency-Key --> API[API]
  API -- one transaction --> PG[(Postgres<br/>messages · deliveries · attempts)]
  W[Workers] -- claim: SKIP LOCKED + lease --> PG
  W -- Standard Webhooks<br/>signed POST --> E[Endpoints]
  W -- attempt + outcome --> PG
```

- **Postgres is the queue** ([ADR-0001](docs/adr/0001-postgres-as-queue.md)): accepting a message and queueing its deliveries is one transaction.
- **At-least-once delivery with leases** ([ADR-0002](docs/adr/0002-at-least-once-delivery.md)): a crashed worker's deliveries are picked up when its lease expires.
- **Standard Webhooks signatures** ([ADR-0003](docs/adr/0003-standard-webhooks-signing.md)): receivers can use the official verification libraries.
- **Retries, dead letters, replay** ([ADR-0004](docs/adr/0004-retries-and-dead-letters.md)): exponential backoff with jitter, `Retry-After`, attempt budget and retry window.
- **Tenants and API keys** ([ADR-0005](docs/adr/0005-tenancy-and-auth.md)).

What Hookline guarantees, and the code and test behind each claim: **[docs/reliability.md](docs/reliability.md)**.
Threats and mitigations: [docs/security.md](docs/security.md).

## Quick start

```sh
docker compose up --build -d     # Postgres, Hookline on :8080, example receiver on :9000

# 1. Create a tenant (admin token from docker-compose.yml). Save the api_key.
curl -s -X POST localhost:8080/v1/tenants \
  -H 'Authorization: Bearer dev-admin-token-change-me' -d '{"name":"acme"}'
export KEY=hk_...

# 2. Add an endpoint. The secret matches the example receiver's default.
curl -s -X POST localhost:8080/v1/endpoints -H "Authorization: Bearer $KEY" \
  -d '{"url":"http://receiver:9000/webhooks","event_types":["order.paid"],
       "secret":"whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"}'

# 3. Send an event. Retrying with the same Idempotency-Key never creates a duplicate.
curl -s -X POST localhost:8080/v1/messages -H "Authorization: Bearer $KEY" \
  -H 'Idempotency-Key: order-42' -d '{"event_type":"order.paid","payload":{"order_id":42,"amount":1500}}'

docker compose logs receiver     # "verified <id>: {"type":"order.paid",...}"
```

## API

All tenant routes take `Authorization: Bearer <api key>`. Errors are `{"error":{"code":"...","message":"..."}}`.

| Method & path | Does |
|---|---|
| `POST /v1/tenants` *(admin)* | Create a tenant; returns its API key once |
| `POST /v1/endpoints` | Add an endpoint: `url`, optional `event_types` (empty = all), `description`, `secret`. Returns the signing secret once |
| `GET /v1/endpoints` · `GET /v1/endpoints/{id}` | List (`?limit=1..200`) / read endpoints |
| `DELETE /v1/endpoints/{id}` | Disable an endpoint; its pending deliveries stop |
| `POST /v1/messages` | Send `{event_type, payload}`. Optional `Idempotency-Key` header: same key + same body → `200` with the original and `Idempotent-Replayed: true`; same key + different body → `409` |
| `GET /v1/messages/{id}` | The message and the status of each delivery |
| `GET /v1/deliveries/{id}/attempts` | Every attempt: status code, error, duration, response excerpt |
| `POST /v1/deliveries/{id}/replay` | Re-queue a dead or succeeded delivery with a fresh retry budget |
| `GET /healthz` · `GET /readyz` | Liveness · database reachability |
| `GET /v1/ops/health` *(admin)* | Queue backlog and age; `503` when falling behind |

**What receivers get:** a `POST` with body `{"type","timestamp","data"}` and headers `webhook-id`,
`webhook-timestamp`, `webhook-signature`. Verify with any [Standard Webhooks library](https://github.com/standard-webhooks/standard-webhooks)
or see [`examples/receiver`](examples/receiver/main.go). Delivery is at-least-once: dedupe on `webhook-id`.

## Configuration

| Variable | Default | |
|---|---|---|
| `DATABASE_URL` | required | Postgres connection string |
| `HOOKLINE_ADMIN_TOKEN` | required for API | ≥ 16 characters |
| `HOOKLINE_ROLE` | `all` | `api`, `worker` or `all` |
| `HOOKLINE_LISTEN_ADDR` | `:8080` | |
| `HOOKLINE_WORKER_CONCURRENCY` | `16` | In-flight deliveries per process |
| `HOOKLINE_REQUEST_TIMEOUT` | `15s` | Per attempt |
| `HOOKLINE_WORKER_LEASE` | `60s` | Must exceed the request timeout |
| `HOOKLINE_MAX_ATTEMPTS` · `HOOKLINE_RETRY_WINDOW` | `12` · `72h` | Retry budget |
| `HOOKLINE_BACKOFF_BASE` · `HOOKLINE_BACKOFF_MAX` | `5s` · `6h` | |
| `HOOKLINE_MAX_PAYLOAD_BYTES` | `262144` | Request body cap |
| `HOOKLINE_ALLOW_PRIVATE_NETWORKS` | `false` | Disables SSRF protection. Local development only |

## Checks

```sh
make fmt lint            # gofmt, go vet, golangci-lint
make test                # unit tests (no database)
make test-integration    # unit + integration against Postgres 16, coverage floor 80%
```

CI runs all of these plus `govulncheck` and a Docker build on every push and pull request.
How changes are made: [CONTRIBUTING.md](CONTRIBUTING.md).

## Roadmap

| Milestone | Scope | |
|---|---|---|
| 1. Design + skeleton | ADRs, migrations, health checks, CI | ✅ |
| 2. Core delivery | Signed delivery, retries, idempotency, DLQ + replay, integration tests | ✅ |
| 3. Failure handling | Circuit breaker, per-tenant rate limits, retention, chaos test (kill workers mid-delivery) | |
| 4. Observability + load | OpenTelemetry, Prometheus, Grafana dashboard, k6 benchmark table | |
| 5. Dashboard + SDKs | Next.js dashboard, TypeScript and Python SDKs, NestJS receiver module | |
| 6. AI-agent layer | MCP server (`send_event`, `list_failed_deliveries`, `replay_message`, `get_endpoint_health`) with scoped keys and an audit log; durable callbacks for long-running agent jobs | |
| 7. Evals + security | LLM failure explainer with secret redaction, 50-scenario eval suite in CI, threat model | |
| 8. Ship | Public demo, Chapa payment-callback example, write-up | |

## License

[MIT](LICENSE)
