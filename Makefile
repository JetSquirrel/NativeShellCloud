# Native Shell Cloud. `make` builds the CLI; see README.md.
.PHONY: build test test-fast vet demo site services

# nshc carries the entry function inside it, built for Linux on arm64 (Lambda, containers) and amd64 (containers),
# and the runner of `nshc farm` for the systems it sends runs to.
build:
	@for arch in arm64 amd64; do \
	  GOOS=linux GOARCH=$$arch CGO_ENABLED=0 go build -tags lambda.norpc -ldflags="-s -w" -o internal/provider/entrybin/entry-$$arch ./cmd/nshc-entry \
	  && gzip -9 -f internal/provider/entrybin/entry-$$arch || exit 1; \
	done
	@for sys in linux-amd64 windows-amd64; do \
	  GOOS=$${sys%-*} GOARCH=$${sys#*-} CGO_ENABLED=0 go build -ldflags="-s -w" -o internal/farm/runnerbin/runner-$$sys ./cmd/nshc-runner \
	  && gzip -9 -f internal/farm/runnerbin/runner-$$sys || exit 1; \
	done
	go build -o bin/nshc ./cmd/nshc

# All tests. The PostgreSQL ones start `postgres:16` in Docker (container nshc-pg), the DynamoDB ones
# `amazon/dynamodb-local` (container nshc-ddb).
test:
	go test -count=1 ./...

# Skips everything that needs PostgreSQL or DynamoDB.
test-fast:
	NSHC_SKIP_PG=1 go test -count=1 ./...

vet:
	go vet ./...
	@test -z "$$(gofmt -l cmd internal)" || { gofmt -l cmd internal; echo "gofmt needed"; exit 1; }

demo: build
	scripts/demo.sh

# Builds the website (Node, no dependencies) and serves it at http://localhost:4322
site:
	node website/build.mjs
	python3 -m http.server 4322 --directory website/dist

# docs/services.md, and the same for the website's docs, from the adapters' capability sets.
# A test fails when either is stale.
services:
	go run ./cmd/nshc services --markdown > docs/services.md
	go run ./cmd/nshc services --json > website/services.json
