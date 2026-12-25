# Halyard Beacon

Halyard Beacon stands on a server and says what is running there, when that changed, and what
happened afterwards. It is one of three parts:
[Halyard Fleet](docs/design/halyard-fleet.md) follows a piece of work while it is built,
Beacon says what became of it on a server, and [Halyard Cloud](docs/design/halyard-cloud.md) reads
the two together.

Beacon is for projects deployed as containers. It changes nothing on the server, opens no port, and
cannot read a container's environment, logs or files. What it sends goes to one address, the one
you write down, and it is [listed field by field](docs/records.md). The whole design is in
[docs/design/halyard-beacon.md](docs/design/halyard-beacon.md).

## Status

Early. What exists:

- **The filter** (`halyard-beacon-filter`), the only part that holds the Docker socket. It answers
  two requests, the container list and the event stream, and hands over a fixed set of fields.
- **`halyard-beacon run`**, which follows the server through the filter, keeps a record of what
  changes on it, on disk, and sends the records to Cloud where `beacon.yaml` names one. It has no
  Docker socket and no network.
- **The way out** (`halyard-beacon-out`), the only part with a network. It passes a connection to
  the one address `beacon.yaml` names for Cloud and refuses every other. It holds no record and
  no token, and cannot read the ones it carries.
- **`halyard-beacon doctor`**, which says what state Beacon is in on a server and what is missing,
  and **`halyard-beacon wire`**, which tries the path to Cloud a step at a time and says where it
  stops.
- **The files to install it with**: a [Dockerfile](Dockerfile) and a
  [Compose file](deploy/compose.yaml) that run the three as confined containers.

Sending is optional. Without `cloud:` in `beacon.yaml` the records wait in Beacon's data
directory, which is kept to a fixed size, and nothing leaves the server.

## Installing

Write `/etc/halyard-beacon/beacon.yaml` on the server, then from a checkout of this repository:

```
make up
make doctor
```

[docs/install.md](docs/install.md) has the rest: what each container is given and denied, why,
how to [send the records to Cloud](docs/install.md#sending-the-records-to-cloud), and how to keep
Beacon apart from the application's deployment. [docs/records.md](docs/records.md) lists every
field Beacon writes down and sends.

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

Beacon takes the id in either letter case and records it in lower case; `uuidgen` prints upper
case on macOS. A check of your own for duplicates should ignore case as well.

A label is part of a service's configuration, so the first `docker compose up` after adding one
recreates that service's container, once. That includes services a deployment does not usually
touch, such as a database: add the label at an hour when a short restart of each is acceptable.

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

What `beacon.yaml` says to [leave out](#leaving-part-of-a-server-out) does not pass at all: the
filter drops those containers from both answers.

It is one file, [internal/filter/filter.go](internal/filter/filter.go), written to be read in one
sitting.

## What leaves the server

Beacon is three small programs, and none of them holds two of the things that matter:

| | holds | does not have |
|---|---|---|
| the filter | the Docker socket | a network, the records, the token |
| Beacon | the records and the token | a network, the Docker socket |
| the way out | a network | the Docker socket, the records, the token |

So what can read the server cannot reach the network, and what can reach the network can read
nothing. Beacon asks the way out for a connection over a Unix socket; the way out opens one to
the address `beacon.yaml` names for Cloud, which it read itself when it started, and to no other
address, whatever it is asked for. Inside that connection Beacon speaks TLS with Cloud directly
and checks Cloud's certificate itself, so the way out carries bytes it cannot read.

An install that leaves through a proxy or a tunnel puts it behind the way out, not in its place.
The way out is also one file, [internal/out/out.go](internal/out/out.go), and what is sent is in
[docs/records.md](docs/records.md#what-is-sent-and-how).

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

### Sending the records

Name Cloud, and give Beacon the token Cloud made for this server, in a file of its own:

```yaml
cloud:
  address: https://cloud.example.org
```

```
/etc/halyard-beacon/cloud/token
```

That is all an ordinary install writes. The address is https, and nothing but a name and a port:
no path, and never a user name or a password. The token is not in `beacon.yaml`, which stays
readable by everyone, and not in the environment. Start the containers again (`make restart`),
and `make wire` says whether the records can be sent. A proxy, a tunnel, a Cloud with a
certificate authority of its own: [docs/install.md](docs/install.md#sending-the-records-to-cloud).

Whatever goes wrong with sending, Beacon goes on recording. The records wait on the server and go
when sending works again, without anybody touching Beacon.

### Leaving part of a server out

Beacon follows every Compose project on the server. To keep some out of it, name them in
`beacon.yaml`:

```yaml
leave_out:
  - n8n            # a whole Compose project
  - shop/worker    # one service of a project
```

Or name what alone is to be reported, and everything else on the server is left out:

```yaml
report_only:
  - shop
```

A file has one of the two, not both. A name is a Compose project, or one service as
`project/service`, written exactly as Compose has it: there are no patterns, and letter case
counts.

- **The filter leaves them out, not Beacon.** A container that is left out is in neither of the
  filter's answers, so nothing about it reaches Beacon: no record, no line in `doctor`, not its
  name.
- **The records say that something is left out, and never what.** A `running` record then carries
  `"leaves_out": true`. That comes from the file alone, and is the same whatever is on the server.
- **Start the containers again after changing the file** (`make restart`); they read it when they
  start. `halyard-beacon doctor` fails for as long as the filter that is running leaves out
  something other than the file says.
- **A name that matches nothing leaves nothing out.** Only the filter can know that, and its log
  names such a name when it starts: `docker compose -f deploy/compose.yaml logs filter`.
- **Changing the setting is not a deployment.** What comes into view was running before, so Beacon
  takes it in without recording it as deployed.

With `leave_out`, the names are in `beacon.yaml`, which Beacon's container reads as well, and a
container that Compose did not start still passes as before: `doctor` lists its name, and no
record has it. With `report_only` neither is so: what is not named appears nowhere. Beacon's own
three containers are a Compose project like any other, called `halyard-beacon`.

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
| `lost` | Beacon dropped records that waited too long to be sent: how many, from when to when |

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

To see records sent without a Cloud, the repository has a stand-in for Cloud's receiver. It makes
a token and a certificate authority of its own, and writes every line it is sent to
`received.ndjson`:

```
mkdir -p /tmp/beacon/cloud
go run ./internal/cloudtest/standin --listen 127.0.0.1:18443 --name localhost --dir /tmp/beacon/cloud &
cat >> /tmp/beacon/beacon.yaml <<'END'
cloud:
  address: https://localhost:18443
  token_file: /tmp/beacon/cloud/token
  ca_file: /tmp/beacon/cloud/ca.pem
END
bin/halyard-beacon-out --config /tmp/beacon/beacon.yaml --listen /tmp/beacon/out.sock &
bin/halyard-beacon wire --config /tmp/beacon/beacon.yaml --filter /tmp/beacon/filter.sock --out /tmp/beacon/out.sock --data /tmp/beacon
```

Start `halyard-beacon run` again with `--out /tmp/beacon/out.sock` beside its other flags, and
what it kept arrives in `/tmp/beacon/cloud/received.ndjson`, oldest first.

Run by hand like this, Beacon is not confined, and `doctor` and `wire` say so: a network and a
Docker socket within its reach are reported as problems. In its containers it has neither.

## Development

```
make check
```

Go 1.22 or newer, and no dependencies beyond the standard library.
