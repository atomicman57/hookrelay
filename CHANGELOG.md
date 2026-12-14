# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

When a `v*` tag is pushed, the release workflow copies that version's section from
this file into the GitHub Release notes.

## [Unreleased]

### Added

- Public sandbox (`RELAY_DEMO=on`). A browser page on `/` publishes a test event
  and shows delivery attempts, retries and Standard Webhooks signature checks
  against a receiver bound to loopback inside the process. The tenant API is
  refused, other endpoints are disabled, and rate, body size, retry delay and
  retention are capped. `RELAY_ALLOW_INSECURE_TARGETS` cannot be combined with
  this mode. `npm start` runs it and accepts `DATABASE_URL` when
  `RELAY_DATABASE_URL` is unset.
- `deploy/Dockerfile.demo` runs that sandbox with an ephemeral Postgres bound
  to `127.0.0.1` in the same container, so a small host does not need a managed
  database. The production image (`deploy/Dockerfile`) is unchanged.

## [0.2.0] - 2026-12-12

Fixes the three bottlenecks found by a live stress test of v0.1.0. Includes migration
`0003`; run `relay migrate up` before rolling the workers.

### Added

- `RELAY_MAX_INFLIGHT_PER_ENDPOINT` (default `8`, `0` = unlimited): a cap on running
  deliveries per endpoint across all workers. One slow receiver can no longer hold every
  worker slot and stall healthy endpoints (head-of-line blocking). Expired leases that
  the reaper has not requeued yet do not count. The cap is soft: under READ COMMITTED
  each claim counts running rows from its own snapshot, so `W` claims running at the
  same moment can put up to `cap × W` deliveries in flight for one endpoint.
  Documented in the README, Compose, Kustomize and Terraform.
- Migration `0003`: replaces `deliveries_claim_idx (run_at)` with
  `deliveries_queued_idx (endpoint_id, run_at) WHERE state = 'queued'`, built and dropped
  `CONCURRENTLY` so enqueue and claims keep running. Adds a partial
  `deliveries_running_endpoint_idx (endpoint_id, lease_expires_at)` for running
  counts; retains `deliveries_lease_idx` for reaping.

### Changed

- **Single-endpoint concurrency is bounded by default.** With the default cap, one
  endpoint gets at most 8 in-flight deliveries (`8 × W` while `W` claims race), so a
  single hot endpoint drains more slowly than in v0.1.0. Set
  `RELAY_MAX_INFLIGHT_PER_ENDPOINT=0` for the unlimited v0.1.0 behaviour.
- **Claims walk endpoints, not the whole queue.** `ClaimDeliveries` filters out disabled
  endpoints, open circuits and endpoints at their cap first, then probes each remaining
  endpoint's oldest due row and locks up to its headroom with `SKIP LOCKED`. A skipped
  endpoint's backlog is never read: a claim behind a saturated endpoint with 100,000
  queued rows reads about 100 index entries instead of about 100,000. This holds with the cap
  off too, for open circuits and disabled endpoints. Endpoints are served oldest due row
  first, each up to its headroom. Claim cost now grows with the number of enabled
  endpoints, about 1 µs per idle endpoint. During a rolling upgrade, v0.1.0 workers
  claim without their index, which is slower but correct.
- The circuit breaker runs on the database clock (`now()` returned by `LockEndpoint`), the
  same clock the claim compares `circuit_open_until` against. A worker clock behind
  Postgres can no longer cause a failed probe to be ignored.

### Fixed

- **Hot-endpoint lock contention.** A success on an already-healthy endpoint no longer
  locks or updates the `endpoints` row. A conditional `UPDATE` resets health only when
  there is failure state to clear. Failure updates lock the row `FOR NO KEY UPDATE`
  instead of `FOR UPDATE`, so they no longer conflict with the `FOR KEY SHARE` locks
  that concurrent delivery inserts take through the foreign key. Delivery to one busy
  endpoint no longer collapses while messages are being submitted to it.
- **Dropped result writes and duplicate redeliveries.** The result write after the
  HTTP attempt now has its own 10 s budget (`WriteTimeout`). It no longer depends on the
  attempt or the worker's shutdown. Before, it had a 2 s budget tied to the attempt. A
  delivery that succeeded is no longer discarded because that budget ran out or the
  worker was stopping, which used to let the lease expire and send the message again.
- **Circuit-breaker burst amplification.** Failures that land while the circuit is
  already open are ignored. They come from attempts claimed before it opened. Before,
  N in-flight attempts timing out together counted as N consecutive failures and
  pushed the cooldown straight to the 1 h cap. Now such a burst trips the breaker once,
  to the 1 min base cooldown.

## [0.1.0] - 2026-12-12

### Added

- Postgres schema and goose migrations; sqlc queries for claim (`FOR UPDATE SKIP LOCKED`),
  attempt-fenced finish, lease reaper and release.
- Transactional fan-out of a message to matching endpoints with `Idempotency-Key`.
- Delivery engine: bounded worker pool, poll floor with optional `LISTEN/NOTIFY`,
  reaper, retention cleaner, graceful shutdown, per-endpoint circuit breaker stored in
  the database, retry schedule with jitter and `Retry-After` handling.
- Standard Webhooks signing, status classifier and an SSRF-safe sender that filters
  addresses at dial time.
- REST API: endpoints (create, read, enable/disable, secret rotation, recover),
  messages (publish, read) and deliveries (list with cursor pagination, retry);
  `/healthz`, `/readyz` and `/metrics`; OpenAPI 3.1 contract in `api/openapi.yaml`.
- Telemetry: JSON logs with trace ids, OpenTelemetry traces linking each attempt to
  the submit context, eight Prometheus metrics, three alerts and a Grafana dashboard.
- `fakereceiver` (ok, 500, 429, slow, 410 and flaky modes) for demos and tests.
- Distroless container image, Compose stack, `make e2e` and `make chaos` scenarios.
- Kustomize base and kind overlay, smoke-tested with a worker pod-kill in CI.
- Terraform for ECS Fargate, RDS, Secrets Manager and an ALB, checked in CI with
  `fmt`, `validate`, `tflint` and `trivy config`. It has never been planned or applied.
- Tag-triggered release workflow: multi-arch image on GHCR, build provenance
  attestation, SPDX SBOM and a GitHub Release.
- Weekly Dependabot updates for GitHub Actions, Go modules and Dockerfile base images.
- `CHANGELOG.md`, `SECURITY.md` and `CONTRIBUTING.md`.
- `make bench` and a load generator (`bench/loadgen`) that measures through the real
  API and reads delivery times from Postgres. Measured results from one laptop are
  committed under `bench/results/`. ADR-0005 records what they mean for the design.
- README quickstart, development section, and "what I'd do next" / "what would change
  my mind".

### Changed

- The image build cross-compiles for the target platform instead of emulating it.
- Every GitHub Action is pinned to a full commit SHA.
- The OpenAPI contract test validates real requests and responses with kin-openapi,
  and the CI `openapi` job fails on any Spectral warning.

[Unreleased]: https://github.com/atomicman57/hookrelay/compare/v0.2.0...HEAD
[0.2.0]: https://github.com/atomicman57/hookrelay/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/atomicman57/hookrelay/releases/tag/v0.1.0
