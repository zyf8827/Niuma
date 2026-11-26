GO := /usr/local/go/bin/go
export PATH := /usr/local/go/bin:$(PATH)

.PHONY: dev dev-backend dev-web build test lint sandbox-image

dev:
	$(MAKE) -j2 dev-backend dev-web

dev-backend:
	./scripts/dev-backend.sh

dev-web:
	cd web && pnpm dev

build-web:
	cd web && pnpm build

build: build-web
	$(GO) build -tags embedweb -o bin/mendora ./cmd/mendora

test:
	$(GO) test -v -race ./...

sandbox-image:
	docker build -t mendora-agent-runtime:3.12 deploy/sandbox
