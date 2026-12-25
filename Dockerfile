# Three images from one build: the filter, which holds the Docker socket;
# Beacon, which holds the records; and the way out, which has the network.
# None holds what another does. Each holds one program and next to nothing
# else: no shell, no package manager, no libraries.
#
#   docker build --target filter -t halyard-beacon-filter .
#   docker build --target beacon -t halyard-beacon .
#   docker build --target out -t halyard-beacon-out .
#
# deploy/compose.yaml builds all three.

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
 && mkdir /out/data /out/run
# The certificate authorities Beacon accepts unless beacon.yaml names one of
# its own are the ones the Go image carries. The build stops here if it
# carries none: an image without them could reach no Cloud by default.
RUN test -s /etc/ssl/certs/ca-certificates.crt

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
# The authorities whose certificates are accepted; see above. They are as
# fresh as this build. It is Beacon that checks Cloud's certificate: the way
# out only carries what the two say to each other.
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/halyard-beacon"]
CMD ["run"]

FROM scratch AS out
ARG REVISION=""
LABEL org.opencontainers.image.source="https://github.com/halyard-fleet/halyard-beacon" \
      org.opencontainers.image.revision="${REVISION}"
COPY --from=build /out/halyard-beacon-out /usr/local/bin/halyard-beacon-out
# The directory its socket is in, owned by the user it runs as.
COPY --from=build --chown=65532:65532 /out/run /run/halyard-beacon-out
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/halyard-beacon-out"]
