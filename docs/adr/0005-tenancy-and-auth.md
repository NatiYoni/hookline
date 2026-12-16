# ADR-0005: Tenancy and API authentication

**Status:** Accepted · **Date:** 2026-12-16

## Context

Hookline is self-hosted, but one deployment may serve several apps or customers. Each must see only its own
endpoints, messages and deliveries.

## Decision

- **Tenants** own endpoints, messages and deliveries. Every tenant-facing query filters by `tenant_id`; an id that
  belongs to another tenant answers `404`, not `403`, so ids cannot be probed.
- **API keys** (`hk_` + 192 random bits) are sent as `Authorization: Bearer`. Only the SHA-256 hash is stored;
  the plaintext is returned once, when the tenant is created. A fast hash is enough because the keys are random,
  not passwords.
- **Admin token** (`HOOKLINE_ADMIN_TOKEN`, ≥ 16 chars) guards tenant creation and `/v1/ops/health`, compared in
  constant time.

## Alternatives considered

- **OAuth / OIDC.** Right for a hosted SaaS, too heavy for a self-hosted service at this stage.
- **Postgres row-level security.** Stronger isolation, but harder to debug and test. Revisit if tenants ever get
  direct database access.

## Consequences

- Key rotation, key scopes (needed for the MCP server's per-tool scopes) and per-tenant rate limits are follow-ups.
- Losing an API key means creating a new one; there is no recovery by design.
