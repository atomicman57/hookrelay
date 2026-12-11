# HookRelay developer targets. Tools (sqlc, goose) are pinned in go.mod and run
# with `go tool`, so nothing needs a global install.
SHELL      := /bin/bash
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMPOSE    := docker compose -f deploy/compose.yaml
GO_TEST    := go test -race -shuffle=on
LDFLAGS    := -s -w -X main.version=$(VERSION)

.PHONY: help up up-obs down logs ps test test-unit lint fmt vet generate generate-check build docker tidy tidy-check migrate seed e2e chaos check

help: ## list targets
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN{FS=":.*?## "}{printf "  %-15s %s\n",$$1,$$2}'

up: ## build and start postgres, migrate, relay (api+worker), 2 workers, fakereceiver
	VERSION=$(VERSION) $(COMPOSE) up -d --build

up-obs: ## same as up plus Jaeger, Prometheus and Grafana
	VERSION=$(VERSION) $(COMPOSE) --profile observability up -d --build

down: ## stop the stack and delete its volumes
	$(COMPOSE) --profile observability down -v

logs: ## tail relay logs
	$(COMPOSE) logs -f relay worker fakereceiver

ps: ## show stack status
	$(COMPOSE) ps

test: ## all tests with -race -shuffle=on (DB tests need Docker or HOOKRELAY_TEST_DSN, else they skip)
	$(GO_TEST) ./...

test-unit: ## tests that never need a database
	$(GO_TEST) ./internal/config ./internal/webhook ./internal/telemetry ./cmd/fakereceiver

lint: ## golangci-lint + gofmt -s check
	golangci-lint run ./...
	@test -z "$$(gofmt -s -l .)" || (echo "gofmt -s needed:"; gofmt -s -l .; exit 1)

fmt: ## gofmt -s -w
	gofmt -s -w .

vet: ## go vet
	go vet ./...

generate: ## regenerate sqlc code (commit the output)
	go tool sqlc generate

generate-check: ## fail if generated code is stale
	go tool sqlc diff

build: ## build bin/relay and bin/fakereceiver
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/relay ./cmd/relay
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/fakereceiver ./cmd/fakereceiver

docker: ## build the container image hookrelay:$(VERSION)
	docker build -f deploy/Dockerfile --build-arg VERSION=$(VERSION) -t hookrelay:$(VERSION) .

tidy: ## go mod tidy
	go mod tidy

tidy-check: ## fail if go mod tidy would change anything
	go mod tidy -diff

migrate: ## run migrations against the compose database
	$(COMPOSE) run --rm migrate

seed: ## create a demo tenant and print its API key once
	$(COMPOSE) run --rm --entrypoint /relay migrate seed -tenant demo

e2e: ## placeholder: compose up + submit + verified delivery (milestone 6/10)
	@echo "e2e: not implemented yet (needs the engine loop; see README 'Status')"; exit 1

chaos: ## placeholder: kill -9 a worker mid-batch and assert invariants (milestone 10)
	@echo "chaos: not implemented yet (needs the engine loop; see README 'Status')"; exit 1

check: vet lint tidy-check generate-check test ## everything CI's lint+test jobs run
