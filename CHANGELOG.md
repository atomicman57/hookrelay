# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

When a `v*` tag is pushed, the release workflow copies that version's section from
this file into the GitHub Release notes.

## [Unreleased]

## [0.2.0] - 2026-12-12

Fixes the three bottlenecks found by a live stress test of v0.1.0. No migration is
needed; the new setting defaults to a safe value.

### Added

- `RELAY_MAX_INFLIGHT_PER_ENDPOINT` (default `8`, `0` = unlimited): a soft cap on running
  deliveries per endpoint across all workers. `ClaimDeliveries` skips endpoints already
  at the cap, so their backlog does not hide other endpoints' rows. It ranks candidates
  per endpoint, and claims again at once when the cap trimmed a batch. One
  slow receiver can no longer hold every worker slot and stall healthy endpoints
  (head-of-line blocking). Documented in the README, Compose, Kustomize and Terraform.

### Fixed

- **Hot-endpoint lock contention.** A success on an already-healthy endpoint no longer
  locks or updates the `endpoints` row. A conditional `UPDATE` resets health only when
  there is failure state to clear. Failure updates lock the row `FOR NO KEY UPDATE`
  instead of `FOR UPDATE`, so they no longer conflict with the `FOR KEY SHARE` locks
  that concurrent delivery inserts take through the foreign key. Delivery to one busy
  endpoint no longer collapses while messages are being submitted to it.
- **Dropped result writes and duplicate redeliveries.** The result write after the
  HTTP attempt now has its own 10 s budget from the worker context. Before, it had a
  2 s budget tied to the attempt. A delivery that succeeded is no longer discarded
  because that budget ran out, which used to let the lease expire and send the message
  again.
- **Circuit-breaker burst amplification.** Failures that land while the circuit is
  already open are ignored. They come from attempts claimed before it opened. Before,
  N in-flight attempts timing out together counted as N consecutive failures and
  pushed the cooldown straight to the 1 h cap. Now such a burst trips the breaker once,
  to the 1 min base cooldown.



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
