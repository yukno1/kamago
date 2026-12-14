.PHONY: build test lint

GO ?= go

build:
	$(GO) build ./cmd/...

test:
	$(GO) test ./...

lint:
	test -z "$$($(GO)fmt -l .)"
	$(GO) vet ./...
