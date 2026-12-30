.PHONY: run run-sqlite vet lint test test-unit test-integration build docker-build sdk-check

GO ?= GOTOOLCHAIN=auto go

run:
	$(GO) run ./cmd/server

run-sqlite:
	STORAGE_DRIVER=sqlite SQLITE_PATH=./data/payment-mock.db $(GO) run ./cmd/server

vet:
	$(GO) vet ./...

lint:
	golangci-lint run ./...

test-unit:
	$(GO) test -race -v ./internal/... ./pkg/...

test-integration:
	$(GO) test -race -v ./tests/integration/...

test:
	$(GO) test -race -v ./...

sdk-check:
	$(GO) list -f '{{.Imports}}' ./pkg/mockpay

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w" -o bin/payment-mock-service ./cmd/server

docker-build:
	docker build -t payment-mock-service:local .
