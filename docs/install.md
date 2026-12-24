# Installing Beacon on a server

Beacon is installed once and left alone. It finds the services by itself, so nothing here has to
change when the project does.

It runs as two containers, in a Compose project of its own:

| | `filter` | `beacon` |
|---|---|---|
| Docker socket | yes, the only thing it is for | no |
| Network | none | none in this version |
| Runs as | root, with every capability dropped | user 65532, with every capability dropped |
| Root filesystem | read-only | read-only |
| Can write to | the directory its socket is in | its data directory |
| Image holds | one program | one program |
| Ports | none | none |

The two share one volume, with the Unix socket the filter listens on, and nothing else. What
passes between them is described in the [README](../README.md#what-passes-the-filter), and what
Beacon writes down in [records.md](records.md).

## Install

1. Write `/etc/halyard-beacon/beacon.yaml` on the server, readable by everyone. It holds no
   secret.

   ```yaml
   server: acme-prod-1
   environment: prod
   ```

   Do this first: Docker makes a directory out of a file that is missing when a container asks for
   it.

2. Check out this repository on the server, at a commit you chose, and start Beacon from it:

   ```
   make up
   ```

   This builds the two images on the server and starts the containers. Without `make`:

   ```
   BEACON_REVISION=$(git rev-parse HEAD) docker compose -f deploy/compose.yaml up -d --build
   ```

3. Ask Beacon what it sees and what is missing:

   ```
   make doctor
   ```

Nothing else is needed. The containers start again with the server.

To move to another version, check out another commit and run `make up` again; the records and
Beacon's own id are in a volume and stay. `make down` stops Beacon and keeps that volume.

## Keep it apart from the application

Beacon belongs beside the application's deployment, not in it:

- Install it with whatever sets the server up, not with whatever deploys the application. A
  deployment should not wait for Beacon, and Beacon failing to start should not fail one.
- Do not add its containers to the application's networks. They need none.
- Do not put it in the application's Compose project. Beacon follows every Compose project on the
  server, its own included: its own upgrades show up in the records as deployments of
  `halyard-beacon/beacon` and `halyard-beacon/filter`.

## Why the filter is root

The Docker socket belongs to root, and which group may also use it differs from server to server.
Rather than ask for that group's number, the filter runs as root inside its container with every
capability taken away. It can open what root owns, and can do nothing else root can: not read
other users' files, not change ownership, not bind a low port, not load a module.

This does not make holding the socket safe, and nothing does: whoever can speak to the Docker
socket can do anything on the server. What limits the filter is that it has no network, a
read-only filesystem, one program in its image, and [one file](../internal/filter/filter.go) of
code that makes two fixed requests.

To run it as another user anyway, give it the socket's group in `deploy/compose.yaml`:

```yaml
    user: "65532:65532"
    group_add: ["<the number `stat -c %g /var/run/docker.sock` gives>"]
```

## Settings

All have defaults, and a usual server needs none of them. They are read from the environment of
the `docker compose` command.

| Setting | Default | For |
|---|---|---|
| `BEACON_CONFIG` | `/etc/halyard-beacon/beacon.yaml` | where `beacon.yaml` is on the server |
| `DOCKER_SOCKET` | `/var/run/docker.sock` | where the Docker socket is on the server |
| `BEACON_REVISION` | empty; `make up` sets it | the commit written on the images as their revision label |

The images are built from `golang:1.26-alpine`. For a build that can be repeated exactly, name it
by its digest in the `GO_IMAGE` build argument of the [Dockerfile](../Dockerfile). The build itself
has no network and fetches nothing: Beacon uses Go's standard library only.

## With Ansible

A sketch, not something that has been run:

```yaml
- name: Beacon's configuration directory
  ansible.builtin.file:
    path: /etc/halyard-beacon
    state: directory
    mode: "0755"

- name: Beacon's configuration
  ansible.builtin.copy:
    dest: /etc/halyard-beacon/beacon.yaml
    mode: "0644"
    content: |
      server: {{ inventory_hostname }}
      environment: {{ beacon_environment }}

- name: Beacon's source, at the commit chosen for it
  ansible.builtin.git:
    repo: https://github.com/halyard-fleet/halyard-beacon
    dest: /opt/halyard-beacon
    version: "{{ beacon_commit }}"
  register: beacon_source

- name: Beacon is built and running
  ansible.builtin.command:
    cmd: make up
    chdir: /opt/halyard-beacon
  when: beacon_source.changed
```

## When Beacon starts sending

Sending the records to Halyard Cloud is not built. When it is, this is what changes, and no more:

- `beacon` gets a network, for outgoing connections to one address. `filter` never gets one.
- A rule that limits outgoing traffic belongs to that one container, not to the server.
- The token Beacon sends with is given as a file of its own. It does not go in `beacon.yaml`,
  which stays readable by everyone, and not in the environment.

## Where this has been tried

On Docker Desktop for macOS (Docker 29.10, Compose 5.8) both containers start, report healthy and
record deployments, with the settings in the table above confirmed by `docker inspect`. In that
trial the two programs were compiled outside Docker and copied into the images.

Not tried yet: the build stage of the Dockerfile itself, which needs the Go image; a Linux server, rootless Docker, a daemon with user namespace remapping, and a
server with SELinux enforcing. The last two are likely to keep the filter from opening the socket
as it is set up here.
