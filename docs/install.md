# Installing Beacon on a server

Beacon is installed once and left alone. It finds the services by itself, so nothing here has to
change when the project does.

It runs as three containers, in a Compose project of its own:

| | `filter` | `beacon` | `out` |
|---|---|---|---|
| Docker socket | yes, the only thing it is for | no | no |
| Records, and the token | no | yes | no |
| Network | none | none | one of its own |
| Runs as | root, with every capability dropped | user 65532, with every capability dropped | user 65532, with every capability dropped |
| Root filesystem | read-only | read-only | read-only |
| Can write to | the directory its socket is in | its data directory | the directory its socket is in |
| Image holds | one program | one program, and the list of certificate authorities | one program |
| Ports | none | none | none |

No container holds two of the first three rows. `filter` and `beacon` share a volume with the
Unix socket the filter listens on, `beacon` and `out` share another with the socket the way out
listens on, and nothing else is shared. What passes the filter is described in the
[README](../README.md#what-passes-the-filter), what the way out lets through in
[the same place](../README.md#what-leaves-the-server), and what Beacon writes down and sends in
[records.md](records.md).

`out` runs whether Beacon sends or not, so that turning sending on is a change to two files and
not to the install. Until `beacon.yaml` names a Cloud it passes nothing.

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

   This builds the three images on the server and starts the containers. Without `make`:

   ```
   BEACON_REVISION=$(git rev-parse HEAD) docker compose -f deploy/compose.yaml up -d --build
   ```

3. Ask Beacon what it sees and what is missing:

   ```
   make doctor
   ```

Nothing else is needed to record. The containers start again with the server.

To move to another version, check out another commit and run `make up` again; the records and
Beacon's own id are in a volume and stay. `make down` stops Beacon and keeps that volume.

## Sending the records to Cloud

An install whose Cloud is at an ordinary https address writes two things, and both are below:
the address and the token. Everything after "A proxy" is for installs that need it.

1. Put the token Cloud made for this server into its file, `/etc/halyard-beacon/cloud/token`.
   It is the one secret Beacon has. Cloud makes a sender for each server and writes its token to
   a file, never to the screen;
   [Cloud's own page](https://github.com/halyard-fleet/halyard-cloud/blob/main/docs/tokens.md)
   says how. Bring that file to the server over a path that keeps no copy, such as `scp`, and
   put it in its place:

   ```
   sudo install -d -m 0755 /etc/halyard-beacon/cloud
   sudo install -m 0400 -o 65532 -g 65532 web-server.token /etc/halyard-beacon/cloud/token
   rm web-server.token
   ```

   The file holds the token on one line and nothing else. 65532 is the user Beacon runs as in
   its container, and nobody else needs to read it. Once it is in its place, the file Cloud
   wrote and the copy that travelled are not needed any more: delete them. Where Cloud runs on
   the same machine, the first file is the only copy, and the same `install` line takes it.

   The token is not written in `beacon.yaml`, which everyone may read, and not in the
   environment, which anyone who may look at the containers can read. Where the token and not a
   file is what you were given, the same line takes it from the keyboard, with `/dev/stdin` in
   place of the file's name: paste it, then press Ctrl-D.

2. Name Cloud in `/etc/halyard-beacon/beacon.yaml`:

   ```yaml
   cloud:
     address: https://cloud.example.org
   ```

   The address is https, a name and, where it is not 443, a port. It has no path, and one with a
   user name or a password in it is refused.

3. Start the containers again, and ask whether the records can be sent:

   ```
   make restart
   make wire
   ```

`make wire` tries the whole path now, with a request that holds no record, and says at which step
it stops:

| Step | What can be wrong there |
|---|---|
| the token | the file is missing, cannot be read by user 65532, or does not hold a token; or Cloud does not know the token |
| the way out | it is not running; it was started with another `beacon.yaml` than the one there now; the name of Cloud is not found; nothing answers at the address; the proxy behind it does not answer or says no |
| the certificate | it is for another name, from an authority Beacon does not accept, or out of date |
| the identity | what answers is not the Cloud this token is from |
| the answer | Cloud answered with something else than "kept", asked Beacon to wait, or did not answer in time |

`make doctor` says the same of Beacon's own last attempt, without asking Cloud anything. Each
line comes with what to do about it.

Records that were kept before sending was set up are sent first, oldest first.

### What the token is

`identity.secret`, as Cloud writes it to a file once. The part before the first dot says which
sender this is, and is the name Cloud lists that sender under. It is not a secret: `doctor` and `wire` show it, and Cloud's answer has to repeat it, or
Beacon takes the answer for somebody else's. The rest is the secret, and nothing Beacon writes or
says contains it.

The token's directory is given to Beacon's container, not the file. So a new token, such as one
Cloud made when the old one was renewed, is in use at once: run the `install` line above again
with the new file. Beacon reads the file for every request and notices a changed file within
seconds, and nothing is started again.

### A Cloud with a certificate authority of its own

Beacon accepts certificates from the authorities its image carries, which are the usual public
ones, as fresh as the image's build. For a Cloud whose certificate is from an authority of your
own, put that authority's certificate beside the token and name it:

```
sudo install -m 0644 ca.pem /etc/halyard-beacon/cloud/ca.pem
```

```yaml
cloud:
  address: https://cloud.internal.example
  ca_file: /etc/halyard-beacon/cloud/ca.pem
```

That authority is then the only one accepted, the public ones included. It is Beacon that checks
the certificate, not the way out.

### An address in place of a name

By default the way out looks the name up where it runs. To connect to an IP address you chose
and look nothing up, say so:

```yaml
cloud:
  address: https://cloud.example.org
  connect_to: 203.0.113.7:443
```

The name is then used for the certificate only.

### A proxy

Where the server reaches the outside through a proxy, the proxy goes behind the way out: the way
out still passes one address, and asks the proxy for the connection to it. It is told with the
ordinary setting. Write it into a file called `.env` in the checkout's `deploy` directory, where
it stays for every later `make up`:

```
HTTPS_PROXY=http://proxy.internal.example:3128
```

Compose reads that file, and so does the Makefile. Without the file, `HTTPS_PROXY` in the shell
that runs `make up` is used, as it is by other programs. `NO_PROXY` is read as well. The proxy is
asked over http, with `CONNECT`, as proxies for https are.

A proxy that wants a user and a password gets the user's name in the address and the password
from a file:

```
sudo install -d -m 0755 /etc/halyard-beacon/out
sudo install -m 0400 -o 65532 -g 65532 /dev/stdin /etc/halyard-beacon/out/proxy-password
```

```
HTTPS_PROXY=http://beacon@proxy.internal.example:3128
```

A password in the address is refused: `make up` stops before it makes a container, and the way
out, started any other way, does not run and says where the password goes. What a container is
started with can be read by anyone who may look at the containers, and that is why. Only `out` is
given this directory, as only `beacon` is given the token's. The file is read for every
connection, so a new password needs nothing started again.

A proxy setting in Beacon's own environment decides nothing. Beacon has no network to use it
with.

### A proxy or a tunnel in a container, and a network closed around it

With the above, what keeps the way out to one address is its program. An install whose proxy or
tunnel runs in a container on the same server can have the kernel hold it as well: the way out's
network is then closed, with no route to anywhere, the server itself included, and the only
thing the way out can reach is what you put on that network beside it.

In `deploy/.env`:

```
COMPOSE_FILE=deploy/compose.yaml:deploy/isolated.yaml
HTTPS_PROXY=http://my-proxy:3128
```

and in the Compose file of the proxy or tunnel, which stays your own project:

```yaml
services:
  my-proxy:
    networks: [default, halyard-beacon-out]

networks:
  halyard-beacon-out:
    external: true
```

Start Beacon first, since the network is its own; then `make wire` names the proxy the way out
leaves through. When moving an install from one form to the other, run `make down` before
`make up`.

The server has no address on this network, so nothing that listens on the server can be reached
from it, and no name outside it is looked up. This needs Docker Engine 28 or later, and `make up`
refuses it on an older one: before 28 a network like this still reaches every port the server
listens on, so it would not hold what it says.

### A tunnel whose network the way out shares

Where the tunnel is a container that has the route to Cloud in its own network and offers no
proxy, the way out can run inside that container's network. This asks nothing of the engine, and
it works only when the tunnel is a service of Beacon's own Compose project, in a file of yours
laid over Beacon's:

```yaml
# my-tunnel.yaml
services:
  tunnel:
    image: <your tunnel's image>
    restart: unless-stopped
  out:
    network_mode: service:tunnel
    networks: !reset []
    depends_on: [tunnel]
```

and in `deploy/.env`, with the path of your file as seen from the checkout:

```
COMPOSE_FILE=deploy/compose.yaml:my-tunnel.yaml
```

`!reset` needs Compose 2.24 or later. When the tunnel's container starts again, the way out is
left in a network that no longer exists. It notices within a minute, ends, and is started again
in the tunnel's new network; nobody has to do anything. Sending fails in between, and the records
wait.

### When sending does not work

Beacon goes on recording whatever happens to sending. The records wait in its data directory and
go, oldest first, when sending works again; after a failure Beacon tries again after 5 seconds,
then less often, and never less often than every 5 minutes, unless Cloud itself asks for a
longer wait, which is an hour at most. Nothing has to be started again after a problem is
mended.

- **No container turns unhealthy because of sending.** Cloud being out of reach is what the
  records on disk are for, and starting Beacon again mends none of it. A tool that waits for
  healthy containers is not stopped by a token. The health check's own text says how sending
  goes: `docker inspect` shows it.
- **`make doctor` fails for what will not clear by itself**: a token Cloud refuses, a file that
  cannot be read, a certificate that is not accepted, a way out started with another
  `beacon.yaml`. Cloud not answering is a warning.
- **A Beacon that stops sending goes quiet in Cloud**, which knows from the last `running` record
  how often one should come.
- **The data directory is kept to a size**, 64 MiB. If records wait until it is full, the oldest
  are dropped, and a record of its own says how many and from when to when.

## Changing beacon.yaml

The containers read `beacon.yaml` once, when they start. After changing it, start them again and
ask Beacon what it sees:

```
make restart
make doctor
```

Without `make`, that is `docker compose -f deploy/compose.yaml restart`. Until then the file that
was there when they started stays in force. An editor or a tool that writes a new file and renames
it over the old one is fine: the containers find the new file when they start again.

What can be set is in [beacon.example.yaml](../beacon.example.yaml). Two settings are applied by
another container than Beacon's, and `doctor` fails for as long as that container runs with
something other than the file says: what
[leaves part of the server out](../README.md#leaving-part-of-a-server-out), which the filter
applies, and the address of Cloud, which the way out reads for itself so that Beacon cannot
choose where its connection goes.

The token and the other files beside it are not like this: they are read every time they are
used.

## Keep it apart from the application

Beacon belongs beside the application's deployment, not in it:

- Install it with whatever sets the server up, not with whatever deploys the application. A
  deployment should not wait for Beacon, and Beacon failing to start should not fail one.
- Do not add its containers to the application's networks. Two of them have no network, and the
  third has one of its own. Where a proxy or a tunnel of yours is in a container, it joins
  Beacon's network, as above, and Beacon joins none of yours.
- Do not put it in the application's Compose project. Beacon follows every Compose project on the
  server, its own included: its own upgrades show up in the records as deployments of
  `halyard-beacon/beacon`, `halyard-beacon/filter` and `halyard-beacon/out`. Any of them can be
  [left out](../README.md#leaving-part-of-a-server-out) in `beacon.yaml`.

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

All have defaults, and a usual server needs none of them. An install that sets one keeps it in
`deploy/.env` in the checkout, as a line of `NAME=value`: Compose reads that file, and so does
the Makefile. Git leaves the file alone.

| Setting | Default | For |
|---|---|---|
| `BEACON_CONFIG` | `/etc/halyard-beacon/beacon.yaml` | where `beacon.yaml` is on the server |
| `BEACON_CLOUD` | `/etc/halyard-beacon/cloud` | the directory with the token, and an authority's certificate where one is named |
| `BEACON_OUT` | `/etc/halyard-beacon/out` | the directory with the password of a proxy behind the way out |
| `DOCKER_SOCKET` | `/var/run/docker.sock` | where the Docker socket is on the server |
| `HTTPS_PROXY`, `NO_PROXY` | the shell's own, if any | the proxy the way out leaves through, as [above](#a-proxy) |
| `COMPOSE_FILE` | `deploy/compose.yaml` | Compose's own setting: the files to run from, for an install that lays one over Beacon's |
| `BEACON_REVISION` | empty; `make up` sets it | the commit written on the images as their revision label |

Docker makes an empty directory where one of the two directories is missing, which is all an
install that does not use it needs.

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

# To send: the token, from wherever your secrets are kept, and "cloud:" with
# its address in the configuration above.
- name: The directory for Beacon's token
  ansible.builtin.file:
    path: /etc/halyard-beacon/cloud
    state: directory
    mode: "0755"

- name: Beacon's token
  ansible.builtin.copy:
    dest: /etc/halyard-beacon/cloud/token
    owner: "65532"
    group: "65532"
    mode: "0400"
    content: "{{ beacon_token }}"
  no_log: true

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

## Where this has been tried

Every pull request installs Beacon on a Linux machine the way this page says, with the images
built from the Dockerfile, and checks that the three containers come up healthy and confined as
in the table above, that `doctor` finds no problem, that a deployment is recorded without the
secrets around it, and that a project `beacon.yaml` leaves out reaches no record. It then sends
the records to a stand-in for Cloud behind TLS, by name, and checks that they arrive whole and in
order; that a token Cloud does not know, a certificate from another authority, a way out that is
stopped and a Cloud out of reach are each said by `wire` at the right step; that a replaced token
is used without anything being started again; and that the token is in nothing the containers
wrote, nothing `doctor`, `wire` or the health check said, nothing in the data directory, and
nothing Docker knows of the containers. See [the workflow](../.github/workflows/ci.yml).

By hand, on Docker Desktop for macOS with Engine 29, the same was run, and beside it the two
forms the workflow does not cover: the closed network with a proxy that wants a password behind
the way out, and the way out inside a tunnel container's network, with that container started
again under it.

Not tried yet: a proxy product (the proxy in these trials was a small program written for them),
an engine older than 28 with `deploy/isolated.yaml` (refused there, as above), rootless Docker, a
daemon with user namespace remapping, and a server with SELinux enforcing. The last two are
likely to keep the filter from opening the socket as it is set up here.
