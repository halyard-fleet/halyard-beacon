# What Beacon records, field by field

This is the whole of what Beacon writes down about a server. It is the list to read before
letting Beacon onto one.

**This version sends nothing.** Neither of its containers has a network. The records wait in
Beacon's data directory, as lines of JSON anyone with access to the server can read. When sending
is built, these records are what will be sent, and a field that is not on this page will not be
in them.

## The fields

Every record has these:

| Field | What it is | Where the value comes from |
|---|---|---|
| `id` | the record's own id | made by Beacon, random |
| `kind` | one of `running`, `deployed`, `recreated`, `restarted`, `exited`, `healthy`, `unhealthy`, `gap` | fixed words |
| `time` | when it happened, or when Beacon noticed | Docker's event time, or Beacon's clock |
| `server` | the server's name | `beacon.yaml` |
| `environment` | what the server is for | `beacon.yaml` |
| `beacon` | the id of this Beacon | made by Beacon the first time it runs, random |

A record about one container (every kind but `running` and `gap`) adds:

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

A `gap` record has `from`: when Beacon stopped watching. Its `time` is when it was back.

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
  that `doctor` lists its name.

A container's name passes the filter so that `doctor` can list it. It is in no record.

## Examples

A service started running another version:

```json
{"id":"8f0c5d1e6a7b4c2d9e3f1a0b5c6d7e8f","kind":"deployed","time":"2026-03-04T10:15:02.412Z",
 "server":"acme-prod-1","environment":"prod","beacon":"73e14b28-8e54-42ec-90a0-1afb0bacb452",
 "service":"shop/api","container":"e02861b18ec4c481423fba6ed9921f8cdd118cd6266c95c223110ef6071026d4",
 "version":{"image":"shop_api:2026.03.04","image_id":"sha256:ab3fe4de…",
            "revision":"3f2a9c1d7b6e4a50819c2d3e4f5a6b7c8d9e0f12","source":"https://example.com/acme/shop"},
 "before":{"image":"shop_api:2026.03.01","image_id":"sha256:5d0c7e19…",
           "revision":"a1b2c3d4e5f60718293a4b5c6d7e8f9012345678","source":"https://example.com/acme/shop"}}
```

What is on the server, with one container shown:

```json
{"id":"31c1f809080f7b8af48e4b81b4067722","kind":"running","time":"2026-03-04T10:20:00.004Z",
 "server":"acme-prod-1","environment":"prod","beacon":"73e14b28-8e54-42ec-90a0-1afb0bacb452",
 "services":[{"service":"shop/api","container":"e02861b18ec4…",
              "version":{"image":"shop_api:2026.03.04","image_id":"sha256:ab3fe4de…",
                         "revision":"3f2a9c1d7b6e4a50819c2d3e4f5a6b7c8d9e0f12","source":"https://example.com/acme/shop"},
              "state":"running","health":"healthy","since":"2026-03-04T10:15:02.412Z"}]}
```

A container ended:

```json
{"id":"4efd5f01072ddcbad3ebc1bdb39d1d82","kind":"exited","time":"2026-03-04T11:02:41.090Z",
 "server":"acme-prod-1","environment":"prod","beacon":"73e14b28-8e54-42ec-90a0-1afb0bacb452",
 "service":"shop/api","container":"e02861b18ec4…",
 "version":{"image":"shop_api:2026.03.04","image_id":"sha256:ab3fe4de…",
            "revision":"3f2a9c1d7b6e4a50819c2d3e4f5a6b7c8d9e0f12","source":"https://example.com/acme/shop"},
 "exit_code":137}
```

## What else Beacon keeps

Beside the records, Beacon's data directory holds three files it works from. They are not records:

- `state.json`: what Beacon last saw of each service, in the same fields as above, so that it can
  say what changed while it was away;
- `beacon-id`: the id in the `beacon` field;
- `outbox/lost.json`: how many records were dropped, and from when to when, if the directory
  reached its size (64 files of 1 MiB) before anything took them.

## Checking it yourself

- The records are plain text. On a server where Beacon runs in containers:

  ```
  docker compose -f deploy/compose.yaml cp beacon:/var/lib/halyard-beacon/outbox ./outbox
  ```

- What can reach Beacon at all is decided in one file,
  [internal/filter/filter.go](../internal/filter/filter.go), and the types it fills are in
  [internal/view/view.go](../internal/view/view.go). The record itself is
  [internal/record/record.go](../internal/record/record.go).
- [internal/filter/filter_test.go](../internal/filter/filter_test.go) puts secrets into a
  container's command, mounts, environment and labels, and checks that none comes out.
