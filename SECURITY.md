# Security Policy

OmegaCD controls Docker engines and handles credentials, so we take security reports seriously.

## Reporting a vulnerability

Please **do not open a public issue**. Report it privately through GitHub: go to the repository's **Security** tab and choose **Report a vulnerability** ([direct link](https://github.com/obleey/omegacd/security/advisories/new)).

Include what you found, how to reproduce it, and the affected version (`omegacd version`). You will get an answer within a few days; once a fix is released, the advisory is published with credit to you unless you prefer otherwise.

## Supported versions

| Version | Supported |
| --- | --- |
| v0.2.x | ✅ fixes go into the latest v0.2 release |
| v0.1 | ⛔ frozen on `release-0.1`, no fixes: reinstall with v0.2 ([README → Install](README.md#install)) |

## The security model

OmegaCD is three parts ([architecture](docs/v0.2/architecture.md)): the **Control Plane** (UI, API, the database), the
**Source Server** (Git), and on every Host an **Agent** (Compose). Each holds only what its job needs:

| Part | Holds | Talks to |
| --- | --- | --- |
| Control Plane | Applications, their history, users (bcrypt), API tokens (SHA-256 hashes), registry credentials sealed with the Master Key, each Agent's public keys | browsers and the CLI; the Source Server over mutual TLS; Agents, which dial in |
| Source Server | repository credentials, sealed with its own key; a cache of the Repositories. No database, no Docker, no Host's key | Git hosts; only the Control Plane may call it |
| Agent | its Host's keys (`signing.key`, and `host.key`, which decrypts the Host's secrets), the cache of what it deployed, the container engine | its Control Plane, over https, by its own signature |

Secrets in Git are encrypted (SOPS with age) for each Host's Host Key and decrypted only on that Host, by its Agent.
The Control Plane and the Source Server handle them encrypted. That keeps them from whoever reads those parts' data,
not from whoever controls what they deploy: a Host's secrets are decrypted for the Applications deployed to it, so
they are as safe as the Control Plane and the Repositories deploying to that Host (below).

### What a compromise gives

- **The Control Plane** holds no key that decrypts a secret, but it decides what runs on every Host. Compromised, it
  can deploy any container to any Host, within what that Host's Agent allows (below), and so get a Host's secrets:
  it can have them deployed into a container of its choosing, which the Agent decrypts them for like any other. Its
  own data reads no secret; what it deploys can. It doesn't get the repository credentials while the Source Server
  runs standalone.
- **The Source Server** renders what is deployed, so compromised it can change what runs on the Hosts its
  Repositories deploy to; it holds the repository credentials. Run it standalone to keep it apart from the Control
  Plane (the Compose files and the `.deb` do); built in, the two are one.
- **An Agent** exposes its own Host: its secrets, its containers, the registry credentials its pulls are sent. It
  can't decrypt another Host's secrets, and its signing key lets it speak only as its own Host. Its state dir is as
  sensitive as the secrets themselves: a copy of it can deploy the Host's Applications elsewhere, secrets included.
- **Write access to a Repository** an Application deploys from is the power to run anything on its Host, and so to
  get that Host's secrets into a container of one's choosing: that is GitOps. Protect the branch as you would the
  Host and its secrets.

### The container engine is the boundary

An Agent controls its Host's container engine, and what that is worth depends on the engine:

- **Rootful Docker**: access to its socket is root on that Host (`docker run -v /:/host`), for any deploy tool that
  uses it. The Agent runs as its own user (`omegacd-agent`, or `omegacd` in a container), never root, but in the
  `docker` group. So a compromised Agent, or a compromised Control Plane through it, controls that Host entirely.
- **Rootless Docker or Podman**: the engine runs as an ordinary user, the Agent as that same user, and container root
  is that user. A compromise reaches that user's files and containers, the Host's secrets among them (that user reads
  `host.key`), not the machine.

Choosing an engine: [Engines, users and files](README.md#engines-users-and-files).

### What OmegaCD does about it

The details are in the [README's Security section](README.md#security): secrets write-only in the API and UI,
credentials sealed at rest, hashed tokens, sessions that expire, CSRF protection, login throttling, no plain http on a
public address, Agents enrolled by single-use invites and approved by their key's fingerprint, Git's host keys always
verified.

An Application gets its own folder, named volumes, host networking and sysctls; anything more of its Host only where
that Host's own `omegacd.yaml` allows it, per Application ([What an Application may use](README.md#what-an-application-may-use)).
The Control Plane can't change that list. The Agent's state dir and other Applications' folders are never allowed,
and every file the Agent reads for a project is in its folder. A volume allowed by name mounts a network share; a disk
or another filesystem of the Host's needs `privileged` too. Don't nest a folder one Application may bind in one another
binds writable: the Agent refuses it while that one runs. An Agent in a container checks a bind by its path only.
An entry trusts whatever arrives under that Application's name, from its repository or the Control Plane, which can
create an Application of that name or rename one to it: allow an Application only what it needs.
