# ADR-0001: Postgres is the store and the queue

**Status:** Accepted · **Date:** 2026-12-16

## Context

Hookline must never lose an accepted message, must survive process crashes, and should be easy to self-host.
Every message needs a durable record anyway (for status, replay and audit).

## Decision

Use one Postgres 16 database for everything. The `deliveries` table is the queue: workers claim due rows with
`SELECT … FOR UPDATE SKIP LOCKED` inside an `UPDATE` that sets a lease. Accepting a message and queueing its
deliveries is one transaction (transactional outbox, R2).

## Alternatives considered

- **Kafka / NATS JetStream / RabbitMQ.** Higher throughput ceiling, but a second stateful system to run, and
  the "write to DB, then publish" step needs its own outbox to avoid losing messages. Overkill before we have
  numbers showing Postgres is the bottleneck.
- **Redis lists / streams.** Fast, but durability depends on persistence settings, and status/replay would still
  need a database.

## Consequences

- One dependency to run and back up. `docker compose up` is the whole stack.
- Delivery state, history and the queue can be joined in SQL, which makes the API and debugging simple.
- Throughput is bounded by Postgres write capacity. Milestone 4 measures it; if it is not enough, the queue moves
  behind an interface to a log system in a new ADR.
- Finished rows accumulate. A retention job is needed before production use (tracked for milestone 3).
