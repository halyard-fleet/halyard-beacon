# Halyard Beacon

Halyard Beacon stands on a server and says what is running there, when that changed, and what
happened afterwards. It is one of three parts:
[Halyard Fleet](docs/design/halyard-fleet.md) follows a piece of work while it is built,
Beacon says what became of it on a server, and [Halyard Cloud](docs/design/halyard-cloud.md) reads
the two together.

Beacon is for projects deployed as containers. It changes nothing on the server, opens no port, and
cannot read a container's environment, logs or files. The whole design is in
[docs/design/halyard-beacon.md](docs/design/halyard-beacon.md).

## Status

Early. What exists:

- **The filter** (`halyard-beacon-filter`), the only part that holds the Docker socket. It answers
  two requests, the container list and the event stream, and hands over a fixed set of fields.
- **`halyard-beacon run`**, which follows the server through the filter and keeps a record of what
  changes on it, on disk.
- **`halyard-beacon doctor`**, which says what state Beacon is in on a server and what is missing.

- **The files to install it with**: a [Dockerfile](Dockerfile) and a
  [Compose file](deploy/compose.yaml) that run the two as confined containers.

Not built yet: sending the records to Cloud. Until Beacon sends, its records wait in its data
directory, which is kept to a fixed size, and neither container has a network.

## Installing

Write `/etc/halyard-beacon/beacon.yaml` on the server, then from a checkout of this repository:

```
make up
make doctor
```

[docs/install.md](docs/install.md) has the rest: what each container is given and denied, why, and
how to keep Beacon apart from the application's deployment. [docs/records.md](docs/records.md)
lists every field Beacon writes down.

## What Beacon asks of your project

Three things, all of them standard and worth having without Beacon. `halyard-beacon doctor` says
which are missing.

| Asked | How | Without it |
|---|---|---|
| A version says which commit it is | The standard image label `org.opencontainers.image.revision`, set where the image is built | Deployments are still reported, but cannot be tied to a commit |
| A service says whether it works | A Docker health check: `HEALTHCHECK` in the image or `healthcheck:` in the Compose file | Beacon reports exits and restarts only |
| A container belongs to a service | Docker Compose, which labels its containers by itself | The container is not followed |

### Optional: an id that outlives a rename

A service is known by its Compose project and service name, as `project/service`. Renaming either
one starts a new service as far as the records go. The image's name and the container's name are
not part of it and can change freely.

To carry a service's history through a rename, give the service an id of its own, as a label in the
Compose file:

```yaml
services:
  api:
    labels:
      service.id: 7c1e0d3a-5b1f-4e0a-9c57-2f6d1b8a4e11
```

Beacon looks for the id first and goes by the name where there is none, so the id can be added at
any time, as long as it is deployed once before the rename. It has to be a UUID (`uuidgen` gives
one), one for each service: two services with the same id are taken for one, and
`halyard-beacon doctor` reports that as a problem. Put it under the service's `labels:`, not under
`build: labels:`, or every service that runs the image shares it.

The label is called `service.id` unless `beacon.yaml` names another with `service_id_label`.

Setting the revision label:

```
docker build --label org.opencontainers.image.revision=$(git rev-parse HEAD) .
```

or under `build: labels:` in a Compose file. Set `org.opencontainers.image.source` beside it. A
label you do not set can be inherited from the base image, and then names somebody else's commit;
the source says whose it is.

Beacon sends both labels as they are written and reads nothing into them. A build that includes
changes in no commit can say so by ending the revision in `-dirty`, as `git describe --dirty` does;
`halyard-beacon doctor` warns about one that is running. Images you did not build are reported as
well. They have no revision, and some carry their own project's source, so it is the source, not
the presence of a label, that tells your services from the rest.

## What passes the filter

Access to the Docker socket is access to the machine, and inspecting a container shows its
environment. So Beacon never touches the socket; it asks the filter.

The filter is not a proxy. Nothing a caller sends reaches Docker, and what Docker answers is not
passed on. The filter makes two fixed requests and writes its own answer:

- per container: id, name, image, image id, state, health, exit code, creation time;
- per event: a container starting, ending (with its exit code) or changing health;
- of the labels, five: Compose's project, service and one-off marks, and the OCI revision and
  source;
- the service's id, from the one label `beacon.yaml` names for it, and only if it is a UUID.

A container's command line, mounts, ports and every other label stay behind it. Which label holds
the id is read by the filter itself, from `beacon.yaml`; Beacon cannot ask for a label by name. A
user name or password in the source's address does not pass. The filter listens on a Unix socket
only, so it can run with no network at all: what can reach the Docker socket cannot reach the
network.

It is one file, [internal/filter/filter.go](internal/filter/filter.go), written to be read in one
sitting.

## Configuration

`beacon.yaml` says where Beacon is. Nothing else has to be set, and nothing in it has to change
when the project does: Beacon finds the services by itself.

```yaml
server: acme-prod-1
environment: prod
```

Every record carries both names. It also carries an id Beacon gives itself the first time it runs
and keeps in its data directory, so a server that is renamed is still known as the same one.
[beacon.example.yaml](beacon.example.yaml) has the rest.

## What Beacon records

Each record is a fact with a time and an id of its own. None passes judgement: `deployed` means a
service started running another version, not that the deployment went well.

| Record | Says |
|---|---|
| `running` | what is on the server now; kept at a steady interval, changed or not |
| `deployed` | a service started running another version: which, and which one before it |
| `recreated` | a service got a new container on the version it already ran |
| `restarted` | a container that had ended started again |
| `exited` | a container ended, with its exit code |
| `healthy`, `unhealthy` | a container's health check changed its answer |
| `gap` | Beacon was not watching from one time to another |

What happened while Beacon was not watching is worked out from the container list when it is back,
and marked `inferred`: its time is when Beacon noticed, not when it happened.

[docs/records.md](docs/records.md) goes through the records field by field.

## Trying it

```
make build
mkdir -p /tmp/beacon && cp beacon.example.yaml /tmp/beacon/beacon.yaml
bin/halyard-beacon-filter --config /tmp/beacon/beacon.yaml --docker /var/run/docker.sock --listen /tmp/beacon/filter.sock &
bin/halyard-beacon run --config /tmp/beacon/beacon.yaml --filter /tmp/beacon/filter.sock --data /tmp/beacon &
bin/halyard-beacon doctor --config /tmp/beacon/beacon.yaml --filter /tmp/beacon/filter.sock --data /tmp/beacon
```

`run` writes a line for each record it keeps; the records themselves are in `/tmp/beacon/outbox`.
`doctor` ends with a non-zero exit code when it finds a problem. Installed on a server, all three
find their files in the usual places and are given no flags.

## Development

```
make check
```

Go 1.22 or newer, and no dependencies beyond the standard library.
