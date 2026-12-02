AMP_TEST_LLAMA_SERVER ?= $(HOME)/.local/share/llama-embeddings/release.b8100/llama-server
AMP_TEST_LLAMA_ARCHIVE ?= $(HOME)/.local/share/llama-embeddings/llama-b8100.tar.gz
AMP_TEST_GGUF_MODEL ?= $(HOME)/.local/share/llama-embeddings/granite-small-q8_0.gguf
export AMP_TEST_LLAMA_SERVER AMP_TEST_LLAMA_ARCHIVE AMP_TEST_GGUF_MODEL

.PHONY: help install install-llama viewer build start deploy test typecheck check

help:
	@printf '%s\n' \
		'make install       Install development dependencies' \
		'make install-llama Install and start the shared embedding service' \
		'make build         Build AMP in ./build' \
		'make start      Start AMP in the foreground' \
		'make deploy     Install and start the systemd user service' \
		'make test       Run Go and MCP contract tests' \
		'make typecheck  Check TypeScript test types' \
		'make check      Run type checking and tests'

install:
	go mod download
	npm ci

install-llama:
	sh deploy/install-llama-service.sh

viewer:
	npm run build:viewer

build: viewer
	mkdir -p build
	go build -o build/amp ./cmd/amp

start: viewer
	AMP_VIEWER_PORT=$${AMP_VIEWER_PORT-3101} go run ./cmd/amp

deploy:
	sh deploy/install.sh

test: viewer
	go test ./...
	@tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT HUP INT TERM; \
		go build -o "$$tmp/amp" ./cmd/amp && \
		AMP_TEST_BINARY="$$tmp/amp" node --test --test-concurrency=1 test/*.test.ts

typecheck:
	npm run typecheck

check: typecheck test
