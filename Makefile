SHELL       := /usr/bin/env bash
MODULE      := github.com/autobrr/brrito
BINARY      := brrito
BIN_DIR     := bin
PKG         := ./...

# Incus images the e2e suite runs against, one `go test` run per image.
E2E_IMAGES  ?= images:debian/13 images:ubuntu/24.04
# Set to 1 to launch virtual machines in place of system containers.
E2E_VM      ?=
# Set to native, container or build to run the e2e tests of that runtime
# alone. CI runs each in a job of its own, with 45 minutes for it, and an
# hour for the tests that compile an app. A run of all three gets two hours.
# E2E_TIMEOUT sets another limit, as the container builder needs.
E2E_RUNTIME ?=
E2E_TIMEOUT ?= $(if $(E2E_RUNTIME),$(if $(filter build,$(E2E_RUNTIME)),60m,45m),120m)
# The builder a test that compiles an app uses, host or container. The host
# builder needs a machine whose systemd shuts a unit in, which is a virtual
# machine: E2E_VM=1. The container builder takes more than twice as long.
E2E_BUILDER ?=
# Tests to leave out, as go test -skip reads them, such as TestDelugeBuild
# where a CI job has no time left for it.
E2E_SKIP    ?=
# Recipes, by commas or spaces, that hold the run to the tests that list one
# of them with uses, such as E2E_RECIPES=sonarr. Unset runs every test.
E2E_RECIPES ?=
# Tests that each have to pass, or the run fails, such as
# E2E_EXPECT=TestSonarr/prebuilt. A run held to recipes that ran nothing
# passes otherwise.
E2E_EXPECT  ?=
# A directory TestRecipe writes a result file into per subtest, which the
# nightly's report reads into the status table. Empty writes none.
E2E_RESULTS ?=
# How many tests run at once, each on a machine of its own. Most of a test is
# waiting on its machine, so three share a CI runner's four CPUs. Empty
# leaves it to go test, which runs one per CPU.
E2E_PARALLEL ?= 3

VERSION     ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "0.0.0-dev")
COMMIT      ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "none")
DATE        ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS     := -s -w \
	-X $(MODULE)/internal/buildinfo.Version=$(VERSION) \
	-X $(MODULE)/internal/buildinfo.Commit=$(COMMIT) \
	-X $(MODULE)/internal/buildinfo.Date=$(DATE)

.DEFAULT_GOAL := help

## help: list targets
.PHONY: help
help:
	@grep -E '^##' $(MAKEFILE_LIST) | sed -E 's/## //'

## build: compile to bin/brrito
.PHONY: build
build:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/$(BINARY) ./cmd/brrito

## test: run the suite with the race detector
.PHONY: test
test:
	go test -race -count=1 $(PKG)

## vet: go vet
.PHONY: vet
vet:
	go vet $(PKG)

## e2e: run the e2e suite in Incus instances, once per image in E2E_IMAGES
.PHONY: e2e
e2e: build
	@for image in $(E2E_IMAGES); do \
		echo "==> e2e on $$image"; \
		BRRITO_E2E_BINARY='$(CURDIR)/$(BIN_DIR)/$(BINARY)' BRRITO_E2E_IMAGE="$$image" BRRITO_E2E_VM='$(E2E_VM)' BRRITO_E2E_RUNTIME='$(E2E_RUNTIME)' BRRITO_E2E_BUILDER='$(E2E_BUILDER)' \
		BRRITO_E2E_RECIPES='$(E2E_RECIPES)' BRRITO_E2E_EXPECT='$(E2E_EXPECT)' BRRITO_E2E_RESULTS='$(E2E_RESULTS)' \
			go test -tags e2e -count=1 -timeout $(E2E_TIMEOUT) $(if $(E2E_PARALLEL),-parallel $(E2E_PARALLEL)) $(if $(E2E_SKIP),-skip '$(E2E_SKIP)') -v ./test/e2e/... || exit 1; \
	done

## e2e-clean: delete instances an interrupted e2e run left behind
.PHONY: e2e-clean
e2e-clean:
	incus list --format csv --columns n | grep '^brrito-e2e-' | xargs --no-run-if-empty incus delete --force

## lint: run golangci-lint
.PHONY: lint
lint:
	golangci-lint run

## lint-fix: run golangci-lint with --fix
.PHONY: lint-fix
lint-fix:
	golangci-lint run --fix

## fmt: format with the configured formatters (gofmt + gci)
.PHONY: fmt
fmt:
	golangci-lint fmt

## tidy: go mod tidy
.PHONY: tidy
tidy:
	go mod tidy

## snapshot: build a release for every target into dist/ without publishing
.PHONY: snapshot
snapshot:
	goreleaser release --snapshot --clean

## install-test: have install.sh install from the snapshot in dist/
.PHONY: install-test
install-test: snapshot
	BRRITO_INSTALL_DIST='$(CURDIR)/dist' go test -count=1 -run '^TestSnapshot$$' -v ./test/install

## precommit: fmt + lint + test, before pushing any code change
.PHONY: precommit
precommit: fmt lint test

## tools: install dev tools
.PHONY: tools
tools:
	# Pinned to the version CI uses (.github/workflows/ci.yml). An unpinned install
	# drifts ahead of CI and fails locally against a green build. Bump both together.
	go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.15.0

## clean: remove build artifacts
.PHONY: clean
clean:
	rm -rf $(BIN_DIR) dist
