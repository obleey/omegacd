<p align="center">
  <img src="assets/logo-wordmark.svg" alt="OmegaCD" width="360">
</p>

<p align="center">
  <b>GitOps continuous delivery for Docker Compose hosts.</b>
</p>

<p align="center">
  <a href="https://github.com/obleey/omegacd/actions/workflows/ci.yml"><img src="https://github.com/obleey/omegacd/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/obleey/omegacd" alt="License: Apache-2.0"></a>
  <a href="https://github.com/obleey/omegacd/releases/latest"><img src="https://img.shields.io/github/v/release/obleey/omegacd?sort=semver" alt="Latest release"></a>
  <a href="https://github.com/obleey/omegacd/pkgs/container/omegacd"><img src="https://img.shields.io/badge/ghcr.io-obleey%2Fomegacd-blue?logo=docker" alt="Container image on GHCR"></a>
</p>

OmegaCD watches Git repositories and keeps Docker Compose projects on your Docker hosts in line with what is committed. Point an **Application** at a path in a Git repository; OmegaCD shows whether it is in sync and healthy, shows the diff, and syncs it — manually, or automatically on every push.

![Applications overview](assets/screenshots/applications-dark.png)

> **v0.2 is OmegaCD's first stable release.** From v0.2.0 on, a breaking change comes only in a minor version, announced in the release notes. Feedback, bug reports and ideas are very welcome — please [open an issue](https://github.com/obleey/omegacd/issues).

## Why

Plenty of apps run on plain Docker hosts — a VPS, a homelab box, a few servers for a small team or an agency's clients — with no Kubernetes in sight. Deploying usually means SSH-ing in and running `git pull && docker compose up -d`, and nobody can say for sure what is running, what changed, or how to get back to yesterday's version. OmegaCD makes Git the answer:

- **Git is the single source of truth.** What is committed is what runs; a deploy is a commit.
- **See the diff before you deploy.** Per-service changes and the Git diff between the deployed and the target Revision.
- **Drift detection and Self-Heal.** A container changed or removed by hand shows up as OutOfSync, and OmegaCD can put it back.
- **History and Rollback.** Every Sync is recorded; roll back to any earlier Revision.
- **Secrets encrypted in Git.** SOPS + age files live next to your compose files and are decrypted only on the Host, by its Agent.
- **Many hosts from one place.** Every Host runs a small Agent that dials out to OmegaCD — no SSH into your servers, and its Applications keep running while OmegaCD is down. One UI, API and CLI for all of them.

It stays small: one binary — OmegaCD, and on each Host the same binary as its Agent — no database server, and your compose files unchanged. OmegaCD runs Compose as a library, so whatever `docker compose up` accepts works (except `build:` — build images in CI; OmegaCD pulls and runs them).

