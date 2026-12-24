.PHONY: build test vet fmt check up down doctor

# Extra flags for the Go tool, for example GOFLAGS=-ldflags=-linkmode=external
GOFLAGS ?=

build:
	go build $(GOFLAGS) -o bin/ ./cmd/...

test:
	go test $(GOFLAGS) -timeout 60s ./...

vet:
	go vet ./...

fmt:
	@test -z "$$(gofmt -l .)" || { echo "not formatted:"; gofmt -l .; exit 1; }

check: fmt vet test

# Beacon on this server, in containers; see docs/install.md.
COMPOSE := docker compose -f deploy/compose.yaml
# The commit the images are built from, marked when the checkout holds
# changes that are in no commit.
REVISION := $(shell git rev-parse HEAD 2>/dev/null)$(shell test -z "$$(git status --porcelain 2>/dev/null)" || echo -dirty)

up:
	BEACON_REVISION=$(REVISION) $(COMPOSE) up -d --build

down:
	$(COMPOSE) down

doctor:
	$(COMPOSE) exec -T beacon /usr/local/bin/halyard-beacon doctor
