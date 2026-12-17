.PHONY: build test web

build: web
	go build -o bin/phone-agent ./cmd/phone-agent

web:
	cd web && npm ci && npm run build

test:
	go test -race ./...
	cd web && npm run check
