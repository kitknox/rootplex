GO ?= go
TAGS ?=
VERSION ?=
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
MODULE := github.com/kitknox/rootplex
LDFLAGS := -X $(MODULE)/internal/wire.builtAt=$(BUILD_TIME)
ifneq ($(VERSION),)
LDFLAGS += -X $(MODULE)/internal/wire.releaseVersion=$(VERSION)
endif
VERSION_FLAGS := -ldflags "$(LDFLAGS)"
GHOSTTY_SRC ?= $(if $(wildcard .build/ghostty-src),.build/ghostty-src,../ghostty)
GHOSTTY_REV ?= $(shell cat scripts/ghostty-revision)
export GHOSTTY_SRC GHOSTTY_REV
# The Go build cache does not track changes to external static libraries.
export CGO_CFLAGS := $(or $(CGO_CFLAGS),$(shell $(GO) env CGO_CFLAGS)) -DROOTPLEX_VT_SAFE_$(GHOSTTY_REV)

.PHONY: all build full tmux vt test race vet smoke e2e notices source vulncheck ci install uninstall
all: build

.PHONY: .build/ghostty/lib/libghostty-vt.a
.build/ghostty/lib/libghostty-vt.a:
	./scripts/build-vt.sh --if-needed

vt:
	./scripts/build-vt.sh
	$(GO) build -trimpath $(VERSION_FLAGS) -a -tags "$(TAGS)" -o rootplex ./cmd/rootplex

build: .build/ghostty/lib/libghostty-vt.a
	$(GO) build -trimpath $(VERSION_FLAGS) -tags "$(TAGS)" -o rootplex ./cmd/rootplex

full: .build/ghostty/lib/libghostty-vt.a
	$(GO) build -trimpath $(VERSION_FLAGS) -tags "tailscale tailcat tmux $(TAGS)" -o .build/rootplex-full ./cmd/rootplex

tmux: .build/ghostty/lib/libghostty-vt.a
	$(GO) build -trimpath $(VERSION_FLAGS) -tags "tmux $(TAGS)" -o .build/rootplex-tmux ./cmd/rootplex

test: .build/ghostty/lib/libghostty-vt.a
	$(GO) test -tags "$(TAGS)" ./...

race: .build/ghostty/lib/libghostty-vt.a
	$(GO) test -race -tags "$(TAGS)" ./...

vet: .build/ghostty/lib/libghostty-vt.a
	$(GO) vet -tags "$(TAGS)" ./...

vulncheck: .build/ghostty/lib/libghostty-vt.a
	$(GO) run golang.org/x/vuln/cmd/govulncheck@v1.10.0 -tags=tmux,tailscale,tailcat ./...

ci: vulncheck
	$(GO) test ./...
	$(GO) vet -tags "tmux tailscale tailcat integration" ./...
	$(GO) test -race -tags "tmux tailscale tailcat" ./...

smoke: build
	./scripts/test-rootshell.sh

e2e: build
	ROOTPLEX_BIN="$(CURDIR)/rootplex" $(GO) test -count=1 -tags "integration $(TAGS)" ./tests/e2e

notices: .build/ghostty/lib/libghostty-vt.a
	./scripts/notices.sh "$(TAGS)"

PREFIX ?= /usr/local
DESTDIR ?=

install: build
	install -d "$(DESTDIR)$(PREFIX)/bin"
	install -m 755 rootplex "$(DESTDIR)$(PREFIX)/bin/rootplex"

uninstall:
	rm -f "$(DESTDIR)$(PREFIX)/bin/rootplex"

source:
	mkdir -p .build
	COPYFILE_DISABLE=1 tar -czf .build/rootplex-source.tar.gz --exclude=.DS_Store \
		.gitignore LICENSE README.md SECURITY.md CONTRIBUTING.md Makefile go.mod go.sum cmd docs internal packaging scripts tests
