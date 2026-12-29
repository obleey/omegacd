# M7 · Hardening

Proving "no data loss" and every supported setup (Q50, Q52).

### M7-01 · Test pyramid with real Agents
**Status:** done (2026-11-24, PR #174)
**Depends on:** M4-05

Unit tests; integration tests running a real Agent against Docker-in-Docker **rootful and rootless**, and **rootless
Podman**; CI runs all of them. M2-06 builds this matrix for the Agent alone; here it grows to the Control Plane
driving the Agent.

Found on 2026-11-23 (M6-11): `test/e2e/migrations.sh` fails every time on macOS (also on `main`, and with Compose
v5.7.2), never on Linux: after a new Revision the migrate container runs the old `schema.sql` (the schema check, the
failing migration and the app left as it was all fail), the OrbStack quirk of a file rewritten at the same path within
a second mounted stale. Make it hold on macOS too, so the local suite is green before the Linux run.

**Decisions (Q332–Q334, 2026-11-23):** the engines job runs every integration test of `agent`, `importer` and `engine`
on each engine, plus one new test with a real controller, hub, Source Server and Agent through an Application's life
(Q332); `migrations.sh` skips its after-rewrite checks on macOS only, naming OrbStack's stale file cache, with no
product change, Linux running them all (Q333); done when the engines job is green on all four engines on both
architectures, `make e2e` green on macOS and the Linux gate passes (Q334).

**Done when:** CI is green on all three engines.

### M7-02 · End-to-end suite on Control Plane + Agent
**Status:** done (2026-11-26, PR #177): covered by the scripts M3–M6 wrote (Q343)
**Depends on:** M6-02

Port `test/e2e` (mounts, compose views, secrets, adopt, README walkthrough, webhook) to a Control Plane with an Agent,
and add: enrollment, offline Host, queued Sync, offline rollback, OmegaCD managing its own Control Plane through its machine's Agent (Q104).

Open: CI could run this whole gate on the Hetzner test servers too (the API token as a GitHub secret; up, test, down
per run), so Debian is tested in CI and pull requests from people who don't run the gate are covered: today GitHub's
runners are Ubuntu only and Debian is tested by the local gate before every push. Decide when outside contributions
start (a Debian container on the runners was rejected: no systemd or Docker of its own there, only part of the suite).

**Covered (Q343, 2026-11-26)**, every script through an Agent since v0.2 deploys only through Agents:

| Asked for | Where |
|---|---|
| mounts, compose views, secrets, adopt, README walkthrough, webhook | each enrolls an Agent (`enroll.sh`) and deploys through it, most checking "deployed by the Agent of the Control Plane's machine" (Q104) |
| enrollment | `enrollment.sh`: invite, fingerprint approval, key rotation, lock and unlock, revoke, allowlist |
| offline Host | `agent-sync.sh` (its last state "as of", logs refused, the last Diff), `agent-ops.sh` (a delete waits for it) |
| queued Sync | `agent-sync.sh`: it waits, `app cancel` ends it, and one that waited runs when its Agent is back, as the same Sync Operation |
| offline rollback | `agent-sync.sh`: on the Host itself, reported from the outbox on reconnect, exactly once |
| OmegaCD managing its own Control Plane (Q104) | `agent-self.sh`: an Agent in a container deploys the Control Plane's project, refusing only its own |

The open question is answered by M7-07 (Q344): CI moves to the maintainer's own runners, labelled by Ubuntu and Debian
on both architectures, one job at a time, which is the gate; no Hetzner servers come up from GitHub's CI. Until then
Debian is tested by the local gate before every push.

**Done when:** `make e2e` is green.

### M7-03 · Chaos tests for no data loss
**Status:** done (2026-11-26, PR #178)
**Depends on:** M7-02

Kill the Control Plane mid-Sync; kill the Source Server; reboot an Agent Host while offline; restore the Control Plane
from a backup and rebuild it from nothing (Q24, Q30, Q31).
Damage a Source Server's repo cache (`<data>/repos/<hash>`): it deletes and clones it again on its own (Q139; until
then its errors name the folder to delete).

**Decisions (Q345–Q349, 2026-11-26):** the reboot while offline is the gate's real reboot (`systemd.sh`, no Control
Plane up), the restore and the rebuild `recovery.sh`; a new `chaos.sh` kills the Control Plane mid-Sync (the Agent's
report closes it once it is back), the standalone Source Server mid-render and the Agent mid-deploy, apps keeping data
in a volume (Q345–Q347); the repo cache repairs itself: a failed read or open makes the Source Server delete it, clone
again and retry once, logging it; a failed fetch never does (Q348).

**Done when:** in every case all apps run afterwards with their data, and nothing was recreated that didn't change.

### M7-04 · Real-world run
**Status:** done (2026-12-21, PR #208): every row run; row 17e's finding 83 (Q508, Q509) fixed
**Depends on:** M6-01

Your VPS and a Host behind NAT, installed with `install.sh`, a real stack imported and taken over, a week of normal use.
It also covers what v0.1 never tested on a real server (Q97): a fresh install following the README only, the VPS's
own Host Key and its secrets, `omegacd import` of the stacks already running there and their takeover, a private Git
repository over SSH, and images from a private registry.

The scenarios, with steps and expected results, are TESTING.md's "Real-world run (v0.2, M7-04)" checklist: each ticket
that builds one of its parts adds its exact commands.

From M6-06 (Q284): the Control Plane once through Cloudflare, proxied DNS in front of a `deploy/proxy` proxy: the
Agents connect and stay, the CLI with an API token works, and `host allow` sees real client addresses once the README's
Cloudflare step is done.

Found in the run so far (2026-12-12, `v0.2.0-rc.1`, issue #62; decisions Q350–Q387), fixed for rc.2 on
`fix/m7-04-install-folder`: `install.sh` full makes its folder in `/opt` with sudo (Q264), keeps `.env` on a rerun but
the image and the port (Q267), names `http://127.0.0.1:PORT` and the proxy instead of a short hostname, and writes the
`known_hosts` that `deploy/compose.yaml` now mounts into the Source Server, whose missing file is said in OmegaCD's
words (Q368); Add Host says what `install.sh` asks (Q366); a Host's copied `.sops.yaml` rule matches its Applications
(Q367); after a reboot rootless Podman's containers left only created are Degraded and restored (Q369); a pull a
registry refused names the image, the registry and what to do (Q370); the Compose install passes the Control Plane's
settings from `.env`, and `install.sh` makes a webhook secret there (Q371); a failed login and a refused webhook are
logged (Q372, Q373: findings 9 and 18, first planned for M7-08, fixed in M7-04's rc.2 PR); a rollback on the Host says
so in History (Q374); an App of Apps' Sync says what it did to its children, and its empty folder goes with its last
child (Q376); a copy of a Host's state that locks it no longer shows as the Host, and the lock shows both machines
(Q377); a deleted Host's Agent hears so (Q378); an unreachable Source Server is logged once and named by its address
(Q379), and what it left Unknown is refreshed when it is back (Q381); an Agent reinstalled with its keys deploys into
its folders again (Q380); a delete shows Deleting from its start (Q382); one Agent per machine (Q383); a takeover labels every container, a hand-started stack's too (Q384); import takes the definitions' repoURL (Q385) and prints a mount's variable whole (Q386); the CLI names its server (Q387); `deploy/proxy/Caddyfile.cloudflare`; README: fetching `deploy/proxy`, `COMPOSE_FILE`, DNS caching,
rootless engines' disks, sops' example content, `agent rollback` with the user unit (Q375).

Found on 2026-12-13 (`v0.2.0-rc.2`, the container Agent on rootless Podman through a reboot), fixed for rc.4 on
`fix/m7-04-findings-36-42`: `install.sh` runs Podman's Agent with `podman compose` (36), `restart: always` (37), the
work dir made at boot (38), the mode as an argument (39), an Agent moved between systemd and a container with its keys
(40); an offline Host's Applications say so at once, `app list` too (Q428, 41); a process stopped logs why (42);
`podman-restart.service` survives an app that can't start yet (43).

Found on 2026-12-13 (`v0.2.0-rc.3`: the upgrade, the Control Plane imported to manage itself, rows 16b–e and 13),
fixed for rc.5 on `fix/m7-04-findings-44-57` (Q432–Q441, Q449, Q450): install.sh's output, fingerprint and restarts
(35, 44, 47, 55), a user's `agent.env` on a package upgrade (45), a stop during a start (46), import of a Control Plane
(48, 49, 51, 56), `app sync --wait` on an App of Apps (50), the reconnect wait (52), restore docs (53), `login URL`
(54), recovery from nothing with `adopt` (57), compose-go's log lines (58).

Found on 2026-12-19 (`v0.2.0-rc.8`, row 16a: rw-cp upgraded rc.6 → rc.8 through Git), fixed for rc.9 on
`fix/m7-04-findings-75-77`: after a takeover `import` names the host's files still holding in plain text what it
encrypted, to remove (75, Q496); a spent invite in the Agent's settings said harmless (76, Q497); a self-managed
Control Plane's upgrade is its image tag in Git, a release's other file changes in its notes (77, Q498).

Found on 2026-12-20 (`v0.2.0-rc.9`, the homelab rows of Q410, row 15), fixed for rc.10 on `fix/m7-04-findings-78-82`:
the CLI trusts a private CA by its fingerprint, served by the Control Plane (78, Q499); `install.sh` names Caddy only
when it runs (79, Q500), takes several proxy addresses (80, Q501), recreates every container on any switch of its files (81, Q502),
and suggests `cloudflare-dns` for an internal name (Q503); the README's Kubernetes proxy note (82, Q504).

Found on 2026-12-21 (`v0.2.0-rc.10`, row 17e), fixed on `fix/m7-04-finding-83`: `install.sh` prints the proxy configs
for a proxy on another machine too (83, Q508); `https-modes` checks a trusted proxy's client on a real bridge (Q509).

**Done when:** every row of that checklist is run and recorded in TESTING.md with what was found and fixed.

### M7-05 · Documentation
**Status:** in progress (feat/m7-05-docs, PR #218): row 1, a fresh install from the README alone, on the next rc (Q545)
**Depends on:** M7-03

README rewritten for v0.2 (concepts, install modes, Agents, Source Server, proxies, security model, upgrade note:
reinstall from v0.1), TESTING.md, ROADMAP.md, SECURITY.md (trust boundaries), ADRs final, screenshots. The Agent's
support table (Q61: Agents on Debian/Ubuntu, amd64 and arm64; the RHEL family after v0.2; macOS for development only), the
work dir in RAM vs on disk (where decrypted secrets live, what a reboot does, Q19/Q59) and the file modes of decrypted
secrets per engine (Q58) get their own section, from the draft user-ids.md (now the README's [Engines, users and files](../../../README.md#engines-users-and-files)): rootful vs rootless,
who owns which files, data folders and `chown`, the "user 1000" convention, choosing an engine.

Found on 2026-11-23: the security model says plainly that access to a rootful Docker socket is root on that Host. The
Agent runs as `omegacd-agent`/`omegacd`, never root (Q236, Q242), but in the docker group it can start a privileged
container, as any deploy tool using the socket can. So a compromised Agent or Control Plane controls its rootful Hosts.
Rootless Docker or Podman keep it to the Agent's own user; README, SECURITY.md and the engine choice say so.

**Done when:** a new user installs from the README alone (the v0.1 checklist's test 6, redone).

### M7-06 · RHEL-family test matrix
**Status:** deferred: after v0.2 (Q61, 2026-11-08; ROADMAP)
**Depends on:** M6-07

`test/linux.sh` gets Rocky and Fedora machines next to Ubuntu, arm64 and amd64, with the same tests and engines, and a
Rocky VM with SELinux enforcing (OrbStack's kernel has no SELinux policy; a Lima VM locally, KVM in CI). A first
version was built during M2 and removed when v0.2 narrowed to Debian/Ubuntu (kept only on the maintainer's local branch
`archive/rhel-test-machines`). What it taught:
- Docker CE comes from Docker's dnf repository; `age` isn't packaged (not even in EPEL), so it and `sops` come from
  their releases, and checks for them go by path: sudo's `secure_path` on RHEL lacks `/usr/local/bin`.
- SELinux: Docker needs `"selinux-enabled": true`; the VM's own rootless Podman confines containers by default. Tests
  that mount a user's own folder need `:z` like a real stack would; containers that mount the Docker socket need
  `label=disable` (never relabel the socket).
- Emulated amd64 (Rosetta) Rocky had its Docker daemon hang twice in a day: prefer native machines or CI runners for
  amd64.

**Done when:** `make test-linux` is green on Ubuntu, Rocky and Fedora on both architectures, and the SELinux
enforcing suite is green on a RHEL-family VM.

### M7-07 · Forgejo becomes primary
**Status:** todo
**Depends on:** M7-05

The project moves from GitHub to the maintainer's Forgejo, where CI runs on the maintainer's own runners. Until then Forgejo is a
pull mirror of GitHub (every 10 minutes, Actions off). The switch:
- **Migrate once** with Forgejo's GitHub migration: issues, PRs, comments, labels, milestones, releases; the mirror
  is replaced.
- **CI on Forgejo Actions** with the maintainer's runners, labelled by need: `ubuntu-24.04-amd64`,
  `ubuntu-24.04-arm64`, `debian-13-amd64`, `debian-13-arm64` (host jobs, one at a time: the gate), and `docker` for
  light container jobs (web UI, secret scan); jobs from others' pull requests only after approval. This is how Debian
  and pull requests from people who don't run the gate get tested in CI (Q344, M7-02's open question).
- **Releases stay public** while the source may become private:
  - images on Docker Hub (`obleey/omegacd`), optionally a second registry as a fallback;
  - binaries and `install.sh` from a public place, chosen then (a release-only repository, an own domain with object
    storage, or the Forgejo exposed);
  - the README, the install docs and the `readme-walkthrough` e2e follow.
- **Tooling moves over:** `create-issues.sh`, CLAUDE.md's commands and the release workflow move from `gh` to Forgejo.
- **GitHub goes private** only after the public download places exist.

**Done when:** an issue, a pull request with its CI on the maintainer's runners, and a release (image pulled from Docker
Hub, binary and install script downloaded by someone not logged in) all work on Forgejo alone.

### M7-08 · Security review before the release
**Status:** todo
**Depends on:** M7-05

Until now, OmegaCD's security rests on tests written against our own decisions; nobody has looked at it from the
outside. Before v0.2 is released, a review by someone other than its authors (a person, or at least a separate review
pass with a fresh context), against SECURITY.md's trust boundaries:
- **Authentication:** login and sessions, API tokens, the first admin password and its reset, CSRF (`X-Requested-With`),
  login throttling, cookies behind a proxy. (Found in M7-04 and fixed in M7-04's rc.2 PR: a failed login and a
  refused webhook are logged, Q372, Q373.)
- **The Agent protocol:** enrollment, invites and fingerprints, approval, signing keys, what a Control Plane can make an
  Agent do and what an Agent can make a Control Plane believe; the Source Server's mTLS.
- **Secrets:** the Host Key, people's keys and the key list, decryption on the Host only, the work dir's file modes, no
  secret in logs, API or UI; repository and registry credentials sealed at rest.
- **Engine access:** the Docker socket (M7-05's note), bind mounts and paths from Git (`../`, symlinks, absolute paths),
  `omegacd import` reading the Host.
  Found in M7-05 (Q546, issue #217): a compromised Control Plane can deploy a container that bind-mounts the Agent's
  state dir and reads its Host Key, on every engine; the review chose the mitigation and #217 built it: what an
  Application may use beyond its own folder is the Host's `agent.allow` (Q568).
- **Supply chain:** dependencies (`govulncheck`, `pnpm audit`), the image and its base, the release's checksums,
  `install.sh`.

Each finding becomes a ticket, or is recorded as accepted with its reason in decisions.md.

**Done when:** the review's report is in `docs/v0.2/security-review.md`, every finding high or above is fixed with a test,
and the rest are fixed or accepted in decisions.md.

### M7-09 · Ownership of Compose projects
**Status:** done (2026-11-24, PR #176)
**Depends on:** M7-01

Found on 2026-11-24: an Agent takes a Compose project as its own when its containers carry any OmegaCD's label. The e2e
walkthrough's throwaway OmegaCD, on the same Docker as a demo OmegaCD, deployed an Application `whoami` over the demo's
and its delete removed the demo's container. Two OmegaCDs on one engine (staging beside production, a trial install),
or two Hosts of one whose Agents share an engine, would do the same in production, and a delete with volumes would
remove the other's data.

Every container, volume and network the Agent creates for a project gets `dev.omegacd.owner=<Control Plane ID>` (Q341:
128 random bits made once and kept in the Control Plane's database, never changed; it survives a Host enrolling again,
Q289, and a Host's rename). A project
with another owner is never synced, self-healed or deleted, the refusal naming the owner; `--forget` still works; a delete
with volumes and Prune volumes touch only this owner's volumes. Containers from before the label are the Agent's own
only if its database has the Application (then labelled at the next Sync), otherwise refused unless `adopt: true`.

An Agent belongs to the first Control Plane that approves it (Q340): another one, with another ID, is refused before
the Agent enrolls, both sides saying why; only a reinstall with an empty state dir moves it.

**Decisions:** Q335–Q342 (2026-11-24).

**Done when:** integration tests with two Agents on one engine and the same Application name pass on every engine of
the matrix (the second refused; the first's containers and volume untouched by the second's Sync, Self-Heal and delete
with volumes; adopt taking over on purpose); an e2e test runs two OmegaCDs on one Docker with the same Application name
and the first's app keeps running with its data; an Agent approved by one Control Plane refuses a second one, whose
invite stays unused; the README says how two OmegaCDs share a Host and what binds an Agent to its OmegaCD.

### M7-10 · Settings in one file
**Status:** done (2026-12-13, PR #189)
**Depends on:** M7-04's rc.2 fixes (#183) · before M7-05 (Q393)

OmegaCD's settings, about 25 `OMEGACD_*` variables across the Control Plane, the Source Server and the Agent, lived in
`.env`, `agent.env`, `omegacd.env` or a systemd drop-in depending on the install; M7-04's finding 17 showed the Compose
install couldn't even pass them. They move into one YAML file, `omegacd.yaml`, a section per process; the env files
are dropped before v0.2.0, an older install's moved into the file once (Q395). `omegacd config example` prints the
whole file commented (Q396), `omegacd config show` the settings in effect. With it, the Agent's Compose file becomes
`deploy/compose.agent.yaml` (Q397), the .deb runs a standalone Source Server (Q398, finding 32), `install.sh`
colors its output on a terminal (Q399), and the Control Plane listens on loopback only (Q400, finding 33): `install.sh`
sets up HTTPS for a domain given, or prints the SSH tunnel to reach it (Q401, Q402); Add Host starts with the
configured public address and warns of a tunnel's (Q403, finding 34).

**Decisions:** Q389–Q403 (2026-12-12 – 2026-12-13).

**Done when:** every process reads its section, with the environment overriding; the mode check, unknown keys,
`config show` and `config example` tested, README → Configuration's tables checked against the code's; `install.sh`
(full and agent, .deb and container) writes the file and moves an older install's env files into it; the .deb's
Source Server runs standalone; nothing listens on a non-loopback port 8080 after a plain install, Compose's or the
.deb's; `import` converts the file to `omegacd.sops.yaml`; unit, integration and e2e
(deploy-compose, systemd, import) cover it; the gate is green.

### M7-11 · Sync Policy from the CLI (app set)
**Status:** done (2026-12-15)
**Depends on:** M7-10

Found on 2026-12-13 in the real-world run (#62): the CLI can't change an Application's Sync Policy. Turning on
Self-Heal for `hello` (created by hand) was possible only in the UI. `app create` sets the policy, nothing changes it
afterwards; a Child Application's policy lives in its definitions file in Git, so this is for Applications created by
hand. `omegacd app set NAME [--auto-sync[=false]] [--self-heal[=false]] [--prune[=false]] [--prune-volumes[=false]]`,
the same rules as the UI (Self-Heal requires Auto-Sync; Prune volumes requires Prune); a Child Application refused,
naming its App of Apps and its definitions file.

**Decisions:** Q421–Q425 (2026-12-13, on #186).

**Done when:** unit and e2e tests for each flag and each refusal; `app get` shows the policy; the README's CLI table lists
`app set`.

### M7-12 · HTTPS and proxies on real networks
**Status:** done (2026-12-18, PR #200); the homelab rows (Q410) on rc.9, 2026-12-20 (TESTING.md 17a–d, PR #204)
**Depends on:** M7-10

Internal DNS, a company's own proxy, a homelab without inbound ports (Q404–Q420, Q426, Q427, Q481–Q483; issue #187):
- **Caddy's certificate** (`OMEGACD_TLS`, Q405): `public` (Let's Encrypt over 80/443, or `OMEGACD_ACME_CA`),
  `cloudflare-dns` (the release's `omegacd-caddy`, Q406), `internal` (Caddy's CA as `ca.pem`), `files` (read where they
  are, a reload after renewal, Q420); install.sh checks each with its own hints (Q409).
- **A private CA** (Q407, Q482): its fingerprint in `controlPlane.caFingerprint`, Add Host and `host add` naming
  `ca.pem` for the Agent, `install.sh agent` putting it where the Agent reads it, `compose.agent-ca.yaml`.
- **A proxy of yours** (`OMEGACD_PROXY=external`, Q411–Q414): on another machine (a private address bound, the proxy's
  trusted, Q418), installed on this one (`proxy/host.yaml`, the network's gateway trusted), in a container
  (`proxy/external.yaml`, its network joined); **none**: an SSH tunnel, or plain http on a private address (Q426).
- **Plain http only where private** (Q427, Q481): checked by the Control Plane at its start, Compose's published address
  in its container; an untrusted `X-Forwarded-For` logged once (Q415).
- README: each mode and placement, configs for nginx, Caddy, Traefik, Nginx Proxy Manager and HAProxy, Cloudflare
  Tunnel (Q408, Q416, Q419); e2e `https-modes`.

### M7-13 · UI sessions: idle logout and a maximum lifetime
**Status:** done (2026-12-15)
**Depends on:** M7-04's findings 36–43 PR
**Issue:** [#190](https://github.com/obleey/omegacd/issues/190)

An open UI never logged out: every background poll slid its session. A UI session now ends after 30 minutes without
a user action (Q429, `controlPlane.sessionIdle`) and 12 hours after its login in any case (Q430,
`controlPlane.sessionMax`); API tokens keep their own expiry.

**Done when:** unit tests for the sliding only on user actions, the idle end and the maximum lifetime; an e2e test
where polling alone doesn't keep a session and an idle one gets a 401 (the UI's login page); both settings in README →
Configuration.
