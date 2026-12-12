# HookRelay

A small, readable **signed webhook delivery engine** in Go, backed by **Postgres only**.
Think of it as a tiny Svix: tenants register endpoints, publish messages, and HookRelay
delivers each message to each matching endpoint with
[Standard Webhooks](https://www.standardwebhooks.com/) signatures, retries with jitter,
`Retry-After` handling, a per-endpoint circuit breaker, SSRF-safe sending and a dead state
you can replay.

The engine and tenant API are implemented. Database tests exercise leases, fencing,
replay budgets and shutdown. `make e2e` and `make chaos` run isolated local Compose
stacks with signed HTTP delivery. Nothing has been deployed to a cloud account.

## Why does this exist when River and Svix do?

They are better choices for real use:

- **[River](https://riverqueue.com/)** is the right tool for background jobs inside a Go
  application on Postgres: transactional enqueue, a mature rescuer/cleaner, a UI.
- **[Svix](https://www.svix.com/)** is the right tool if you want webhook delivery as a
  hosted (or self-hosted) product.

HookRelay is a deliberately small service for **studying and demonstrating the delivery
problem end to end**: leases and fencing, at-least-once semantics, retry schedules,
circuit breaking, SSRF, graceful shutdown, and Postgres-as-a-queue hygiene, in code short
enough to read in an afternoon. **If you need this in production tomorrow, use River
(embedded) or Svix (service).** The longer answer is in
[ADR-0001](docs/adr/0001-why-build-hookrelay.md).

## Non-goals

- **Ordering.** Delivery is at-least-once and unordered; receivers dedupe on `webhook-id`.
- **Priorities.** No priority queues; FIFO on `run_at`.
- **Cron / scheduled jobs.** Not part of webhook delivery.
- **Redis, Kafka or any second datastore.** Postgres is the queue (`FOR UPDATE SKIP LOCKED`),
  polling is the correctness floor and `LISTEN/NOTIFY` is an optional accelerator.
- **Fairness between tenants.** A noisy tenant can delay others today (FIFO on `run_at`);
  per-tenant round-robin claiming is a known follow-up.

## Status

| Area | State | Where |
|---|---|---|
| Schema + migrations (goose, embedded) | Implemented, tested up/down/up | `internal/store/migrations` |
| Hot-path SQL: claim, fenced finish, reap, release (sqlc) | Implemented, tested against real Postgres (50 goroutines × 5000 rows, fencing, reaper) | `internal/store/queries`, `internal/store/store.go` |
| Transactional fan-out + `Idempotency-Key` | Implemented, tested (incl. concurrent same-key) | `internal/store/publish.go` |
| Standard Webhooks signing/verification | Implemented; official test vector + cross-check with the official Go library | `internal/webhook/signature.go` |
| Status classifier, `Retry-After`, SSRF dial guard, sender | Implemented, table-tested | `internal/webhook` |
| Retry schedule + jitter, circuit-breaker math | Implemented, table-tested (pure functions) | `internal/engine/retry.go`, `circuit.go` |
| **Engine loop: claim, attempt, fenced finish, reaper, cleaner, NOTIFY, shutdown** | Implemented, with race-tested lifecycle and invariant coverage | `internal/engine/engine.go` |
| REST API: endpoints, messages, health, metrics | Implemented: `POST /v1/endpoints`, `GET /v1/endpoints/{id}`, `POST /v1/messages`, `GET /v1/messages/{id}`, `/healthz`, `/readyz`, `/metrics` | `internal/httpapi` |
| REST API: PATCH endpoint, recover, list deliveries, retry | Implemented, tenant-scoped and contract-tested | `internal/httpapi/routes.go` |
| Telemetry: slog + trace ids, OTel setup, 8 metrics | Implemented; API/client spans and per-attempt links to submit context | `internal/telemetry` |
| Fake flaky receiver | Implemented (ok/500/429/slow/410/flaky, verifies signatures) | `cmd/fakereceiver` |
| Dockerfile, compose, Makefile, CI | GitHub Actions on every PR: lint, test, OpenAPI (Spectral with zero warnings + kin-openapi request/response contract tests), image build + Trivy scan, compose e2e + chaos. Actions pinned to commit SHAs; weekly Dependabot updates | `deploy/`, `.github/workflows/ci.yml`, `.github/dependabot.yml` |
| Terraform (ECS Fargate, RDS, Secrets Manager, ALB) | Checked in CI (`fmt`, `init -backend=false`, `validate`, `tflint` with the AWS ruleset, `trivy config`); **never planned or applied** | `infra/terraform` |
| Kubernetes (Kustomize base + kind overlay) | Deployed to a throwaway kind cluster in CI on every PR: delivery smoke test and worker pod-kill with lease recovery, restricted Pod Security, NetworkPolicy. Never run on a real cluster | `deploy/k8s`, `scripts/kind-smoke.sh` |
| Release workflow (tag `v*`) | Added: linux/amd64 + linux/arm64 image on GHCR, build provenance attestation, SPDX SBOM, GitHub Release with changelog notes. **Not yet run by a tag** | `.github/workflows/release.yml` |
| Benchmarks | Later milestone (blueprint step 10) | – |

There are no benchmark numbers in this repository yet, and nothing has been deployed
beyond the throwaway kind cluster in CI.

## Quickstart

Requirements: Go 1.27.5 or newer, golangci-lint 2.16.0, Docker (for the compose stack and the database tests).
`sqlc` and `goose` are pinned in `go.mod` as tools, so there is nothing else to install.

```sh
make test       # go test -race -shuffle=on ./... (DB tests use Testcontainers; they skip if Docker is off)
make lint       # golangci-lint + gofmt -s
make generate   # go tool sqlc generate (generated code is committed)
make up         # build the image; start postgres, migrate, relay, 2 workers, fakereceiver
make seed       # create a demo tenant; prints its API key once
make down
```

`docker compose up --build` from the repo root uses the same stack: the root `compose.yaml` includes
`deploy/compose.yaml`. `make up-obs` adds Jaeger, Prometheus and Grafana.

Kubernetes: `make kind-test` deploys the Kustomize manifests to a temporary kind cluster and runs
the smoke test (needs kind, kubectl, curl and jq). See [deploy/k8s](deploy/k8s/README.md).

Try the API and inspect the receiver's signature-verified delivery counts:

```sh
KEY=hr_...   # from make seed
curl -s -XPOST localhost:8080/v1/endpoints -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -d '{"url":"http://fakereceiver:9090/hook"}'                 # returns whsec_... once
curl -s -XPOST localhost:9090/admin/secret -d 'whsec_...'       # let the receiver verify
curl -s -XPOST localhost:8080/v1/messages -H "Authorization: Bearer $KEY" -H "Content-Type: application/json" \
  -H 'Idempotency-Key: order-1' -d '{"event_type":"order.created","payload":{"id":1}}'
curl -s localhost:9090/admin/stats
```

Database tests can also run against an existing server: `HOOKRELAY_TEST_DSN=postgres://... make test`
(the role needs `CREATEDB`; each test gets its own database).

## End-to-end checks

```sh
make e2e        # signatures, 500/429 retries, Retry-After, dead/retry, circuit, shutdown
make chaos      # kill -9 a worker mid-batch; verify all messages succeed and report recovery
```

Each target builds an image, creates a unique Compose project with random loopback
ports and its own volume, and removes them on exit. Existing stacks are left running.
The harness uses short test-only timeouts/schedules. Its circuit scenario advances the
database cooldown timestamp after observing five real failures, avoiding a minute-long
sleep. These are correctness checks, not production capacity benchmarks.

Delivery listing accepts `state`, `endpoint_id`, `limit` (1–100, default 100), and
`cursor` (last delivery UUID). Follow `next_cursor` until absent. Results are ordered
by UUID and are not a snapshot. `POST /v1/deliveries/{id}/retry` accepts only dead
rows, preserves the attempt fence and grants a fresh retry budget. Endpoint recovery
requires RFC3339 `since`, re-enables the endpoint and resets its circuit. See the
[API contract](api/openapi.yaml) and [runbook](docs/runbook.md).

## Layout

```
cmd/relay            single binary: serve | migrate | seed | --version (wiring only)
cmd/fakereceiver     flaky receiver for demos and chaos tests
internal/config      env -> Config, validation, redacted print
internal/store       pgx pool, Tx helper, goose migrations, sqlc queries (db/), Publish, Sealer
internal/engine      Handler/Result types, retry + circuit math, bounded delivery loop
internal/webhook     Standard Webhooks signing, SSRF-safe sender, status classifier
internal/httpapi     NewServer(Deps) http.Handler, routes.go, middleware, handlers
internal/telemetry   slog with trace ids, OpenTelemetry setup, Prometheus metrics
internal/testutil    Testcontainers harness: one container per package, one database per test
api/openapi.yaml     API contract (kin-openapi tests check routes and real requests/responses against it)
deploy/              Dockerfile, compose.yaml, k8s/ (Kustomize base + kind overlay)
scripts/             compose e2e/chaos runner, kind smoke test
observability/       Prometheus config, 3 alerts, Grafana dashboard
infra/terraform/     ECS Fargate + RDS + Secrets Manager + ALB (validated, never applied)
docs/                architecture, runbook, ADRs
```

Dependency rule: `cmd/relay` wires everything; `engine` and `httpapi` import `store`;
`webhook` satisfies the `engine.Handler` interface and is imported only by the commands.

## Docs

- [Architecture](docs/architecture.md)
- [Runbook](docs/runbook.md)
- [Changelog](CHANGELOG.md) · [Contributing](CONTRIBUTING.md) · [Security policy](SECURITY.md)
- ADRs: [0001 Why build HookRelay](docs/adr/0001-why-build-hookrelay.md) ·
  [0002 Leases and fencing](docs/adr/0002-leases-fencing-visibility-timeout.md) ·
  [0003 Postgres-only dispatch](docs/adr/0003-postgres-only-dispatch.md) ·
  [0004 Delivery semantics](docs/adr/0004-delivery-semantics.md)

## Licence

MIT © Blessing Adesina Philips. A personal open-source project.

## Security and storage notes

JSON writes require `Content-Type: application/json`, reject unknown fields and trailing
documents, and cap bodies at 256 KiB. Idempotency keys are 1–255 printable ASCII
characters without spaces. Payload object keys sort recursively before hashing with
the event type. JSON number spellings remain significant: `1` and `1.0` differ.

API keys are high-entropy random tokens, looked up by their SHA-256 hash in Postgres.
There is no plaintext comparison in Go and no per-character secret comparison whose
prefix could be learned through timing. Authentication errors share one response.
The in-process limiter retains at most 10,000 tenant buckets, evicts fully replenished buckets inactive
for ten minutes at capacity, and rejects new buckets while all retained ones are active.

Dial filtering rejects metadata even in development, IPv4 documentation/reserved ranges,
and IPv6 transition ranges including NAT64 and 6to4. These transition ranges are refused
entirely, including public embedded IPv4. `RELAY_ALLOW_INSECURE_TARGETS` still combines
plain HTTP and private/loopback access for the local demo; splitting it remains a design
choice. Response snippets are limited to 1 KiB and signed header values are redacted.
Another 4 KiB is drained at most, within the client timeout, and the body is closed.
Snippets are untrusted receiver data and must never be logged. URL errors omit the URL.

Foreign resource IDs return 404, including ownership checks on mutation
routes. Worker claim, health, attempt and maintenance queries deliberately span tenants;
API reads and replay mutations require a tenant. Tenant/endpoint/message deletion uses
restrictive foreign keys, so deleting a tenant requires an explicit data-retention plan.
Deleting a delivery cascades to its attempts. Rotation history has an endpoint/expiry lookup index. Delivery-list and replay
query plans still need measurement at scale.

Endpoint secrets use AES-256-GCM with fresh nonces. Ciphertexts are not yet bound to
endpoint/tenant IDs with AAD; that requires coordinating secret creation and engine
opening, and a versioned migration for existing ciphertexts.

Retry/recover preserves `attempt` and resets `budget_base`; consumed budget is
`attempt-budget_base`. Replays are audited. Shutdown can decrement only an abandoned,
unrecorded claim, after its handler has stopped. See ADR-0002 for the precise boundary.

Remaining choices include tenant fairness, single-probe circuits, secret ciphertext AAD,
a separate insecure-HTTP/private-target flag, an explicit idempotency-retention promise,
and benchmark-driven storage tuning.
