# Provisional binary name — change BINARY and internal/buildinfo.Name together.
BINARY ?= netwatch
VERSION ?= 0.2.0-m2
PREFIX ?= /usr/local

.PHONY: build static test vet race smoke clean install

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

clean:
	rm -rf bin

install: build
	install -d $(DESTDIR)$(PREFIX)/bin
	install -m 755 bin/$(BINARY) $(DESTDIR)$(PREFIX)/bin/$(BINARY)
