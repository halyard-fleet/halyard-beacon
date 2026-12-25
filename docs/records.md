# What Beacon records, field by field

This is the whole of what Beacon writes down about a server. It is the list to read before
letting Beacon onto one.

**It is also the whole of what Beacon sends.** The records are kept in Beacon's data directory,
as lines of JSON anyone with access to the server can read. Where `beacon.yaml` names a Cloud,
the same lines go there, as they are written and in the order they were written, and nothing else
does: [what is sent, and how](#what-is-sent-and-how) is below. Where it names none, they wait on
the server. A field that is not on this page is not in them.

## The fields

Every record has these:

| Field | What it is | Where the value comes from |
|---|---|---|
| `v` | which version of this format the record is in; `1` | fixed |
| `id` | the record's own id | made by Beacon, random |
| `kind` | one of `running`, `deployed`, `recreated`, `restarted`, `exited`, `healthy`, `unhealthy`, `gap`, `lost` | fixed words |
| `time` | when it happened, or when Beacon noticed | Docker's event time, or Beacon's clock |
| `server` | the server's name | `beacon.yaml` |
| `environment` | what the server is for | `beacon.yaml` |
| `beacon` | the id of this Beacon | made by Beacon the first time it runs, random |

`v` is the first field of every line. It changes when a field changes its meaning or goes away,
and not when one is added: a reader passes over a field it does not know.

A record about one container (every kind but `running`, `gap` and `lost`) adds:

| Field | What it is | Where the value comes from |
|---|---|---|
| `service` | `project/service` | the two labels Compose writes on the container |
| `service_id` | the service's own id, if the project gave it one | one label, named in `beacon.yaml`; passes only as a UUID |
| `container` | the container's id | Docker |
| `version.image` | the image as the container names it, tag included | Docker |
| `version.image_id` | the digest of the image's contents | Docker |
| `version.revision` | the commit the image was built from | the image's `org.opencontainers.image.revision` label |
| `version.source` | the repository that commit is in | the image's `org.opencontainers.image.source` label, without any user name or password in the address |
| `before` | on `deployed`: the version the service ran until then, with the same four fields | what Beacon recorded earlier |
| `exit_code` | on `exited`: the number the container ended with | Docker |
| `inferred` | `true` when Beacon did not see it happen and worked it out afterwards | Beacon |

A `running` record has `services`, a list with one entry for each container Beacon follows:
`service`, `service_id`, `container` and `version` as above, and

| Field | What it is | Where the value comes from |
|---|---|---|
| `state` | `running`, `exited`, `restarting`, `paused` or `dead` | Docker |
| `health` | `healthy`, `unhealthy` or `starting`; absent with no health check | Docker's health check |
| `exit_code` | for a container that has ended | Docker |
| `since` | when the container last started, where Beacon saw it start | Docker's event time |

A `running` record also says how often one comes:

| Field | What it is | Where the value comes from |
|---|---|---|
| `report_every` | every how many seconds this Beacon writes a `running` record | `beacon.yaml`; 300 unless it says otherwise |

So a reader can tell a Beacon that has gone quiet from one that is not due yet, without knowing
how that server was set up.

A `running` record of a Beacon that was told to
[leave part of the server out](../README.md#leaving-part-of-a-server-out) also has `leaves_out`,
which is always `true`:

| Field | What it is | Where the value comes from |
|---|---|---|
| `leaves_out` | that `beacon.yaml` has `leave_out` or `report_only` | `beacon.yaml`, through the filter |

It does not say what the file names, and it does not move with the server: it is there whether or
not anything is being kept back at that moment. What it tells a reader is that a service which
stops appearing may have been left out and not removed.

A `gap` record has `from`: when Beacon stopped watching. Its `time` is when it was back.

A `lost` record says that Beacon dropped records it had kept. That happens in one case: records
waited to be sent until the data directory reached its size (64 files of 1 MiB), and the oldest
were dropped to keep the disk from filling.

| Field | What it is | Where the value comes from |
|---|---|---|
| `records` | how many records were dropped | counted by Beacon |
| `from`, `to` | the times of the oldest and the newest of them | the dropped records' own `time` |

It says how many and from when to when, and not which: what they said is gone. The record waits
and is sent like any other, so whoever reads the records knows of the hole and where it is. If it
is dropped itself before it could be sent, what it counted is counted again in the next one. A
record that Cloud had already kept is never counted.

## Which of these a person wrote

Most values are ids, numbers, times and fixed words. Six are text somebody chose, and so are the
ones to look at:

- `server` and `environment`: whoever installed Beacon, in `beacon.yaml`;
- `service`: the Compose project and service names;
- `version.image`: the image's name and tag;
- `version.revision` and `version.source`: whoever builds the image, in two labels.

Beacon passes them as written. The one change it makes is to the source: a user name or password
in the address is taken out, because a build that copies the address from a checkout can leave an
access token there. `halyard-beacon doctor` warns when it finds one.

## What is never read

Beacon cannot get at any of this, whatever it asks the filter:

- a container's environment;
- its command line, entry point and arguments;
- its mounts, volumes, ports and networks;
- its logs and files;
- any label other than the ones named above, including the host paths Compose writes into labels;
- images that no container uses, and the networks, volumes and secrets Docker knows of;
- anything about a container that Compose did not start, or that `compose run` started, except
  that `doctor` lists its name;
- anything at all about a container that `beacon.yaml` leaves out, its name included.

A container's name passes the filter so that `doctor` can list it. It is in no record.

## Examples

A service started running another version:

```json
{"v":1,"id":"8f0c5d1e6a7b4c2d9e3f1a0b5c6d7e8f","kind":"deployed","time":"2026-03-04T10:15:02.412Z",
 "server":"acme-prod-1","environment":"prod","beacon":"73e14b28-8e54-42ec-90a0-1afb0bacb452",
 "service":"shop/api","container":"e02861b18ec4c481423fba6ed9921f8cdd118cd6266c95c223110ef6071026d4",
 "version":{"image":"shop_api:2026.03.04","image_id":"sha256:ab3fe4de…",
            "revision":"3f2a9c1d7b6e4a50819c2d3e4f5a6b7c8d9e0f12","source":"https://example.com/acme/shop"},
 "before":{"image":"shop_api:2026.03.01","image_id":"sha256:5d0c7e19…",
           "revision":"a1b2c3d4e5f60718293a4b5c6d7e8f9012345678","source":"https://example.com/acme/shop"}}
```

What is on the server, with one container shown:

```json
{"v":1,"id":"31c1f809080f7b8af48e4b81b4067722","kind":"running","time":"2026-03-04T10:20:00.004Z",
 "server":"acme-prod-1","environment":"prod","beacon":"73e14b28-8e54-42ec-90a0-1afb0bacb452",
 "services":[{"service":"shop/api","container":"e02861b18ec4…",
              "version":{"image":"shop_api:2026.03.04","image_id":"sha256:ab3fe4de…",
                         "revision":"3f2a9c1d7b6e4a50819c2d3e4f5a6b7c8d9e0f12","source":"https://example.com/acme/shop"},
              "state":"running","health":"healthy","since":"2026-03-04T10:15:02.412Z"}],
 "report_every":300}
```

A container ended:

```json
{"v":1,"id":"4efd5f01072ddcbad3ebc1bdb39d1d82","kind":"exited","time":"2026-03-04T11:02:41.090Z",
 "server":"acme-prod-1","environment":"prod","beacon":"73e14b28-8e54-42ec-90a0-1afb0bacb452",
 "service":"shop/api","container":"e02861b18ec4…",
 "version":{"image":"shop_api:2026.03.04","image_id":"sha256:ab3fe4de…",
            "revision":"3f2a9c1d7b6e4a50819c2d3e4f5a6b7c8d9e0f12","source":"https://example.com/acme/shop"},
 "exit_code":137}
```

Records were dropped before they could be sent:

```json
{"v":1,"id":"c7a9e0b3d4f15a6b8c9d0e1f2a3b4c5d","kind":"lost","time":"2026-03-09T02:11:40.250Z",
 "server":"acme-prod-1","environment":"prod","beacon":"73e14b28-8e54-42ec-90a0-1afb0bacb452",
 "from":"2026-03-04T10:20:00Z","to":"2026-03-04T19:05:00Z","records":412}
```

## What is sent, and how

Where `beacon.yaml` names a Cloud, Beacon sends the lines above to it, and these things about the
sending are fixed:

- **One request, to one address.** `POST /v1/records` at the address in `beacon.yaml`, over TLS,
  with the lines as its body, oldest first: as many as fit in 256 KiB, and never more than 1 MiB. The `/v1/` is the version
  of this way of sending; `v` in a line is the version of the record.
- **What travels beside the lines is the token**, in the `Authorization` header, inside TLS. It
  is `identity.secret`: the part before the first dot says which sender this is and is not a
  secret, the rest is. Nothing else about the server is put in the request: its other headers
  are the kind of content and the fixed word `halyard-beacon`.
- **A line is forgotten only when Cloud said it kept it.** The answer has to name this Beacon's
  own identity and the number of lines sent. Anything else, whatever its status, means nothing
  was kept, and the same lines go again later. So a line can arrive twice, with the same `id`,
  and a reader takes the sender and the `id` together as what makes a record one record.
- **Nothing is followed and nothing is discovered.** A redirect is not followed. The address is
  never taken from an answer, from the environment or from the network.
- **The connection leaves through one door.** Beacon's own container has no network. It asks the
  way out, a separate small program, for a connection, and the way out opens one to the address
  in `beacon.yaml` and to no other. It carries what Beacon and Cloud say to each other inside
  TLS and can read none of it.

The token is in no record, no log, no output of `doctor`, `wire` or the health check, and no file
Beacon writes. [The check of every pull request](../.github/workflows/ci.yml) sends records with
a marked token and then searches all of those for the mark.

## What else Beacon keeps

Beside the records, Beacon's data directory holds the files it works from. They are not records
and are not sent:

- `state.json`: what Beacon last saw of each service, in the same fields as above, so that it can
  say what changed while it was away. Where `beacon.yaml` leaves something out it also holds a
  mark that stands for that setting, sixteen characters made from the names in the file and from
  nothing on the server. Beacon notices by it that the setting changed. The mark is in no record;
- `beacon-id`: the id in the `beacon` field;
- `outbox/sent.json`: up to where the records have been sent and kept, as a file's number and a
  place in it;
- `outbox/lost.json`: how many records were dropped, and from when to when, for as long as no
  `lost` record has said so yet;
- `sending.json`: how the last attempt to send ended: when, as which identity, when Cloud last
  kept something, and if it failed, at which step and in which words. `doctor` and the health
  check read it. The token is not in it.

## Checking it yourself

- The records are plain text. On a server where Beacon runs in containers:

  ```
  docker compose -f deploy/compose.yaml cp beacon:/var/lib/halyard-beacon/outbox ./outbox
  ```

- What can reach Beacon at all is decided in one file,
  [internal/filter/filter.go](../internal/filter/filter.go), and the types it fills are in
  [internal/view/view.go](../internal/view/view.go). The record itself is
  [internal/record/record.go](../internal/record/record.go).
- What leaves is decided in two: [internal/send/send.go](../internal/send/send.go) makes the one
  request, and [internal/out/out.go](../internal/out/out.go) is the way out, which decides where
  a connection may go.
- A stand-in for Cloud's receiver is in the repository, to see with your own eyes what arrives:
  [internal/cloudtest/standin](../internal/cloudtest/standin/main.go) answers as the receiver
  does and writes every line it is sent to a file.
- [internal/filter/filter_test.go](../internal/filter/filter_test.go) puts secrets into a
  container's command, mounts, environment and labels, and checks that none comes out.
