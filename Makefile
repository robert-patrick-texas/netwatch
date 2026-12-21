# Provisional binary name — change BINARY and internal/buildinfo.Name together.
BINARY ?= netwatch
VERSION ?= 0.4.0-m4
PREFIX ?= /usr/local

.PHONY: help check test-pg build static test vet race smoke bench package clean install

help:          ## show these targets
	@grep -hE '^[a-z-]+:.*##' $(MAKEFILE_LIST) | sed 's/:.*##/:/'

# A local PostgreSQL role with CREATEDB; each run makes its own netwatch_test_* database and drops it.
PG_DSN ?= host=/var/run/postgresql port=5432 dbname=postgres user=$(USER)

check:         ## what every change runs: gofmt, go vet, and every test with the race detector
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt: format the files above"; exit 1; }
	go vet ./...
	go test -race -count=1 ./...

build:
	go build -ldflags "-X netwatch/internal/buildinfo.Version=$(VERSION)" -o bin/$(BINARY) ./cmd/netwatch

static:
	CGO_ENABLED=0 go build -ldflags "-s -w -X netwatch/internal/buildinfo.Version=$(VERSION)" -o bin/$(BINARY) ./cmd/netwatch
	@file bin/$(BINARY) || true
	@ldd bin/$(BINARY) 2>&1 || true

test:          ## the tests alone
	go test ./...

test-pg:       ## the store's tests on SQLite and on a local PostgreSQL (PG_DSN)
	NETWATCH_TEST_PG_DSN="$(PG_DSN)" go test -race -count=1 -cover ./internal/store/

vet:
	go vet ./...

race:
	go test -race ./...

smoke: build
	./scripts/smoke.sh

bench: build
	./scripts/bench.sh

package: static
	./scripts/package-deb.sh

clean:
	rm -rf bin dist

install: build
	install -d $(DESTDIR)$(PREFIX)/bin
	install -m 755 bin/$(BINARY) $(DESTDIR)$(PREFIX)/bin/$(BINARY)
