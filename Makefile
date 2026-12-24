GO      ?= go
BIN     := factory-mcp
BIN_DIR := bin
DIST    := dist
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w

PREFIX ?= $(HOME)/.local

.PHONY: build test race vet tidy ui release plugins install clean

## build: compile the factory MCP server into bin/
build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BIN) ./cmd/factory-mcp

## ui: bundle the ui/ page sources into the committed single-file view assets
ui:
	$(GO) run ./cmd/factory-ui

## test: run the full test suite
test:
	$(GO) test ./...

## race: run the test suite with the race detector
race:
	$(GO) test -race ./...

## vet: static analysis
vet:
	$(GO) vet ./...

## tidy: sync go.mod and go.sum
tidy:
	$(GO) mod tidy

## release: cross-compile release binaries and checksums into dist/
release:
	mkdir -p $(DIST)
	GOOS=darwin GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BIN)-darwin-arm64 ./cmd/factory-mcp
	GOOS=linux  GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(DIST)/$(BIN)-linux-amd64  ./cmd/factory-mcp
	cd $(DIST) && shasum -a 256 $(BIN)-* > SHA256SUMS

## plugins: assemble the Claude Code, Codex and OpenCode plugin packages into dist/plugins
plugins: release
	sh packaging/build.sh

## install: install the factory MCP server into $(PREFIX)/bin (default ~/.local/bin)
install: build
	mkdir -p $(PREFIX)/bin
	cp $(BIN_DIR)/$(BIN) $(PREFIX)/bin/$(BIN)

## clean: remove build output
clean:
	rm -rf $(BIN_DIR) $(DIST)