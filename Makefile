# Local checks and dev shortcuts. CI runs the same targets, so a green `make check` here means a
# green CI. Tool versions are pinned below and run with `go run`, so only Go, Python 3 and Helm 4
# need to be installed (plus Docker for `make docker` and Node for `make e2e`). `make pins` reports
# when these and the other pins Dependabot cannot update fall behind.

GOLANGCI_LINT_VERSION := v2.15.0
GOVULNCHECK_VERSION := v1.10.0
KUBECONFORM_VERSION := v0.8.0
ACTIONLINT_VERSION := v1.7.12
# Oldest Kubernetes the chart supports (Chart.yaml kubeVersion).
KUBE_VERSION := 1.30.0
CRDS_CATALOG := https://raw.githubusercontent.com/datreeio/CRDs-catalog/a156431e79b70bc42c4a280a90abc1d5f1045e69/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json

IMAGE ?= specter:dev
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
INGEST_URL ?= http://localhost:8080/ingest

.DEFAULT_GOAL := help
.PHONY: help check test lint vuln helm pins e2e run sample docker

help: ## List targets
	@grep -E '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | awk -F':.*## ' '{printf "  %-8s %s\n", $$1, $$2}'

check: lint test vuln helm ## Everything CI runs except e2e and the image build

test: ## Go tests with the race detector, generator self-tests
	go test -race ./...
	go test -run TestOTLPMemoryAtTheCap ./internal/server/ # allocation bound, skipped under -race
	for s in gen-asnames gen-colos gen-basemap gen-badges check-pins; do python3 "scripts/$$s.py" --selftest; done

lint: ## gofmt, go vet, golangci-lint (when .golangci.yml exists), actionlint
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	go vet ./...
	@if [ -f .golangci.yml ]; then \
		go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION) run; \
	else echo "no .golangci.yml, skipping golangci-lint"; fi
	go run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)

vuln: ## Known vulnerabilities in reachable code
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

helm: ## helm lint and kubeconform for every values file in helm/specter/ci
	@set -e; for values in helm/specter/ci/*.yaml; do \
		echo "== $$values"; \
		helm lint --strict --kube-version $(KUBE_VERSION) helm/specter -f "$$values"; \
		helm template specter helm/specter -n specter --kube-version $(KUBE_VERSION) -f "$$values" | \
			go run github.com/yannh/kubeconform/cmd/kubeconform@$(KUBECONFORM_VERSION) -strict -summary \
			-kubernetes-version $(KUBE_VERSION) -schema-location default -schema-location '$(CRDS_CATALOG)'; \
	done
	@# The ingest token wins over allowOpenIngest; open ingest only without a Secret.
	@out="$$(helm template specter helm/specter -f helm/specter/ci/open-ingest-with-secret-values.yaml)"; \
		echo "$$out" | grep -q 'name: SPECTER_INGEST_TOKEN' && ! echo "$$out" | grep -q SPECTER_ALLOW_OPEN_INGEST \
		|| { echo "allowOpenIngest with existingSecret must render only SPECTER_INGEST_TOKEN"; exit 1; }
	@helm template specter helm/specter -f helm/specter/ci/open-ingest-values.yaml | grep -q 'name: SPECTER_ALLOW_OPEN_INGEST' \
		|| { echo "allowOpenIngest without existingSecret must render SPECTER_ALLOW_OPEN_INGEST"; exit 1; }
	@helm template specter helm/specter -f helm/specter/ci/full-values.yaml | grep -qF 'specter_ingest_batches{format=\"logpush\"}[10m]' \
		|| { echo "grafanaAlerts.ingestStalled.format must scope SpecterIngestStalled to that format"; exit 1; }

pins: ## Pins Dependabot cannot update that are behind the newest release (weekly in CI)
	python3 scripts/check-pins.py

e2e: ## Browser tests (needs Node; installs Playwright browsers on first run)
	cd e2e && npm ci && npx playwright install chromium firefox webkit && npx playwright test

run: ## Run Specter on :8080 with the demo config and an open /ingest (local only)
	SPECTER_ALLOW_OPEN_INGEST=1 go run ./cmd/specter

sample: ## Post a batch of fake Logpush records to INGEST_URL
	go run ./scripts/send-sample $(INGEST_URL) 500

docker: ## Build the image as IMAGE (default specter:dev)
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE) .
