# Native Shell Cloud. `make` builds the CLI; see README.md.
.PHONY: build test test-fast vet demo site

# nshc carries the AWS entry function, built for Lambda, inside it.
build:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -tags lambda.norpc -ldflags="-s -w" -o internal/provider/entrybin/bootstrap ./cmd/nshc-entry
	go build -o bin/nshc ./cmd/nshc

# All tests. The PostgreSQL ones start `postgres:16` in Docker (container nshc-pg).
test:
	go test -count=1 ./...

# Skips everything that needs PostgreSQL.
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
