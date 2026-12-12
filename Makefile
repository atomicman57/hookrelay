# HookRelay developer targets. Tools (sqlc, goose) are pinned in go.mod and run
# with `go tool`, so nothing needs a global install.
SHELL      := /bin/bash
VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMPOSE    := docker compose -f deploy/compose.yaml
GO_TEST    := go test -race -shuffle=on
LDFLAGS    := -s -w -X main.version=$(VERSION)
# kind: KIND_IMAGE must match the `images:` entry in deploy/k8s/overlays/kind.
KIND_CLUSTER ?= hookrelay-local
KIND_IMAGE   := hookrelay:kind
KIND_KUBECTL  = kubectl --context kind-$(KIND_CLUSTER)
K8S_RENDER   := bin/k8s

.PHONY: help up up-obs down logs ps test test-unit lint fmt vet generate generate-check build docker tidy tidy-check migrate seed e2e chaos bench check k8s-validate kind-deploy kind-smoke kind-test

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

e2e: ## isolated compose stack: signatures, retries, replay, circuit and shutdown
	./scripts/integration.sh e2e

chaos: ## isolated compose stack: kill -9 worker and verify lease recovery
	./scripts/integration.sh chaos

bench: ## scripts/bench.sh: real load against local Postgres (initdb/pg_ctl), raw results in bench/results/
	./scripts/bench.sh

check: vet lint tidy-check generate-check test ## everything CI's lint+test jobs run

k8s-validate: ## render the Kustomize base and kind overlay into bin/k8s; kubeconform -strict if installed
	@mkdir -p $(K8S_RENDER)
	kubectl kustomize deploy/k8s/base > $(K8S_RENDER)/base.yaml
	kubectl kustomize deploy/k8s/overlays/kind > $(K8S_RENDER)/kind.yaml
	@if command -v kubeconform >/dev/null; then \
		kubeconform -strict -summary $(K8S_RENDER)/base.yaml $(K8S_RENDER)/kind.yaml; \
	else echo "kubeconform not installed: manifests rendered but not schema-validated"; fi

kind-deploy: ## build the image, load it into kind cluster KIND_CLUSTER (default hookrelay-local), apply the overlay
	docker build -f deploy/Dockerfile --build-arg VERSION=$(VERSION) -t $(KIND_IMAGE) .
	kind load docker-image $(KIND_IMAGE) --name $(KIND_CLUSTER)
	$(KIND_KUBECTL) -n hookrelay delete job relay-migrate --ignore-not-found # Job templates are immutable
	$(KIND_KUBECTL) apply -k deploy/k8s/overlays/kind

kind-smoke: ## scripts/kind-smoke.sh: probes, one delivery, worker pod-kill (cluster KIND_CLUSTER)
	KUBE_CONTEXT=kind-$(KIND_CLUSTER) ./scripts/kind-smoke.sh

kind-test: ## create kind cluster KIND_CLUSTER, kind-deploy, kind-smoke, then delete that cluster
	kind create cluster --name $(KIND_CLUSTER) --wait 120s
	@status=0; $(MAKE) kind-deploy kind-smoke || status=$$?; \
		kind delete cluster --name $(KIND_CLUSTER); exit $$status
