GO ?= go
TAGS ?=
GHOSTTY_SRC ?= $(if $(wildcard .build/ghostty-src),.build/ghostty-src,../ghostty)
export GHOSTTY_SRC

.PHONY: all build full tmux vt test race vet smoke e2e notices source
all: build

.build/ghostty/lib/libghostty-vt.a:
	./scripts/build-vt.sh

vt:
	./scripts/build-vt.sh
	$(GO) build -trimpath -a -tags "$(TAGS)" -o rootplex ./cmd/rootplex

build: .build/ghostty/lib/libghostty-vt.a
	$(GO) build -trimpath -tags "$(TAGS)" -o rootplex ./cmd/rootplex

full: .build/ghostty/lib/libghostty-vt.a
	$(GO) build -trimpath -tags "tailscale tailcat $(TAGS)" -o .build/rootplex-full ./cmd/rootplex

tmux: .build/ghostty/lib/libghostty-vt.a
	$(GO) build -trimpath -tags "tmux $(TAGS)" -o .build/rootplex-tmux ./cmd/rootplex

test: .build/ghostty/lib/libghostty-vt.a
	$(GO) test -tags "$(TAGS)" ./...

race: .build/ghostty/lib/libghostty-vt.a
	$(GO) test -race -tags "$(TAGS)" ./...

vet: .build/ghostty/lib/libghostty-vt.a
	$(GO) vet -tags "$(TAGS)" ./...

smoke: build
	./scripts/test-rootshell.sh

e2e: build
	ROOTPLEX_BIN="$(CURDIR)/rootplex" $(GO) test -count=1 -tags "integration $(TAGS)" ./tests/e2e

notices: .build/ghostty/lib/libghostty-vt.a
	./scripts/notices.sh "$(TAGS)"

source:
	mkdir -p .build
	COPYFILE_DISABLE=1 tar -czf .build/rootplex-source.tar.gz --exclude=.DS_Store \
		.gitignore LICENSE README.md Makefile go.mod go.sum cmd docs internal scripts tests
