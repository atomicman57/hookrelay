# Contributing

Thanks for your interest. HookRelay is small on purpose: changes should keep it
readable in an afternoon. Open an issue before large changes, and record design
decisions as an ADR in `docs/adr/` (Context, Decision, Alternatives, Consequences,
What would change my mind).

## Setup

Requirements:

- Go 1.27.5 or newer (`GOTOOLCHAIN=local` in CI)
- golangci-lint 2.16.0
- Docker, for the Compose stack and the database tests (Testcontainers)

`sqlc` and `goose` are pinned in `go.mod` as tools and run with `go tool`; nothing else
needs a global install. Database tests skip when Docker is unavailable, or use an
existing server with `HOOKRELAY_TEST_DSN=postgres://...` (the role needs `CREATEDB`).

## Make targets

Run `make help` for the full list. The ones you will use most:

| Target | What it does |
|---|---|
| `make check` | `vet`, `lint`, `tidy-check`, `generate-check` and `test`: what CI's lint and test jobs run |
| `make test` | `go test -race -shuffle=on ./...` |
| `make lint` | golangci-lint and the `gofmt -s` check |
| `make generate` | regenerate sqlc code after editing `internal/store/queries` (commit the output) |
| `make up` / `make seed` / `make down` | local Compose stack and a demo tenant |
| `make e2e` / `make chaos` | isolated Compose stacks: delivery scenarios and `kill -9` lease recovery |
| `make k8s-validate` / `make kind-test` | render the Kustomize manifests / deploy them to a throwaway kind cluster |
| `make bench` | benchmark scenarios against compiled binaries and a dedicated local Postgres; writes `bench/results/<date>-<commit>/` (see `bench/results/README.md`) |

## Checks before opening a PR

CI runs seven jobs on every pull request: `lint`, `test`, `openapi`, `docker`, `e2e`,
`kind` and `terraform`. Locally, at least:

```sh
make check
govulncheck ./...                                   # golang.org/x/vuln/cmd/govulncheck
npx --yes @stoplight/spectral-cli@6 lint api/openapi.yaml --fail-severity=warn
actionlint .github/workflows/*.yml                  # when touching workflows
```

- API changes update `api/openapi.yaml` and `internal/httpapi/routes.go` together; the
  kin-openapi contract tests (`go test ./internal/httpapi -run 'OpenAPI$'`) validate real
  requests and responses against the spec, and Spectral must report no warnings.
- New GitHub Actions are pinned to a full commit SHA with the version in a trailing
  comment (`uses: owner/action@<sha> # vX.Y.Z`).
- Documentation states only what has been verified. Benchmark numbers come from
  committed raw results; nothing is described as deployed unless it was.
- New benchmark results are committed as produced by `make bench` (JSON, `summary.md`,
  `environment.txt`), from a clean worktree, and are never edited by hand. Explain
  superseded runs and anomalies in `bench/results/README.md` instead of deleting them.

## Commits and pull requests

- [Conventional Commits](https://www.conventionalcommits.org/): `feat`, `fix`, `test`,
  `docs`, `ci`, `build`, `refactor`, `style`, `chore`, with an optional scope such as
  `feat(engine):`. Small, reviewable commits; tests land in the same commit as the code
  they cover. No "wip" commits.
- One topic per pull request, with a description of what changed, why, and how it was
  verified (commands and their output).
- Branch from `main`; never force-push a branch under review. PRs merge with a merge
  commit once all CI jobs are green.
- User-facing changes add a line under `## [Unreleased]` in `CHANGELOG.md`.

By contributing you agree that your contributions are licensed under the
[MIT licence](LICENSE).
