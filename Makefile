SHELL       := /usr/bin/env bash
MODULE      := github.com/autobrr/bale
BINARY      := bale
BIN_DIR     := bin
PKG         := ./...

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

## build: compile to bin/bale
.PHONY: build
build:
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN_DIR)/$(BINARY) ./cmd/bale

## test: run the suite with the race detector
.PHONY: test
test:
	go test -race -count=1 $(PKG)

## vet: go vet
.PHONY: vet
vet:
	go vet $(PKG)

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

## snapshot: build the release binaries for every target without publishing
.PHONY: snapshot
snapshot:
	goreleaser build --snapshot --clean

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
