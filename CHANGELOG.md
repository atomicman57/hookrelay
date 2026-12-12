# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/) and the project uses
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

When a `v*` tag is pushed, the release workflow copies that version's section from
this file into the GitHub Release notes.

## [Unreleased]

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

[Unreleased]: https://github.com/atomicman57/hookrelay/compare/v0.1.0...main
[0.1.0]: https://github.com/atomicman57/hookrelay/releases/tag/v0.1.0
