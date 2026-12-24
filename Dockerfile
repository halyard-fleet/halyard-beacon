# Two images from one build: the filter, which holds the Docker socket, and
# Beacon, which does not. Each holds one program and nothing else: no shell,
# no package manager, no libraries.
#
#   docker build --target filter -t halyard-beacon-filter .
#   docker build --target beacon -t halyard-beacon .
#
# deploy/compose.yaml builds both.

# For a build that can be repeated exactly, name the image by its digest:
#   --build-arg GO_IMAGE=golang:1.26-alpine@sha256:...
ARG GO_IMAGE=golang:1.26-alpine

FROM ${GO_IMAGE} AS build
WORKDIR /src
COPY go.mod ./
COPY cmd ./cmd
COPY internal ./internal
# Beacon uses the standard library only. The build is given no network, and
# Go is told to fetch nothing, so what is compiled is what is in this
# directory and in the Go image.
ENV CGO_ENABLED=0 GOPROXY=off GOTOOLCHAIN=local GOFLAGS=-mod=mod
RUN --network=none go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/... \
 && mkdir /out/data

FROM scratch AS filter
ARG REVISION=""
LABEL org.opencontainers.image.source="https://github.com/halyard-fleet/halyard-beacon" \
      org.opencontainers.image.revision="${REVISION}"
COPY --from=build /out/halyard-beacon-filter /usr/local/bin/halyard-beacon-filter
ENTRYPOINT ["/usr/local/bin/halyard-beacon-filter"]

FROM scratch AS beacon
ARG REVISION=""
LABEL org.opencontainers.image.source="https://github.com/halyard-fleet/halyard-beacon" \
      org.opencontainers.image.revision="${REVISION}"
COPY --from=build /out/halyard-beacon /usr/local/bin/halyard-beacon
# The directory Beacon keeps its records in, owned by the user it runs as, so
# that a volume put there can be written to.
COPY --from=build --chown=65532:65532 /out/data /var/lib/halyard-beacon
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/halyard-beacon"]
CMD ["run"]