**Inspired by** the GitOps tools of the Kubernetes world — [Argo CD](https://argo-cd.readthedocs.io/) and [Flux](https://fluxcd.io/) — and the [OpenGitOps principles](https://opengitops.dev/) (declarative, versioned and immutable, pulled automatically, continuously reconciled), brought to Docker Compose. OmegaCD is an independent project, not affiliated with Argo CD, Flux or the CNCF.

## Features

- **Applications** — a Compose project (one or more compose files, optional profiles) at a path in a Git repository, tracking a branch, tag or commit, deployed to one Host
- **Sync Status and Health Status** — Synced / OutOfSync / Unknown; Healthy / Progressing / Degraded / Missing / Unknown — live over Server-Sent Events, resynced after reconnects
- **Sync Policy** — manual Sync, or Auto-Sync on new commits, Self-Heal on drift, and Prune
- **Diff** — Live (the compose files on the Host) and Desired (the compose files in Git) side by side and as a Compose diff, plus the per-service changes and the Git diff between the deployed and the target Revision
- **History and Rollback** — every Sync Operation is recorded; roll back to any earlier Revision
- **App of Apps** — declare Applications in Git; one parent Application creates, updates and deletes its children
- **Hosts** — each runs an Agent (Docker or Podman, rootful or rootless) that connects out to OmegaCD; enrolled with a single-use invite and an approved key fingerprint
- **Secrets** — SOPS + age encrypted files in Git, decrypted only on the Host, with a Host Key that never leaves it
- **Change detection** — Git polling plus GitHub, GitLab and Gitea/Forgejo webhooks, and a generic one for anything else
- **Web UI** — resource tree, diffs, colored live container logs, syntax colors for compose and config files (YAML, .env, nginx, Apache, Caddyfile, TOML, Markdown… ~240 formats via Shiki), repository access check while creating an Application, links to the Git host, light/dark/system theme, works on phones, by keyboard and with a screen reader (WCAG AA contrast, your browser's font size)
- **CLI and API** — REST API with API tokens; a CLI for scripts and CI (`omegacd app sync myapp --wait`)
- **Prometheus metrics** at `/metrics`

| Application detail: resource tree and Sync Policy | Compose diff of a pending change |
| --- | --- |
| ![Application detail](assets/screenshots/app-detail.png) | ![Diff](assets/screenshots/diff.png) |

| Light theme | On a phone |
| --- | --- |
| ![Applications, light theme](assets/screenshots/applications-light.png) | <img src="assets/screenshots/mobile.png" alt="Applications on a phone" width="300"> |

![Live container logs with ANSI colors and highlighted warnings and errors](assets/screenshots/logs.png)

## Install

OmegaCD (the Control Plane) makes an [age](https://github.com/FiloSottile/age) key at its first start, the Master Key: it seals the registry credentials OmegaCD stores, so **back it up** apart from the data directory. OmegaCD deploys nothing itself: every machine that runs Applications, the one OmegaCD runs on included, is a [Host](#hosts) with an Agent.

**Quick install** — on a Linux server with Docker (or Podman) installed:

```sh
curl -fsSL https://github.com/obleey/omegacd/releases/latest/download/install.sh | sh
```

A release candidate, or any other version, from that release's own `install.sh` (`latest` skips pre-releases):
`curl -fsSL https://github.com/obleey/omegacd/releases/download/v0.2.0-rc.11/install.sh | sh`.

[`install.sh`](deploy/install.sh) asks **full** (OmegaCD itself) or **agent** (a [Host's](#hosts) Agent). Full mode asks for the folder, the port and a domain for HTTPS, starts OmegaCD with Docker Compose, its port on `127.0.0.1` only, and prints the first admin password, which you change at the first login; then open the UI and add a Host. Then it asks what is in front of it ([Reverse proxy](#reverse-proxy)): **caddy**, the default with a domain, puts [Caddy](#caddy-and-its-certificate) there and asks how its certificate comes: from Let's Encrypt over ports 80 and 443 (the domain's DNS name pointing at this machine; asked too: behind Cloudflare's proxy, whose SSL mode must then be Full (strict)), through Cloudflare's DNS (no inbound port), from Caddy's own CA (a name only your network knows), or your own files; it waits up to two minutes for the certificate and prints `https://DOMAIN`, or what is likely in the way, leaving it running. **external** is [a proxy of yours](#a-proxy-of-yours), on another machine, installed on this one or in a container here: it sets up how OmegaCD is reached and whom it trusts, and prints what to point the proxy at. **none**, the default without a domain, keeps OmegaCD to this machine and prints the SSH tunnel to reach it from your computer (over SSH, with the address, port and login you came in with), or [serves plain http on a private address](#no-proxy) of yours, saying what that means. A rerun keeps what it has; `none` as the domain removes it. Its folder gets [`omegacd.yaml`](#configuration), OmegaCD's settings, with a [webhook secret](#webhooks), never printed, and a `known_hosts` with GitHub's, GitLab's and Codeberg's SSH keys, for [Git over SSH](#git-access). Agent mode takes OmegaCD's address and an invite (Hosts → Add Host shows the line with both filled in), asks how to install the Agent (systemd, the default where apt is, or container) and installs it for the engine it finds (install Docker or Podman first; on Debian with its recommended packages, as apt does by default: a minimal image without them lacks the `docker` command and Podman's networking): the [`.deb`](#option-2-binary--systemd)'s systemd service where apt is there (as its own user with rootful Docker, as you with rootless Docker or Podman), or [in a container](#the-agent-in-a-container). Run it as the user whose Docker or Podman the Agent uses; it asks for `sudo` where it needs root. `… | sh -s agent` (or `full`) picks the mode without asking. Switching how a Host's Agent runs is a rerun too: with an Agent installed the other way on that machine (systemd or container), it moves that Agent's keys and database over, stopping it first, so the Host keeps its identity (`OMEGACD_AGENT_MOVE=no` refuses instead). Each release has its own `install.sh`, which installs that release; running it again upgrades to it and keeps the keys and settings (it keeps `omegacd.yaml` and your edits to it, adding the keys new in its version as commented lines; full mode sets `OMEGACD_IMAGE` and `OMEGACD_PORT` in `.env`, Compose's own variables, and keeps the rest, and never overwrites `known_hosts`). An older install's settings in `.env`, `agent.env` or `omegacd.env` move into `omegacd.yaml` once, and it says which. On a terminal its output has colors; `NO_COLOR` turns them off. It runs unattended with the settings listed at its top (`OMEGACD_MODE`, `OMEGACD_PORT`, `OMEGACD_AGENT_CONTROL_PLANE`, …). The options below do the same by hand.

### Option 1: Docker Compose (recommended)

Download [`deploy/compose.yaml`](deploy/compose.yaml): OmegaCD and its [Source Server](#standalone-source-server) as two services, both as the image's `omegacd` user (uid 10001), never root, and no Docker socket: OmegaCD deploys through Agents. Their mTLS certificates are made at the first start and kept; the Master Key too, in the `omegacd-keys` volume. OmegaCD's [settings](#configuration) are in `omegacd.yaml` next to it, mounted read-only into both, readable by their group (0640; they join yours, `OMEGACD_CONFIG_GID`); Compose's own variables go in a `.env` next to it: `OMEGACD_IMAGE` (pin a release), `OMEGACD_PORT`, `OMEGACD_DATA` (instead of the volume, an absolute path to a folder owned by uid 10001: a relative one is refused once OmegaCD manages its own Compose project, as data not in Git). After changing either, run `docker compose up -d --force-recreate`.

```sh
curl -fsSLO https://raw.githubusercontent.com/obleey/omegacd/main/deploy/compose.yaml
touch known_hosts   # the Git hosts' SSH keys, mounted into the Source Server: see Git access
docker run --rm ghcr.io/obleey/omegacd:latest config example > omegacd.yaml   # every setting, commented: change nothing yet
chmod 0640 omegacd.yaml && echo "OMEGACD_CONFIG_GID=$(id -g)" >> .env
docker compose up -d
docker compose exec omegacd cat /data/initial-admin-password   # the first admin password: change it at the first login
```

Back up the Master Key (`age.key` in the `omegacd-keys` volume) and the Source Server's `source.key` (in `source-data`) apart from [`omegacd backup`](#backup-and-recovery)'s files: without them, registry and Git credentials have to be entered again.

Its port is published on `127.0.0.1` only: no plain http from the network, the first login included. On the machine
itself open http://localhost:8080; from your computer, through an SSH tunnel (`ssh -L 8080:127.0.0.1:8080 you@server`,
then http://localhost:8080) until a [reverse proxy](#reverse-proxy) with TLS is in front. Log in as `admin` with the
password from `initial-admin-password`, and set a new password (required on first login).

Then [add a Host](#hosts) — this machine too, if Applications should run on it. An Agent on another machine connects
over https only, so put a [reverse proxy](#reverse-proxy) with TLS in front first.

**Upgrade:** bump the image tag (or `docker compose pull` for `latest`) and run `docker compose up -d`. Data lives in the `omegacd-data` and `source-data` volumes.

**From v0.1:** there is no migration. v0.2 refuses a v0.1 database with a message and leaves it untouched: export each Application's definition with v0.1's `omegacd app export`, start v0.2 with a new data directory, enroll an Agent on each Host and create the Applications again (naming their `host:`); running Compose projects are Adopted by name.

### Option 2: Binary + systemd

On Debian or Ubuntu, install the `.deb` from [GitHub Releases](https://github.com/obleey/omegacd/releases) (`amd64` or
`arm64`): `/usr/bin/omegacd`, the Control Plane's unit and the [Agent's](#the-agent-with-systemd). Verify it, install
it, then enable the Control Plane, which the package doesn't do by itself:

```sh
VERSION=v0.2.0 ARCH=amd64
curl -LO https://github.com/obleey/omegacd/releases/download/$VERSION/omegacd_${VERSION}_linux_${ARCH}.deb
curl -LO https://github.com/obleey/omegacd/releases/download/$VERSION/SHA256SUMS
sha256sum --ignore-missing -c SHA256SUMS
sudo apt install ./omegacd_${VERSION}_linux_${ARCH}.deb
sudo systemctl enable --now omegacd
sudo cat /var/lib/omegacd/initial-admin-password   # the first admin password: change it at the first login
```

It runs as the system user `omegacd`, with its data in `/var/lib/omegacd`, and its [Source Server](#standalone-source-server)
standalone beside it, as the user `omegacd-source` on `127.0.0.1:9090` only, started with it
([`packaging/omegacd-source-server.service`](packaging/omegacd-source-server.service)): the Git credentials and the
clones are in `/var/lib/omegacd-source`, and the package made their mutual TLS pair in `/etc/omegacd/source-tls`. The
Master Key, `/etc/omegacd/keys/age.key`, is created at the first start (logged with its path); keep a copy apart from
your backups (see [Backup and recovery](#backup-and-recovery)). The unit is
[`packaging/omegacd.service`](packaging/omegacd.service); the settings are in `/etc/omegacd/omegacd.yaml`, which the
package writes with its folders and Source Server set and every other setting commented (root's, 0640 with the
`omegacd-config` group, which the package's users are in): edit it with `sudoedit`, then `sudo systemctl restart omegacd`.
It listens on `127.0.0.1:8080` only (`addr:`): put a [reverse proxy](#reverse-proxy) with TLS in front, or reach it
from your computer through an SSH tunnel (`ssh -L 8080:127.0.0.1:8080 you@server`, then http://localhost:8080).
An upgrade from a version whose Control Plane ran its Source Server inside moves `credentials.age`, `source.key` and the
Git cache from `/var/lib/omegacd` to `/var/lib/omegacd-source` once, saying so.

**Upgrade:** `sudo apt install` the newer `.deb`; it restarts what runs. `apt remove` stops it and keeps everything;
`apt purge` also removes the Agent's state, but never the Control Plane's data, its Master Key or the system users.

Elsewhere, the `linux_amd64` and `linux_arm64` archives hold the binary alone: put it at `/usr/bin/omegacd` and the units
from [`packaging/`](packaging/) into `/etc/systemd/system/`, with a system user `omegacd` and `/etc/omegacd/keys` owned
by it.

### Option 3: CLI only

For laptops and CI, download the `darwin_*` or `linux_*` archive from [Releases](https://github.com/obleey/omegacd/releases) and put `omegacd` on your `PATH`. It is the same binary as the Control Plane — see [CLI](#cli).

### Reverse proxy

OmegaCD serves plain http on 8080; put a proxy with TLS in front before anyone else reaches it. Agents on other machines need it: they take `https://` only, plain `http://` only on loopback. At its start the Control Plane checks where it is reached over plain http: loopback is fine; a private address (10/8, 172.16/12, 192.168/16, 100.64/10) works with a warning at every start; a public one, or every address of the machine (`0.0.0.0`, `:8080`), is refused unless `OMEGACD_BIND_PUBLIC=yes`. With Compose that is the address its port is published on (`OMEGACD_BIND` in `.env`, `127.0.0.1` by default), with the `.deb` its `addr:`. A request with `X-Forwarded-For` from an address it doesn't trust is logged once, naming the address: a proxy missing from `trustedProxies` makes every client look like the proxy, to login throttling and [`host allow`](#hosts-and-keys) alike.

[`install.sh`](#install) sets up each of the ways below (`OMEGACD_PROXY` caddy, external or none). By hand, [`deploy/proxy`](deploy/proxy) has one Compose override each for **Caddy** (automatic HTTPS), **Traefik** (Let's Encrypt) and **nginx** (your certificate, e.g. certbot's), all tested; fetch the folder of your release next to `compose.yaml`, set what its file names at the top in `.env`, and name both files in `.env`'s `COMPOSE_FILE`, so a plain `docker compose` (and `install.sh`'s upgrade) starts them together:

```sh
V=v0.2.0   # the release you run (OMEGACD_IMAGE in .env)
mkdir -p proxy/tls && for f in caddy.yaml caddy-files.yaml caddy-cloudflare-dns.yaml Caddyfile Caddyfile.cloudflare \
  tls/public.caddy tls/public-acme.caddy tls/cloudflare-dns.caddy tls/internal.caddy tls/files.caddy \
  traefik.yaml nginx.yaml nginx.conf host.yaml external.yaml; do
  curl -fsSL -o proxy/$f https://raw.githubusercontent.com/obleey/omegacd/$V/deploy/proxy/$f; done
echo OMEGACD_DOMAIN=omegacd.example.com >> .env
echo COMPOSE_FILE=compose.yaml:proxy/caddy.yaml >> .env
docker compose up -d
```

**DNS:** create the domain's record before anything looks the name up: a name looked up before its record exists
stays unknown (NXDOMAIN) in resolvers for up to the zone's negative TTL (Cloudflare's: 30 minutes), Let's Encrypt's
and your own included. After switching a record (to Cloudflare's proxy, say), Agents keep the old address until they
reconnect and their resolver's cache expires: a few minutes, or restart them.

Each puts the proxy and the Control Plane on a network of their own, the proxy at a fixed address, and trusts `X-Forwarded-For` from that address alone (`OMEGACD_TRUSTED_PROXIES`), so the client's address is the real one for login throttling and [`host allow`](#hosts-and-keys) and nobody can claim another. The Control Plane's own port stays open on `127.0.0.1` for an Agent on the same machine. If `172.16.255.0/29` clashes with a network you have, set `OMEGACD_PROXY_NET` (e.g. `172.16.254`). It sits outside Docker's default address pools, so no network Docker numbers itself takes it (Q494); an install from before keeps `172.30.255.0/29`, written into `.env`. A self-managed Control Plane imported before rc.8 that takes the newer `proxy/caddy.yaml` into Git sets `OMEGACD_PROXY_NET=172.30.255` in its `.env` first, or Caddy's network moves (Q498). WebSockets and event streams pass through all three; the Agents ping every 30 s, so idle timeouts of a minute or more (nginx's 60 s) don't cut them.

#### Caddy and its certificate

With `proxy/caddy.yaml`, `OMEGACD_TLS` in `.env` says how Caddy gets the certificate for `OMEGACD_DOMAIN`. Caddy runs
OmegaCD's own image, `ghcr.io/obleey/omegacd-caddy`: Caddy with the
[caddy-dns/cloudflare](https://github.com/caddy-dns/cloudflare) module, rebuilt by each release with the fixes since
Caddy's own image (its Alpine packages upgraded, its Go modules past their known vulnerabilities). `install.sh` sets
`OMEGACD_CADDY_IMAGE` in `.env` to its release's by digest, also listed in the release's `SHA256SUMS`; by hand, without
it, `proxy/caddy.yaml` runs the latest release's `omegacd-caddy:2.11`.

| `OMEGACD_TLS` | The certificate | It needs |
|---|---|---|
| `public` (default) | Let's Encrypt's (ZeroSSL's besides), over ports 80 and 443; your company's ACME server instead with `OMEGACD_ACME_CA`, its directory URL | the name pointing at this machine, ports 80 and 443 open to the internet |
| `cloudflare-dns` | Let's Encrypt's, proven through Cloudflare's DNS: no inbound port, so a name only your network knows gets a public certificate too: nothing to install on any browser, CLI or Agent, the choice when you have a domain on Cloudflare (`install.sh` suggests it for a name that doesn't resolve on the internet) | the zone on Cloudflare; `CLOUDFLARE_API_TOKEN` in `.env`, a token from My Profile → API Tokens with Zone → DNS → Edit on that zone alone; `COMPOSE_FILE` with `proxy/caddy-cloudflare-dns.yaml`, which gives Caddy the token |
| `internal` | Caddy's own CA's: for a network with no public domain at all (`omegacd.home.lan`) | nothing; every browser, CLI and Agent must be given its root, which `install.sh` saves as `ca.pem` next to `compose.yaml` |
| `files` | yours, `OMEGACD_TLS_CERT` (the full chain) and `OMEGACD_TLS_KEY`, read where they are | `COMPOSE_FILE` with `proxy/caddy-files.yaml`, which mounts `OMEGACD_TLS_DIR`, the folder holding both and what their links point to (certbot's `live/` and `archive/`: `/etc/letsencrypt`); for a private CA, its certificate as `ca.pem` |

Caddy doesn't watch your files: after a renewal, `docker compose exec caddy caddy reload --config /etc/caddy/Caddyfile --force` in OmegaCD's folder (certbot: as its `--deploy-hook`). `install.sh` checks each mode on this machine's Caddy, against `ca.pem` for a private CA, and names what is likely wrong: the ports and DNS for `public`, the token or its zone for `cloudflare-dns`, the certificate and key for `files`. Cloudflare's proxy checks the certificate against public CAs, so it goes with `public` and `cloudflare-dns` only.

**A private CA** (`internal`, or `files` with `ca.pem`): `install.sh` prints its SHA-256 fingerprint and writes it in `omegacd.yaml` (`caFingerprint`). Add Host then has each Host's Agent trust it: copy `ca.pem` to the Host (to `/etc/omegacd/ca.pem`, or next to `compose.agent.yaml` for the [container](#the-agent-in-a-container), which then takes [`compose.agent-ca.yaml`](deploy/compose.agent-ca.yaml) too), compare its fingerprint (`openssl x509 -noout -fingerprint -sha256 -in ca.pem`) with the one Add Host shows, and run the command, which names it (`OMEGACD_AGENT_CA_FILE`); `install.sh agent` puts it where its Agent reads it. Give browsers the same file (import it as a trusted root). `omegacd login` needs no file: OmegaCD serves `ca.pem` (`proxy/ca.yaml`, `caFile`), and the CLI shows its fingerprint to compare with the one `install.sh` printed and asks, or takes `--ca-fingerprint` without a terminal; it keeps the CA beside the Control Plane's address in its `config.json`. Nothing is trusted on first contact unchecked.

#### A proxy of yours

Where your proxy runs decides how it reaches OmegaCD and whom OmegaCD trusts to name a client (`OMEGACD_PROXY=external`, `OMEGACD_PROXY_AT`):

- **On another machine** (`machine`, with `OMEGACD_PROXY_IP`): OmegaCD's port is published on this machine's address on the network to the proxy (`OMEGACD_BIND` in `.env`) and only the proxy's address is trusted (a proxy that runs on any of several machines, a cluster's nodes: all of them in `OMEGACD_PROXY_IP`, comma-separated, or a CIDR). Between the two it is plain http, so that network must be a private one: a provider's private network, a VPN, your LAN; a public address, the proxy's or this machine's, is refused unless `OMEGACD_BIND_PUBLIC=yes` (Q493).
- **Installed on this machine** (`host`), nginx or Caddy from apt: the proxy reaches `http://127.0.0.1:8080`, where Docker forwards the port from the gateway of OmegaCD's network; [`proxy/host.yaml`](deploy/proxy/host.yaml) fixes that network on `172.16.253.0/24` (`OMEGACD_NET` for another) and trusts its gateway. Every process on the machine can then name a client to OmegaCD.
- **In a container on this machine's Docker** (`container`, with `OMEGACD_PROXY_NETWORK`): Traefik, Nginx Proxy Manager, a Caddy of yours for every site. [`proxy/external.yaml`](deploy/proxy/external.yaml) joins OmegaCD to that network as `omegacd`, so the proxy forwards to `http://omegacd:8080`, and trusts the network's subnet: every container on it can then name a client.

What each proxy needs, with `trustedProxies` as the placement above says (`10.0.0.5:8080` stands for where it reaches OmegaCD). The Agents hold a WebSocket open, pinging every 30 s, and the UI an event stream:

- **nginx**: the WebSocket upgrade and a read timeout above 60 s, and `/metrics` kept off it ([Metrics](#metrics)):
  ```nginx
  location = /metrics { return 404; }
  location / {
    proxy_pass http://10.0.0.5:8080;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $http_connection;
    proxy_set_header Host $host;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_read_timeout 1h;
    proxy_buffering off;
  }
  ```
- **Caddy**: nothing more, it passes both and sets the headers; `/metrics` kept off it:
  ```
  omegacd.example.com {
    respond /metrics 404
    reverse_proxy 10.0.0.5:8080
  }
  ```
- **Traefik** on another VPS, with its file provider: nothing more for WebSockets:
  ```yaml
  http:
    routers:
      omegacd: { rule: "Host(`omegacd.example.com`) && !Path(`/metrics`)", service: omegacd, tls: { certResolver: le } }
    services:
      omegacd: { loadBalancer: { servers: [{ url: "http://10.0.0.5:8080" }] } }
  ```
- **Nginx Proxy Manager**: a Proxy Host to `10.0.0.5` port `8080`, scheme http, with **Websockets Support** on and a Let's Encrypt certificate in its SSL tab.
- **HAProxy**: `option forwardfor` and `timeout tunnel 1h` in the backend, which keeps a WebSocket past `timeout server`.

A proxy in Kubernetes behind a `LoadBalancer` Service sees the client's address only with `externalTrafficPolicy: Local`; with `Cluster` (the default) the node forwarding the connection replaces it, and OmegaCD logs that node as every client.

Behind Cloudflare's proxied DNS, your proxy sees Cloudflare's edge as the client: let it restore the real one from `CF-Connecting-IP`, from [Cloudflare's ranges](https://www.cloudflare.com/ips/) alone, before it sets `X-Forwarded-For`: nginx with `set_real_ip_from` (each range) and `real_ip_header CF-Connecting-IP`, Caddy with `trusted_proxies` and `client_ip_headers CF-Connecting-IP` (as [`proxy/Caddyfile.cloudflare`](deploy/proxy/Caddyfile.cloudflare) does), Traefik with `forwardedHeaders.trustedIPs` on its entry point.

#### No proxy

`OMEGACD_PROXY=none` keeps OmegaCD on `127.0.0.1`, reached through an SSH tunnel. On your network, `OMEGACD_BIND` set to this machine's private address serves plain http there: logins, API tokens and everything else travel unencrypted, and Agents on other machines refuse it. Caddy with `OMEGACD_TLS=internal` gives the same network https with no outside service.

#### Cloudflare Tunnel

No open port at all: `cloudflared` beside OmegaCD connects out to Cloudflare, which serves your domain. Create a tunnel in Cloudflare's Zero Trust dashboard (Networks → Tunnels) with a public hostname for your domain to the service `http://omegacd:8080`, put its token in `.env` as `CLOUDFLARE_TUNNEL_TOKEN`, and add this override (`proxy/cloudflared.yaml`, after `proxy/host.yaml`, which fixes its network: `COMPOSE_FILE=compose.yaml:proxy/host.yaml:proxy/cloudflared.yaml`):

```yaml
services:
  omegacd:
    environment:
      OMEGACD_TRUSTED_PROXIES: 172.16.253.10 # cloudflared, which passes the client's address on
  cloudflared:
    image: cloudflare/cloudflared:2026.12.2
    command: ["tunnel", "--no-autoupdate", "run"]
    environment:
      TUNNEL_TOKEN: ${CLOUDFLARE_TUNNEL_TOKEN:?set CLOUDFLARE_TUNNEL_TOKEN in .env}
    networks:
      default: { ipv4_address: 172.16.253.10 }
    restart: unless-stopped
```

Agents reach it at `https://` your domain like browsers. With **Cloudflare Access** in front, keep it to the UI, as below.

**Behind Cloudflare** (proxied DNS in front of your proxy): nothing changes for OmegaCD; WebSockets pass and API tokens reach it. Your proxy sees Cloudflare's edge as the client: let it restore the real one if `host allow` or login throttling should see real clients. With Caddy, `OMEGACD_CADDYFILE=Caddyfile.cloudflare` in `.env` takes [`proxy/Caddyfile.cloudflare`](deploy/proxy/Caddyfile.cloudflare): it trusts Cloudflare's `CF-Connecting-IP` from Cloudflare's [address ranges](https://www.cloudflare.com/ips/) alone, so a fake one sent from anywhere else isn't believed. The ranges change rarely; compare them with https://www.cloudflare.com/ips-v4 and https://www.cloudflare.com/ips-v6 now and then. With nginx, the same ranges go into `real_ip` (`set_real_ip_from`, `real_ip_header CF-Connecting-IP`). With **Cloudflare Access** in front, keep it to the UI: a Bypass rule for `/api/agents/`, `/api/webhooks/` and API-token calls to `/api/`, which can't log in with a browser (or give the CLI a service token). A **WAF rule** that lets only some addresses reach OmegaCD must leave out `/.well-known/acme-challenge/` (`… and not starts_with(http.request.uri.path, "/.well-known/acme-challenge/")`): Let's Encrypt checks the domain from addresses of its own, and Caddy never gets its certificate otherwise.

A proxy between the Control Plane and a [standalone Source Server](#standalone-source-server) must pass TLS through: see there.

### Kubernetes

Not in v0.2: OmegaCD is for Docker hosts, and its Control Plane runs on one with Docker Compose. A Kubernetes manifest comes after v0.2 ([ROADMAP](ROADMAP.md)).

### Versions

The version is always the Git release tag: pushing tag `v0.2.0` builds and stamps the binaries (`omegacd version` → `omegacd v0.2.0`) and the image (`ghcr.io/obleey/omegacd:0.2.0`, `:0.2` and `:latest`). The Control Plane reports it at `GET /api/version`, and the UI shows it in the sidebar and on the login page.

## Your first Application

This repository has a ready example, [`examples/hello`](examples/hello): nginx serving a page that lives in Git. It runs on a [Host](#hosts): enroll an Agent on the machine you want it on first. The examples call that Host `local` — any name works; this machine is a Host like any other:

```sh
omegacd host add local      # prints the command that starts its Agent, with a single-use invite
# run that command on the machine, then approve the fingerprint it prints:
omegacd host approve local SHA256:…
```

```yaml
# examples/hello/compose.yaml
services:
  web:
    image: nginx:1.29-alpine
    ports:
      - "8081:80"
    volumes:
      - ./index.html:/usr/share/nginx/html/index.html:ro # a file from Git, restored on every Sync
    restart: unless-stopped
```

**In the UI:** **New Application** → name `hello`, repository `https://github.com/obleey/omegacd`, path `examples/hello`, Host `local`, turn on **Auto-Sync**, **Create**. OmegaCD deploys it within seconds; open http://localhost:8081 (or that machine's address). The Application page shows its containers, the Diff, History and Logs.

**With the CLI** (`omegacd login` first, see [CLI](#cli)):

```sh
omegacd app create hello --repo https://github.com/obleey/omegacd --path examples/hello --host local --auto-sync
omegacd app wait hello --sync --health
```

**Make it yours:** copy `examples/hello` into your own repository, point the Application at it, change `index.html` and push — OmegaCD sees the new commit (on the next poll, or within seconds [with a webhook](#webhooks)) and recreates the container with the new page. Add a `.sops.env` next to it for [secrets](#secrets).

### Your first App of Apps

Instead of creating each Application by hand, declare them in Git. [`examples/apps.yaml`](examples/apps.yaml) defines two: `hello` (Auto-Sync on) and [`whoami`](examples/whoami) (Auto-Sync off — it waits for a Sync):

```yaml
# examples/apps.yaml
name: hello
repoURL: https://github.com/obleey/omegacd.git
path: examples/hello
host: local
autoSync: true
selfHeal: true
---
name: whoami
repoURL: https://github.com/obleey/omegacd.git
path: examples/whoami
host: local
autoSync: false
```

**New Application** → name `examples`, kind **App of Apps**, repository `https://github.com/obleey/omegacd`, path `examples`, **Create**, then **Sync** it (or `omegacd app create examples --repo https://github.com/obleey/omegacd --path examples --kind apps && omegacd app sync examples --wait`). The Sync creates both Child Applications and deploys them — http://localhost:8081 and http://localhost:8082. From then on a new commit deploys `hello` by itself, while `whoami` shows *OutOfSync* until you Sync it (or the App of Apps). In your own repository, one folder of definitions like this per server describes everything that runs there; see [Defining Applications](#defining-applications) for every field.

## Concepts

| Term | Meaning |
| --- | --- |
| **Application** | A Compose project whose desired state lives at a path in a Git repository and is deployed to one Host. |
| **App of Apps** | An Application whose path holds Application definitions instead of compose files. Syncing it creates and updates its Child Applications, and with Prune deletes those no longer declared. It deploys nothing itself and has no Host: each Child Application names its own, so one App of Apps can span several Hosts. |
| **Child Application** | An Application declared in an App of Apps. Its settings are owned by Git, not the UI. It is rolled back as any Application; while rolled back, its App of Apps' Syncs leave it alone (Auto-Sync off) until a Sync of it, after which its App of Apps applies Git's settings again. One adopting a running Compose project waits for its first manual Sync, after its Diff. A manual Sync of the parent also syncs children that are OutOfSync or whose last Sync failed; a Refresh of the parent refreshes all children. |
| **Host** | A machine Applications are deployed to, through its Agent: `omegacd agent`, enrolled with `omegacd host add`. The machine OmegaCD runs on is a Host like any other. |
| **Control Plane** | The central OmegaCD server: it holds the Applications, their history and settings, serves the UI, API and CLI, and tells Agents what to deploy. "OmegaCD" in this README means it. |
| **Agent** | The `omegacd agent` process on a Host. It dials out to the Control Plane, pulls its Applications' Desired State, runs Compose there, decrypts their secrets and reports what runs. |
| **Source Server** | The part that fetches Git, validates and renders Desired States with secrets still encrypted; the only part holding Git credentials. Built into the Control Plane, or [standalone](#standalone-source-server). |
| **Enrollment** | Connecting an Agent: an admin names the Host and gets a single-use invite, the Agent registers its keys with it, and the admin approves the key's fingerprint. |
| **Host Key** | The age key pair a Host's Agent makes and keeps there; it decrypts the secrets of the Applications on that Host. Its public key is what you encrypt to. |
| **Master Key** | The age key the Control Plane starts with; it seals the credentials OmegaCD stores. It decrypts no Application's secret. |
| **Sync** | Making the running containers match the compose files at the target Revision (commit). Each attempt is a Sync Operation, recorded as Running, Succeeded or Failed. |
| **Sync Status** | **Synced**, **OutOfSync** (Live State differs, or a new Revision is waiting), or **Unknown** (the desired state cannot be determined, e.g. Git is unreachable). |
| **Health Status** | **Healthy**, **Progressing**, **Degraded**, **Missing**, or **Unknown** (its Host's Agent hasn't reported it), from container state and healthchecks, as the Agent reports them. A container that exited 0 counts as Healthy (one-shot jobs) — unless its service has a restart policy, then it is long-running and stopped means Degraded. |
| **Rollback** | A Sync to an earlier Revision from the history. It turns Auto-Sync off so the next commit does not undo it; a manual Sync to the target Revision ends it. |

**Sync Policy**, per Application:

- **Auto-Sync** — Sync whenever the repository moves to a new Revision.
- **Self-Heal** — also Sync when the Live State drifts without a new commit (a container was stopped, removed or changed by hand). Requires Auto-Sync.
- **Prune** — what happens to services no longer declared (removed from the compose files, or their profile switched off): with Prune **off**, a Sync *stops* their containers; with Prune **on**, it *deletes* their containers and the project networks no longer declared (a network still used by any container is kept and shown as prune pending). Volumes are kept. Prune is also available as a one-off Sync option.
- **Prune volumes** — a sub-option of Prune (off by default, and turned off with Prune): a Sync also *deletes* the project's named volumes no longer declared, **with their data**, unless a container (of any project, even a stopped one) still uses them. External volumes, volumes OmegaCD's Compose project did not create, volumes of profile-disabled services and host paths are never touched. The Diff tab lists undeclared networks and volumes under *Would be pruned*; they never make an Application OutOfSync.

**Change detection.** Compose recreates a container when its service definition changes. OmegaCD additionally hashes the *content* of file-based `configs:` and `secrets:` and of bind-mounted regular files inside the Application's path into a `dev.omegacd.content-hash` label — so editing `nginx.conf` in Git recreates the container that mounts it, and shows up as OutOfSync until synced. Images are pulled by each service's `pull_policy` (Compose default: only when missing) — push a new tag rather than overwriting one.

## Defining Applications

Create Applications in the UI (**New Application**), with the CLI, or declaratively in Git with an **App of Apps**. Point an Application with kind *App of Apps* at a directory of definitions; every `*.yaml` / `*.yml` file directly in it may hold several documents:

```yaml
# platform/apps.yaml — the path of the App of Apps "platform"
name: web
repoURL: https://github.com/acme/deploy.git
path: apps/web                 # directory with the compose files
targetRevision: main           # branch, tag or commit
composeFiles: [compose.yaml]   # default: the first of compose.yaml, compose.yml, docker-compose.yaml, docker-compose.yml
profiles: [prod]               # optional Compose profiles
host: edge-01                  # required: the Host whose Agent deploys it
autoSync: true
selfHeal: true
prune: true
pruneVolumes: false            # with prune: also delete volumes no longer declared (data is lost)
workDir: /srv/apps             # optional: the Host's folder for its files, under a root the Agent
                               # allows (OMEGACD_AGENT_WORKDIR_ALLOW); default the Agent's work dir. Not inherited
---
name: cache
repoURL: https://github.com/acme/deploy.git
path: apps/cache
host: edge-01
autoSync: true
selfHeal: false
prune: false
```

`omegacd app export NAME` (or **Export YAML** in the UI) writes this format for an existing Application, and `omegacd app create -f FILE` reads it. Every Application names its `host:`: there is no default, and a definition without one fails the App of Apps' Sync, so nothing is deployed to a Host Git didn't name. Nested App of Apps are not supported. `adopt: true` lets an Application Adopt an existing Compose project of the same name: one started by hand, or one
[another OmegaCD](#one-omegacd-per-agent-and-two-omegacds-on-one-host) runs (its containers are then recreated as
this OmegaCD's).

![App of Apps](assets/screenshots/app-of-apps.png)

**What each action does on an App of Apps:**

| Action | Order | Children |
| --- | --- | --- |
| **Refresh** | children first, then the App of Apps (its status sums up theirs) | all re-read Git — one Refresh after fixing a Git credential brings them all back |
| **Sync** (manual) | the App of Apps first (creates, updates, with Prune deletes the definitions), then children | only those OutOfSync or whose last Sync failed; Synced ones are not touched |
| **Auto-Sync** | the App of Apps only | each child follows its own Sync Policy |

The App of Apps shows the worst Health of its children.

**Recommended Sync Policies:**

- **The App of Apps:** Auto-Sync on, Prune **off**. A definition removed from Git then only marks its Application *not in Git* and keeps it running until you delete it — a bad commit can't take services down.
- **Stateless Applications** (proxies, dashboards, monitoring): Auto-Sync and Self-Heal on; a push deploys them.
- **Applications with a database** (WordPress, Forgejo, analytics): Auto-Sync off, or on without Prune — upgrades there often want a backup or a migration first.
- **Prune volumes** only where losing the data is fine; never on a database Application.

**Database migrations.** Use Compose's own init pattern: a one-shot service that runs the migration, and the app waiting for it to complete. OmegaCD runs the migration first and touches the rest only once it succeeded: a failing migration fails the Sync with its output and leaves the running app as it was.

```yaml
services:
  migrate:
    image: ghcr.io/acme/shop:1.4           # the app's own image
    command: ["php", "artisan", "migrate", "--force"]   # Django: python manage.py migrate; Rails: bin/rails db:migrate
    depends_on: {db: {condition: service_healthy}}
  app:
    image: ghcr.io/acme/shop:1.4
    depends_on: {migrate: {condition: service_completed_successfully}}
```

The migration runs on **every** Sync, and again when the Host restores the Application after a reboot, so it must be idempotent: running it twice changes nothing the second time. Laravel's, Django's and Rails' migrations are (they record what ran). A completed migration counts as Healthy and Self-Heal leaves it alone. A migration in a profile that is off, waited for with `required: false`, doesn't run, as with `docker compose up`. Something that should run once per change rather than on every Sync, like a backup before an upgrade, is a Sync hook ([Roadmap](ROADMAP.md)).

**Labels.** Every container OmegaCD creates carries `managed-by=omegacd` and `dev.omegacd.application=<name>` (on Docker and Podman alike), so `docker ps --filter label=managed-by=omegacd` lists everything OmegaCD manages. Containers created before an upgrade get the label on their next recreate.

## Where your data lives

Each Application has its own folder in its Host's work dir (the Agent's `workDir`, or the Application's `workDir:`): `<work dir>/<name>`, or `<work dir>/<App of Apps>/<name>` for a Child Application (an App of Apps itself has no files). Its Agent makes that folder match Git on every Sync (files not in Git are deleted), so **data must not live there**. Only named volumes and absolute paths keep data:

| In your compose file | Where the data is | Kept across reboots, Syncs and deletes? |
|---|---|---|
| `- media:/data` (named volume) | Docker's volume storage | ✅ kept, even with Prune — deleted only by **Prune volumes** once no longer declared, or by deleting the Application with **Also delete its volumes** (`app delete --volumes`) |
| `- /opt/media/torrents:/data` (absolute path) | that folder **on the Host running the container** | ✅ once its Host [allows it](#what-an-application-may-use); OmegaCD never touches it; a missing folder is created by Docker (as root, so `chown` it for non-root images) |
| `- ./nginx.conf:/etc/nginx/nginx.conf:ro` | a file from Git | ✅ restored from Git; changing it recreates the container |
| `- ./app.yaml:/etc/app/app.yaml:ro` (from `app.sops.yaml`) | a file decrypted from an [encrypted one in Git](#secrets) | ✅ decrypted again on every Sync and after a reboot; a plain `app.yaml` in Git beside `app.sops.yaml` fails the Sync, as decrypting would replace it |
| `- ./conf.d:/etc/nginx/conf.d:ro` | a folder from Git | ✅ for config only: anything a container writes into it is deleted on the next Sync (a `.gitkeep` doesn't make it a data folder) |
| `- ./data:/data` (not in Git) | — | ⛔ **refused**: every Sync deletes files that are not in Git, so the Sync fails and asks for a named volume or an absolute path. The same goes for `../` paths |

Symlinks from Git are kept as symlinks, as long as they lead somewhere inside the Application's folder: one that leads outside it (alone or through other links) or loops fails the Sync, naming it.

Changes *inside* data folders and volumes never count as drift. Back up volumes and data folders yourself (e.g. restic or borg) — OmegaCD doesn't.

**Folders OmegaCD didn't create are never synced into.** A work dir like `/opt/services` may already hold other folders. A Sync writes into an Application's folder only if it is missing or empty (or holds only empty directories), if the Agent recorded that it wrote there for that Application, or if a container OmegaCD created for it (`managed-by=omegacd`) runs from it — containers of other tools don't count. An App of Apps' folder may also hold its children's folders. Anything else fails, naming the folder: rename the Application, pick another work dir, or move the folder away. Older versions marked their folders with a `.omegacd` file instead: a folder marked for the Application is still taken, and the Sync deletes the marker; one marked for another Application is refused.

### What an Application may use

An Application gets its own folder, named volumes, host networking and sysctls. Anything more of its Host is its
Host's choice, not the Control Plane's: the Agent refuses it unless the Host's `omegacd.yaml` allows it, and the
failed Sync names what and the entry to add:

```yaml
agent:
  allow:
    - apps: [traefik]                # these Applications; ["*"] for every one
      socket: true                   # the engine's socket (a bind of it, or use_api_socket)
    - apps: [media]
      binds: [/srv/media]            # absolute paths, and what's under them
      devices: [/dev/dri]            # devices; "gpu" for gpus: and reserved devices (any CDI device), "*" for any
    - apps: [vpn]
      capabilities: [NET_ADMIN]      # cap_add
      privileged: true               # privileged, another runtime, a cgroup parent, a security_opt other than
                                     # no-new-privileges or the runtime's default AppArmor profile (an SELinux
                                     # label:, another AppArmor profile)
      hostNamespaces: [pid]          # pid, ipc, uts, userns, cgroup: host
      containers: true               # another container's namespaces (container: in network_mode, pid, ipc, uts,
                                     # userns_mode, cgroup) or volumes
      volumes: [shared-certs]        # volumes outside its project (external:, name:, another driver, an NFS or CIFS
                                     # share mounted by driver_opts), or one that exists for another project or
                                     # that another project's container uses; a disk or any other filesystem
                                     # mounted by driver_opts (an overlay) needs privileged: true in the same entry
      networks: [proxy]              # networks outside its project (external:, name:, driver_opts, network_mode
                                     # naming one), or one that exists for another project
```

Restart the Agent after changing it; `allow` is set in `omegacd.yaml` only, no environment variable. Upgrading from
an rc that had no `allow`, an Application using any of this fails its Sync, naming the entry, until it's added; its
containers keep running. A `pre_start` hook is checked as a container of its own; `jobs:` are refused for
now. A logging driver other than `json-file`, `local`, `journald` or `none` needs `privileged`: the engine runs it
with the Host's files and sockets. Never allowed: the Agent's state dir, its work dirs and other Applications' folders,
`provider:` services and `models:`, a bind (or a config's or secret's file) under a folder of the Application's that a
container binds writable, a bind or a file under a folder a running container of another
project binds writable (so don't nest the folders `binds:` allows one Application in those another writes: give each
its own), a namespace named by its path (Podman's `ns:`), a file the Agent reads that isn't a regular file (a FIFO), a
path naming `..` (past a link it leads elsewhere than it reads), and any service setting this OmegaCD doesn't know yet
(a newer Compose's): the Sync names it. A container of the last Revision that can write
what the new one reads or mounts is stopped first (one writing a file compose opens, `.env` or an `env_file`, before
the project is loaded; an `env_file` named by a variable is found from the folder's `.env`, and when it can't be, one
writing anywhere under the part before the variable), and the project loaded again; it starts again if the Sync fails. A file the Agent reads or writes in the
folder that isn't a regular file (a FIFO), or is a link out of it, fails the Sync, never holds it. A status report, a drift
check and a Self-Heal's look load the deployed Revision's own files, staged once beside the folder, not the folder
itself; the files its containers mount are hashed where they are, so one a container rewrote is still drift.
That is on every Sync, Self-Heal's too: a container binding the Application's folder writable (`.:/app`) restarts
each time. Bind it read-only (`.:/app:ro`), or only the subfolder it writes. Every file the Agent reads for a project
(compose files, `.env`, `env_file`, `label_file`, `include` with its `env_file`, `extends`, configs' and secrets'
`file:`, a seccomp profile) must be in the Application's folder, and an `include` or `extends` names its file as a
path, not through a variable. An Agent in a container checks a bind by its path only, as it can't see the Host's
symlinks. An entry trusts whatever arrives under the Application's name: allow only what that Application needs.

## Backup and recovery

**History** (every Sync Operation) is kept forever unless you set `historyKeep` (the newest N per Application) or `historyMaxAge` (e.g. `720h`); pruning runs at start and hourly, and never deletes an Application's deployed Sync Operation. The files OmegaCD delivered go with the history: those no Sync Operation uses any more are deleted hourly.

**Back up** the Control Plane while it runs:

```sh
omegacd backup omegacd-$(date +%F).tar     # owner-only; never overwrites a file
```

The tar holds the database and, with the built-in Source Server, its encrypted Git credentials (`credentials.age`). **No key is in it**: keep these two apart, safely, once:

| Key | Seals | Lost? |
|---|---|---|
| the Master Key (`ageKeyFile`) | the registry credentials' passwords | enter the registry credentials again |
| `source.key` (in the data dir, or the standalone Source Server's) | the Git credentials | enter the Git credentials again |

Your Applications' secrets are not in either: each Host's Agent holds its own Host Key, on that Host. A standalone Source Server (Docker Compose's, the `.deb`'s) keeps its `credentials.age` and `source.key` in its own data dir, which the tar doesn't hold: back the two up together (Compose: the `source-data` volume; the `.deb`: `/var/lib/omegacd-source`).

**Each Host's Agent keys**: back up `signing.key` and `host.key` from its state dir (e.g. `/var/lib/omegacd-agent`) once. A Host reinstalled with those two put back reconnects as itself, no enrollment: the Control Plane deploys its Applications again at their deployed Revisions, even with the Source Server down. Lost, the Agent can't get back on a Host that has Applications, and the Host Key can't decrypt the secrets in Git that were encrypted for it: re-encrypt them for the new one (`omegacd host key show HOST`).

**Restore** on a stopped Control Plane: an empty data dir, `tar -xf omegacd-….tar -C <data dir>`, `source.key` and the Master Key back where they were, start. The Agents reconnect by themselves. The files OmegaCD delivered aren't in the tar (Git has them): until the Source Server is reachable, Rollbacks work from what each Agent keeps (its last 10 Revisions per Application), and a reinstalled Host waits for the Source Server. A Sync the backup caught running, whose result reached only the Control Plane you lost, shows as **Unknown**; what runs is what each Agent reports.

With Docker Compose the data dir is the `omegacd-data` volume, and the files in it are the image's `omegacd` user's (uid 10001), so restore through a container of the same image:

```sh
cd /opt/omegacd && docker compose stop omegacd
IMG=$(docker compose config --images | grep -m1 omegacd)
docker run --rm --user 0:0 --entrypoint sh -v omegacd_omegacd-data:/d "$IMG" -c 'rm -rf /d/* /d/.[!.]*'   # or move it away first
docker run --rm -i --user 10001:10001 --entrypoint tar -v omegacd_omegacd-data:/d "$IMG" -xf - -C /d < omegacd-….tar
docker compose start omegacd
```

**From nothing** (no backup): an empty Control Plane has a new ID, and [an Agent belongs to the OmegaCD that approved it](#one-omegacd-per-agent-and-two-omegacds-on-one-host), so each refuses the new one. Reinstall each Agent with an empty state dir (new keys, and a new Host Key: rekey your secrets with `omegacd secrets rekey`), add its Host again and run the Agent with the new invite. Its apps keep running meanwhile, but they carry the old OmegaCD's ID: create your App of Apps again with `adopt: true` on their definitions, which takes each over by recreating its containers (volumes and data stay). A backup avoids all this: restored, the Control Plane keeps its ID and the Agents reconnect by themselves.

## Git access

**Settings → Source Server** shows where it runs (in-process, or standalone at its address), whether it answers and
how fast, its version (warned when it doesn't fit OmegaCD's) and the size of its Repository and blob caches. A
standalone Source Server's log lines carry the Application and Sync Operation of each call (`app=… op=…`), so one
Sync reads through the Control Plane's, the Source Server's and the Agent's logs.

A file this Host can't decrypt fails the Sync with what to do: "app.sops.env can't be decrypted on this Host: it's
encrypted for age1abc…7x2c, not for this Host's key age1… Add that key to the file's rule in .sops.yaml and run sops
updatekeys on it", on the Application's page, in History and in `omegacd app sync --wait`.

A decrypted file (an env file from `app.sops.env`, say) shows its key names only, `API_TOKEN=••••`: OmegaCD reads
them from the encrypted file in Git, where SOPS leaves names readable. Its values are decrypted only on the Host and
never sent anywhere.

An Application may name its own **work dir**, the root for its folder on the Host (`workDir:` in its definition, the
form's Work dir field, `omegacd app create --work-dir`), under a root its Agent allows: its own work dir or one in
`OMEGACD_AGENT_WORKDIR_ALLOW`. The form and the API refuse one outside them when saving, in the Agent's words; a Host
card shows its roots. Changing it later deploys into the new folder and leaves the old one, data included.

Public repositories need no setup; the New Application form checks access as you type (public / private with a credential / denied, with an inline *Add credential*). For private ones, add a credential under **Settings → Repository credentials** (for reading Git repositories), matched by URL prefix: a username and password/token for HTTPS, or an SSH private key. Credentials are kept by the [Source Server](#standalone-source-server), not in OmegaCD's database: in `credentials.age` in its data dir, encrypted with its own key `source.key` (created at its first start, owner-only). Back up both together; without `source.key` the credentials can't be read. Secrets go in and are never shown again. Private images need **Settings → Registry credentials** (for pulling Docker images), keyed by registry host such as `ghcr.io` — not a URL.

![New Application form reporting a public repository](assets/screenshots/new-app.png)

SSH host keys are always verified against the `known_hosts` file (`sshKnownHosts`, default `/etc/omegacd/known_hosts`); without it, or without the Git host's key in it, the New Application form and the Sync say so. Where it is:

- **Docker Compose**: `known_hosts` next to `compose.yaml`, mounted read-only into the Source Server. `install.sh` writes it with GitHub's, GitLab's and Codeberg's published keys and never overwrites it.
- **`.deb`**: `/etc/omegacd/known_hosts`, readable by the `omegacd` user.

Another Git host's key: scan it, check its fingerprint against what the provider publishes, then add it (no restart needed):

```sh
ssh-keyscan git.example.com > /tmp/kh && ssh-keygen -lf /tmp/kh   # compare the SHA256 fingerprints
cat /tmp/kh >> known_hosts
```

## Hosts

Every Host runs an Agent: the same binary, as `omegacd agent`. It dials out to OmegaCD over one WebSocket — https only, except to its own machine — so nothing connects into your servers; it deploys with the Host's Docker or Podman, decrypts its secrets, reports Health, containers and logs, and keeps its Applications running and self-healing while OmegaCD is down.

```sh
omegacd host add web-1                       # prints the command that starts its Agent, with a single-use invite (an hour)
# on the Host, as a user of its container engine (docker group, or rootless Docker or Podman):
OMEGACD_AGENT_CONTROL_PLANE=https://omegacd.example.com OMEGACD_AGENT_INVITE=omegacd-invite-… omegacd agent
omegacd host approve web-1 SHA256:…          # after comparing the fingerprint the Agent printed with host list's
```

In the UI it is **Hosts → Add Host**: name the Host (its address field starts with `publicURL` from
[`omegacd.yaml`](#configuration), else the browser's, and warns of one the Host can't reach, such as `localhost:8090`
from an SSH tunnel), copy the commands that run its Agent (`install.sh`'s one-liner,
in a container with [`deploy/compose.agent.yaml`](#the-agent-in-a-container), or the command line with `omegacd` installed), and
watch it connect; compare the fingerprint it shows with the one
the Agent printed, and **Approve**. **Cancel** removes the Host with its invite (and the key of an Agent that enrolled
meanwhile); **Close** leaves it waiting for its Agent. Agents connect over https only: open OmegaCD at the address they reach it at.
Each Host then has a card, live: online or last seen, its Agent's version (flagged **outdated** when older than
OmegaCD), engine and rootless, OS/arch, its Applications (each a link, with a dot in its status color, grouped by the App of Apps that declares them), its key's fingerprint and its Host Key with its `.sops.yaml`
rule to copy; and **Rotate key** (once approved), **Allowlist…** (showing the address its Agent last connected from), **Rename…**
(only while no Application uses it), **Revoke**, and for a locked Host both connections with **Unlock**.

![A Host's card: online, approved, its Agent and engine, its Applications, its key and Host Key](assets/screenshots/hosts.png)

Wherever an Application shows (its tile, its row, its page), its Host's name comes with its engine
(`obleey-macbook · Docker 29.8.2`), and badges say what needs attention: **Host offline** (or **Host locked**), **Agent outdated**,
**Rolled back on the Host** (with `omegacd agent rollback`) and **Sync waiting**; each tooltip says what it means and
what to do. The tiles are one grid, as in Argo CD: an App of Apps is a tile with its child count, and each child names
it (**↳ platform**).

While a Host is offline its Applications show what its Agent last reported, dimmed and "as of" when, with since when
the Host is offline; a Sync waits for it (**Sync waiting**) and is cancelled with **Cancel** on the Last Sync card or in
History, or `omegacd app cancel NAME`. Logs come only from the Agent: OmegaCD stores none. A container's uptime
("Up 2 h 14 min", "Exited (1) 5 min ago") counts on live from the start time its Agent reports.

**Settings → Display** picks how dates and times are shown, in this browser: the browser's own format, European
(`17.11.2026 18:42`) or US (`11/17/2026 6:42 PM`).

Applications with `host: web-1` then deploy through it; a Sync to it while it's offline waits for it, and its Applications show their last known state. `omegacd agent --help` lists its settings (its work dir, state dir, engine). The machine OmegaCD runs on is a Host like any other: give it an Agent too, and OmegaCD can deploy its own Compose project as an Application — an Agent only refuses the project it runs in itself.

### One Agent per machine

**A machine is one Host, with one Agent.** Two Agents of one OmegaCD on one machine would be two Hosts sharing an
engine, a work dir and the same containers, each believing the machine its own. So each Agent sends the sha256 of the
machine's ID (`/etc/machine-id`; in a container [`deploy/compose.agent.yaml`](deploy/compose.agent.yaml) mounts the Host's, read-only),
and OmegaCD refuses an Agent on a machine another Host's Agent already runs on: "this machine already runs the Agent of
Host web: one Agent per machine". The Agent logs it and the refused Host shows it (Hosts page, `host list`). The same
Host's Agent reinstalled, or with a rotated key, is fine; deleting a Host frees its machine. Where there is no machine
ID (macOS for development), nothing is checked.

### One OmegaCD per Agent, and two OmegaCDs on one Host

Each OmegaCD has an ID of its own, made at its first start and never changed. **An Agent belongs to the first OmegaCD
that approves it, for good**: pointed at another one (another URL and invite), it refuses it before enrolling, logs why,
and that OmegaCD shows on the Host that its Agent belongs to another OmegaCD; the invite stays unused. Its Applications
keep running and self-healing for their own OmegaCD meanwhile. Moving a Host to another OmegaCD means reinstalling its
Agent with an empty state dir: a new Host Key too, so its secrets are rekeyed (`omegacd secrets rekey`).

**What an Agent creates carries its OmegaCD's ID** (`dev.omegacd.owner`, on containers, volumes and networks), so two
OmegaCDs can share a Host's engine — staging beside production, a trial install — without touching each other's
projects: a Sync of an Application whose Compose project of the same name belongs to another OmegaCD fails, naming it
("belongs to another OmegaCD (…): rename the Application, or set adopt: true to take it over"), and no delete or Prune
removes another OmegaCD's containers or volumes. Containers from before these labels count as an Agent's own if it
deployed them, and get the label when Compose next recreates them; `adopt: true` Adopts a project on purpose,
recreating its containers as the new OmegaCD's. Adopting a project no OmegaCD started (a hand-started stack, one
`omegacd import` found) also needs its Host's consent: `adopt: true` in the `agent:` section of that Host's
`omegacd.yaml` (or `OMEGACD_AGENT_ADOPT=true`), removed once it is Adopted, as its containers and volumes become the
Application's.

### The Agent in a container

[`deploy/compose.agent.yaml`](deploy/compose.agent.yaml) runs the Agent as the image's `omegacd` user in the engine
socket's group, never root, on host networking, so an Agent beside its OmegaCD reaches it at `http://127.0.0.1:8080`.
Next to it, its settings in `omegacd.yaml` (mounted read-only, 0640 for its group) and Compose's variables in `.env`
(Add Host fills both in):

```sh
(umask 077; printf 'agent:\n  controlPlane: %s\n  invite: %s\n' https://omegacd.example.com omegacd-invite-… \
  > omegacd.yaml) && chmod 0640 omegacd.yaml        # the invite is ignored once the Agent is enrolled
cat > .env <<EOF
COMPOSE_FILE=compose.agent.yaml
OMEGACD_DOCKER_GID=$(stat -c %g /var/run/docker.sock)
OMEGACD_CONFIG_GID=$(id -g)
EOF
```

`docker compose up -d`, then approve its fingerprint. Its work dir (`/run/omegacd`, in RAM) is mounted at the same path
on both sides, as the engine resolves the Applications' bind mounts on the Host: the Agent refuses another path, and
takes the folder back when Docker made it as root after a reboot. Its keys are in the `omegacd-agent` volume: back up
`signing.key` and `host.key`. With **rootless Docker or Podman** the engine's root in a container is your own user on
the Host, so the Agent runs as that: `OMEGACD_AGENT_USER=0:0`, `OMEGACD_DOCKER_GID=0`, your socket in
`OMEGACD_DOCKER_SOCK` (`/run/user/1000/docker.sock`, Podman's `/run/user/1000/podman/podman.sock`) and a work dir under
it in `OMEGACD_AGENT_WORKDIR` (`/run/user/1000/omegacd`). Anywhere else the Agent refuses to run as root. Rootless
Docker's host network has a loopback of its own, so there the Agent takes OmegaCD's `https://` URL even on the same
machine (a private CA: `caFile:` in `omegacd.yaml`, with the file mounted); or run it as a
[user unit](#the-agent-with-systemd) instead.

To come back after a reboot, a rootless engine needs lingering (`loginctl enable-linger`), and the work dir, in RAM,
made again at boot: Docker makes a missing bind mount's source, Podman doesn't. On **Podman**, `podman compose up -d`
instead, with a Compose provider (`docker-compose-v2` on Ubuntu, `docker-compose` on Debian, or `podman-compose`); its
`podman-restart.service` starts the containers with `restart: always` at boot, so enable it, with a drop-in in
`~/.config/systemd/user/podman-restart.service.d/` that makes the work dir first
(`ExecStartPre=/bin/mkdir -p -m 0750 /run/user/1000/omegacd`) and has `SuccessExitStatus=125`: an app that can't start
before the Agent restores its files would otherwise fail the unit, and systemd would stop the Agent's container with
it; and Podman's events and logs in files (see [below](#the-agent-with-systemd)). `install.sh` does all of this.

### The Agent with systemd

`install.sh` in agent mode does what follows (see [Quick install](#install)). The `.deb` (see
[Binary + systemd](#option-2-binary--systemd)) has the Agent's units. With **rootful Docker**, its system
unit runs the Agent as its own user, `omegacd-agent`, in the `docker` group, never root. The package enables it; it
starts once `/etc/omegacd/omegacd.yaml` names its Control Plane:

```sh
sudo apt install ./omegacd_${VERSION}_linux_${ARCH}.deb
sudoedit /etc/omegacd/omegacd.yaml   # in agent:, uncomment and fill in controlPlane: and invite:
sudo systemctl start omegacd-agent
journalctl -u omegacd-agent | grep fingerprint         # approve it in the UI
```

Its keys and cache are in `/var/lib/omegacd-agent` (back up `signing.key` and `host.key`), its work dir is
`/run/omegacd`, in RAM, and stays while the Agent restarts or upgrades. After a reboot Docker restarts containers before
the Agent runs, and would make their missing files root-owned folders: `omegacd-agent-restore` puts the files back
first, decrypted from the Agent's cache, so every app comes back as it was, OmegaCD reachable or not. Its other
settings (`omegacd agent --help`) are in the same `agent:` section; `omegacd agent rollback` runs as the Agent's user,
which reads them too: `sudo -u omegacd-agent omegacd agent rollback`.
Upgrading the package restarts the Agent; the apps run on. `apt purge` removes its keys and state too: the Host is then
enrolled again.

With **rootless Docker or Podman**, the package's user units run it as you, lingering so it starts with the machine:

```sh
mkdir -p ~/.config/omegacd
(umask 077; omegacd config example --section agent --set OMEGACD_AGENT_CONTROL_PLANE=https://omegacd.example.com \
  --set OMEGACD_AGENT_INVITE=omegacd-invite-… \
  --set DOCKER_HOST=unix://$XDG_RUNTIME_DIR/podman/podman.sock \
  > ~/.config/omegacd/omegacd.yaml)   # DOCKER_HOST: Podman only
sudo loginctl enable-linger "$USER"
systemctl --user enable omegacd-agent-restore && systemctl --user enable --now omegacd-agent
```

Its keys are in `~/.local/share/omegacd-agent`, its work dir is `$XDG_RUNTIME_DIR/omegacd`, and the restore unit runs
before rootless Docker's `docker.service` and Podman's `podman-restart.service` (enable it for containers with
`restart: always` to come back at boot; `install.sh` adds the drop-in `SuccessExitStatus=125`, so one container that
can't start doesn't stop the others it started). Apps come back after a reboot here too: Podman leaves the containers that ran
without a restart policy only created, and the Agent starts them (Degraded until then, never Progressing). **Podman** also needs its events and logs in files, which Self-Heal reads,
with the logs capped: copy `/usr/share/omegacd/containers.conf.d/omegacd-agent.conf` (from
[`packaging/containers.conf.d/`](packaging/containers.conf.d/omegacd-agent.conf)) into
`~/.config/containers/containers.conf.d/`, then `systemctl --user restart podman.socket`. `omegacd agent rollback [APP [REVISION]]`
runs as you, with the unit's settings from the same file.

Without the package, the units are in [`packaging/`](packaging/): the system ones into `/etc/systemd/system/` with the
user `omegacd-agent` made by hand, the user ones into `~/.config/systemd/user/`, and the binary at `/usr/bin/omegacd`.

### Rootless Docker

An Agent on rootless Docker runs as you, with your own Docker; nothing of it runs as root. On Debian 13 or Ubuntu
24.04, from Docker's own repository (its [guide](https://docs.docker.com/engine/security/rootless/) for the rest;
the distributions' `docker.io` differ: Ubuntu's lacks the rootless setup tool), as root and then as yourself:

```sh
# as root
apt-get install -y ca-certificates curl uidmap dbus-user-session
. /etc/os-release
install -m 0755 -d /etc/apt/keyrings
curl -fsSL "https://download.docker.com/linux/$ID/gpg" -o /etc/apt/keyrings/docker.asc
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/$ID $VERSION_CODENAME stable" >/etc/apt/sources.list.d/docker.list
apt-get update
apt-get install -y docker-ce docker-ce-cli containerd.io docker-ce-rootless-extras docker-compose-plugin
systemctl disable --now docker.service docker.socket   # the rootful Docker the package started
loginctl enable-linger YOU                             # your Docker and Agent start at boot, without a login
# as YOU (grep YOU /etc/subuid shows a range: Debian and Ubuntu give each new user one)
dockerd-rootless-setuptool.sh install                  # your Docker as a user unit, enabled
docker -H "unix://$XDG_RUNTIME_DIR/docker.sock" info --format '{{.SecurityOptions}}'   # name=rootless
```

Then `install.sh` agent mode as yourself; it finds rootless Docker (a rootful one only while its service runs) and
installs the [user unit](#the-agent-with-systemd), or [the container](#the-agent-in-a-container).

## Engines, users and files

### Where an Agent runs

| | Supported in v0.2 |
| --- | --- |
| Debian 13, Ubuntu 24.04 · amd64, arm64 | ✅ tested before every change on real servers: rootful Docker, rootless Docker and rootless Podman |
| Other Debian- or Ubuntu-based systems | not tested |
| The RHEL family (Rocky, Alma, Fedora) | after v0.2 ([ROADMAP](ROADMAP.md)) |
| macOS (Docker Desktop, OrbStack) | for development only: file sharing ignores owners and modes, so containers can read decrypted secrets; the Agent warns at start |

The CLI runs anywhere, Linux and macOS.

### Rootful or rootless

**Rootful Docker**: `dockerd` runs as root and the Agent as an ordinary user in the `docker` group. A uid in a
container *is* that uid on the Host: container root is real root, container uid 1000 is Host uid 1000.

**Rootless Docker or Podman**: the engine runs as an ordinary user, and the Agent as that same user. Ids are shifted:
container root *is* that user; any other container uid is one of the user's spare ids (`/etc/subuid`, container 999 →
Host 100998), which belongs to nobody real.

| | Rootful | Rootless |
| --- | --- | --- |
| Container root is | real root on the Host | the Agent's user |
| Container uid 1000 is | Host uid 1000 | a spare id (≈ 100999) |
| The Agent's power | the `docker` group is root on the Host (`docker run -v /:/host`) | its own user's |
| Images | all of them, privileged ports too | most; ports below 1024 need a sysctl |

**Choosing:** rootless is the safer: the Agent is one ordinary user and owns everything it writes, so a compromised
Agent or Control Plane gets that user, and the Host's secrets that user can read, not the machine
([SECURITY.md](SECURITY.md)). An Agent in a container is the same: [The Agent in a container](#the-agent-in-a-container). Rootful with a `docker`-group
Agent is the most compatible; the `docker` group is the trust you hand it.

### What OmegaCD writes, and who reads it

| Files | Owner, mode | Read by |
| --- | --- | --- |
| The work dir: files from Git (`<work dir>/<name>/`) | the Agent's user, `0644` (`0755` if executable in Git), folders `0755` | any container uid; mount them `:ro` |
| Decrypted secrets (`.env`, `tls/key.pem`, …) | the Agent's user, `0600` | Compose (the Agent) for a `.env`; a bind-mounted one: containers running as root (rootful), or as root, that is the Agent's user (rootless) |
| The same, with `secretGroup:` set (`OMEGACD_AGENT_SECRET_GROUP`) | `0640`, that group | also non-root containers that join it: `group_add: ["<gid>"]` rootful, `group_add: ["0"]` rootless |
| Cache, database, keys (the state dir) | the Agent's user, owner-only | the Agent alone |

**The work dir in RAM or on disk.** By default it is in RAM (`/run/omegacd`, or `$XDG_RUNTIME_DIR/omegacd` for a
rootless Agent), so decrypted secrets never reach the disk ([What reaches the disk](#what-reaches-the-disk) has the
exception). After a reboot it is empty and the Agent writes it again from its cache. With rootful Docker, containers
with a restart policy start before the Agent, and Docker makes their missing bind-mount sources as root-owned empty
folders: the system unit writes the files back before Docker starts (`omegacd agent restore --files`), and an Agent in
a container clears those placeholders through Docker. A work dir on disk (`workDir:`) keeps its files, decrypted
secrets included, across reboots; the Agent warns at start.

### Your data folders

An absolute path is made by the engine if it is missing: as **root** with rootful Docker, where a non-root image then
can't write. Make it once, owned by the uid the image runs as:

```sh
docker run --rm --entrypoint id postgres:17            # uid=999(postgres) …  (or the image's docs)
sudo install -d -o 999 -g 999 -m 700 /srv/pgdata       # rootful
podman unshare chown 999:999 /srv/pgdata               # rootless Podman
rootlesskit chown 999:999 /srv/pgdata                  # rootless Docker (as its user)
```

`ls -l` then shows bare numbers (999, or shifted ones like 100998 when rootless): Linux only compares numbers. A
**named volume** needs none of this: the engine gives it the image's ownership, rootful or rootless alike.

### The "user 1000" convention

For images that run as uid 1000, on a Host where you are 1000:

| Setup | Works? |
| --- | --- |
| Rootful, the Agent runs as you (1000) | yes: work dir, secrets and data are all yours |
| Rootful, the Agent as a service user (`omegacd-agent`) | files from Git yes; bind-mounted secrets need `secretGroup:` and `group_add` (or the Agent as you) |
| Rootless | no: container 1000 isn't you. Let the image run as root (that root *is* you), or Podman's `userns_mode: keep-id` |

## Secrets

Commit secrets encrypted with [SOPS](https://github.com/getsops/sops) for the **Host Key** of the Host the Application deploys to, and for the **people's keys** allowed to open and edit them. Each Host's Agent makes its own age key when it enrolls and keeps it in its state dir; only its public half reaches OmegaCD, so OmegaCD can decrypt nothing, and a key leaked from one server exposes only that server's secrets. Back up each Agent's state dir: it holds the Host Key.

A file encrypted for a Host alone can be opened by no person again, so each person who edits secrets has a key of their own, on OmegaCD's key list:

```sh
omegacd keygen                                 # your key, where sops reads it (~/.config/sops/age/keys.txt on Linux,
                                               # ~/Library/Application Support/sops/age/keys.txt on macOS); prints its public half
omegacd secrets key add ana age1…              # the admin adds it, for all Hosts (or --host web --host db); or Settings → Encryption keys
```

Then, in your repository's checkout, `omegacd secrets init` writes a `.sops.yaml` rule for each Application of a Host, with its Host Key and the people's keys covering that Host, and `sops` encrypts by it:

```sh
omegacd secrets init --host prod               # one rule per Application of prod from this repository; --path DIR for more
sops encrypt --in-place apps/shop/.sops.env    # or sops edit apps/shop/.sops.env
```

```yaml
# .sops.yaml, as secrets init writes it (your own rules stay, after OmegaCD's)
creation_rules:
  # omegacd: Host prod
  - path_regex: ^apps/shop/.*\.sops\.
    age: age1…,age1…   # the Host Key of prod, then ana's
```

The **Hosts** page shows each Host's public key and copies a ready rule for it (**Copy .sops.yaml for all Hosts** gives one per Host), with the people's keys too: for the folders of its Applications, or every `.sops.` file while it has none (narrow it once several Hosts share the repository); `omegacd host key show HOST` prints the key. `sops edit` of a new file starts from sops' example content (`hello`, `example_key`, `example_multiline`): delete it.

When the key list changes, or a Host's key does, run `omegacd secrets rekey` in the checkout and commit: it refreshes the rules OmegaCD wrote and re-encrypts every Encrypted Secret for them with your key, the values unchanged and a new data key, so a key removed (or one that once learned the old data key) opens nothing written after. It lists the files it can't open (encrypted only for keys you don't hold, such as a Host's alone): write those values again. Until then, an Application whose files are encrypted for an outdated set of keys warns in its Diff.

- **Keep one key offline** (made with `omegacd keygen --out recovery.key`, stored safely) on the list for recovery. With the list empty, only the Hosts can decrypt: nobody can edit the secrets, and a lost Host loses them; `secrets init` and `import` refuse that unless you pass `--host-only`.
- **A key new to your `.sops.yaml` is shown before anything is encrypted for it**: `secrets init`, `secrets rekey` and `import` list each key OmegaCD serves that the rules in Git don't name for that Host yet, and the ones dropped. Its name comes from OmegaCD too (anything in it a terminal wouldn't print as such shown quoted, with escapes), so compare the key itself: a Host Key with the `hostKey=age1…` its Agent logs when it starts, a person's with the one their `omegacd keygen` printed. At a terminal they ask; in a script, pass `--accept-keys age1…,age1…` once you checked each. The keys in Git are the record they trust: a compromised OmegaCD can't slip its own key in.
- **The list decides who can read the secrets, not who can change them**: anyone who can push to the repository can encrypt a new value with a Host's public key. Who may change production is decided in Git (branch protection, reviews).
- **When someone leaves**, remove their key and rekey, then **change the secret values**: old commits stay readable to the removed key.
- **A Host whose keys are lost** gets a new Host Key: with Applications, forget them (`app delete NAME --forget`), delete the Host and add it again, create the Applications again, and rekey. Deleting a Host takes it off the keys that named it.

Decryption uses age keys only: files encrypted solely with PGP or a cloud KMS are not decrypted.

A file its Host's key can't decrypt fails the Sync, naming the keys it is encrypted for.

Any file whose name contains `.sops.` is decrypted by the Agent at Sync time, with `.sops.` removed from the name — `app.sops.env` becomes `app.env`, `db-password.sops.txt` becomes `db-password.txt`. The work dir keeps only the decrypted file, which is what the containers read; the encrypted one stays in Git:

```sh
sops encrypt --age age1... --input-type dotenv --output-type dotenv app.env > app.sops.env
sops encrypt --age age1... app.yaml > app.sops.yaml
sops encrypt --age age1... --input-type binary --output-type binary db-password.txt > db-password.sops.txt
rm app.env app.yaml db-password.txt   # commit only the .sops. files
```

```yaml
services:
  app:
    image: ghcr.io/acme/app:1.4.2
    env_file: app.env          # decrypted from app.sops.env
    volumes:
      - ./app.yaml:/etc/app/app.yaml:ro   # decrypted from app.sops.yaml
    secrets: [db_password]
secrets:
  db_password:
    file: ./db-password.txt    # decrypted from db-password.sops.txt
```

The format is taken from the decrypted file's extension: `.yaml`/`.yml`, `.json`, `.env`/`.dotenv`, `.ini`, anything else binary. Plaintext exists only in the Application's folder on its Host (mode 0600; the Agent's default work dir is under `/run`, a tmpfs on most Linux hosts) — never in Git, never on OmegaCD's side and never in the UI, which shows only the keys of decrypted env files:

![A decrypted env file in the UI: keys only, every value hidden](assets/screenshots/secret-file.png)

### What reaches the disk

How a secret reaches the container decides where it ends up:

| In your compose file | Where the plaintext is |
| --- | --- |
| `env_file: app.env` or `${VAR}` from a decrypted `.env` | the work dir, **and the engine's container configuration on disk** (Docker's `/var/lib/docker`, rootless Docker's `~/.local/share/docker`, rootless Podman's `~/.local/share/containers/storage`; readable with `docker inspect`) — that is how engines pass environment variables, with or without OmegaCD |
| `secrets: [db_password]` with `file: ./db-password.txt` | **only the work dir**: with the default `/run` it never touches disk; the app reads `/run/secrets/db_password` |

For a secret that must stay off disk, use a Compose secret file and, where the image supports it, a `*_FILE` variable (`MARIADB_PASSWORD_FILE: /run/secrets/db_password`).

## Webhooks

Polling (`pollInterval`, default 3m) always works; webhooks make Syncs start within seconds of a push. Add a push webhook pointing to:

| Provider | URL | Secret |
| --- | --- | --- |
| GitHub | `https://omegacd.example.com/api/webhooks/github` | "Secret" field, checked via `X-Hub-Signature-256` |
| GitLab | `https://omegacd.example.com/api/webhooks/gitlab` | "Secret token", checked via `X-Gitlab-Token` |
| Gitea / Forgejo | `https://omegacd.example.com/api/webhooks/gitea` | "Secret", checked via the HMAC signature header |
| Anything else | `https://omegacd.example.com/api/webhooks/generic` | `Authorization: Bearer <secret>`; the body is `{"repoURL": "<the repository's URL>"}` |

**Other Git hosts** (Bitbucket, Azure DevOps, …) send payloads of their own, which OmegaCD doesn't parse: let polling find their pushes, or call the generic endpoint from a CI step after a push:

```sh
curl -fsS -H "Authorization: Bearer $OMEGACD_WEBHOOK_SECRET" -d '{"repoURL":"https://bitbucket.org/acme/deploy.git"}' \
  https://omegacd.example.com/api/webhooks/generic
```

Set the same value in `omegacd.yaml`'s `webhookSecret:` (see [Configuration](#configuration)): with Docker Compose next to `compose.yaml`, where `install.sh` puts one it made (`grep webhookSecret omegacd.yaml`), then `docker compose up -d --force-recreate`; with the `.deb` in `/etc/omegacd/omegacd.yaml`, then `sudo systemctl restart omegacd`. A webhook only triggers a refresh of the Applications using that repository; without a secret anyone who can reach the URL can trigger refreshes, so set one (the Control Plane warns at start when it is unset). The log shows each webhook: a refused one at warn with its sender's address, an accepted one with the Applications it refreshes.

**Polling with webhooks.** Webhooks are always on; polling is the safety net for a push OmegaCD missed (it was down, or the Git host could not reach it). With webhooks set up, a long interval like `pollInterval: 1h` is a good fit; `0` turns polling off entirely — changes then arrive only through webhooks, **Refresh**, or a restart of OmegaCD, which checks everything once.

## CLI

The same binary is also the client: `omegacd` (or `omegacd server`) runs the Control Plane, any other command talks to one. On a laptop or in CI, get it from [Releases](https://github.com/obleey/omegacd/releases) (see [Option 3](#option-3-cli-only)). Create an API token under **Settings → API tokens**, then log in once:

```sh
omegacd login https://omegacd.example.com   # asks for the token (Settings → API tokens), not echoed; saved to ~/.config/omegacd/config.json (0600)
```

A private CA (`internal`): `login` shows its SHA-256 fingerprint and asks before it trusts it (in scripts, `--ca-fingerprint` with the one `install.sh` printed).

### Everyday use

```sh
omegacd app list                          # all Applications, Child Applications indented under their App of Apps
omegacd app get web                       # status, Revisions, Sync Policy; -o json for the API object
omegacd app diff web                      # what the next Sync changes (exit 1 if anything)
omegacd app sync web --wait               # Sync, then wait until it succeeded and the app is Healthy
omegacd app logs web nginx -f --tail 50   # follow one service's logs
omegacd app history web                   # past Sync Operations with their IDs
omegacd app rollback web 42 --wait        # back to the Revision of operation 42 (turns Auto-Sync off)
omegacd app refresh platform              # re-read Git now; on an App of Apps, its children too
omegacd app export web > web.yaml         # the definition, for an App of Apps folder

# create an Application from the command line (or app create -f web.yaml)
omegacd app create web --repo https://github.com/acme/deploy --path apps/web --host vps --auto-sync --self-heal

# delete it: containers too (asks first); --volumes also deletes its named volumes and their data
omegacd app delete web
```

### In CI

Pass the Control Plane's address and token as environment variables, and let `--wait` fail the job when a deployment fails:

```yaml
# GitHub Actions, after pushing a new image tag to the deploy repository
- run: omegacd app sync myapp --wait --timeout 5m
  env:
    OMEGACD_SERVER: https://omegacd.example.com
    OMEGACD_TOKEN: ${{ secrets.OMEGACD_TOKEN }}
```

`--wait` exits 0 when the Sync Operation succeeded and the Application is Healthy, and 1 when the operation failed, the Application is Degraded, or `--timeout` (default 10m) passes. `--no-health` stops after the operation. `app diff` exits 0 without differences, 1 with, 2 on an error — handy as a check.

### Moving an existing server to OmegaCD

Compose projects you started by hand with `docker compose up` can move into Git without downtime planning. Install the machine's Agent first (`install.sh agent`, then approve it: [Hosts and keys](#hosts-and-keys)), and allow imports on that machine: set `import: true` in the `agent:` section of its `omegacd.yaml` (or `OMEGACD_AGENT_IMPORT=true` in its environment) and restart the Agent (it refuses an import otherwise, and logs a warning while it is set; remove it once imported: while it is set, a compromised OmegaCD could have the Agent encrypt the stacks' secrets for a key of its own and read them; `omegacd import` checks every secret it writes is encrypted exactly for the keys you accepted, so such a file never reaches Git, refuses a stack whose files hold a secret in plain text, which only such a Control Plane would send, and encrypts each secret again with a new data key, opened with your key where sops reads it (`omegacd keygen` puts it there), so one the Control Plane passed on opens nothing; with `--host-only`, which no key of yours opens, they stay as the Agent made them). Then `omegacd import`, run **in a checkout of your repository** on any machine logged in to your OmegaCD, has that Agent read the Compose projects running there and send back the files, secrets already encrypted on that machine — nothing on it changes:

```sh
cd ~/server-apps                           # your (possibly brand-new) Git repository
omegacd import --host vps --dry-run        # see what would happen; vps: the machine's Host name in OmegaCD
omegacd import --host vps                  # write it
```

```text
✓ blog → apps/blog (2 services)
    config   nginx.conf
    data     wp-content → /opt/stacks/blog/wp-content (stays on the host)
    secret   db.env → db.sops.env, encrypted for age1qv7…8x2c
    moved    wordpress: WORDPRESS_DB_PASSWORD from the compose file into the encrypted .sops.env
    takeover recreates its containers once: they mount files that now come from Git, and get this OmegaCD's label
    ! after the takeover these still hold in plain text what is now encrypted in Git, remove them: rm /opt/stacks/blog/compose.yaml /opt/stacks/blog/db.env
✓ uptime → apps/uptime (1 service)
    takeover recreates its containers once, to give them this OmegaCD's label; volumes and data stay
```

For each Compose project it:

- copies the compose files and the **config** they mount (files up to 1 MB, read-only folders up to 1 MB) into `apps/<name>/`; what in them isn't a regular file (a symlink) is left out with a warning, to copy by hand;
- leaves **data** where it is: writable or big folders become absolute paths on the Host (`./wp-content` → `/opt/stacks/blog/wp-content`), named volumes stay as they are; a project whose data would be inside another tool's storage (a Docker or Podman volume, e.g. another deploy tool's checkout) is refused, naming it: move the data out first;
- treats what a project reads from **beside its folder** (`env_file: ../shared/app.env`, `../traefik/site.conf:/etc/site.conf:ro`) the same way, the copy going into `apps/<name>/` without the `../` (`shared/app.env`) and the compose file pointing at it;
- **encrypts secrets** with the Host's Host Key: env files with password-like keys (`*PASSWORD*`, `*_PASS`, `*_PWD`, `*SECRET*`, `*TOKEN*`, `*CREDENTIAL*`, `*JWT*`, `*_SALT`, `*PASSPHRASE`, `APP_KEY`, `ERLANG_COOKIE`, API, private, access, auth, signing, master, session, HMAC, service-role and encryption keys, or a URL with a password in it), and any it can't read as an env file (with a warning), become `*.sops.env`, Compose secret files and any other file that holds a key or credential (by name, or by content: private keys, age keys, `password:`/`token=` settings) `*.sops.*` — never as is; one without a file extension is left out with a warning — and passwords written in `environment:` move into an encrypted `.sops.env` (the compose file then says `${WORDPRESS_DB_PASSWORD}`; one also set differently in `.env` refuses the stack until they're one). The keys are the Host Key and the people's keys covering it (see [Secrets](#secrets)), looked up on your OmegaCD by `--host`, or given with `--recipient age1…`; with no person's key covering the Host a Compose project with secrets is refused unless you pass `--host-only` (not with `--recipient`);
- adds a definition to `platform/apps.yaml` with `host: vps` and `adopt: true`, Auto-Sync **off**, written by the CLI from what it asked (the repository, the branch, the Host), not taken from the Agent's answer, which may name only the projects asked for; and prints the `agent:` settings its Host needs to let it be taken over: `adopt: true`, and an `allow` entry for its data folders;
- names the files on the Host that still hold in plain text what it encrypted (the originals, and a compose file it moved a password out of), to remove once it is Adopted; the rest of the project's folder can stay as a backup (Q496);
- says what Adopting it will do: it recreates every container once, so each carries this OmegaCD's label (`dev.omegacd.owner`, which a running container can't be given) and a later delete or Prune finds it; named volumes and data paths stay as they are.

Then review with `git diff`, commit and push, and create an App of Apps with path `platform`. Check each Application's Diff and Sync it to Adopt its project. Name projects (`omegacd import blog uptime`) to import only those. Projects already Managed by OmegaCD or already defined are skipped, and an existing `apps/<name>` is only overwritten with `--force`. One project's files go to the Agent's connection in one piece, at most 6 MB; `--timeout` (default 5m) bounds the wait for the Agent's answer.

### Hosts and keys

```sh
omegacd host list                          # Hosts with their Agents, connection and Host Key
omegacd host add web                       # a Host; prints the command that starts its Agent, with its invite
omegacd host approve web SHA256:…          # after comparing the fingerprint the Agent printed with host list's
                                           # then Applications with host: web deploy through its Agent
omegacd host rotate web                    # the Agent makes a new signing key
omegacd host allow web 203.0.113.7         # its Agent may connect only from there (CIDRs too; none: anywhere)
omegacd host unlock web                    # locked by two connections with one key, for a harmless cause
omegacd host rename web web-1              # only while no Application uses it: Git names Hosts
omegacd host delete web                    # revokes its Agent's key (a key that may be stolen: delete, add again)
omegacd host key show web                  # its Host Key's public half, for .sops.yaml
omegacd keygen                             # your age key, where sops reads it (--out FILE elsewhere, --out - to stdout)
omegacd secrets key add ana age1… [--host web]   # a person's public key on the key list; secrets key list, secrets key remove NAME
omegacd secrets init --host web            # in your checkout: a .sops.yaml rule per Application of web
omegacd secrets rekey                      # in your checkout: rules and Encrypted Secrets for the current keys
```

### All commands

| Command | |
| --- | --- |
| `login URL`, `logout`, `version` | the token asked for on the terminal without echo, or read from stdin (`omegacd login URL < token-file`): never in your shell's history; `--token` too; a private CA's fingerprint shown to check before it is trusted, or given with `--ca-fingerprint` |
| `app list`, `app get NAME` | `-o json` for the raw API object |
| `app create NAME --repo URL --host H [--path P] [--revision R] [--file F]... [--profile P]... [--kind apps] [--auto-sync] [--self-heal] [--prune [--prune-volumes]] [--adopt] [--work-dir PATH]` | or `app create -f app.yaml`; an App of Apps (`--kind apps`) has no Host; `--work-dir`: [its own work dir](#where-your-data-lives) on the Host |
| `app sync NAME [--prune] [--wait] [--no-health] [--timeout 10m]` | |
| `app refresh NAME` | re-read Git and the Live State now; an App of Apps refreshes its children too |
| `app diff NAME` | exit 0: no differences, 1: differences, 2: error |
| `app history NAME`, `app rollback NAME OP_ID [--wait] [--no-health] [--timeout 10m]` | a Rollback deploys the Revision of the Sync Operation `OP_ID` again, its Auto-Sync off |
| `app wait NAME [--sync] [--health] [--timeout 10m]` | |
| `app logs NAME [CONTAINER_OR_SERVICE] [-f] [--tail N]` | |
| `app export NAME` | Application definition YAML |
| `app set NAME [--auto-sync[=false]] [--self-heal[=false]] [--prune[=false]] [--prune-volumes[=false]]` | an Application made by hand: its Sync Policy, only the flags given; Self-Heal needs Auto-Sync and Prune volumes needs Prune, so turning one of those off turns its sub-option off too, as in the UI; a Child Application's policy is in Git, so it is refused, naming its App of Apps |
| `app delete NAME [--cascade=false \| --volumes \| --forget] [--yes]` | asks first on a terminal; `--cascade=false` keeps the containers; `--volumes` also deletes the volumes and their data; its Host's Agent deletes, and to an offline Host the delete waits for it; `--forget` removes it from OmegaCD only, for an Application whose Host is gone for good; a Child Application still declared in Git is refused, `--forget` too: remove it from Git |
| `import --host NAME [STACK]... [--recipient age1…] [--host-only] [--accept-keys age1…,…] [--apps-dir apps] [--definitions platform/apps.yaml] [--repo-url URL] [--dry-run] [--force] [--timeout 5m]` | run in your repository's checkout; Host NAME's Agent reads the Compose projects — see [Moving an existing server](#moving-an-existing-server-to-omegacd) |
| `host list` | |
| `host add NAME`, `host approve NAME FINGERPRINT` | enrolls a Host's Agent with a single-use invite (valid an hour), approved by its key's fingerprint; Applications on it then deploy through the Agent, which decrypts their secrets and reports their Health, containers, resources and logs (a Sync to it while it's offline waits for it; offline, the app shows its last known state and since when the Host is gone). The Agent connects over https only, except to its own machine; `OMEGACD_AGENT_CA_FILE` trusts a private CA |
| `host allow NAME [CIDR]...` | the addresses the Host's Agent may connect from, and enroll from: an invite used elsewhere is refused and stays unused (behind a reverse proxy: set `OMEGACD_TRUSTED_PROXIES`); none: anywhere |
| `app cancel NAME` | cancel the Sync waiting for the Application's offline Host: it won't run when the Host is back |
| `host rename NAME NEW` | rename a Host no Application uses; its Agent reconnects under the new name |
| `host rotate NAME`, `host unlock NAME`, `host delete NAME` | a new signing key for the connected Agent; let a Host locked by two connections with its key connect again; delete a Host, revoking its Agent's key |
| `host key show HOST` | the public half of its Host Key; the private half never leaves the Host |
| `backup FILE` | the Control Plane's backup: the database, and the encrypted Git credentials with the built-in Source Server (it says where a standalone one keeps them), no key; owner-only, never overwrites a file |
| `source-certs [--out DIR] [--host NAME]...` | the mTLS certificates of a [standalone Source Server](#standalone-source-server) and its Control Plane; `--host`: every name the Control Plane dials it by |
| `keygen [--out FILE]` | a new age key, like `age-keygen`, by default where `sops` reads keys (a key there already is kept); `--out -` prints it; works offline, never overwrites a file |
| `secrets key add NAME age1… [--host H]...`, `secrets key list`, `secrets key remove NAME` | the people's public keys Hosts' secrets are encrypted for, each for all Hosts or the ones named |
| `secrets init --host NAME [--path DIR]... [--repo-url URL] [--host-only] [--accept-keys age1…,…] [--source sops]` | in your checkout: a `.sops.yaml` rule per Application of the Host, for its Host Key and the people's keys covering it |
| `secrets rekey [--host-only] [--accept-keys age1…,…] [--source sops]` | in your checkout: the rules OmegaCD wrote refreshed from the current keys, every Encrypted Secret re-encrypted with your key; exit 1 lists the ones it couldn't open |

On the machine that runs it, the same binary is also the Control Plane, the Agent and their tools:

| Command | |
| --- | --- |
| `omegacd`, `omegacd server` | the Control Plane, with the built-in Source Server unless it is told of a standalone one |
| `omegacd source-server` | a [standalone Source Server](#standalone-source-server) |
| `omegacd agent`, `agent restore --files`, `agent rollback [APP [REVISION]]` | the Agent; its deployed Applications' files written back from its cache before Docker starts; a cached Revision deployed again without the Control Plane (no argument: the Revisions it has). `omegacd agent --help` lists its settings |
| `omegacd config show [--section NAME]`, `config example` | the settings in effect where it runs, each with where it comes from; a whole `omegacd.yaml`, commented — see [Configuration](#configuration) |
| `omegacd reset-admin-password` | a new password for `admin`, written to `initial-admin-password` in the data dir, from the Control Plane's machine; every session ends, API tokens still work |

Every command talking to a Control Plane takes `--server`, `--token` and `-o table|json`; `OMEGACD_SERVER` and `OMEGACD_TOKEN` override the saved login. `omegacd version` prints the Control Plane it talks to and that one's version, and a table ends with that Control Plane on stderr (JSON output stays as it is); a v0.1 OmegaCD is named as one instead of answering "not found". Colors are used only on a terminal and honour `NO_COLOR`.

![History and Rollback](assets/screenshots/history.png)

## Configuration

OmegaCD's settings are in one file, **`omegacd.yaml`**, with a section per process; each reads its own:

| Install | The file |
| --- | --- |
| Docker Compose (`install.sh` full, [Option 1](#option-1-docker-compose-recommended)) | next to `compose.yaml`, mounted read-only into both containers |
| The Agent in a container | next to `compose.agent.yaml`, mounted read-only |
| The `.deb` ([Option 2](#option-2-binary--systemd)): the Control Plane, its Source Server, the Agent's system unit | `/etc/omegacd/omegacd.yaml` |
| A user's Agent (rootless Docker, Podman), and `omegacd` run by a user | `~/.config/omegacd/omegacd.yaml` where there is one |

`OMEGACD_CONFIG` names another. None there is fine: then the defaults apply. `omegacd config example` prints a whole one,
every key commented out with its default, what it does and its environment variable, so it changes nothing until you
uncomment a line; `install.sh` and the `.deb` write that file, with what they know filled in, and an upgrade adds the
keys new in its version, commented, leaving your lines alone. `omegacd config show [--section NAME]` prints the
settings in effect where it runs (`docker compose exec omegacd omegacd config show`), each with where it comes from
(file, environment, default), secrets as `••••`.

```yaml
controlPlane:
  # pollInterval: 3m # how often Git is polled (a Go duration); 0: webhooks only (OMEGACD_POLL_INTERVAL)
  webhookSecret: 6f1c… # the webhooks' shared secret, the same in your Git host's (OMEGACD_WEBHOOK_SECRET)
  trustedProxies: [10.0.0.2, 192.168.1.0/24]
sourceServer:
  # logLevel: info # debug, info, warn or error (OMEGACD_LOG_LEVEL)
agent:
  controlPlane: https://omegacd.example.com
```

- **The environment wins** over the file: each key's variable (in its comment, and the tables below) overrides it, for
  one start or for good; `config show` says so. The env files of before (`.env`'s OmegaCD settings, `agent.env`,
  `omegacd.env`) are no longer read: a process finding `agent.env` or `omegacd.env` in `/etc/omegacd` or
  `~/.config/omegacd` refuses to start, naming it; `install.sh` and the `.deb`'s upgrade move them into `omegacd.yaml`
  once.
- **Secrets may be in it**, so a process refuses to start when others than its owner and the owner's group may read it,
  or its group may write it: `chmod 600` (or 640: the Compose containers read it through your group,
  `OMEGACD_CONFIG_GID` in `.env`; the `.deb`'s through `omegacd-config`). Docker makes a missing bind-mount source a
  folder: that is refused too, naming the file to create.
- **An unknown key is an error**, naming the nearest known one (`controlPlane.pollIntervall: no such setting; did you
  mean pollInterval?`), and so is a key twice; a list is a value too, joined with commas as the variables take it.
- **After a change**, restart what reads it: `docker compose up -d --force-recreate` (an editor saving a new file leaves
  the running containers the old one), `sudo systemctl restart omegacd`, `systemctl --user restart omegacd-agent`.
- **A self-managed Control Plane** (OmegaCD deploying its own Compose project through its Host's Agent) keeps the file
  in Git as `omegacd.sops.yaml`, with only the secret keys (`webhookSecret`, `invite`) encrypted (SOPS's
  `encrypted_regex`), the rest readable in diffs; `omegacd import` of the running project converts it so. Edit it with
  `sops edit omegacd.sops.yaml` (a plain edit of a readable value breaks SOPS's checksum); the Agent decrypts it into
  its work dir, as `omegacd.yaml`, and the Control Plane never decrypts. The containers read it through the Agent's
  secret group (`secretGroup:` in its `agent:` section, `OMEGACD_CONFIG_GID` in its Compose project's `.env`). A change that
  keeps the Control Plane from starting is undone on the Host, without it: `omegacd agent rollback omegacd REVISION`
  (`omegacd agent rollback omegacd` lists the Revisions it has). Its upgrade is the image tag in its `.env`, pushed
  and synced; the project's other files change only when a release's notes say so, with the steps (Q498).

The keys, from the code's own table (`go test ./internal/config` checks this one against it):

<!-- config tables: go test ./internal/config -update -->
`controlPlane:` omegacd server, and omegacd reset-admin-password

| Key | Environment | Default | |
| --- | --- | --- | --- |
| `addr` | `OMEGACD_ADDR` | `:8080` | listen address |
| `publicURL` | `OMEGACD_PUBLIC_URL` | *the browser's address* | where Hosts and people reach OmegaCD, e.g. https://omegacd.example.com: Add Host's default |
| `data` | `OMEGACD_DATA` | `/data` | database, Git cache and rendered files |
| `ageKeyFile` | `OMEGACD_AGE_KEY_FILE` | `/etc/omegacd/age.key` | the Master Key, made at the first start: back it up apart from the data |
| `pollInterval` | `OMEGACD_POLL_INTERVAL` | `3m` | how often Git is polled (a Go duration); 0: webhooks only |
| `webhookSecret` | `OMEGACD_WEBHOOK_SECRET` | *none, anyone may call the webhooks* | the webhooks' shared secret, the same in your Git host's (a secret) |
| `trustedProxies` | `OMEGACD_TRUSTED_PROXIES` | *none* | reverse proxies (IPs, CIDRs, a list) whose X-Forwarded-For is believed |
| `bindPublic` | `OMEGACD_BIND_PUBLIC` | *no* | a listen address not on loopback must be a private one, where it serves plain http; yes: a public one too |
| `caFingerprint` | `OMEGACD_CA_FINGERPRINT` | *a public CA's certificate* | SHA-256 fingerprint of the private CA OmegaCD's certificate is from (ca.pem): Add Host then has the Host's Agent trust it |
| `caFile` | `OMEGACD_CA_FILE` | *none* | that private CA's ca.pem, served for omegacd login to trust once its fingerprint is checked; must match caFingerprint |
| `historyKeep` | `OMEGACD_HISTORY_KEEP` | *all* | Sync Operations kept per Application, the deployed one always |
| `historyMaxAge` | `OMEGACD_HISTORY_MAX_AGE` | *forever* | older Sync Operations are deleted (a Go duration, e.g. 720h) |
| `sessionIdle` | `OMEGACD_SESSION_IDLE` | `30m` | a UI session ends after so long without a user action; the UI's polling doesn't count |
| `sessionMax` | `OMEGACD_SESSION_MAX` | `12h` | a UI session ends so long after its login, active or not; API tokens don't expire, they last until deleted |
| `sshKnownHosts` | `OMEGACD_SSH_KNOWN_HOSTS` | `/etc/omegacd/known_hosts` | Git servers' host keys, for Git over SSH (in-process Source Server) |
| `sourceServer` | `OMEGACD_SOURCE_SERVER` | *in-process* | https://host:port of a standalone Source Server |
| `sourceTlsDir` | `OMEGACD_SOURCE_TLS_DIR` | `/etc/omegacd/source-tls` | ca.pem, client.pem, client.key from omegacd source-certs |
| `logLevel` | `OMEGACD_LOG_LEVEL` | `info` | debug, info, warn or error |
| `logFormat` | `OMEGACD_LOG_FORMAT` | `text` | text, or json: one object per line |

`sourceServer:` omegacd source-server

| Key | Environment | Default | |
| --- | --- | --- | --- |
| `addr` | `OMEGACD_SOURCE_ADDR` | `:9090` | listen address |
| `data` | `OMEGACD_DATA` | `/data` | Git credentials and clones |
| `tlsDir` | `OMEGACD_SOURCE_TLS_DIR` | `/etc/omegacd/source-tls` | ca.pem, server.pem, server.key from omegacd source-certs |
| `sshKnownHosts` | `OMEGACD_SSH_KNOWN_HOSTS` | `/etc/omegacd/known_hosts` | Git servers' host keys, for Git over SSH |
| `logLevel` | `OMEGACD_LOG_LEVEL` | `info` | debug, info, warn or error |
| `logFormat` | `OMEGACD_LOG_FORMAT` | `text` | text, or json: one object per line |

`agent:` omegacd agent, its restore --files and rollback

| Key | Environment | Default | |
| --- | --- | --- | --- |
| `controlPlane` | `OMEGACD_AGENT_CONTROL_PLANE` | *none, the Agent works on its own* | the Control Plane's URL, https:// (http:// on this machine only) |
| `invite` | `OMEGACD_AGENT_INVITE` | *none* | single-use, from Add Host, for the first connection; spent once the Host is approved, it may stay (Q497) (a secret) |
| `caFile` | `OMEGACD_AGENT_CA_FILE` | *the system's certificates* | PEM CA certificates to trust for the Control Plane, for a private one |
| `stateDir` | `OMEGACD_AGENT_STATE_DIR` | *$STATE_DIRECTORY, else ~/.local/share/omegacd-agent* | keys, database and cache: back up its signing.key and host.key |
| `workDir` | `OMEGACD_AGENT_WORKDIR` | *$XDG_RUNTIME_DIR/omegacd, else /run/omegacd* | the Applications' files, decrypted secrets too: keep it in RAM |
| `workDirAllow` | `OMEGACD_AGENT_WORKDIR_ALLOW` | *none* | further absolute paths an Application may name as its workDir (a list) |
| `cacheRevisions` | `OMEGACD_AGENT_CACHE_REVISIONS` | `10` | Revisions kept per Application for restore and rollback |
| `secretGroup` | `OMEGACD_AGENT_SECRET_GROUP` | *none, decrypted files 0600* | a group (name or gid) decrypted files belong to, 0640, for containers joining it |
| `allowRoot` | `OMEGACD_AGENT_ALLOW_ROOT` | `false` | true runs the Agent as root |
| `allow` | `omegacd.yaml only` | *none: only their own folders* | what Applications may use beyond their own folders ([a list of entries](#what-an-application-may-use)) |
| `import` | `OMEGACD_AGENT_IMPORT` | `false` | true lets omegacd import read this Host's running Compose stacks, their secrets too: remove it once imported |
| `adopt` | `OMEGACD_AGENT_ADOPT` | `false` | true lets an Application's adopt: true take over a Compose project OmegaCD didn't start; remove it once adopted |
| `dockerHost` | `DOCKER_HOST` | *the first engine socket found* | the Docker or Podman socket, e.g. unix:///run/user/1000/podman/podman.sock |
| `machineIdFile` | `OMEGACD_AGENT_MACHINE_ID_FILE` | `/etc/machine-id` | the machine's ID: one Agent per machine |
| `logLevel` | `OMEGACD_LOG_LEVEL` | `info` | debug, info, warn or error |
| `logFormat` | `OMEGACD_LOG_FORMAT` | `text` | text, or json: one object per line |
<!-- /config tables -->

`logLevel: debug` logs why OmegaCD did what it did: each reconcile's verdict and Auto-Sync decision, the Compose options
of a Sync, kept and pruned containers, renders and fetches. Secrets are never logged at any level. Every entry has a
`component`, and the ones about an Application its `app`, and during a Sync its `op` (the Sync Operation), `revision`
and `host`. With Docker Compose, `compose.yaml` sets the paths and the Source Server's address itself, and a
`deploy/proxy` override sets `OMEGACD_TRUSTED_PROXIES`: as variables, they win over the file.

### Standalone Source Server

The Source Server is the only part that reads Git. Without the Control Plane's `sourceServer` setting (`OMEGACD_SOURCE_SERVER`) it runs inside the Control Plane; Docker Compose and
the `.deb` run it on its own (`omegacd source-server`), so that a breach of one doesn't hand over the other; do that
too elsewhere in production. They talk gRPC with
mutual TLS: the Source Server accepts nothing without the Control Plane's client certificate.

```sh
omegacd source-certs --out source-tls --host source-server   # --host: every name the Control Plane uses for it
# the Source Server (OMEGACD_DATA holds its Git cache): ca.pem, server.pem, server.key
OMEGACD_SOURCE_TLS_DIR=./source-tls omegacd source-server
# the Control Plane: ca.pem, client.pem, client.key
OMEGACD_SOURCE_SERVER=https://source-server:9090 OMEGACD_SOURCE_TLS_DIR=./source-tls omegacd server
```

`source-certs` keeps no CA key: nobody can issue another certificate the pair trusts; to replace them, delete the
directory and run it again on both sides. Keep the Source Server on an internal network. A reverse proxy or load
balancer between the two must pass TLS through untouched (TCP mode: Traefik `HostSNI` TCP router with
`tls.passthrough`, nginx `stream` with `ssl_preread`, HAProxy `mode tcp`): terminating TLS there would drop the
client certificate and the Source Server refuses the connection. Repository credentials live in the Source
Server's data dir (see [Git access](#git-access)). Its log shows each request that fails for a reason of its own (Git
unreachable, its disk) at Warn. A damaged Repository cache (a read of it fails) repairs itself: the Source Server deletes
its folder under `repos/`, clones the Repository again and retries, logging a warning. One that still fails says "may
be damaged" and names that folder.

**While it is down**, what runs keeps running, and what was rendered before still deploys: the Control Plane keeps
the files it delivered (`payloads` in its data dir), so Rollbacks, Syncs that waited for a Host and reinstalled Hosts
work. A new Revision can't be rendered: Applications show "Source Server unreachable … the deployed Revision keeps
running", a Sync is refused (HTTP 503), and once it is back (found within seconds) polling, webhooks and Auto-Sync carry on.

The CLI has no part in `omegacd.yaml`: `OMEGACD_SERVER`, `OMEGACD_TOKEN` and its login (`~/.config/omegacd/config.json`),
`NO_COLOR`, and `OMEGACD_LOG_LEVEL` (default `warn`; `debug` shows its API calls).

## Metrics

`GET /metrics` (no authentication) serves Prometheus metrics. They name every Application with its status, so they stay off the internet: the bundled proxies (`deploy/proxy`) answer `/metrics` with 404, and the configs for a proxy of yours in [A proxy of yours](#a-proxy-of-yours) do the same with nginx, Caddy and Traefik (with another, leave `/metrics` out of what it forwards). Scrape it where OmegaCD listens: from its machine, `http://127.0.0.1:8080/metrics` (`OMEGACD_PORT`); from a Prometheus on a private network, `OMEGACD_BIND` set to this machine's address there; from a container on the same Docker network, `http://omegacd:8080/metrics`. They are:

- `omegacd_sync_operations_total{app, phase}` — finished Sync Operations
- `omegacd_sync_duration_seconds{app}` — Sync Operation duration histogram
- `omegacd_app_info{app, sync_status, health}` — always 1; one series per Application with its current status
- Go runtime and process metrics

`GET /healthz` returns `ok` for liveness checks.

## Security

- **Secrets stay secret.** Passwords, tokens and private keys are write-only in the API and UI; decrypted SOPS files are never shown (env files show keys only).
- **Credentials are sealed at rest**: registry credentials with the Master Key, repository credentials by the Source Server with its own key. Secrets in Git are decrypted only on their Host, by its Agent.
- **API tokens** (`ocd_…`) are shown once and stored only as SHA-256 hashes; the admin password is stored as a bcrypt hash.
- **The admin's first password** is generated at the first start, never set by a setting, and written only to `initial-admin-password` in the data folder (owner-only; the log says where, never what). The first login must change it, which deletes the file. A lost password: on the Control Plane's machine, `docker compose exec omegacd omegacd reset-admin-password` (Compose) or `sudo omegacd-reset-admin-password` (the `.deb`) writes a new one to the same file, to change at the next login; every session ends, API tokens keep working.
- **Sessions** are HttpOnly, SameSite=Lax cookies (Secure behind HTTPS) that end after 30 minutes without a user action (the UI's background polling doesn't count) and 12 hours after the login in any case: `sessionIdle`, `sessionMax` in [`omegacd.yaml`](#configuration); an open stream ends with its session. API tokens don't expire: each lasts until it is deleted in Settings → API tokens, which also ends the streams it has open. State-changing requests from the browser must carry an `X-Requested-With` header, which cross-site forms cannot send (CSRF protection).
- **No plain http on the internet**: OmegaCD refuses to start on a public address, or every address of its machine, unless `OMEGACD_BIND_PUBLIC=yes`; a private one works with a warning at every start ([Reverse proxy](#reverse-proxy)).
- **Login throttling** with exponential backoff per client IP. Behind a reverse proxy, set `OMEGACD_TRUSTED_PROXIES` so the real client IP is used. A failed login is logged at warn with the client's address and the name tried, never the password.
- **An Agent's state dir is as sensitive as the secrets themselves.** It holds the Host's keys, `signing.key` and `host.key`, and the cache of the Revisions it deployed, their secrets still encrypted; with `host.key` they can be decrypted, so a copy of the whole state dir can deploy the Host's Applications elsewhere, secrets included, offline. Protect it and back it up like the secrets. A copy that connects while the Host's own Agent does locks the Host (the Hosts page shows both connections' machines, to tell them apart); the lock only keeps it from the Control Plane. OmegaCD refuses to start with a key of its own (the Master Key, a Host Key, `signing.key`, the Source Server's, the two parts' TLS keys `server.key` and `client.key`) that anyone but its owner can read, or an Agent's state dir others can write.
- **Host keys** are always verified for Git over SSH; there is no "accept unknown host" mode.
- **OmegaCD decides what runs on every Host**, so treat admin access to it, and write access to the Repositories it deploys from, like access to those Hosts and their secrets: within what each Host's [`agent.allow`](#what-an-application-may-use) grants, and on rootful Docker with an entry like `socket: true` or `privileged: true`, that is root. Secrets are decrypted only on their Host, but for whatever is deployed there: a compromised OmegaCD, or anyone who can write such a Repository, can have a Host's secrets deployed into a container of their choosing. A Host's secrets are as safe as OmegaCD and the Repositories deploying to it. What each part holds and what a compromise of it gives: [SECURITY.md](SECURITY.md#the-security-model).
- **Releases**: a release's `install.sh` runs that release's image by its digest and refuses a deploy file or `.deb` whose SHA-256 isn't the one it carries; `SHA256SUMS` lists the archives, the packages and both images' digests. A release builds from no cache of earlier CI runs, and the images it builds on (Caddy, buildkit, binfmt) are pinned by digest, Renovate keeping them current. Signatures (cosign) come after v0.2.0; until then a release rests on GitHub's account and tag protection. CI fails on a known vulnerability in what the code calls (`govulncheck`) or what the UI ships (`pnpm audit --prod`).

Please report vulnerabilities privately, see [SECURITY.md](SECURITY.md).

## Development

Requires Go (version in `go.mod`), Node.js 24 and a running Docker engine.

```sh
make build              # web UI, then bin/omegacd (VERSION from git describe)
make test               # unit tests
make test-integration   # integration tests against the local Docker engine
make e2e                # end-to-end: throwaway OmegaCDs driven through the CLI (test/e2e; needs sops, pnpm and
                        # Playwright's Chromium for the browser test)
make stop               # stop a locally running omegacd (only the process listening on :8080)
make run                # build and run with data in ./data
make docker             # build the container image
make up / make down     # run that image with deploy/compose.yaml (its own volumes)
```

On macOS the suite runs too, as a check before the Linux one: Hosts are Linux (macOS is for development only), and
`test/linux.sh` runs everything on the supported Linux servers. One check is Linux-only: OrbStack's file sharing now and
then hands a container started right after a file was rewritten its old content, so `migrations.sh` skips what a
rewritten migration did there, saying so.

| Path | |
| --- | --- |
| `cmd/omegacd` | entry point: server and CLI |
| `internal/api` | HTTP API, auth, webhooks, metrics |
| `internal/controller` | reconcile loop, Sync Operations, Sync Policy, App of Apps |
| `internal/agent`, `internal/agents` | the Agent on a Host; the Control Plane's side of its connection |
| `internal/engine` | Docker Compose (as a library) for the Agent: deploy, diff, health |
| `internal/source` | Source Server: Git fetch, rendering and validating Desired States, diffs, webhook parsing |
| `internal/blob`, `internal/workdir` | content-addressed file store; writing an Application's files |
| `internal/secrets`, `internal/crypto` | SOPS decryption, sealing with age |
| `internal/store` | SQLite storage |
| `internal/cli` | the CLI client |
| `web` | SvelteKit UI, embedded into the binary |

Contributions are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md). What is tested, automatically and by hand, is in [TESTING.md](TESTING.md).

## Roadmap

See [ROADMAP.md](ROADMAP.md). v0.2 redesigned OmegaCD around pull-based Agents (every Host runs an Agent that dials out, secrets are decrypted only on the Host, Git lives in a separate Source Server); every decision behind it is in [docs/v0.2](docs/v0.2/README.md). v0.1 (push over SSH/TLS) is frozen on the `release-0.1` branch, unsupported.

## License

[Apache-2.0](LICENSE)
