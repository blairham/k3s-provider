BINARY_NAME := k3s-provider
BUILD_DIR := build
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
# Where `make install` puts the binary. Set explicitly: under asdf, `go` runs with GOBIN pointing at
# the Go version's own folder, which is not on PATH and disappears on the next Go upgrade.
INSTALL_DIR ?= $(shell go env GOPATH)/bin
LDFLAGS := -ldflags "-X github.com/blairham/k3s-provider/command.Version=$(VERSION)"

.PHONY: all build install test e2e fmt vet tidy docs clean check

all: build

build:
	@mkdir -p $(BUILD_DIR)
	go build $(LDFLAGS) -o $(BUILD_DIR)/$(BINARY_NAME) ./cmd/k3s-provider

# chaos-lab never looks on PATH: link the result with `chaos-lab dev link`.
install:
	GOBIN=$(INSTALL_DIR) go install $(LDFLAGS) ./cmd/k3s-provider
	@echo "installed $(INSTALL_DIR)/$(BINARY_NAME)"

test:
	go test -race ./...

# From nothing back to nothing, twice, through chaos-lab (docker required, a
# few minutes). CHAOS_LAB_ROOT is a chaos-lab checkout after `make build examples`.
CHAOS_LAB_ROOT ?= ../chaos-lab
e2e: build
	E2E_CHAOS_LAB_ROOT=$(abspath $(CHAOS_LAB_ROOT)) E2E_PROVIDER=$(abspath $(BUILD_DIR)/$(BINARY_NAME)) go test -tags e2e -timeout 30m -count=1 -v ./e2e/

fmt:
	go tool gofumpt -w . 2>/dev/null || gofmt -w .

vet:
	go vet ./...

tidy:
	go mod tidy

docs:
	UPDATE_CLI_REFERENCE=1 go test ./command/ -run TestCLIReferenceIsCurrent -count=1

clean:
	rm -rf $(BUILD_DIR)

check: vet test
