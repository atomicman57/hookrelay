# HookRelay

A small, readable **signed webhook delivery engine** in Go, backed by **Postgres only**.
Think of it as a tiny Svix: tenants register endpoints, publish messages, and HookRelay
delivers each message to each matching endpoint with
[Standard Webhooks](https://www.standardwebhooks.com/) signatures, retries with jitter,
`Retry-After` handling, a per-endpoint circuit breaker, SSRF-safe sending and a dead state
you can replay.

> **Status: scaffold.** The storage layer, signing, API and tooling are implemented and tested.
> The delivery loop itself (claim → attempt → fenced finish → reap → graceful shutdown)
> is deliberately stubbed and is being written by hand. Today, published messages are
> stored and fanned out, but **nothing is delivered yet**. See [Status](#status).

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
| **Engine loop: claim, attempt, fenced finish, reaper, cleaner, NOTIFY, shutdown** | **Stubbed for Blessing** (`ErrNotImplemented`), 6 ready-to-unskip TDD tests | `internal/engine/engine.go` |
| REST API: endpoints, messages, health, metrics | Implemented: `POST /v1/endpoints`, `GET /v1/endpoints/{id}`, `POST /v1/messages`, `GET /v1/messages/{id}`, `/healthz`, `/readyz`, `/metrics` | `internal/httpapi` |
| REST API: PATCH endpoint, recover, list deliveries, retry | Routed, return `501` (queries already exist) | `internal/httpapi/routes.go` |
| Telemetry: slog + trace ids, OTel setup, 8 metrics | Implemented; spans on API/HTTP client only (no per-attempt spans yet) | `internal/telemetry` |
| Fake flaky receiver | Implemented (ok/500/429/slow/410/flaky, verifies signatures) | `cmd/fakereceiver` |
| Dockerfile, compose, Makefile, CI | Compose configuration and image build checked locally; CI has not run | `deploy/`, `.github/workflows/ci.yml` |
| Terraform (ECS Fargate, RDS, Secrets Manager, ALB) | Validated locally (`fmt`, `init -backend=false`, `validate`, `tflint`); **never planned or applied** | `infra/terraform` |
| Kustomize + kind, e2e, chaos, benchmarks, release workflow | Later milestones (blueprint steps 9–13) | – |

There are no benchmark numbers in this repository yet, and nothing has been deployed.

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

Try the API (the worker logs `engine not implemented yet (TODO(blessing))` and stays idle,
so deliveries remain `queued` until the engine exists):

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

## Where to implement the core loop

All of it is in [`internal/engine/engine.go`](internal/engine/engine.go). Each stub returns
`ErrNotImplemented` and carries a `TODO(blessing)` block with its invariants and blueprint
references. Suggested order (blueprint build steps 2 and 4):

| # | Function | What it owns | Test to unskip |
|---|---|---|---|
| 1 | `Engine.fetchLoop` | claim loop: poll floor ≤ 1 s, NOTIFY wake + 100 ms debounce, claim ≤ free slots, one short statement, no tx during HTTP | `TestEngineClaimNeverDoubleDelivers` (with 2, 3 and 5) |
| 2 | `Engine.attempt` | load message/endpoint, open secrets, call `Handler` under `AttemptTimeout`, panic → `Retry`, record attempt | `TestEngineHandlerPanicBecomesRetry` |
| 3 | `Engine.finish` | fenced write (`WHERE id AND attempt AND state='running'`; 0 rows ⇒ discard), `NextRunAt`, dead, 410 disables, `NextCircuit` | `TestEngineFenceDiscardsStaleResult` |
| 4 | `Engine.reap`, `Engine.every` | requeue expired leases, dead at max attempts, ticker ownership | `TestEngineReaperRecoversCrashedWorker` |
| 5 | `Engine.Run` | errgroup lifecycle: soft stop → hard stop → release; returns nil on clean shutdown | `TestEngineClaimNeverDoubleDelivers`, `TestEngineShutdownReleasesLeases` |
| 6 | `Engine.release` | `ReleaseRunning` with `context.WithoutCancel`, attempt−1 | `TestEngineShutdownReleasesLeases` |
| 7 | `Engine.listen` | dedicated LISTEN connection, coalescing channel, reconnect; nil when `RELAY_NOTIFY=off` | write one (no test yet) |
| 8 | `Engine.clean` | batched retention deletes for succeeded (24 h) and dead (14 d) | write one (no test yet) |
| – | all of the above | invariant: every delivery ends terminal; nothing stays running past its lease | `TestEngineInvariantAfterRandomFailures` |

Each engine test has a complete body and starts with `t.Skip("TODO(blessing): ...")`.
Delete that line, run it red, make it green:

```sh
go test ./internal/engine -run TestEngineClaimNeverDoubleDelivers -race -count=1 -v
go test ./internal/engine -run TestEngineHandlerPanicBecomesRetry -race -count=1 -v
go test ./internal/engine -run TestEngineFenceDiscardsStaleResult -race -count=1 -v
go test ./internal/engine -run TestEngineReaperRecoversCrashedWorker -race -count=1 -v
go test ./internal/engine -run TestEngineShutdownReleasesLeases -race -count=1 -v
go test ./internal/engine -run TestEngineInvariantAfterRandomFailures -race -count=1 -v
```

`TestRunIsStubbed` fails as soon as `Run` stops returning `ErrNotImplemented`, as a reminder
to unskip the rest; delete it then. The store-level versions of the claim, fencing and
reaper tests (the SQL itself) already run for real in `internal/store/store_test.go`.

## Layout

```
cmd/relay            single binary: serve | migrate | seed | --version (wiring only)
cmd/fakereceiver     flaky receiver for demos and chaos tests
internal/config      env -> Config, validation, redacted print
internal/store       pgx pool, Tx helper, goose migrations, sqlc queries (db/), Publish, Sealer
internal/engine      Handler/Result types, retry + circuit math, the loop (stubbed)
internal/webhook     Standard Webhooks signing, SSRF-safe sender, status classifier
internal/httpapi     NewServer(Deps) http.Handler, routes.go, middleware, handlers
internal/telemetry   slog with trace ids, OpenTelemetry setup, Prometheus metrics
internal/testutil    Testcontainers harness: one container per package, one database per test
api/openapi.yaml     API contract (a test keeps it in sync with routes.go)
deploy/              Dockerfile, compose.yaml
observability/       Prometheus config, 3 alerts, Grafana dashboard
infra/terraform/     ECS Fargate + RDS + Secrets Manager + ALB (validated, never applied)
docs/                architecture, runbook (stub), ADRs
```

Dependency rule: `cmd/relay` wires everything; `engine` and `httpapi` import `store`;
`webhook` satisfies the `engine.Handler` interface and is imported only by the commands.

## Docs

- [Architecture](docs/architecture.md)
- [Runbook](docs/runbook.md) (stub)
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

Foreign resource IDs return 404, including ownership checks on unfinished mutation
routes. Worker claim, health, attempt and maintenance queries deliberately span tenants;
API reads and replay mutations require a tenant. Tenant/endpoint/message deletion uses
restrictive foreign keys, so deleting a tenant requires an explicit data-retention plan.
Deleting a delivery cascades to its attempts. No additional indexes were added without
measured query-plan evidence.

Endpoint secrets use AES-256-GCM with fresh nonces. Ciphertexts are not yet bound to
endpoint/tenant IDs with AAD; that requires coordinating secret creation and engine
opening, and a versioned migration for existing ciphertexts.

Retry/recover SQL still resets the attempt budget, while the corresponding API routes
remain 501 for owned resources. Before implementing them, decide how to preserve attempt
audit history and fencing across reset/release: `(delivery_id, attempt)` is currently
unique and the attempt counter is also the fencing token. A separate monotonic claim
version and retry generation may be needed. The engine stubs are unchanged.
