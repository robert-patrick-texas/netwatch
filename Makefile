# Provisional binary name — change BINARY and internal/buildinfo.Name together.
BINARY ?= netwatch
VERSION ?= 0.4.0-m4
PREFIX ?= /usr/local

.PHONY: build static test vet race smoke bench package clean install

build:
	go build -ldflags "-X netwatch/internal/buildinfo.Version=$(VERSION)" -o bin/$(BINARY) ./cmd/netwatch

static:
	CGO_ENABLED=0 go build -ldflags "-s -w -X netwatch/internal/buildinfo.Version=$(VERSION)" -o bin/$(BINARY) ./cmd/netwatch
	@file bin/$(BINARY) || true
	@ldd bin/$(BINARY) 2>&1 || true

test:
	go test ./...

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
