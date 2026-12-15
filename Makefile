.PHONY: setup dev build-go lint test build contracts test-integration test-e2e init bundle update deploy-node1

NPM_EXEC = npm exec --yes --package=node@22.24.0 --package=npm@11.6.2 -- npm
PYTHON = .venv/bin/python
GOLANGCI_LINT = GOTOOLCHAIN=go1.27.5 go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0 run --config $(CURDIR)/.golangci.yml

setup: init
	@go -C services/gateway mod download
	@go -C modules/reference/backend mod download
	@python3 -m venv .venv
	@$(PYTHON) -m pip install --disable-pip-version-check -r dev/requirements.txt
	@cd web && $(NPM_EXEC) ci
	@cd modules/reference/frontend && $(NPM_EXEC) ci
	@cd e2e && $(NPM_EXEC) ci

dev: init build-go
	@bash scripts/dev.sh

build-go:
	@mkdir -p bin
	@go -C services/gateway build -o ../../bin/gateway ./cmd/gateway
	@go -C modules/reference/backend build -o ../../../bin/reference-backend ./cmd/reference-backend

lint:
	@cd services/gateway && $(GOLANGCI_LINT) ./...
	@cd contracts/node-auth && $(GOLANGCI_LINT) ./...
	@cd services/node-manager && $(GOLANGCI_LINT) ./...
	@cd modules/reference/backend && $(GOLANGCI_LINT) ./...
	@cd web && $(NPM_EXEC) run lint
	@cd modules/reference/frontend && $(NPM_EXEC) run lint
	@cd e2e && $(NPM_EXEC) run lint

test: contracts
	@go -C services/gateway test -race ./...
	@go -C contracts/node-auth test -race ./...
	@go -C services/node-manager test -race ./...
	@go -C modules/reference/backend test -race ./...
	@cd web && $(NPM_EXEC) run test:coverage
	@cd modules/reference/frontend && $(NPM_EXEC) run test:coverage

# Needs Docker; runs against a dedicated <app>_test database.
test-integration: init
	@bash scripts/test-integration.sh

# Needs the stack from `make dev` and Playwright browsers (npx playwright install chromium).
test-e2e:
	@cd e2e && $(NPM_EXEC) exec -- playwright test

build:
	@go -C services/gateway build ./...
	@go -C services/node-manager build ./...
	@go -C modules/reference/backend build ./...
	@cd web && $(NPM_EXEC) run build
	@cd modules/reference/frontend && $(NPM_EXEC) run build

contracts:
	@$(PYTHON) dev/validate_manifest.py
	@PYTHONDONTWRITEBYTECODE=1 $(PYTHON) -m unittest discover -s dev
	@$(PYTHON) dev/check_migrations.py
	@$(PYTHON) dev/check_secrets.py

# Packs the signed reference module into .installation/reference-bundle.tar.gz (the format of manual
# installs and GitHub releases); `go run ./cmd/bundletool verify` checks it offline.
bundle: init
	@go -C services/gateway run ./cmd/bundletool pack --dir ../../modules/reference --out ../../.installation/reference-bundle.tar.gz

# Creates the per-installation secrets and signing key, and signs the module manifest.
# Safe to re-run; run it again after changing a module manifest.
init:
	@bash scripts/init.sh

# Pull updates from the original repository: make update ARGS="check" | "update --apply" | "rollback".
update:
	@bash scripts/update.sh $(ARGS)

deploy-node1:
	@test -n "$$KUBECONFIG" || (echo "Set KUBECONFIG to a target-scoped Node 1 kubeconfig." >&2; exit 1)
	@echo "Node 1 deployment manifests and smoke tests are not implemented yet; no cluster changes were made." >&2
	@exit 1
