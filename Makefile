.PHONY: build test lint verify

GO ?= go

build:
	mkdir -p bin
	$(GO) build -o bin/ ./cmd/...

test:
	$(GO) test ./...

lint:
	test -z "$$($(GO)fmt -l .)"
	$(GO) vet ./...

# docs/docs-check are deferred to P9: the wire-protocol generator does not
# exist yet, so wiring an empty target here would be a false green.
verify:
	test -z "$$($(GO)fmt -l .)"
	$(GO) vet ./...
	$(GO) test ./...
	$(GO) test -race ./internal/...
	$(GO) build ./cmd/...
	$(GO) test ./internal/transport/... -run Interop
