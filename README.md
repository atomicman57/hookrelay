# HookRelay

A small, readable **signed webhook delivery engine** in Go, backed by **Postgres only**.
Think of it as a tiny Svix: tenants register endpoints, publish messages, and HookRelay
delivers each message to each matching endpoint with
[Standard Webhooks](https://www.standardwebhooks.com/) signatures, retries with jitter,
`Retry-After` handling, a per-endpoint circuit breaker, SSRF-safe sending and a dead state
you can replay.

![Local HookRelay quickstart showing a signed delivery, HTTP 500 failure and successful retry](docs/media/quickstart.gif)

The local Compose recording hides credentials and generated resource IDs.

## Live demo

[https://hookrelay-6kqr.onrender.com](https://hookrelay-6kqr.onrender.com) is a public sandbox that delivers only to a built-in receiver. The free instance may take about a minute to wake up.

The engine and tenant API are implemented. Database tests exercise leases, fencing,
replay budgets and shutdown. `make e2e` and `make chaos` run isolated local Compose
stacks with signed HTTP delivery. The public sandbox runs on Render's free tier;
the AWS Terraform has not been applied.

![Public sandbox form restricted to its built-in receiver](docs/media/sandbox.png)

![Built-in receiver reporting a verified signature and an HTTP 200 delivery attempt](docs/media/signed-delivery.png)

Generated event IDs and signed headers are masked in the delivery screenshot.
[Capture notes](docs/media/README.md).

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
| Release workflow (tag `v*`) | Added: linux/amd64 + linux/arm64 image on GHCR, build provenance attestation, SPDX SBOM, GitHub Release with changelog notes. Run for [`v0.1.0`](https://github.com/atomicman57/hookrelay/releases/tag/v0.1.0) | `.github/workflows/release.yml` |
| Public sandbox | `RELAY_DEMO=on` serves `/` and delivers only to an in-process loopback receiver. Tenant API writes are refused. The Render image bundles Postgres on 127.0.0.1 | `internal/demo`, `deploy/Dockerfile.demo` |
| Benchmarks (`make bench`) | Load generator + scenario runner; measured on one laptop against a real Postgres, raw results committed. See [Benchmarks](#benchmarks) | `bench/`, `scripts/bench.sh`, `bench/results/` |

What has **not** happened: `terraform plan` and `terraform apply` have never been run, so
no AWS resources have been created by this Terraform. The public sandbox runs on Render's
free tier; Kubernetes has only been deployed to a throwaway kind cluster in CI.
The release workflow has been run by the `v0.1.0` tag:
[`v0.1.0`](https://github.com/atomicman57/hookrelay/releases/tag/v0.1.0) is published, with the
multi-arch (linux/amd64 and linux/arm64) image `ghcr.io/atomicman57/hookrelay:0.1.0` on GHCR.

## Quickstart: the five-minute demo

Requirements: Docker with Compose, `make`, `curl` and `jq`. Ports 5432, 8080 and 9090 on
127.0.0.1 must be free (override with `RELAY_POSTGRES_PORT`, `RELAY_API_PORT`, `RELAY_RECEIVER_PORT`).

```sh
git clone https://github.com/atomicman57/hookrelay && cd hookrelay
make up        # builds the image; starts Postgres, migrate, relay (api+worker), 2 workers, fakereceiver
make seed      # creates a demo tenant and prints its API key once
KEY=hr_...     # paste the key from make seed

# 1. Register the fake receiver as an endpoint; the signing secret is returned once.
SECRET=$(curl -s -XPOST localhost:8080/v1/endpoints -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' -d '{"url":"http://fakereceiver:9090/hook"}' | jq -r .secret)
curl -s -XPOST localhost:9090/admin/secret -d "$SECRET"        # the receiver now verifies signatures

# 2. Publish a message and see it delivered with a verified signature.
MSG=$(curl -s -XPOST localhost:8080/v1/messages -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: order-1' -d '{"event_type":"order.created","payload":{"id":1}}' | jq -r .id)
sleep 1; curl -s localhost:8080/v1/messages/$MSG -H "Authorization: Bearer $KEY" | jq '.deliveries[] | {state, attempt}'
curl -s localhost:9090/admin/stats | jq '{received, rejected_signatures, unique_webhook_ids}'
# -> {"state":"succeeded","attempt":1} and {"received":1,"rejected_signatures":0,"unique_webhook_ids":1}

# 3. Make the receiver fail, publish, then let the 5 s retry succeed.
curl -s -XPOST localhost:9090/admin/mode -d '{"mode":"500"}'
MSG=$(curl -s -XPOST localhost:8080/v1/messages -H "Authorization: Bearer $KEY" -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: order-2' -d '{"event_type":"order.created","payload":{"id":2}}' | jq -r .id)
curl -s -XPOST localhost:9090/admin/mode -d '{"mode":"ok"}'     # within ~4 s of publishing
sleep 7; curl -s localhost:8080/v1/messages/$MSG -H "Authorization: Bearer $KEY" | jq '.deliveries[] | {state, attempt}'
# -> {"state":"succeeded","attempt":2}

make down      # stops the stack and deletes its volume
```

`docker compose up --build` from the repo root uses the same stack: the root `compose.yaml` includes
`deploy/compose.yaml`. `make up-obs` adds Jaeger (traces of each attempt), Prometheus and Grafana.
`make e2e` and `make chaos` run the longer scenarios (circuit breaker, dead-letter replay, `kill -9`).

Kubernetes: `make kind-test` deploys the Kustomize manifests to a temporary kind cluster and runs
the smoke test (needs kind, kubectl, curl and jq). See [deploy/k8s](deploy/k8s/README.md).

## Public sandbox

The live sandbox is [https://hookrelay-6kqr.onrender.com](https://hookrelay-6kqr.onrender.com). It delivers only to a built-in receiver. The free instance may take about a minute to wake up.

`RELAY_DEMO=on` is the mode for a shared, public process. It migrates on startup,
serves a browser page at `/`, and delivers only to a mock receiver bound to
`127.0.0.1` inside the same process. Endpoint registration and the rest of the
tenant API return 403. Any endpoint that does not point at that receiver is
disabled, and the sender refuses every other address, including cloud metadata
and the public internet. `RELAY_ALLOW_INSECURE_TARGETS` is rejected.

Rate, body size (8 KiB on the sandbox page), retry delay, concurrency and
retention are capped. The page states the limits the process is actually using.
Signing secrets are generated in the process and are not shown. With
`RELAY_SECRETS_KEY` unset, the sealing key is random and lives only in memory;
the sandbox endpoint is resealed on startup. In demo mode only, `DATABASE_URL` (or
`DATABASE_URL_UNPOOLED`) is used when `RELAY_DATABASE_URL` is unset.

The sandbox rate limiter uses the socket peer address and ignores forwarded headers.
Behind Render’s proxy, visitors share one per-address bucket as well as the global
limit. Receiver unique-ID statistics retain at most 2,000 recent IDs (arbitrary
eviction); receipt history retains 256 requests. These are not lifetime counters.
Demo mode returns 404 for `/metrics`; ordinary private deployments retain it.

`npm start` forces this mode. `relay serve` without `RELAY_DEMO` is unchanged.

The public demo image is [`deploy/Dockerfile.demo`](deploy/Dockerfile.demo). It is
separate from the distroless production image ([`deploy/Dockerfile`](deploy/Dockerfile)).
On start it creates an ephemeral Postgres data directory, listens on
`127.0.0.1` only, generates a password that is not printed, points
`RELAY_DATABASE_URL` at that database, and runs `relay serve` with
`RELAY_DEMO=on`. `fsync` is off because the data dies with the container.
`shared_buffers` is 16 MB and `max_connections` is 20, sized for a 512 MB
instance. If `PORT` is set (Render's free web service sets `PORT=10000`), the
relay binds `0.0.0.0:$PORT`; otherwise it binds `0.0.0.0:10000` unless
`RELAY_HTTP_ADDR` is already set.

On Render, set the service's Dockerfile to `deploy/Dockerfile.demo`, the health
check path to `/healthz`, and do not set `RELAY_DATABASE_URL`. No managed
Postgres instance is required.

## Development

Requirements: Go 1.27.5 or newer, golangci-lint 2.16.0, Docker (for the database tests).
`sqlc` and `goose` are pinned in `go.mod` as tools, so there is nothing else to install.
See [CONTRIBUTING.md](CONTRIBUTING.md) for the checks CI runs.

```sh
make check      # vet, lint, tidy and sqlc diffs, go test -race -shuffle=on ./...
make test       # tests only (DB tests use Testcontainers; they skip if Docker is off)
make generate   # go tool sqlc generate (generated code is committed)
make bench      # benchmarks against a local Postgres; see bench/results/README.md
```

Database tests can also run against an existing server: `HOOKRELAY_TEST_DSN=postgres://... make test`
(the role needs `CREATEDB`; each test gets its own database).

Configuration is environment variables only (`internal/config`; defaults in
[`deploy/compose.yaml`](deploy/compose.yaml)). The worker tuning knobs most deployments touch:

| Variable | Default | Meaning |
|---|---|---|
| `RELAY_CONCURRENCY` | `16` | in-flight attempts per worker process |
| `RELAY_MAX_INFLIGHT_PER_ENDPOINT` | `8` | running deliveries per endpoint across all workers, so one slow receiver cannot hold every slot; `0` = unlimited. Soft: `W` workers claiming at the same moment can reach `8 × W` |
| `RELAY_ATTEMPT_TIMEOUT` | `15s` | hard HTTP deadline per attempt; the lease is twice this |
| `RELAY_POLL_INTERVAL` | `1s` | claim poll floor (at most 1s); `RELAY_NOTIFY=on` wakes workers sooner |

## Benchmarks

`make bench` runs the scenarios in [`scripts/bench.sh`](scripts/bench.sh). It uses compiled
binaries, a dedicated local Postgres, and the [load generator](bench/loadgen), which
measures through the real API and reads delivery times from Postgres. Every scenario starts
from a fresh database. Raw JSON, the generated summary and the environment are committed
under [`bench/results/`](bench/results/README.md).

Headline numbers from [the current run](bench/results/2026-12-12-22bc1ec/summary.md). It ran
on one Apple M3 Max laptop with PostgreSQL 16.13 at default memory settings, everything on
the same machine and 16 delivery slots per worker. Compose (`deploy/compose.yaml`) and the
Testcontainers database tests use PostgreSQL 17, so the benchmarks ran on a different major
version (16.13):

| Measurement | Result |
|---|---|
| Ingest, `POST /v1/messages`, 32 clients, no workers | 10284.2 msg/s, p99 6.0 ms |
| Drain over 16 endpoints, median of 3 (1 / 2 / 4 / 8 workers) | 3329.1 / 5199.0 / 5593.2 / 4223.7 deliveries/s |
| Drain of one endpoint, median of 3 (1 / 2 / 4 / 8 workers) | 4190.6 / 4005.0 / 2670.7 / 2001.8 deliveries/s |
| End-to-end p99 at 500 msg/s, 16 endpoints, 1 to 8 workers | 82.8 to 90.4 ms |
| End-to-end p50, 1 worker, NOTIFY off vs on | 476.9 to 482.2 ms vs 43.4 to 53.1 ms |
| `kill -9` of 1 of 2 workers holding 6 deliveries | all 6 delivered after 30.1 s (lease expiry); 0 lost |

Read these as behaviour on one laptop, not production capacity. The single-endpoint drain
gets *slower* with more workers. Sampled lock waits point at the endpoint row that each
finish transaction locks to update circuit health. Two of the 24 drain repeats ran about ten
times slower than the others, and reruns did not reproduce them. Both caveats are reported
in [`bench/results/README.md`](bench/results/README.md), and the design consequences are in
[ADR-0005](docs/adr/0005-benchmark-results-and-limits.md).

The [v0.2.0 review stress run](bench/results/2026-12-12-c4f07a9-review/README.md)
measured `c4f07a9` with the default cap 8. Behind a 100k capped backlog, healthy
traffic improved from 237/s at p99 123.6 s to 1,000/s at p99 84.8 ms. At a
sustained 2,500/s, the first run improved p95/p99 from 435.2/567.2 ms to
55.7/289.7 ms; v0.1.0 was 17.6/46.4 ms. A later cap-8 repeat reached p99
1,898.9 ms as host load rose, so stable near-capacity latency remains unproven.
These measurements predate the follow-up running endpoint index. Under READ
COMMITTED the bound is `cap * concurrent claimers` live, unexpired deliveries
per endpoint.

## What I'd do next

- **Fair claiming across tenants.** One busy tenant can delay others today (FIFO on `run_at`).
- **A ready-endpoint set for very many endpoints.** Each claim probes every enabled
  endpoint once (about 1 µs per idle endpoint, 2 ms at 2,000). Keeping a small table of
  endpoints with due work would bound that by active endpoints (ADR-0005, v0.2.0 update).
- **A long soak benchmark.** Hours of steady load to measure bloat and autovacuum, then
  decide `fillfactor` and partitioning from data. Today `fillfactor = 70` on `deliveries`
  buys no HOT updates (ADR-0005).
- **Bind secret ciphertexts to their endpoint with AAD.** Also split
  `RELAY_ALLOW_INSECURE_TARGETS` into separate HTTP and private-network flags.

## What would change my mind

- **Add Redis or another broker** only if a steady-state profile showed the claim query
  itself limiting throughput at a rate the product needs. The benchmarks found the finish
  transaction's endpoint lock instead, and a broker would not remove that.
- **Partition `deliveries`** if a soak run showed bloat or autovacuum lag growing without
  bound at the target rate.
- **Recommend this over River or Svix** only after real production use. Until then, use
  them (see [ADR-0001](docs/adr/0001-why-build-hookrelay.md)).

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
bench/loadgen        load generator: submits through the API, measures from Postgres
bench/results        raw benchmark output, summaries and environment per run
scripts/             compose e2e/chaos runner, kind smoke test, bench.sh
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
  [0004 Delivery semantics](docs/adr/0004-delivery-semantics.md) ·
  [0005 Benchmark results and limits](docs/adr/0005-benchmark-results-and-limits.md)
- [Benchmark results](bench/results/README.md)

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
