GO      ?= go
BIN     := factory-mcp
BIN_DIR := bin
DIST    := dist
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w

.PHONY: build test race vet tidy release clean

## build: compile the factory MCP server into bin/
build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(BIN) ./cmd/factory-mcp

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

## clean: remove build output
clean:
	rm -rf $(BIN_DIR) $(DIST)