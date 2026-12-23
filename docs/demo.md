# Public demo

Setting `HOOKLINE_DEMO=true` turns a Hookline instance into a self-serve demo
(`internal/demo`):

- **`GET /`** serves a dashboard that drives the real public API: send an event,
  watch it fan out, see each attempt, replay dead deliveries.
- **`POST /demo/session`** creates a throwaway tenant with three endpoints that point
  back at built-in receivers: one always answers 204, one fails the first two
  attempts of each message with 503 + `Retry-After`, and one answers 500 until the
  visitor brings it back up. Every receiver verifies the Standard Webhooks signature
  and flags redeliveries of a `webhook-id` it already accepted.
- **Guards for a public instance:** creating or deleting endpoints is refused (so the
  service can't be used to send requests to arbitrary URLs), and sessions and
  messages are rate-limited per visitor and in total.

Receiver state is in memory, so after a restart old sessions answer `410 Gone`, which
Hookline treats as final, and the dashboard starts a new session.

## Deploying on Render

[`render.yaml`](../render.yaml) deploys the demo on Render's free plan: one web
service running the API, workers and dashboard. Render allows one free Postgres per
workspace, so the blueprint reuses an existing database and sets
`HOOKLINE_DB_SCHEMA=hookline`, which keeps every Hookline table in its own schema
and leaves the other application's tables alone.

[![Deploy to Render](https://render.com/images/deploy-to-render-button.svg)](https://render.com/deploy?repo=https://github.com/NatiYoni/hookline)

Free web services sleep after 15 minutes without traffic, so the first request after
that takes about a minute. Free Postgres databases expire after 30 days; recreate the
database (or move to a paid plan) to keep the demo running.
