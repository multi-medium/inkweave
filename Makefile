VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: build test fmt vet

build:
	go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o vaultmcp ./cmd/vaultmcp

test:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -w .
