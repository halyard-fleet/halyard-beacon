.PHONY: build test vet fmt check up down restart doctor wire engine proxy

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
#
# COMPOSE_FILE is Compose's own setting: the files it runs from, separated by
# colons. An install that lays a file over Beacon's, such as
# deploy/isolated.yaml, names them all there for every command here.
#
# What an install sets, it keeps in deploy/.env, as lines of NAME=value.
# Compose reads that file by itself; it is read here as well, so that the two
# cannot disagree about which files Beacon runs from. What the file says is
# what is used, whatever the shell that runs make has set.
-include deploy/.env
export COMPOSE_FILE ?= deploy/compose.yaml
COMPOSE := docker compose
# The commit the images are built from, marked when the checkout holds
# changes that are in no commit.
REVISION := $(shell git rev-parse HEAD 2>/dev/null)$(shell test -z "$$(git status --porcelain 2>/dev/null)" || echo -dirty)

up: engine proxy
	BEACON_REVISION=$(REVISION) $(COMPOSE) up -d --build

# The proxy setting is handed to the way out's container, and what a
# container is started with can be read by anyone who may look at the
# containers. So a password in it stops here, before any container is made.
# The way out refuses one as well, for an install that does not use make.
proxy:
	@case "$(or $(HTTPS_PROXY),$(https_proxy))" in *://*:*@*) \
	  echo "The proxy setting (HTTPS_PROXY) carries a password, and would be written where anyone"; \
	  echo "who may look at the containers can read it. Leave the user's name in the address, as"; \
	  echo "http://user@host:port, and write the password to /etc/halyard-beacon/out/proxy-password;"; \
	  echo "docs/install.md says how."; \
	  exit 1;; \
	esac

# deploy/isolated.yaml needs Docker Engine 28: an older one does not know the
# option that closes the network to the server itself, and what it does when
# given it has not been measured. So it is refused, not tried.
engine:
	@case ":$(COMPOSE_FILE):" in *isolated.yaml:*) \
	  version=$$(docker version --format '{{.Server.Version}}') || exit 1; \
	  if [ "$${version%%.*}" -lt 28 ] 2>/dev/null; then \
	    echo "deploy/isolated.yaml needs Docker Engine 28 or later, and this server has $$version."; \
	    echo "Before 28 a network without a way out still reaches every port the server listens on,"; \
	    echo "so it would not hold what it says. Leave the file out, or see docs/install.md for"; \
	    echo "the form that asks nothing of the engine."; \
	    exit 1; \
	  fi;; \
	esac

down:
	$(COMPOSE) down

# After beacon.yaml was changed: the containers read it once, when they start.
restart:
	$(COMPOSE) restart

doctor:
	$(COMPOSE) exec -T beacon /usr/local/bin/halyard-beacon doctor

# Tries the path to Cloud now, a step at a time. It sends no record.
wire:
	$(COMPOSE) exec -T beacon /usr/local/bin/halyard-beacon wire
