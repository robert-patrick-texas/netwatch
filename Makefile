# The binary's name; internal/buildinfo.Name holds the same name.
BINARY ?= netwatch
VERSION ?= $(shell cat VERSION)
PREFIX ?= /usr/local

.PHONY: help check test-pg test-web test-snmp screenshots build static test vet race smoke bench package deb dist docs outdated upgrade licenses clean install

help:          ## show these targets
	@grep -hE '^[a-z-]+:.*##' $(MAKEFILE_LIST) | sed 's/:.*##/:/'

# A local PostgreSQL role with CREATEDB; each run makes its own netwatch_test_* database and drops it.
PG_DSN ?= host=/var/run/postgresql port=5432 dbname=postgres user=$(USER)

LICENSES := internal/buildinfo/licenses.txt

check:         ## what every change runs: gofmt, the licenses, go vet, and every test with the race detector
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt: format the files above"; exit 1; }
	@./scripts/licenses.sh | cmp -s - $(LICENSES) || { echo "$(LICENSES) is not up to date: run make licenses"; exit 1; }
	go vet ./...
	go test -race -count=1 ./...

build:         ## bin/netwatch, with the version from VERSION
	go build -ldflags "-X netwatch/internal/buildinfo.Version=$(VERSION)" -o bin/$(BINARY) ./cmd/netwatch

static:        ## bin/netwatch, static (CGO off), as the packages ship it
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X netwatch/internal/buildinfo.Version=$(VERSION)" -o bin/$(BINARY) ./cmd/netwatch
	@file bin/$(BINARY) || true
	@ldd bin/$(BINARY) 2>&1 || true

test:          ## the tests alone
	go test ./...

test-pg:       ## the store's tests on SQLite and on a local PostgreSQL (PG_DSN)
	NETWATCH_TEST_PG_DSN="$(PG_DSN)" go test -race -count=1 -cover ./internal/store/

test-web:      ## the web UI in a real browser, behind the nginx example of docs/TLS.md (needs Docker)
	./scripts/test-web.sh

test-snmp:     ## SNMP checks and pings against Net-SNMP, over IPv4 and IPv6 (needs Docker)
	./scripts/test-snmp.sh

screenshots:   ## the pictures in docs/images, from the daemon at NETWATCH_URL (needs Docker)
	./scripts/screenshots.sh

vet:
	go vet ./...

race:
	go test -race ./...

smoke: build   ## run the daemon, and the CLI and API against it
	./scripts/smoke.sh

bench: build   ## a short load run; writes docs/BENCH.md
	./scripts/bench.sh

package: deb

deb:           ## the .deb (nfpm, or its container image) and the install tarball, in dist/
	./scripts/package-deb.sh

dist:          ## every release file in dist/, with SHA256SUMS; needs a clean tree
	./scripts/dist.sh

outdated:      ## modules that have a newer release
	@go list -m -u -f '{{if .Update}}{{.Path}} {{.Version}} -> {{.Update.Version}}{{end}}' all

upgrade:       ## take the newest release of every module, in its major version
	go get -u ./... && go mod tidy
	$(MAKE) licenses

licenses:      ## write the licenses of the modules in the executable, for "netwatch licenses" and the packages
	./scripts/licenses.sh > $(LICENSES)

# The builder is the one of vakr (github.com/robert-patrick-texas/vakr, tools/md2html), where its
# tests are. This copy differs in one thing: it names no package versions.
docs:          ## the website, in _site/: a page for each Markdown file; stops at a broken link or picture (needs uv)
	uv run tools/md2html/md2html.py . _site --title netwatch --release "$$(cat VERSION)" --check \
		--repo-url https://github.com/robert-patrick-texas/netwatch --exclude CLAUDE.md

clean:         ## remove bin/ and dist/
	rm -rf bin dist

install: build
	install -d $(DESTDIR)$(PREFIX)/bin
	install -m 755 bin/$(BINARY) $(DESTDIR)$(PREFIX)/bin/$(BINARY)
