# How we work on Hookline

These rules keep `main` releasable and make every change easy to review,
even when one person is doing all of the work.

## 1. Every change has a key

- Work starts from a GitHub issue. Its key is `HL-<issue number>` (issue #12 is `HL-12`).
  A small change with no issue uses its own PR number.
- Branch: `HL-<n>-<short-slug>`, for example `HL-12-circuit-breaker`.
- One concern per branch. If you find a second problem, open a second issue.

## 2. Commit and PR titles say what changed for the user

Format: `HL-<n> <type>(<scope>): <outcome in plain words>`

- `type` is one of `feat`, `fix`, `test`, `perf`, `refactor`, `docs`, `ci`, `chore`.
- `scope` is the area: `api`, `worker`, `store`, `signing`, `netguard`, `docs`, `ci`.
- Describe the outcome, not the mechanism:
  - Good: `HL-14 fix(worker): a crashed worker's deliveries are retried within one lease`
  - Weak: `HL-14 fix(worker): change UPDATE query`

## 3. Pull requests

Every change lands through a PR, and CI must be green before merge.
The PR description follows [the template](.github/pull_request_template.md):

| Section | What goes in it |
|---|---|
| **Why** | The problem, with evidence (failing run, issue, numbers). |
| **What changed** | The approach. A table when several modules change. |
| **Verified** | The exact checks you ran and their numbers (tests, coverage, benchmark). |
| **Not done here** | Known gaps and follow-ups, each with an issue key. |
| **Ops** | Migrations, new settings, anything a deployer must do. |

If you made an assumption (a guessed key, an unconfirmed requirement), say so in the PR.

## 4. Checks (all run in CI on every push and PR)

```sh
make fmt lint            # gofmt, go vet, golangci-lint
make test                # unit tests, no database
make test-integration    # unit + integration against Postgres, coverage floor 80%
go run golang.org/x/vuln/cmd/govulncheck@latest ./...   # known vulnerabilities fail the build
```

- **Unit tests** (`internal/...`) need no database and run in milliseconds.
- **Integration tests** (`test/integration`) run the API, store and workers against a real Postgres 16.
  The queue's locking is the thing being tested, so it is never mocked.
- **Coverage floor:** 80% of statements in `internal/`. Raise it when you can; never lower it to get green.
- A bug fix comes with a test that failed before the fix.
- Never skip, disable or loosen a test to make CI pass.

## 5. Reliability rules are numbered

The guarantees Hookline makes are listed as **R1, R2, …** in [docs/reliability.md](docs/reliability.md).
Code that implements a rule names it in a comment (`// R1: ...`), and every claim in the docs
points at the code and the test that back it. A PR that changes a rule updates that table.

## 6. Design decisions are written down

Decisions that are expensive to reverse get an ADR in [`docs/adr/`](docs/adr): context, decision,
alternatives, consequences. Change a decision by adding a new ADR that supersedes the old one.

## 7. Defaults that are not up for debate

- Postgres is the source of truth. Idempotency and deduplication are database constraints, not memory.
- Everything is bounded: request bodies, stored responses, list sizes, retries, retry windows.
- Secrets are never logged. API keys are stored hashed and shown once.
- Outbound requests go through the network guard (no private addresses, no redirects).
- Health endpoints page when the system is **falling behind**, not only when it is down.
