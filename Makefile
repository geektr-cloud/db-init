GO ?= go
DOCKER ?= docker

BIN_DIR ?= bin
IMAGE_PREFIX ?= ghcr.io/geektr-cloud/db-init
IMAGE_TAG ?= dev
DOCKER_BUILD_ARGS ?=

GO_BUILD_FLAGS ?= -trimpath -buildvcs=false
GO_LDFLAGS ?= -s -w

EMBED_DBENV := cmd/pg-init/dbenv
GO_SOURCES := $(wildcard go.mod go.sum) $(shell find . -type f -name '*.go' -not -path './.git/*' 2>/dev/null)

.PHONY: all build test test-e2e docker-build clean

all: build

build: $(BIN_DIR)/pg-init $(BIN_DIR)/pg-proxy $(BIN_DIR)/dbenv

$(BIN_DIR):
	mkdir -p $@

$(BIN_DIR)/dbenv: $(GO_SOURCES) | $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build $(GO_BUILD_FLAGS) -ldflags='$(GO_LDFLAGS)' -o $@ ./cmd/dbenv

# pg-init embeds dbenv through the embed_dbenv build tag.
$(EMBED_DBENV): $(BIN_DIR)/dbenv
	cp $< $@

$(BIN_DIR)/pg-init: $(GO_SOURCES) $(EMBED_DBENV) | $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build $(GO_BUILD_FLAGS) -ldflags='$(GO_LDFLAGS)' -tags=embed_dbenv -o $@ ./cmd/pg-init

$(BIN_DIR)/pg-proxy: $(GO_SOURCES) | $(BIN_DIR)
	CGO_ENABLED=0 $(GO) build $(GO_BUILD_FLAGS) -ldflags='$(GO_LDFLAGS)' -o $@ ./cmd/pg-proxy

test:
	$(GO) test -race ./...

test-e2e:
	@if [ -f test/e2e/run.sh ]; then \
		sh test/e2e/run.sh; \
	else \
		echo "test/e2e/run.sh not found; e2e tests skipped" >&2; \
	fi

docker-build:
	$(DOCKER) build $(DOCKER_BUILD_ARGS) --target pg-init -t $(IMAGE_PREFIX)/pg-init:$(IMAGE_TAG) .
	$(DOCKER) build $(DOCKER_BUILD_ARGS) --target pg-proxy -t $(IMAGE_PREFIX)/pg-proxy:$(IMAGE_TAG) .

clean:
	rm -rf $(BIN_DIR)
	rm -f $(EMBED_DBENV)
