.PHONY: build build-all test test-race test-e2e vet fmt lint cover docker clean help

GO       ?= go
BIN      ?= ./bin/clickhouse-mcp
PKG      ?= ./cmd/clickhouse-mcp
VERSION  ?= dev
LDFLAGS  := -s -w -X main.version=$(VERSION)

help:
	@echo "Targets:"
	@echo "  build       Build the binary at ./$(BIN)"
	@echo "  build-all   Cross-build release binaries under bin/"
	@echo "  test        Run unit tests"
	@echo "  test-race   Run unit tests with the race detector"
	@echo "  test-e2e    Run the JDBC HTTPS use case with ClickHouse in Docker"
	@echo "  vet         go vet ./..."
	@echo "  fmt         go fmt ./..."
	@echo "  lint        Run golangci-lint"
	@echo "  cover       Generate coverage.html"
	@echo "  docker      Build the Docker image"
	@echo "  clean       Remove build artifacts"

build:
	$(GO) build -trimpath -ldflags='$(LDFLAGS)' -o "$(BIN)" $(PKG)

build-all:
	@set -e; for os in linux darwin windows; do \
		for arch in amd64 arm64; do \
			suffix=; if [ "$$os" = windows ]; then suffix=.exe; fi; \
			CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(MAKE) build BIN="bin/clickhouse-mcp-$$os-$$arch-$(VERSION)$$suffix"; \
		done; \
	done

test:
	$(GO) test -count=1 ./...

test-race:
	$(GO) test -race -count=1 ./...

test-e2e:
	python3 -B use-cases/customer-growth-analytics/runner.py

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

lint:
	golangci-lint run

cover:
	$(GO) test -count=1 -coverprofile=coverage.out ./...
	$(GO) tool cover -html=coverage.out -o coverage.html
	@echo "open coverage.html"

docker:
	docker build --build-arg VERSION=$(VERSION) -t clickhouse-mcp:$(VERSION) .

clean:
	rm -f $(BIN) coverage.out coverage.html
