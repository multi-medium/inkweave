.PHONY: build test fmt

build:
	go build -trimpath -o vaultmcp ./cmd/vaultmcp

test:
	go test -race ./...

fmt:
	gofmt -w .
