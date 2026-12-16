# Security notes

| Threat | Mitigation | Status |
|---|---|---|
| SSRF: endpoint URL pointing at internal services or cloud metadata | URL checked on save (https only, no private/loopback/link-local IPs, no `localhost`/`.internal`); every connection checked after DNS resolution; redirects not followed (R7) | Done |
| DNS rebinding | Dial-time check on the resolved IP | Done |
| Forged or replayed webhooks | Standard Webhooks HMAC signature + 5-minute timestamp tolerance | Done |
| Leaked API key | Keys stored as SHA-256 hashes, shown once | Done; revocation API is a follow-up |
| Cross-tenant access | Every query scoped by tenant; foreign ids return 404 | Done |
| Oversized requests / responses | Request body cap (256 KB default), stored response capped at 4 KB | Done |
| Internal errors leaking details | 500s return a generic message; details go to logs with the request id | Done |
| Endpoint secrets readable by anyone with DB access | Plaintext today (HMAC needs them) | Follow-up: encrypt at rest |
| Abuse by one tenant | — | Follow-up: per-tenant rate limits (milestone 3) |
| Prompt injection via webhook bodies into the AI failure explainer | — | Planned with the explainer (milestone 7): redact secrets, treat bodies as data |

`HOOKLINE_ALLOW_PRIVATE_NETWORKS=true` turns the SSRF checks off and also allows plain `http`. It exists for local
development and tests only and logs a warning at startup.
