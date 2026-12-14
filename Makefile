IMG ?= flux-retro:dev

.PHONY: all
all: check build

.PHONY: build
build: ## Build the manager binary into bin/.
	CGO_ENABLED=0 go build -trimpath -o bin/manager ./cmd/manager

.PHONY: test
test: ## Run every test: Go, the UI logic (needs node) and the chart (needs helm).
	go test ./...

.PHONY: fmt
fmt: ## Format the Go code.
	gofmt -w cmd internal web hack charts

.PHONY: vet
vet:
	@test -z "$$(gofmt -l cmd internal web hack charts)" || { echo "gofmt needed:"; gofmt -l cmd internal web hack charts; exit 1; }
	go vet ./...

.PHONY: spec-check
spec-check: ## Every requirement in docs/spec is cited by a test, and vice versa.
	go run ./hack/spec-coverage

.PHONY: check
check: vet spec-check test ## What CI runs.

.PHONY: demo
demo: ## Run the real UI and controller against a pretend cluster: http://127.0.0.1:9080
	go run ./hack/demo

.PHONY: docker-build
docker-build: ## Build the container image $(IMG).
	docker build -t $(IMG) .

.PHONY: helm-lint
helm-lint:
	helm lint charts/flux-retro --set insecureNoAuth=true

.PHONY: e2e
e2e: ## Full run against real Flux in a throwaway kind cluster (KEEP=1 to keep it).
	hack/e2e/run.sh

.PHONY: e2e-oidc
e2e-oidc: ## Sign-in end to end: an HTTPS Gateway and a real Pocket ID in a kind cluster of its own (KEEP=1 to keep it).
	hack/e2e/oidc.sh

.PHONY: help
help:
	@awk 'BEGIN {FS = ":.*## "} /^[a-z0-9-]+:.*## / {printf "  %-14s %s\n", $$1, $$2}' $(MAKEFILE_LIST)
