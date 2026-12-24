# v0.2 design decisions

The design review of [the original specification](original-spec.md), 2026-11-06. Each line is a question that
was put and the decision taken; [architecture.md](architecture.md) is the result. When something here changes,
change it here first.

## Scope and releases

- **Q1** No v0.1.0 release now; v0.2 is the redesign.
- **Q8** v0.1.0 is its own release from its own codebase; v0.2 breaks; 0.1.x gets fixes only. Both are released together.
- **Q18** No compatibility: no migration of v0.1's database, Hosts or work dirs; push and legacy code are deleted.
- **Q54** `release-0.1` branch for fixes (created from rc.10); v0.2 is built on `main`, one PR per ticket or
  milestone. Issue #9 (import and `../` references) stays unfixed in 0.1.

## Model

- **Q2** Pull-based like Argo; rootless Docker and non-root docker-group users must work.
- **Q9** One model: every Host runs an Agent; push (SSH/TLS) goes away; the Control Plane's machine runs one too,
  enrolled like any Host (Q104).
- **Q3** The Agent runs Compose itself; the Control Plane never talks to a Host's engine.
- **Q23** The Agent computes Live State, Diff, Health and drift and streams them; the Control Plane derives Sync Status and keeps History.
- **Q6** The Control Plane is reachable by Agents (public behind a proxy, or a private network); Agents only dial out.
- **Q7** Names: Host, Agent, Control Plane; **Q17** Source Server (not repo server).

## Secrets

- **Q4** Agent Hosts decrypt only on the Agent, with a Host Key born there (supersedes ADR 0002).
- **Q11/Q19** The Agent caches ciphertext only, decrypts in memory, and writes plaintext only to the app's folder in
  its configured work dir (RAM or disk); in-place file writes, not wipe-and-copy.
- **Q29** Secret sources plug in on the Agent; their credentials stay in the Agent's configuration; v0.2 ships
  SOPS+age. KeePass, 1Password, LastPass, Vault, OpenBao, Ansible Vault come later as paid features. Everything
  around secrets is per source, not SOPS-shaped: the Agent's `SecretSource`, the repository helper (M6-08), the
  "can't decrypt" report (M5-08).

## Source Server

- **Q5** A standalone component: isolation and rendering matter.
- **Q12** It builds the Desired State with secrets still encrypted: fetch, validate, render what needs no secret,
  package; the Agent decrypts and does the final Compose render.
- **Q13** It owns Git credentials and Git access; no database, keys or Docker; only the Control Plane may call it.
- **Q14** Agents get payloads through the Control Plane, never from the Source Server.
- **Q15** In-process by default, standalone with one setting; docs recommend standalone for production.
- **Q40** Credentials are passed through the Control Plane and stored sealed by the Source Server; Settings shows
  its status; the repository access check asks it.
- **Q45** Control Plane ↔ Source Server: gRPC with mTLS, certificates generated at install.
- **Q46** Polling, webhooks and App of Apps definitions all go through it.
- **Q31** The Control Plane keeps every payload it delivered; only new Revisions wait for the Source Server.

## Connection

- **Q16/Q20** One Agent-initiated WebSocket for everything (signals, payloads, status, logs); no separate HTTPS
  payload download. Argo's agent does the same (gRPC with a WebSocket fallback).
- **Q27** Protobuf messages now, gRPC transport later; content-addressed cache; only missing files travel.
- **Q22** Enrollment: single-use invite → the Agent generates an ed25519 signing key and its age Host Key →
  registers them; every connection signs a fresh challenge; no access/refresh tokens; revoke = delete the Host.
- **Q28** Extra layers: admin approval comparing the key fingerprint; a second live connection with the same key
  locks the Host; keys stored owner-only (optionally sealed with systemd-creds/TPM); one-click rotation and
  revocation; optional IP allowlist. No passphrase (it would break unattended restarts).
- **Q41** Protocol version handshake; Agents one minor behind supported; older refused, apps keep running; "Agent
  outdated" in the UI; self-update later.
- **Q51** Reverse proxies everywhere: WebSocket through any proxy, signed challenge works behind TLS termination,
  30 s pings, Source Server mTLS needs TLS passthrough, WebSocket stays as the fallback once gRPC exists, IP
  allowlist via trusted proxies, docs with Caddy/Traefik/nginx examples.
- **Q73** (2026-11-08, design check before M3) An invite is valid for one hour and once; a new one is a click away.
- **Q74** Every new Host is approved by the admin comparing the fingerprint; no auto-approve, the Control Plane's own
  machine included (Q104).
- **Q75** A Host locked by a second connection with its key shows both connections (address, time) with two actions:
  unlock (a harmless cause, such as a cloned VM now gone) or revoke and add again (a key that may be stolen). Its
  Applications keep running meanwhile.
- **Q76** Key rotation is by hand, one click per Host; automatic rotation is later (roadmap).
- **Q77** In v0.2 keys are owner-only files (0600); sealing them with systemd-creds or a TPM is after v0.2 (roadmap):
  it needs testing per platform, and the test servers have no TPM. Q28's "optionally sealed" moves there.
- **Q78** The Agent sends its checksums (resync) on every connect and every 5 minutes, not configurable in v0.2: the
  safety net for lost signals, which carry changes at once.

## Agent

- **Q10** Native systemd service (user unit for rootless, system unit with a docker-group user) and, **Q21**, a
  container image with `deploy/agent.yaml` (socket, path parity enforced, rootless sockets); never root by default.
- **Q24** No data loss: offline, the Agent keeps apps as deployed, restores after reboot from its cache, self-heals,
  never deploys new things, reports on reconnect.
- **Q25** Offline rollback `omegacd agent rollback` to cached Revisions, reported on reconnect, Auto-Sync turned off.
- **Q32** Cache keeps the last 10 Revisions per app (configurable); online Rollback reaches all of History.
- **Q48** The Agent keeps a small SQLite database; the work-dir ownership rules move to it.
- **Q57** (2026-11-06) An Application may name its own work dir (`workDir:`, absolute); empty means the Host's
  (`OMEGACD_AGENT_WORKDIR`), as before. The Agent writes only under roots its own configuration allows
  (`OMEGACD_AGENT_WORKDIR_ALLOW`, plus the Host's work dir), so Git or a breached Control Plane can't aim it at
  `/etc`; ownership rules and path parity hold in every root. A Child Application sets its own, like `host:`; an App
  of Apps deploys nothing and passes no defaults to its children.
- **Q58** (2026-11-06) Decrypted files are owned by the Agent's user, mode `0600`: no one else on the Host reads them,
  and containers running as root (rootful) or as the Agent's user (rootless) do. For images that read a secret file
  as a non-root user, `OMEGACD_AGENT_SECRET_GROUP=<gid>` makes them `0640` with that group, and the service joins it
  with `group_add:` (rootless engines show the Agent's user and group as root inside containers: `group_add: ["0"]`,
  verified on rootless Docker). Later: owner and mode per file, declared in Git next to the encrypted file. On macOS, Docker
  Desktop and OrbStack share host folders ignoring owner and mode: there any container reads them (Linux Hosts don't).
- **Q59** (2026-11-06) Plaintext stays in RAM, also across reboots with rootful Docker. After a reboot Docker restarts
  containers with a restart policy before the Agent runs, and creates their missing bind-mount sources as empty
  root-owned directories a non-root Agent can't replace. So the restore is split: the files (from the cache, decrypted)
  and then Compose. A native Agent writes the files before Docker starts (`omegacd agent restore --files`, a systemd
  unit ordered `Before=docker.service`); a containerised Agent, which starts after Docker, removes those placeholders
  through Docker with a short-lived container of its own image (local, so offline is fine; empty directories only, never
  files) and then writes the files. Rootless engines need neither. Anything left over is reported with the fix.
- **Q60** (2026-11-07; **deferred to after v0.2** on 2026-11-08, see Q61) RHEL-family Hosts (RHEL, Rocky, Alma 9+,
  Fedora), with their defaults: SELinux **enforcing**, Podman (rootless) or Docker CE, dnf, firewalld. Containers read bind-mounted
  files there only with the `container_file_t` label: the Agent adds the **`z`** option (shared label: services of a
  project may mount the same file; `Z`, private to one container, would break that) to every bind mount whose source
  is inside the app's own folder, as Docker, Podman and Red Hat document. It never relabels anything else: absolute
  paths (the user's data) keep their labels, `:z` there is the user's choice; relabelling system paths can break the
  Host. `z` is a no-op without SELinux, so it's the same on every Host. Rejected: a `semanage fcontext` rule at install
  (for fixed package paths, fragile for folders the Agent creates and moves), `chcon` (undone by a relabel). Also
  planned then: `label=disable` on the Agent's helper containers (reclaim, import) and on containers that mount the
  Docker socket. A Rocky 9 VM with SELinux enforcing proved all of it during M2; with the narrowed scope (Q61) none of
  it is in v0.2 (code nobody can test on Debian/Ubuntu doesn't stay): it comes back with the RHEL family, M7-06 keeps
  what the VM taught.
- **Q61** (2026-11-07, narrowed 2026-11-08) Workloads run on Linux: in v0.2 Agents (Hosts) are supported on
  **Debian/Ubuntu, amd64 and arm64**, tested before every push on Debian 13 and Ubuntu 24.04, both architectures (real servers), with
  the same tests (`make test-linux`): v0.2 is the MVP. The RHEL family (Q60) follows
  after v0.2 (M6-07, M7-06 deferred): an emulated Rocky machine's Docker hung twice in a day and the gate grew past an
  hour, for Hosts no one runs yet; the SELinux handling and the test machines go with it. macOS is for development only: the CLI, a local Control Plane, trying an
  Agent; an Agent there warns at start (file sharing ignores owners and modes, so containers can read decrypted
  secrets; no systemd).
- **Q62** (2026-11-07) Logging everywhere, done early (M2-10) so it helps find bugs while v0.2 is built: every persona
  (Control Plane, Source Server, Agent, CLI) logs through `log/slog` with levels **error** (something failed, with
  what to do), **warn**, **info** (what happened: a Sync, a restore, a connection) and **debug** (the why: decisions
  like "kept container, same config hash and image", inputs, timings). `OMEGACD_LOG_LEVEL` (default info) and
  `OMEGACD_LOG_FORMAT` (text, json). Every entry carries `component` and, where they apply, `app`, `host`, `revision`,
  `op` (the Sync Operation), so one Sync can be followed across Control Plane, Source Server and Agent. **Secrets are
  never logged**, at any level (a test injects known secrets and scans every log line); URLs are logged redacted, and
  the logger replaces any value whose key names a secret (password, token, …) as a safety net. One exception, on
  purpose (user's choice, 2026-11-08): the admin password generated at first start without `OMEGACD_ADMIN_PASSWORD`,
  logged once and changed at first login. (Gone with Q300: the first password is in a file, the log says only where.)
  The CLI reads the same settings with `warn` as its default: it talks to people (at `debug` it shows its API calls).
- **Q47** `import` goes only through the Agent (`--host NAME`); no SSH path.
- **Q34/Q52** Talks to any Docker-compatible socket; Podman rootless is in v0.2's test matrix; engine badges everywhere.

## Control Plane

- **Q26/Q35** (superseded by Q104: no built-in Agent) Built-in Agent only in a full install; `OMEGACD_BUILTIN_AGENT=auto|true|false`, auto = on when a
  Docker-compatible socket is reachable and not in Kubernetes (`KUBERNETES_SERVICE_HOST`).
- **Q30** Disaster recovery: from backup, Agents reconnect; from nothing, re-enroll, apps show as "on the Host, not
  managed" and the App of Apps takes them over by name without redeploying unchanged ones.
- **Q36** History kept forever by default, optional retention.
- **Q38** Offline Hosts: last known state with a timestamp; Syncs queued until reconnect, a newer one replaces a queued one.
- **Q49** One admin in v0.2; GitHub SSO and roles in v0.3 (paid tiers).

## UI

- **Q37/Q43/Q53** Hosts are named when added (Git references them by name); cards show name and hostname; renaming
  only while no Application uses the Host.
- **Q37** Add Host flow with install commands, live wait, fingerprint approval; Host cards with status, versions,
  engine, rootless, keys and actions.
- **Q39** Badges: engine, Host offline, rolled back on the Host, queued Sync, Agent outdated.
- **Q42/Q44** Logs over the WebSocket; the web terminal is v0.3 and paid.

## Work plan

- **Q50** Done means: unit + integration with a real Agent against dind (rootful and rootless) + Podman rootless +
  `test/e2e` ported + chaos tests (kill Control Plane mid-Sync, kill Source Server, offline reboot, restore from
  backup and from nothing) + a real-world run (VPS and a Host behind NAT).
- **Q55** Milestones in order: 1 Foundations, 2 Agent core, 3 Connection, 4 Control Plane in pull mode, 5 UI,
  6 Install and import, 7 Hardening, 8 UI polish (then release).
- **Q56** ADRs 0003–0006 record the four hard-to-reverse decisions.

## Later features (design check before M3, 2026-11-08)

The roadmap's items after v0.2, decided where they shape what M3 and M4 build: the protocol, who runs what, where it
is declared. Their details (syntax, UI, messages) are decided when each is built.

- **Q63** Only what is hard to change later is decided now. Protobuf fields are additive: none is reserved for these.
- **Q64** **Sync hooks** run **on the Agent**, so offline too, and are declared in the **Application definition**
  (API, CLI, UI, App of Apps), not in `compose.yaml`: Compose stays plain Compose, and one Compose folder deployed
  twice (staging, prod) can have different hooks. A hook names a service of the project and a command, and runs as a
  one-shot of that service (as `docker compose run --rm SERVICE CMD`: its image, environment, volumes, network), e.g.
  `preSync: [{service: db, run: [sh, -c, "pg_dump … > /backup/…"]}]`. They travel to the Agent as a field of the
  Desired State, stored with the Application, so an `omegacd agent rollback` runs the ones it last got. They run **only
  on a Sync or a Rollback**, never on a restore after a reboot, a Self-Heal or as init services (M2-11, which run on
  every `up`). Order: pre-sync hooks, init services, the new containers, Healthy, post-sync hooks. A failing pre-sync
  hook stops the Sync before anything changed; a failing post-sync hook makes it "Succeeded with warnings" (the new
  version runs); post-sync hooks run only once the Application is Healthy. What a hook does is the Application's
  developers' responsibility; OmegaCD guarantees when it runs and what a failure does.
- **Q65** **Rollback reverts code, not data.** Code is what Git holds for the Application: its Compose files, the files
  beside them, its encrypted secrets, and so the image versions the Compose files name. Data is what the Application
  wrote while running: named volumes, absolute data folders, a database's content and schema. OmegaCD never reverts
  data: a Rollback deploys the older Revision, whose migrations change nothing on a newer schema. The docs say so and recommend backward-compatible
  migrations (expand/contract: the previous version runs on the new schema); the safety net is a pre-sync backup
  hook, which also runs before a Rollback, so there is a backup from just before every change. Down migrations or
  restoring a backup are a person's deliberate step (`docker compose run --rm …`); an explicit restore hook is an idea
  for the roadmap, not automatic.
- **Q66** **Order between Child Applications** (`dependsOn`): the **Control Plane** orchestrates, the one that sees every
  Host: a child is synced once those it depends on report Synced and Healthy; one on an offline Host makes its
  dependents wait, shown ("waiting for prod-1"), like queued Syncs (Q38). The Agents' reports already carry this.
- **Q67** **Restart unhealthy containers** is Self-Heal **on the Agent**, offline too; its setting is a field of the
  Desired State.
- **Q68** **Image updater**: the **Source Server** commits the tag bump, with an optional, separate **write** credential
  per repository used only for it; read-only stays the default (Q13, Q40). Neither the Control Plane nor an Agent
  ever gets write access to Git.
- **Q69** **Follow the latest Git tag**: `targetRevision` may be a semver range (`~1.4`, `v1.*`), resolved by the
  Source Server to the newest matching tag; a pushed tag refreshes through webhooks or polling. The Source Server's
  interface keeps a Revision as a string (M1).
- **Q70** **ApplicationSet**: the **Source Server** expands generators, like App of Apps definitions (Q46); for a Host
  generator the Control Plane passes the Hosts in with the render. The Source Server never calls the Control Plane.
- **Q71** **Notifications** come from the **Control Plane**, from the Agents' reports; what failed while a Host was
  offline arrives in its outbox and is notified once, on reconnect, with the time it happened and that the Host was
  offline. Agents never notify (no credentials on Hosts).
- **Q72** SSO, RBAC, ApplicationSet's UI, Swarm and self-upgrade touch only the Control Plane: nothing in M3. Agent
  self-update stays later (Q41).

## Control Plane in pull mode (design check before M4, 2026-11-09)

- **Q79** M3-06 (resync, outbox drain) moves after M4-01 and depends on it: it heals real Syncs and drains real Sync
  Operations, end to end through the binary, instead of stand-ins.
- **Q80** Agents sit behind the controller's existing engine seam (`domain.Engine`): the controller and its tests stay.
  Push Hosts (SSH/TLS) and Agent Hosts coexist, chosen per Host, until M4-05 deletes push; `local` uses the Docker
  socket until M4-05 deletes it (Q104). M4-01 refined it: a Sync to an Agent Host branches right after Render, since
  the engine seam works on a folder the Control Plane writes and decrypts; the files go to the Agent as rendered,
  secrets still encrypted. Diff, Live State, logs and resources stay behind the seam until M4-02 moves them.
- **Q81** A Sync to an offline Host is a Sync Operation "Waiting for Host", kept in the database (it survives a Control
  Plane restart). No separate queue: on reconnect the resync (M3-06) finds the difference and delivers it. A newer
  Sync supersedes a waiting one (Q38). So does a rollback run on the Host (Q25), reported from its outbox (M3-06): the
  later, deliberate act; the waiting Sync would undo it on reconnect.
- **Q82** Self-Heal always runs on the Agent, online too; the Control Plane no longer self-heals and records the
  Agent's reports as Sync Operations with trigger `self-heal`. One implementation, faster, the same History.
- **Q83** Deleting an Application goes through the Agent with a new `RemoveApp` message (delete volumes, keep
  containers), so `app delete`, `--volumes` and `--cascade=false` keep their meaning. To an offline Host it waits like
  a Sync: the Application shows "Deleting, waiting for Host" and leaves the Control Plane only once its Agent confirms.
- **Q84** Registry credentials stay on the Control Plane (Settings unchanged).
- **Q85** The Agent asks for a registry's credentials when it is about to pull from it (image names may come from an
  encrypted `.env` only the Agent reads); the Control Plane answers only for Hosts it serves an Application to.
- **Q86** No plaintext anywhere: the answer is age-encrypted to the Host's Host Key (its public half from enrollment),
  so it is ciphertext on the wire whatever the transport or proxy; sealed at rest on the Control Plane; on the Agent
  decrypted in memory for that pull only, never written; never in any log.
- **Q87** Live Sync progress (pulling, creating, started, …) is streamed by the Agent in a new message, so the UI's
  live progress view keeps working.
- **Q88** (superseded by Q104) The built-in Agent's Host is `local` (the Control Plane's machine, today's name and default); its state dir
  is in the Control Plane's data dir, its work dir `OMEGACD_WORKDIR`.
- **Q89** (superseded by Q104) The built-in Agent may run as the Control Plane's user, root included (the image runs as root today), with a
  warning: it holds the Docker socket anyway. M6-02 makes the image run as a non-root user in the socket's group.
- **Q90** After M4-05's fresh schema, the Control Plane refuses a v0.1 database with a message (export the Application
  definitions with v0.1's `app export`, then reinstall) and leaves the file untouched (Q18).
- **Q91** Resync never deletes: Applications on a Host the Control Plane doesn't know are "on the Host, not managed"
  (Q30) and keep running; only `RemoveApp` removes anything from a Host.
- **Q92** `app delete --forget` (and the UI's delete dialog) removes an Application whose Host is gone for good from
  the Control Plane only, after a confirmation that its containers, if any still exist, are left alone.
- **Q93** A Sync whose connection drops finishes on the Agent, and its result arrives through the outbox on reconnect;
  meanwhile it shows "Running, Host disconnected", never failed.
- **Q94** M4-01 is split: M4-01 Sync through Agents (files, blob transfer, Sync Operations, waiting for the Host,
  Rollback, Self-Heal reports, Q95); new M4-08 deletes through Agents (Q83, Q92), registry credentials on request (Q85,
  Q86), live progress (Q87). Order: M4-01, M3-06, M4-08, M4-02, then the rest of M4.
- **Q95** The Agent trusts a Control Plane only over TLS: it refuses `http://` except on loopback (`localhost`,
  `127.0.0.1`, `::1`: development and the built-in Agent), since over plain HTTP anyone in between could pose as the
  Control Plane and deploy to the Host; the Agent's signature proves the Agent, only TLS proves the Control Plane.
  `OMEGACD_AGENT_CA_FILE` trusts a private CA. Part of M4-01, the first ticket where the Control Plane sends what
  deploys.

## Coverage (2026-11-09)

- **Q96** Coverage is **100% of all reachable code, existing code included**, measured combined: unit, integration
  and e2e (the binary built with `go build -cover`, its coverage collected while the e2e scripts drive it), generated
  protobuf code excluded. A line no test can reach (an error that can't happen, such as encoding a fixed struct into
  memory or a healthy SQLite transaction failing) is marked in the code with a comment `coverage: unreachable, <reason>`
  on its block's first line (M4-09: a marker moves with the code and is reviewed with it, where a list of line numbers
  would go stale); any other uncovered line fails CI. No fault-injection hooks are added to production code just to reach
  such lines. M4-09 builds the measurement and the CI check (at first: a PR's changed lines, and no drop in total);
  M4-10 brings the existing code to 100%, after which CI checks all of it. (Refined the same day: first only new code
  was required; the user wants all code.)

## v0.1 (2026-11-09)

- **Q97** v0.1 is deprecated. v0.2.0 is a new OmegaCD and its first stable release; there is no v0.1.0:
  `v0.1.0-rc.10` stays v0.1's last release, marked deprecated with the `release-0.1` branch, which is frozen (no
  fixes). v0.1-only code gets no tests or features: M4-05 deletes it, and M4-10's coverage starts after that. What
  v0.1 still had to test on a real VPS moves to v0.2's real-world run (M7-04). Supersedes Q54's "fixes only" branch.

## Status from Agents (2026-11-09)

- **Q98** M4-02 is split: M4-02 has the Agent report Health, Live State, drift and resources as they change, the
  Control Plane keeping the latest report for the last-known state offline, and logs on demand; new M4-11 has the
  Agent compute the Diff of a Revision not yet deployed, staged in its work dir (RAM, Q19) and never deployed. Order:
  M4-02, M4-11, then M4-03.

## Webhook providers (2026-11-10)

- **Q99** Webhooks keep their native formats (GitHub, GitLab, Gitea/Forgejo) and add one **generic** endpoint,
  `POST /api/webhooks/generic` with `Authorization: Bearer <OMEGACD_WEBHOOK_SECRET>` and `{"repoURL": "…"}`, for any
  other caller: a CI step after a push, a script, a Git host without a format here. Bitbucket, Azure DevOps and Gogs
  get no native parser: their payloads are fixed, so they use polling or a CI step calling the generic endpoint. A
  body that isn't the provider's format answers 400 (before: 401, like a wrong signature). Part of M4-03.

## Built-in Agent (2026-11-10)

- **Q100** (superseded by Q104) The built-in Agent has its own Host Key, generated in its state dir (`<data>/agent`) like any Agent's, and
  is enrolled and approved as the Host `local` at every start, without an invite (the Control Plane made both keys
  itself). The Master Key then only seals the database and decrypts no Application's secret (Q19); secrets for
  `local` are encrypted to the built-in Agent's recipient, shown with the Host. Nothing carries over: v0.2 starts
  fresh (Q90, Q97). Part of M4-04.
- **Q101** (superseded by Q104) With the built-in Agent off (`OMEGACD_BUILTIN_AGENT=false`, or auto without an engine or in Kubernetes),
  `local` deploys from the Control Plane as before until M4-05 deletes that path and `OMEGACD_LOCAL_HOST` with it;
  from then on, off means there is no `local` Host. M4-04 only adds.
- **Q102** `adopt` may be changed on an existing Application. An Agent checks for a hand-started project of the same
  name at its first deploy of the Application, not at create (the Control Plane can't look at the Host), so a refused
  first Sync is answered by setting adopt and syncing again; once the Agent has deployed it, adopt changes nothing.
  Before: create-only, the old path refusing at create.
- **Q103** One machine, one Agent, one Host. The machine is provisioned with its engine (rootful Docker, rootless
  Docker or Podman) and its Agent uses that one: `DOCKER_HOST` when set (checked at start), otherwise the first socket
  found of rootful Docker, rootless Docker, rootless Podman and rootful Podman, the log naming it and any others. Several
  Agents on one machine are not supported.

## No built-in Agent (2026-11-11)

- **Q104** No built-in Agent: the Control Plane's machine is a Host like any other, with an `omegacd agent` installed
  beside the Control Plane and enrolled with an invite under the name the admin gives it; `omegacd server` never talks
  to a container engine. Every Application names its Host (`host:`): there is no default Host and no Host `local`
  (M4-05 deletes them with `OMEGACD_LOCAL_HOST` and the Control Plane's own deploy path). `install.sh full` installs
  the Control Plane and Source Server only; an Agent on the same machine is installed and enrolled with `install.sh
  agent`, as on any Host. Why: the Control Plane serves the UI and API and should not hold the engine's socket, which
  is root on the machine (Q89 only warned); one enrollment and one code path, without `local`'s special cases (M4-04
  found one: the built-in Agent turned off left `local` waiting for it); nothing to switch off in Kubernetes; and
  OmegaCD manages its own Control Plane as an Application on that Agent, which an Agent inside the server could not
  (a Sync of its own project would restart it mid-deploy). If the Control Plane restarts during that Sync, the Agent
  finishes it and reports it on reconnect (M3-06). An Agent refuses only its own Compose project (M4-05).
  Supersedes the built-in Agent of Q9, Q26/Q35, Q74, Q88, Q89, Q100 and Q101, and ADR 0003's consequence. M4-04 keeps
  what every Agent needs (Q102, Q103) and runs the e2e scripts through an enrolled Agent.

## Before M4-05: deleting push (2026-11-11)

- **Q105** A fresh v0.2 database schema, one `CREATE` instead of v0.1's migrations, with its own version marker. Any
  older database, v0.1 or v0.2 from before M4-05, is refused with Q90's message and left untouched; v0.2 is not
  released, so there is no one to migrate. The repository credentials the Control Plane kept before M1-06 go with it.
- **Q106** Git over SSH stays: the Source Server clones with a deploy key saved as a repository credential, verifying
  the server against `OMEGACD_SSH_KNOWN_HOSTS`, which is now for Git only. HTTPS tokens alone would lose deploy keys
  (GitHub has no HTTPS equivalent not tied to a person). The image's `openssh-client` goes: it served only `ssh://`
  Hosts, and go-git needs none. After v0.2 (ROADMAP), as Argo CD does: built-in host keys for the big Git providers,
  known hosts managed through the CLI and UI, and GitHub App credentials.
- **Q107** The engine package is the Agent's own: every push trace goes (SSH/TLS Hosts and their fields and settings,
  the remote file helper, the engine's `host` parameter, the Control Plane's engine path and its `Engine`,
  `OMEGACD_WORKDIR` and `OMEGACD_LOCAL_HOST`). The Control Plane reaches every Host through its Agent.
- **Q108** One public Host Key recipient per Host, the one its Agent reported at enrollment, shown with its
  `.sops.yaml` rule and used by `import`. Stored private Host Keys and `host key generate|import|remove` go (Q9).
  Rotating an Agent's Host Key, the previous one kept for decryption until files are re-encrypted, is a ticket after
  v0.2 (ROADMAP).
- **Q109** An Agent refuses only the Compose project that contains its own container (found as `SelfID` was: the
  container ID from the hostname); an Agent under systemd refuses nothing. The Control Plane's project is an
  Application like any other (Q104).
- **Q110** `local` is an ordinary Host name. M4-05 edits the README to be correct (push, `local` and the Control Plane's
  Host Keys gone; "Your first Application" installs and enrolls an Agent first), and strips the deploy files of what the
  server no longer uses (the Docker socket, the work dir, `OMEGACD_LOCAL_HOST`); the full rewrite comes with M6.
  `import --ssh` goes (Q47); `import` without it stays until M6-05. One PR, deleting the UI parts that call removed
  endpoints, with no new UI (M5 builds the Add Host flow).

## Ubuntu 26.04 (2026-11-12)

- **Q111** v0.2 is tested on Ubuntu 24.04 (and Debian 13), not 26.04: every CI job is pinned to `ubuntu-24.04`
  (`ubuntu-24.04-arm` for arm64), so a runner image change can't move the tests under us. On GitHub's 26.04 runner,
  rootless Podman couldn't remove a container's network (cause not found yet); Ubuntu 26.04 as a tested Host is after
  v0.2.0 (ROADMAP), with what M4-12 found. M4-12 is deferred.

## History and disaster recovery (design check before M4-06, 2026-11-13)

- **Q112** History is kept forever unless `OMEGACD_HISTORY_KEEP=N` (the newest N Sync Operations per Application)
  or `OMEGACD_HISTORY_MAX_AGE` (a Go duration) is set (Q36). Pruned at start and hourly, logged with how many went.
  An Application's deployed Sync Operation and its last successful one are always kept: Rollback and the deployed view
  need them.
- **Q113** M4-07's store of delivered payloads (Q31) prunes with the history, a payload going when no kept Sync
  Operation uses it.
- **Q114** `omegacd backup FILE` writes one tar (mode 0600, never over an existing file): a consistent `omegacd.db`
  (SQLite's `VACUUM INTO`, the server running) and, with the Source Server in-process, its still encrypted
  `credentials.age`. No private key is in it. Only the admin may take one (`GET /api/backup`), logged at info, never
  its contents. Restoring is documented steps, not a command: an empty data dir, `tar -xf`, the keys back in place,
  start.
- **Q115** The admin backs up the Control Plane's two keys themselves: the Master Key (`age.key`) seals only the
  registry credentials' passwords, `source.key` only the Git credentials; losing one means entering those credentials
  again. `omegacd backup` and the README say so. The Master Key is generated at the first start when missing (as
  `source.key` is), logged with its path: no `age-keygen` install step.
- **Q116** After a restore the database can be older than its Hosts. When an Agent resyncs, a Sync Operation still
  Running for one of its Applications that the Agent neither deploys now nor reported (its outbox arrives before its
  checksums) is closed as Unknown, "result unknown", logged. The Agent's resync names the Sync Operations it is
  deploying. The same closes a Sync whose Desired State was lost with a dropped connection (the hub resends one only
  within a connection), which until then stayed Running.
- **Q117** An Agent an invite enrolls clears its outbox first, logging how many reports it dropped: the Control Plane
  that enrolled it knows none of those Sync Operations (after a recovery from nothing, a report for an old op 5 would
  otherwise close a new, unrelated op 5).
- **Q118** "On the Host, not managed" (Q30, Q91): per Host, the Applications its Agent runs that the Control Plane
  doesn't know, refreshed at every resync, shown by `host list`, `host get` and the API (the UI comes with M5-02),
  never acted on.
- **Q119** An App of Apps (or anyone) creating an Application over one its Host's Agent already runs at the target
  Revision takes it over without deploying: its first Sync, finding its Agent's checksum of the deployed tree (sent with
  every resync, kept per Host) equal to the target's, sends nothing and records one Sync Operation, Succeeded, "taken
  over: its Agent already runs this Revision"; no container is touched, and history, Rollback, the deployed Revision
  and retention work as after any Sync. At another Revision it Syncs normally, Compose recreating only what changed.
  (Refined while building M4-06: first "no Sync Operation", but the Control Plane counts as deployed only what a Sync
  Operation recorded.)

## Payloads without the Source Server (design check before M4-07, 2026-11-13)

- **Q120** The Control Plane keeps each render's file list, by tree checksum (`renders` in its database): a Sync
  records the render it made, and deploys from it without rendering again. A Sync Operation an Agent ran itself
  (restore, self-heal, rollback on the Host) reports the same checksum, so it finds the render too.
- **Q121** The files themselves go in the Control Plane's own blob store (`<data>/payloads`, apart from the in-process
  Source Server's `blobs`, which it collects as a cache): before sending a Desired State it copies the ones it lacks
  from the Source Server, and a Sync whose files can't be copied fails before the Agent gets anything. Agents' blob
  requests and the Diff's compose text read that store first. With the Source Server in-process its files are stored
  twice, accepted for one code path.
- **Q122** Rollback, and a Sync that waited for an offline Host, deploy the stored render of their tree; only without
  one is the Source Server asked. An App of Apps renders through the Source Server: its children's definitions are read
  from Git.
- **Q123** A resync that shows an Application deployed (a Succeeded Sync Operation) that its Agent doesn't run, not
  being deleted and with no Sync Operation Running or Waiting, deploys its deployed Revision again from the stored
  render: trigger `restore`, whatever Auto-Sync says, "its Agent didn't run it (reinstalled?)". It restores what the
  Control Plane already deployed, nothing new.
- **Q124** With the Source Server unreachable a new Revision gets no Sync Operation: `ErrUnavailable` (HTTP 503), the
  status saying "Source Server unreachable … the deployed Revision keeps running". Polling and webhooks find it once
  it is back, Auto-Sync runs it; a manual Sync is clicked again.
- **Q125** Payloads prune with the history (Q113): hourly, after the retention, renders no Sync Operation uses, then
  blobs no render uses (an hour's grace), also with history kept forever: a deleted Application's payloads go.
- **Q126** `omegacd backup` holds the renders (in the database), not the blobs: after a restore Agents with their
  cache roll back without the Source Server; a reinstalled Agent needs it until its files are copied again.
- **Q127** A reinstalled Agent gets back on its Host by its keys: the README has the operator back up its state dir's
  `signing.key` and `host.key`, and a reinstall that puts them back is a plain reconnect, no enrollment, Encrypted
  Secrets still decrypting; its Applications come back by Q123, the files from the Control Plane's store. A Host with
  Applications whose keys are lost has no way back in v0.2 (`host add` refuses an enrolled Host, `host delete` one with
  Applications). (Found while building M4-07.)
- **Q128** A Host Key that is lost can't decrypt the Encrypted Secrets in Git: a restore fails with the Agent's
  decryption error naming the file. No code: the README says to back the key up, or to re-encrypt for the new one
  (`host key show`); M5-08 shows it in the UI.

## Coverage and no silent path (design check before M4-10, 2026-11-13)

- **Q129** M4-10 is split into sub-tickets by package, one PR each (M4-10a–e); each brings its packages to 100% and no
  silent path, the last turns on CI's 100%. 713 uncovered blocks at the start (88.0%): one PR would not be reviewable.
- **Q130** What a test reaches in a line or two is tested: a closed store, a read-only or missing folder, an existing
  fake. Marked unreachable is only what no test can reach: a statement in a transaction after an earlier one succeeded,
  `crypto/rand`, marshalling plain structs, a value just validated (Q96: no fault-injection hooks).
- **Q131** A decision that logs at debug (Q62) is a branch that changes what the system does: it skips, retries, waits,
  picks a Revision, refuses or falls back; it says why. Pure functions (parsers, formatters, validators) don't log:
  their errors say why.
- **Q132** Every Warn and Error an operator acts on (server, Source Server, Agent) has a test checking its message;
  errors only returned upward, and debug lines, are covered but not asserted.
- **Q133** At the end CI's Coverage job and `make gate` fail on every uncovered block not marked (`-all`), floor 100.
  No gate-only exceptions: a line only Debian or a gate target reaches gets a test CI's Ubuntu runners run.
- **Q134** From the review before M4-10: the Control Plane refuses a database newer than it knows, as the Agent does;
  the Application name rule lives in `domain` and the Agent refuses a Desired State, Diff or removal naming an
  Application or App of Apps against it (a Failed Sync, not a dropped connection); an unset `OMEGACD_WEBHOOK_SECRET` is
  warned about at start; `emit` logs a dropped event at debug; `omegacd import` says when it falls back to `main`; a
  `du` size it can't read is unknown, not 0; the silent `ListApps` and `AgentStatus` errors are logged or returned to a
  caller that logs. (`ListCredentials` turned out not silent: its list is in memory, and a wrong `source.key` stops the
  start.)
- **Q135** Q96 measures the Go code; the SvelteKit UI keeps its own check and tests, its coverage left to M8 if wanted.

## Source, workdir, secrets, appdef (before M4-10b, 2026-11-13)

- **Q136** The standalone Source Server logs its failed requests where every handler's error passes (`toStatus`):
  Warn for what the caller didn't cause (Git, the disk), debug for not found, invalid and already exists, which the
  Control Plane reports. Messages are already without secrets (`hide`).
- **Q137** The Control Plane's Source Server client logs a lost Invalidate at debug (the next Resolve may use a fetch
  up to `FetchCooldown` old); `domain.Source.Invalidate` keeps returning nothing.
- **Q138** Rendering logs at debug what it doesn't check: compose files that don't load without their secrets (the
  Host's render checks them) and files the plain-secret warning can't read.
- **Q139** Diff's errors name the Repository and Revisions; an error from a damaged repo cache names its folder, to
  delete. Repairing it on its own (delete, clone again) goes to M7-03.
- **Q140** Marked unreachable in these packages: `crypto/rand`, x509 and PKCS8 errors in `GenerateCerts`,
  `grpc.NewClient` (fails only on bad options), age and JSON encoding and `Sync`/`Close` after a good write in the
  credentials file, `ageKeys.Encrypt` (decrypting never calls it), `Chmod`/`Write` on a file just opened.
- **Q141** `workdir.Claim` ignores a marker it can't remove, said in a comment: it is this Application's, and the next
  Write deletes it.

## Agent, hub, engine (before M4-10c, 2026-11-17)

- **Q142** Engine failures where code calls Docker itself (`engine`; the Agent's `reclaim`, `DetectEngine`,
  `CheckPathParity`) are tested through a fault-injecting proxy in front of the real engine (`internal/enginetest`, a
  package only tests import, so `engine`, `agent` and later `importer` share it): a test-side `DOCKER_HOST`, not a hook in
  shipped code (Q96). Engine failures seen from the Agent stay on its fake engines (Q130).
- **Q143** The containerised Agent's restore after a reboot (Docker's placeholders reclaimed with the Agent's own image)
  is tested end to end in `agent-self.sh`: the app's files removed while the Agent is stopped, its container restarted
  by Docker, then the Agent started again.
- **Q144** `OutboxEntry.status_report` (3) is reserved: Status goes live since M4-02 and no Agent records one. An
  outbox entry of a kind the hub doesn't know is acknowledged and logged at Warn (an Agent is never newer than its
  Control Plane, Q41; unacknowledged it would be sent forever); a live envelope of a kind the hub or the Agent doesn't
  handle is logged at debug.
- **Q145** (not needed: a Sync's engine errors already reach its report and the Agent's "deploy failed" Error.)
- **Q146** `Engine.Status` skips a container gone between listing and inspecting it (Compose recreating a service),
  logged at debug, instead of failing: Self-Heal, status reports and Logs read it exactly then.

## Controller, api, cmd/omegacd (before M4-10d, 2026-11-17)

- **Q147** The server's, Source Server's and Agent's startup errors are tested end to end (`test/e2e/startup.sh`): the
  real binary started once per bad setting, exiting 1 with an Error line that says what to fix; `run`, `runSourceServer`
  and `runAgent` stay as they are.
- **Q148** A password over bcrypt's 72 bytes is the user's mistake, not the server's: changing to one is refused (400,
  "at most 72 bytes"), and `OMEGACD_ADMIN_PASSWORD` that long stops the server naming the setting and the limit.
- **Q149** The Agent's macOS warning is a function of the OS and the logger (`warnPlatform`), unit-tested with darwin
  and linux: the gate's Linux targets never run it.

## cli, importer, CI at 100% (before M4-10e, 2026-11-17)

- **Q150** The coverage total is over reachable code: marked statements leave it. CI's Coverage job, `make cover` and
  `make gate` run the check with `-all` alone (every reachable block covered is 100%), so `-base`, `-floor` and
  `test/coverage-floor` are deleted (this replaces Q133's floor of 100).

## UI (design check before M5, 2026-11-17)

- **Q151** Add Host (M5-01) shows the commands that work before M6: the `omegacd agent` command line `host add`
  prints, and a `docker run` of the published image with the same settings. M6-01 (`install.sh`), M6-02
  (`deploy/agent.yaml`) and M6-03 (systemd) each add their tab to the dialog; M6-03 none after all (Q247).
- **Q152** Hosts get a top-level page (cards, Add Host) next to Applications; Settings keeps credentials and API tokens.
- **Q153** The event stream carries a `host` event with the Host's view whenever it changes (enrollment, approval,
  connect and leave, the Agent's Hello, lock, unlock, rotation, allowlist, delete); the UI keeps Hosts in its live
  store like Applications.
- **Q154** A queued (Waiting) Sync Operation is cancelled with `POST /api/apps/{name}/syncs/{id}/cancel`: it finishes
  Superseded, "cancelled by admin" (Q81's phase); no new phase.
- **Q155** The Control Plane stores no logs: offline, the Logs tab says the Host is offline since when and that logs come
  from its Agent; the last known Live State, Health and Diff are shown as M4-02 and M4-11 keep them.
- **Q156** `source/v1` gains a `Status` RPC (version, the repo cache's size and Repository count, the blob cache's size),
  answered by the in-process Source Server too; an older Source Server's "unimplemented" shows as "version unknown".
- **Q157** The Agent's Hello gains `work_dir` and `work_dir_allow`: the Application form shows the Host's work dir as the
  placeholder and refuses a root outside the allowed ones with the Agent's own message; the Agent still enforces it.
- **Q158** M5's UI logic lives in pure `.ts` modules tested with `node --test`; the flows' API calls get the Go e2e;
  each PR shows screenshots of the screens it touched (light, dark, phone width). A browser test framework (Playwright)
  is reconsidered in M8 with UI coverage (Q135).
- **Q159** Add Host's `docker run` runs the Agent from the Control Plane's own image version (`:latest` for a development
  build) with the engine's socket, `/run/omegacd` mounted at the same path (Q21), its state in a named volume, and
  `OMEGACD_AGENT_ALLOW_ROOT=true`: root in a container holding the socket is root on the Host already.
- **Q160** Add Host's commands use an address field prefilled with the browser's address; opened over plain http on
  another address than localhost, the dialog warns that Agents connect over https only (Q95).

## Host cards (before M5-02, 2026-11-17)

- **Q161** The Hosts page shows one card per Host in a grid (one column on a phone), in place of M5-01's table.
- **Q162** A Host is renamed with `POST /api/settings/hosts/{name}/rename` and `omegacd host rename OLD NEW`, refused
  while an Application uses it (Q53). The Agent is found by its key, not its name; the rename drops its live
  connection, as the hub tracks connections by name, and the Agent reconnects under the new name.
- **Q163** "Agent outdated" (Q41) is decided by the Control Plane: `outdated` in the Agent's info when it is older than
  the Control Plane but still served; a development build is never outdated. `host list` shows it; M5-03's badge
  reuses it.
- **Q164** Revoke (delete) confirms in a dialog saying the Agent is cut off and enrolls again while its Applications
  keep running; Unlock confirms naming the two connections (Q75); Rotate key needs no confirmation and is enabled only
  while the Agent is connected.
- **Q165** The allowlist editor takes one address or CIDR per line, empty for any, validated by the server as
  `host allow` is; it shows the address the Agent last connected from, recorded with the Agent's info (`address`).
- **Q166** M5-02's e2e: `secrets.sh` encrypts with the `.sops.yaml` rule from `GET /api/settings/hosts/{name}/keys`
  (what the UI copies) and the secret deploys to that Host; `enrollment.sh` drives rename, rotate, unlock and the
  allowlist through the API.

## Trying M5-02 locally (2026-11-17)

- **Q167** A Sync of an App of Apps doesn't sync a Child Application that has `adopt: true` and was never synced: it
  is created and waits for its first manual Sync, after its Diff is checked (what `omegacd import` asks for). Until
  then every Sync of the App of Apps holds it back; afterwards it is synced like any other child. `autoSync: true` in
  its definition takes it over without review. Found when a Sync of the App of Apps took an imported stack over at
  once. In M6-05.
- **Q168** A **Date and time format** setting: Browser default (as before), European (`17.11.2026 18:42`, 24-hour) or
  US (`11/17/2026 6:42 PM`, 12-hour); every date and time the UI shows goes through it.
- **Q169** It is kept per browser (local storage), in a Display section of Settings: a viewer's preference, nothing on
  the server.
- **Q170** Q168 and Q169 are part of M5-02.
- **Q171** A Child Application is rolled back as any Application, as in Argo CD: an older Revision from its history,
  its Auto-Sync off. While it is rolled back, a Sync of its App of Apps neither syncs it nor turns its Auto-Sync back
  on (other settings from Git still apply); a manual Sync of the child ends the rollback. Its page says it is rolled
  back and why its App of Apps skips it. Replaces "Rollback is owned by Git" (v0.1's App of Apps), README included.
- **Q172** Q171 is its own ticket, M5-09, after M5-02; tested with Q167, as both change which children a Sync of an
  App of Apps syncs.

## Badges (before M5-03, 2026-11-17)

- **Q173** The UI works out the badges itself: each Application's Host joined with the Hosts store (loaded at start,
  kept by `host` events), and its last Sync Operation; no API change.
- **Q174** A rollback run on the Host (`omegacd agent rollback`, Q25) is recorded as the trigger `host-rollback` when
  its Agent reports it, told apart from a Rollback through the Control Plane (`rollback`); the protocol is unchanged.
  The badge "Rolled back on the Host" shows while the Application is rolled back by one.
- **Q175** The resource tree stays Application → services → containers: no Host node (tried, and dropped on review);
  the Application header right above it carries the Host's badges.
- **Q176** Engine (Docker or Podman, its version in the tooltip) shows on tiles, the Application header, list rows,
  the App of Apps' children and Host cards; Host offline, rolled back on the Host, queued Sync and
  Agent outdated only when they apply, each with a tooltip saying what to do. On Host cards the engine moves from its
  row into a badge.
- **Q177** M5-03 is the badges and their tooltips only; the offline views and cancelling a queued Sync are M5-04.
- **Q178** A Host card lists its Applications as links to them, each with a dot in its tile's color (green Synced and
  Healthy, yellow OutOfSync, red failing), under the label Applications: not status badges, which in OmegaCD always mean a status.
- **Q179** A container's uptime reads live: the Agent reports each container's start time (`State.StartedAt`, and
  `FinishedAt` for a stopped one) in the Live State (JSON, so no protocol change); the UI shows "Up 2 h 14 min" or
  "Exited (1) 5 min ago" counted from them, Docker's status line in the tooltip. An Agent that sends none shows the
  status line as before. Found in M5-03's review ("Up 3 seconds", frozen at the last report) and built in M5-03; M5-04
  adds "as of 14:05" while the Host is offline.
- **Q180** The Applications tiles view is one flat grid, as in Argo CD: an App of Apps is a tile like any other (with
  its child count), each of its children follows it as a normal tile naming it ("↳ platform", a link). No box around a
  family (a lone tile framed by a whole row when it had one child) and no section header (tried, and dropped on review).
  The list view keeps its tree with collapsing. An App of Apps' tile counts its children in its badge row, so its details
  are as many rows as any tile's, and its Host's badges are only those that need attention
  (Q181), so the grid's rows line up.
- **Q181** Where an Application names its Host (tile, list row, the App of Apps' children, the Application header) the
  Host's engine is text beside its name ("obleey-macbook · Docker 29.8.2"), not a badge: badges there only say what
  needs attention (Host offline, Agent outdated, rolled back on the Host, Sync queued), so they stand out. Host cards
  keep the engine badge. Changes Q176; the empty badge line Q180 kept goes with it.
- **Q182** A tile and a list row show a Repository by its name and path ("deploy · apps/blog"), the full URL in the
  tooltip and on the Application's page: a long URL cut off showed the part that says nothing.
- **Q183** The web UI moves from npm to pnpm, as its own ticket (M5-10): `pnpm-lock.yaml` in place of
  `package-lock.json`, pnpm from nix, and the Makefile, the Dockerfile, CI, the release workflow, CLAUDE.md and
  TESTING.md together; one package manager, never two lockfiles.

## Offline apps and queued Syncs (before M5-04, 2026-11-18)

- **Q184** An Application's view carries its Host's offline state as times, `hostOffline`, `hostOfflineSince` (when
  its Agent left) and `stateAt` (when what is shown was reported), not a sentence in `syncMessage` written in the
  server's time zone and format: the UI writes it in the viewer's chosen format (Q168), `omegacd app get` in local
  time. The UI also takes "offline" from the live Hosts, so a view not yet recomputed reads offline at once.
- **Q185** While its Host is offline an Application keeps its last known Health (Q38), dimmed, its tooltip "as of 14:05:
  Host … offline", beside the red "Host offline" badge; not Unknown as Argo CD shows.
- **Q186** A queued Sync is cancelled from the Last Sync card and its History row (no confirmation: nothing is undone)
  and with `omegacd app cancel NAME`; the store finishes it only while it still waits, so a Host coming back runs it.
- **Q187** Offline, Resources says "Last known, as of …: Host offline since …" above the tree, its services and
  containers dimmed, their uptimes "as of" the last report (Q179); the Logs tab says logs come only from the Agent.
- **Q188** The Source Server joins a Sync's log trail: the Control Plane passes the app and the Sync Operation's id with
  each call (gRPC metadata) and the Source Server's log lines carry them, so `op=…` reads through all three logs.
  In M5-05.

## Editing secrets (design check, 2026-11-18)

How people encrypt and edit the secrets a Host decrypts. A Host Key's private half never leaves its Host (Q108), so a
file encrypted for the Host alone can be opened by no person again.

- **Q189** OmegaCD keeps a list of **encryption keys**: a name and an age **public** key each, never a private one
  ("Miha's laptop: age1…"), in Settings → Encryption keys; not tied to accounts (v0.2 has one admin, Q49; v0.3's
  users can link to it). The admin adds keys in the UI or with `omegacd secrets key add NAME age1…`; a developer sends
  their public key.
- **Q190** Each key covers all Hosts (the default) or chosen ones. A Host's `.sops.yaml` rule gets its Host Key plus the
  keys allowed for that Host: the Host card's "Copy .sops.yaml rule" and "for all Hosts", `omegacd secrets init` and the
  import. A solo setup with one key on all Hosts needs no extra step.
- **Q191** Recovery is a key on the list kept offline (made with `omegacd keygen`, stored safely); the docs recommend
  one. With the list empty the UI warns that only the Hosts can decrypt: nobody can edit, and a lost Host loses them.
- **Q192** The Control Plane's Master Key is never a recipient: the Control Plane never decrypts an Application's
  secrets (Q108).
- **Q193** Removing a key leaves files as they are until `omegacd secrets rekey` re-encrypts every file for the current
  keys, on a machine holding one of them. Old commits stay readable to the removed key: the UI and docs say to change
  the secret values themselves when someone leaves.
- **Q194** `omegacd import` encrypts for the Host's key plus the people's keys allowed for that Host, not the Host's
  alone (whose files nobody could open again).
- **Q195** All of it is M6-08.
- **Q196** An Application warns, not fails, when its secret files are encrypted for another set of keys than its
  Host's key and the allowed people's: "run `omegacd secrets rekey`"; the Source Server compares each `*.sops.*`
  file's recipients as it renders. In M6-08, which builds the key list it compares against (M5-08's "this Host can't
  decrypt it" needs only the Host's key).
- **Q197** `omegacd secrets init` writes one rule per Application path (`path_regex: ^apps/shop/.*\.sops\.`, with that
  Host's keys), from OmegaCD's definitions; `--path` adds others. The Host card copies a per-Host rule for a quick start.
- **Q198** Taking a Host from a key is a removal (Q193): rekey, and change that Host's secret values.
- **Q199** Any logged-in user or token reads the key list (public halves; `GET /api/settings/encryption-keys`, what
  `secrets init` and `rekey` use); only the admin changes it.
- **Q200** `omegacd secrets rekey` goes through every file, rekeys what it can and lists the ones it can't open
  (encrypted only for keys the user doesn't hold, such as a Host's alone): write their values again and encrypt them.
  Q196's warning names the same files.
- **Q201** `omegacd secrets init` and `import` refuse to encrypt for a Host alone when no person's key covers it ("add
  yours, or pass `--host-only`"); the Host card warns beside "Copy .sops.yaml rule". Only a hand-written rule can still
  make such a file, and Q196's warning shows it.

Two things the docs say with it: the key list controls who can **read** a Host's secrets, not who can **change**
them: anyone who can push to the repository can encrypt a new value with the Host's public key, so who may change
production is decided in Git (branch protection, reviews). And `omegacd keygen` writes a person's key where `sops`
looks for it by default (Q290: `~/.config/sops/age/keys.txt` on Linux, `~/Library/Application Support` on macOS).

## Source Server settings (before M5-05, 2026-11-18)

- **Q202** Settings → Source Server, above the credentials: in-process or standalone at its address, reachable or why
  not with how long it took, its version, the Repository cache (Repositories and size) and the blob cache's size;
  Refresh reloads it. From `GET /api/settings/source` and the `Status` RPC (Q156).
- **Q203** A Source Server of another version than the Control Plane's minor or one behind (Q41's rule) is warned in that
  section, not refused: Syncs keep working while the calls succeed.
- **Q204** The Control Plane sends the app and Sync Operation its context carries (`omegacd-app`, `omegacd-op` gRPC
  metadata) with every call; the standalone Source Server puts them on its log lines (Q188). In-process the context
  flows in as is. The e2e follows one Sync's `op=` through all three logs.
- **Q205** Proof that the Control Plane stores no Repository secret: the e2e adds, rotates and deletes a credential
  through a standalone Source Server and finds neither token in the Control Plane's data; and with Forgejo running,
  the standalone Source Server reads a private Forgejo repository with a credential the Control Plane never holds.
- **Q206** No cache button: Settings shows the caches' size, the Source Server manages them.
- **Q207** A Host card lists its Applications grouped by the App of Apps that declares them, the standalone ones after:
  the App of Apps is a pill like its children (its icon, its status dot, a link), heading its group; it deploys
  nothing itself, the group says its children run there.

## Secret files by their key names (before M5-06, 2026-11-18)

- **Q208** A decrypted file shows its key names, `KEY=••••`, read by the Control Plane from its encrypted source in Git
  (`app.sops.env` for `app.env`): SOPS encrypts values only, so the names are readable without decrypting anything.
  The Agent reports nothing about secret files, so no code path can carry a decrypted value from it (the ticket's
  "from the key names the Agent reports" is dropped).
- **Q209** dotenv and INI read `KEY=••••` in file order; YAML and JSON `db.password: ••••`, nested keys as paths and
  list items by index; SOPS's own metadata is never shown; a binary SOPS file shows "none: an encrypted binary file".
- **Q210** No value in any call: a unit test shows a file encrypted with known values as its key names only, neither
  value nor ciphertext in the view; the e2e checks `API_TOKEN=••••` in the API and that no secret value is in the API,
  the Control Plane's data or its logs.
## Rollback of a Child Application (before M5-09, 2026-11-19)

First written as Q208–Q210 on `main`; renumbered Q220–Q222, as M5-06 to M5-08 had taken Q208–Q219 on their branches.

- **Q220** An App of Apps shows a rolled-back child: a "Rolled back" badge on the child in its children list, and on
  the App of Apps' page how many children are rolled back and that its Syncs skip them. A parent that looks Synced
  while it skips a child would hide that Git is not what runs. Worked out in the UI from the children's `rolledBack`
  (Q173), no API change.
- **Q221** A manual Sync of a rolled-back child ends the rollback as for any Application: the flag goes, Auto-Sync
  stays off. The next Sync of its App of Apps applies the child's settings from Git again, `autoSync` included; until
  then nothing syncs it automatically.
- **Q222** A rolled-back child removed from Git is treated like any other: with Prune on its App of Apps it is deleted,
  without it is marked not in Git (as `main` already does). Removing it from Git is the later, deliberate act, as
  in Q81. M5-09 tests it.

## Work dir in the Application form (before M5-07, 2026-11-20)

- **Q211** The Agent's Hello carries its work dir and the further roots it allows (Q157); the Control Plane checks an
  Application's `workDir` against them when saving (create, edit, an App of Apps' child) and refuses with the Agent's
  own words; the form shows it as you type. Roots not reported yet (never connected, an older Agent): accepted, the
  Agent decides at the Sync. The Agent always enforces it; both use `workdir.Allowed`.
- **Q212** The form's Work dir field has the Host's work dir as its placeholder and its allowed roots as the hint; an
  Application's page and a Host card show the work dir and the roots.
- **Q213** `omegacd app create --work-dir PATH`, matching `workDir:` in a definition and the form.
- **Q214** Changing an Application's work dir is allowed: the next Sync deploys into the new folder, the old one and its
  data stay (the Agent moves nothing); the form warns to move them by hand first.

## "This Host can't decrypt it" (before M5-08, 2026-11-20)

- **Q215** A secret source's reason is the failed Sync Operation's message, the field the UI, History and
  `app sync --wait` already show; a later source reports its own reason there too. For SOPS: which file, the keys
  it's encrypted for, this Host's key, and the fix (add the key to the file's rule in `.sops.yaml`, `sops updatekeys`).
- **Q216** This Host's key is in full, to paste; the file's keys are shortened (`age1abc…7x2c`), to recognize. Public
  keys and a file name only: never a secret.
- **Q217** No new retry rule: Auto-Sync's backoff gives up on that Revision; the next commit gets a fresh try.
- **Q218** The Agent no longer reads decrypted files for their key names (`Decrypted.Keys`, unused since Q208).
- **Q219** Unit: SOPS with another key's file, and a second source's own reason, read the same way; e2e: the message
  in `app sync --wait` and the API's history, with no secret.

## Rollback of a Child Application, building it (before M5-09, 2026-11-20)

- **Q223** Q167 (a child adopting a running stack waits for its first manual Sync) is built in M5-09 with Q171: the
  same check decides which children a Sync of an App of Apps leaves alone. M6-05 no longer carries it.
- **Q224** A "Rolled back" badge wherever a rolled-back Application shows (tile, row, children, its page), its tooltip
  the Revision and the way out; for a child, that its App of Apps skips it until you Sync it. "Rolled back on the Host"
  stays its own (Q174).
- **Q225** A rolled-back child's banner says its App of Apps leaves it alone and that a Sync of it ends the rollback,
  after which its App of Apps applies Git's settings again; standalone Applications keep "turn Auto-Sync back on".

## pnpm for the web UI (before M5-10, 2026-11-20)

- **Q226** Node 26 ships no corepack, so pnpm's version is pinned once, in `web/package.json`'s `packageManager`
  (`pnpm@12.21.0`): CI and the release workflow install it with `pnpm/action-setup` (pinned by SHA), the Dockerfile
  with `npm install -g` of that same field, and a local pnpm switches itself to it. Replaces "a pinned corepack" (Q183).
- **Q227** pnpm comes from nix's common package list, beside `nodejs`, on every machine.
- **Q228** M5-10 skips the Linux gate: no Go code changes and the built UI is the same (identical but for SvelteKit's
  build stamp); the PR shows the comparison, the image built locally, and the UI's check and tests under pnpm.

## Install and import: design check (before M6, 2026-11-20)

- **Q229** M6 is worked in the order its tickets build on each other: M6-02 (compose files), M6-03 (systemd units),
  M6-09 (.deb), M6-01 (`install.sh`, which installs what those three make), M6-04 (Kubernetes), M6-06 (reverse
  proxies), M6-08 (secrets helper and the key list), M6-05 (import, which encrypts for that list). Ticket numbers stay.
- **Q230** The import runs on the Agent: the CLI sends the recipients (the Host's key and the people's keys allowed
  for it, Q194) and the Application names already in the checkout; the Agent reads the stacks, runs the importer and
  returns the finished files with every secret already SOPS-encrypted; the Control Plane relays only that, never a
  plaintext secret (its trust boundary). The CLI writes the files into the checkout: the overwrite check, `--force`
  and `--dry-run` stay its own.
- **Q231** `deploy/compose.yaml` runs the Source Server standalone by default, as Kubernetes does: two services, the
  mTLS certificates made at first start by a one-shot `omegacd source-certs` into a shared volume, no manual step.
  In-process stays for `omegacd server` alone and for development.
- **Q232** `install.sh agent` installs the `.deb` where apt is there (the system unit with a docker-group user; the
  package's user unit with lingering when it finds a rootless engine), and the container (`deploy/agent.yaml`) when
  asked or without apt; always with recommended packages (M6-01's Debian note).
- **Q233** `install.sh full` keeps both targets, compose and kubernetes (the context always confirmed; kubernetes
  dropped for v0.2 by Q276), and drops
  v0.1's leftovers: no `age-keygen` step (the Control Plane makes its Master Key, Q115), no `known_hosts` file (Git
  over SSH only, optional, Q106), no "Master Key for .sops.yaml" line (never a recipient, Q192); it ends with the
  next step: open the UI and add a Host.
- **Q234** `install.sh` installs the version it was released with: the release workflow attaches it to each GitHub
  Release with that version filled in, and the README's one-liner fetches it from the release (pre-releases, such as
  M7-04's `v0.2.0-rc.N`, too); there is no `latest` image before v0.2.0. Tests point it at local builds (a binary, a
  `.deb`, an image), so no M6 ticket needs a release.

## Compose files (before M6-02, 2026-11-20)

- **Q235** A containerised Agent finds its own container by the ID in `/proc/self/mountinfo` (Docker and Podman
  mount its `hostname` and `hosts` files from a path holding it), so host networking works; the hostname stays the
  fallback. The path-parity check, the Q59 reclaim and the Agent's own container all use it.
- **Q236** The image runs as a fixed user `omegacd` (uid and gid 10001) and `/data` is its own, so a new named volume
  inherits that. `deploy/compose.yaml` mounts no socket; `deploy/agent.yaml` runs as `omegacd` with
  `group_add: ["${DOCKER_GID}"]` from a `.env` beside it. Its rootless variant: Q240.
- **Q237** A containerised Agent whose work dir isn't writable (`/run` is emptied at boot, and Docker recreates a
  missing bind source owned by root) gives the folder to its own user at start, through Docker, with a short-lived
  container of its own image, as the Q59 reclaim does: no `mkdir` or `chown` for the operator, after a reboot either.
- **Q238** `deploy/agent.yaml` uses host networking, so an Agent beside its Control Plane reaches it at
  `http://127.0.0.1:8080` (loopback, Q95); a remote one takes its `https://` URL. Add Host's tab shows the file with
  the invite and URL filled in, and `stat -c %g /var/run/docker.sock` for the GID a browser can't know.
- **Q239** An e2e, `deploy-compose.sh`, builds the image with coverage, brings up `deploy/compose.yaml` (Control
  Plane and standalone Source Server, both non-root) and `deploy/agent.yaml` against it, enrolls, deploys an
  Application with a bind-mounted file, and checks the refusal of a work dir mounted at another path; on the Linux test
  servers too, rootful and rootless Docker and rootless Podman.
- **Q240** A rootless engine's container root is the unprivileged user on the host (a container uid 1000 maps to a
  subordinate uid that can't open the user's socket), so the rootless variant of `deploy/agent.yaml` runs as `0:0`:
  the Agent accepts euid 0 without `OMEGACD_AGENT_ALLOW_ROOT` when it is in a container and its engine reports
  rootless; everywhere else root is still refused. One file: the rootless variant is `.env` values (user `0:0`, the
  user's socket, a work dir under `/run/user/<uid>`). Corrects Q236's first answer, `user: "${UID}:${GID}"`.
- **Q241** (while building M6-02) The test servers have rootless Docker only inside a dind container, whose
  RootlessKit network keeps an Agent container from the Control Plane's loopback; so M6-02 proves the rootless variant
  of `deploy/agent.yaml` on the servers' native rootless Podman (the Agent's check is the engine's rootless flag, the
  same for both), and rootless Docker comes with M6-03: native rootless Docker for the test user on the servers
  (omegacd-testinfra), which its rootless user unit needs anyway, and `deploy-compose.sh`'s rootless Docker variant.

## systemd units (before M6-03, 2026-11-21)

- **Q242** The units live in `packaging/`: `omegacd-agent.service` and `omegacd-agent-restore.service` for the system,
  the same two names under `packaging/user/` for a user. The system unit runs as a system user `omegacd-agent` in the
  `docker` group, apart from the Control Plane's `omegacd` (the docker group is root's equal, which the Control Plane
  needs not be), its settings in `/etc/omegacd/agent.env` (0640 root:omegacd-agent: the Control Plane's URL and the
  invite); the user unit's in `~/.config/omegacd/agent.env`. `ExecStart=/usr/bin/omegacd agent`, where M6-09's `.deb`
  puts it: one install path (Q232), and the README's manual steps put it there too.
- **Q243** The work dir is the units' `RuntimeDirectory=omegacd` with `RuntimeDirectoryPreserve=yes`: systemd removes
  a runtime directory when its unit stops, which would take the deployed files from under running containers at every
  Agent restart or upgrade; a reboot still empties it (`/run` is a tmpfs), so plaintext stays in RAM (Q59).
- **Q244** The user unit has its restore unit too, ordered `Before=docker.service podman-restart.service` in the
  user's scope: rootless Docker's user `docker.service` (with lingering) and rootless Podman's `podman-restart.service`
  restart containers at boot before the Agent runs, Q59's case. Each restore unit is `WantedBy=` its engine's units, so
  it runs whenever the engine starts, not only at boot.
- **Q245** The system unit is hardened as the Control Plane's (`NoNewPrivileges`, `ProtectSystem=full`, the kernel
  protections, `RestrictSUIDSGID`, `LockPersonality`) but without `PrivateTmp` or `ProtectHome`: they would show the
  Agent another `/tmp` or `/home` than the one Docker resolves bind mounts in, breaking path parity (Q21) for work dirs
  allowed there (Q57).
- **Q246** The system unit is for Docker (rootful Podman needs root, not a group); Podman Hosts use the user unit. For
  them `packaging/containers.conf.d/omegacd-agent.conf` sets `events_logger = "file"`, `log_driver = "k8s-file"` and
  `log_size_max` of 10 MiB; the README says where it goes until the `.deb` (M6-09) and `install.sh` (M6-01) install it.
- **Q247** M6-03 adds no tab to Add Host (amends Q151 for it): without a package a systemd tab would be some fifteen
  manual lines, which M6-01's `install.sh` tab replaces two tickets later, installing the `.deb` with these units. Until
  then the README has the manual steps; Add Host keeps Docker Compose and the command line.
- **Q248** An e2e, `systemd.sh`, installs the units from `packaging/` with the built binary, deploys an app with a
  restart policy and a decrypted file it mounts, and reboots in simulation: the Agent and the engine stopped, the work
  dir emptied, the engine started; the restore unit must run first, so the container comes back with its file, not a
  root-owned folder; then the Agent reconnects. System unit on rootful Docker, user unit on the test user's native
  rootless Docker and on rootless Podman. The system unit needs root: the test user has passwordless `sudo` on the
  test servers (Ansible), as CI's runners have; macOS skips it, and on Linux under `test-all` a missing systemd or sudo
  fails.
- **Q249** And a real reboot in the gate: after the suite `test/linux.sh` sets up the system unit and a user unit with
  an app each, reboots the server, waits for SSH and checks both apps run with their files: only a boot proves the
  order against `docker.service` starting with the machine. Some two minutes a server; CI can't reboot and has Q248's
  simulation.
- **Q250** Native rootless Docker for the test user on the test servers (omegacd-testinfra, Q241): `rootlesskit`, and
  `dockerd-rootless.sh` from Debian's `docker.io` or, on Ubuntu, whose package lacks it, moby's `contrib/` at the
  installed Docker's tag; a user `docker.service` with lingering, on `/run/user/1000/docker.sock`. `deploy-compose.sh`
  gains its rootless Docker variant there.
- **Q251** "Binary + systemd" drops the Control Plane's v0.1 leftovers, as Q233 does for `install.sh`: the unit's
  `OMEGACD_SSH_KNOWN_HOSTS` line (the default anyway; the file is optional, Git over SSH only, Q106), the README's
  `known_hosts` step and its `v0.1.0` download.
- **Q252** (while building M6-03) Rootless Docker's host network is RootlessKit's namespace, whose loopback isn't the
  Host's: a container Agent there can't reach a Control Plane on the same machine at `http://127.0.0.1` (Q238 holds for
  rootful Docker and Podman). It takes the Control Plane's `https://` URL, as a remote one does, and the Agent keeps
  refusing plain http beyond loopback (Q95); beside its Control Plane on rootless Docker the user unit fits.
  `deploy-compose.sh`'s rootless Docker variant connects through a TLS front on the server's own address, its private
  CA in `OMEGACD_AGENT_CA_FILE`.

## .deb packages (before M6-09, 2026-11-21)

- **Q253** One package, `omegacd`: the binary, the Agent's system units, the user units (`/usr/lib/systemd/user/`)
  and the Control Plane's `omegacd.service`, which the package never enables. "Binary + systemd" becomes installing
  the `.deb` and `systemctl enable --now omegacd`: one install path for both (Q232).
- **Q254** `/etc/omegacd` is root's, 0755, made by the package; the Agent's `agent.env` stays in it (Q242), and the
  Control Plane's Master Key moves to `/etc/omegacd/keys/age.key`, a folder of its own (0700, `omegacd`'s), which its
  unit may write (`ReadWritePaths`; `ProtectSystem=full` makes `/etc` read-only). Before, the Control Plane's steps
  made `/etc/omegacd` 0750 `omegacd`'s and the Agent's 0755: on one machine the second lost.
- **Q255** Installing creates both users from a `sysusers.d` file (`omegacd-agent` in `docker`, the group created
  when Docker isn't there yet) and enables the Agent's system units, as Debian enables a package's services
  (`deb-systemd-helper`, which keeps an admin's disable); `omegacd-agent.service` gains
  `ConditionPathExists=/etc/omegacd/agent.env`, so a machine without it (a Podman Host, a Control Plane alone) skips it
  at boot. The Agent starts at install only when `agent.env` is there. The Control Plane's unit and the user units are
  never enabled by the package (`--global` would start an Agent for every user); Podman's drop-in goes to
  `/usr/share/omegacd/containers.conf.d/`, copied by the operator or `install.sh`, not into `/etc/containers`, which
  would change Podman for every user.
- **Q256** An upgrade restarts what runs (`systemctl try-restart` of `omegacd` and `omegacd-agent`; the work dir and
  the apps stay, Q243) and the running user Agents of lingering users (`systemctl --user -M USER@`), which would
  otherwise run the old binary until a reboot.
- **Q257** `apt remove` stops the units and keeps the users, `/etc/omegacd` and both state dirs. `apt purge` also
  removes the Agent's state (`/var/lib/omegacd-agent`, its keys: an Agent is enrolled again), `agent.env`,
  `/run/omegacd` and both users (amended by Q261: not the users); never the Control Plane's data or its Master Key (losing it loses every sealed
  credential), which it says it kept; never users' homes (the user units' state). Removing stops running user Agents
  too: their binary is gone.
- **Q258** nfpm builds it, through `go run …/nfpm@v2.48.0` in `make deb` (as buf runs): the release workflow and the
  tests use the same, so nothing is added to nix or the test servers. The binary is static: no `Depends`.
- **Q259** The release's packages are named like its archives, `omegacd_v0.2.0-rc.1_linux_amd64.deb`, and listed in
  `SHA256SUMS`; the version inside is Debian's `0.2.0~rc.1`, so a release sorts after its release candidates.
- **Q260** `systemd.sh` installs this checkout as a `.deb` (the coverage binary inside), not copied units: the system
  unit and the user units as the package ships them, so the gate's real reboot (Q249) proves the package; it adds an
  upgrade (a higher version: the Agents restart on it with the same key while the app's container runs on), `apt
  remove` and `apt purge`, and checks the Control Plane's unit. The README's systemd steps become the `.deb`.
- **Q261** (while building M6-09; amends Q257) `apt purge` deletes neither user, as Debian's packages leave their
  system users: it keeps the Control Plane's data and Master Key, owned by `omegacd`, and the Agent may have written
  files outside the folders purge removes (a work dir allowed on disk), so a deleted user's uid, given to the next
  system user, would own them; and a user of that name may not be the package's (an admin's `useradd`, or the test
  servers' own login `omegacd`, which `sysusers` keeps). Purge says it kept them; a reinstall reuses them.

## install.sh (before M6-01, 2026-11-22)

- **Q262** (kubernetes deferred by Q276) `install.sh full` drops the age-keygen step for compose only: `deploy/kubernetes.yaml` still mounts v0.1's
  keys Secret read-only, so its target keeps making the Secret until M6-04 changes the manifest and drops the step,
  tested in OrbStack's Kubernetes there. M6-01 tests compose and agent mode.
- **Q263** Settings for unattended runs: `OMEGACD_MODE` (`full`, `agent`); full: `OMEGACD_TARGET` (`compose`,
  `kubernetes`; gone with Q276) and today's; agent: the Agent's own `OMEGACD_AGENT_CONTROL_PLANE` and `OMEGACD_AGENT_INVITE`,
  `OMEGACD_AGENT_INSTALL` (`systemd`, the default with apt; `container`, Q232) and `OMEGACD_AGENT_ENGINE` (`docker`,
  `rootless-docker`, `podman`; unset: the first found in Q103's order, asked with it as default when several are).
  Whatever is missing is asked on the terminal.
- **Q264** It runs as the user whose engine the Agent uses, with `sudo` only for what needs root (`apt install`,
  `/etc/omegacd/agent.env`, lingering when not allowed without); as root it offers rootful Docker only.
- **Q265** Agent mode installs the release's `.deb`. Rootful Docker: `/etc/omegacd/agent.env` (0640
  `root:omegacd-agent`), `omegacd-agent` started. Rootless Docker or Podman: `~/.config/omegacd/agent.env` (0600,
  `DOCKER_HOST` for Podman), lingering, the user's `omegacd-agent-restore` enabled and `omegacd-agent` started; Podman
  also the package's drop-in copied, `podman.socket` restarted and `podman-restart.service` enabled, so containers with
  `restart: always` come back at boot with their files (Q59). Container: `agent.yaml` and `.env` in
  `/opt/omegacd-agent` (`~/omegacd-agent` on a rootless engine) with Q240's rootless values; on rootless Docker it
  refuses an `http://127.0.0.1` Control Plane (Q252), naming the user unit. Each ends printing the fingerprint to
  approve.
- **Q266** The release workflow attaches `install.sh` with `@VERSION@` filled in, listed in `SHA256SUMS` (Q234); it
  fetches the `.deb`, `compose.yaml` and `agent.yaml` of that version and checks the `.deb` against `SHA256SUMS`.
  `OMEGACD_DOWNLOAD` (`file://` too) and `OMEGACD_IMAGE` point it at local builds for tests. From `main`, unfilled, it
  stops: use the release's `install.sh`, or set `OMEGACD_VERSION`. The README's one-liner is
  `…/releases/latest/download/install.sh`.
- **Q267** Running it again upgrades: the newer `.deb` (which restarts the Agent, Q256), the container's new image in
  `.env` and `up -d`, compose's new image; `agent.env` rewritten only from values given (an enrolled Agent ignores an
  invite); the Master Key never touched.
- **Q268** Add Host gets an **install.sh** tab, first and the default, with the release's one-liner and the invite
  filled in; a development build's tab says it needs a release and points at Docker Compose and Command line, which
  stay.
- **Q269** The tests drive the existing scripts through `install.sh`, as Q260 did for the package: `systemd.sh`
  installs the system and both user units with `install.sh agent` from a local `.deb` (lingering, Podman's drop-in and
  `podman-restart` included; coverage drop-ins placed first); `deploy-compose.sh` brings up the Control Plane with
  `install.sh full` (the coverage image in `OMEGACD_IMAGE`, its overrides in `COMPOSE_FILE`) and the Agent with
  `install.sh agent` in a container, rootful and rootless; plus a rerun upgrading with the state kept, and `main`'s
  copy refusing. The gate's real reboot covers what it installed.

## Kubernetes (before M6-04, 2026-11-22; deferred by Q276)

The design M6-04 was built to, kept for when it comes back (branch `park/m6-04-kubernetes`, tried on OrbStack only):

- **Q270** The Source Server's mTLS certificates are made at install, once, into a Secret `omegacd-source-tls`:
  `install.sh` makes them in a pod of the image (`omegacd source-certs --host omegacd-source-server`, read from its
  log once it ends: `kubectl run -i` loses the output of a pod that ends before it attaches), by hand
  `omegacd source-certs`. Each pod mounts only its side's three files. No Job, RBAC or Kubernetes API code.
- **Q271** The Master Key on its own small PVC `omegacd-keys` at `/etc/omegacd`, made at the first start (Q115), apart
  from the data PVC, as Compose's `omegacd-keys` volume.
- **Q272** `known_hosts` an optional Secret `omegacd-known-hosts`, mounted in the Source Server's pod only (Q106); the
  Source Server has its own PVC for `source.key` and the clones.
- **Q273** The manifest's image is `ghcr.io/obleey/omegacd:latest`, as `compose.yaml`'s; `install.sh` puts its
  release's in.
- **Q274** Tested by `test/e2e/kubernetes.sh` in `make e2e`: OrbStack's cluster on macOS, a kind cluster (`go run`,
  pinned; kubectl fetched and checked when missing) on the Linux servers and CI; `install.sh` full into a namespace of
  its own, a remote Agent enrolled through a port-forward deploying an Application from Forgejo, and a rerun on
  another image keeping the Master Key and the certificates. A Service routes to a new pod seconds after it's ready,
  so the test retries its Syncs as the Control Plane does (Q124).
- **Q275** No NetworkPolicy (mTLS keeps others out of the Source Server), no Helm chart; the commented Ingress has
  TLS: remote Agents take `http://` only on loopback (Q95).
- **Q276** Kubernetes is deferred until after v0.2, as the RHEL family is (Q61): OmegaCD is for Docker hosts, and teams
  on Kubernetes deploy with Argo CD or Flux. v0.2 drops `deploy/kubernetes.yaml`, `install.sh`'s `kubernetes` target
  (`OMEGACD_TARGET` with it: full mode is Compose) and the README's Kubernetes option; M6-04 waits in the ROADMAP.

## Reverse proxies (before M6-06, 2026-11-22)

- **Q277** The examples are files, tested as shipped: `deploy/proxy/` holds one Compose override per proxy
  (`caddy.yaml` with its `Caddyfile`, `traefik.yaml`, `nginx.yaml` with its `nginx.conf`), used as
  `docker compose -f compose.yaml -f proxy/<name>.yaml up -d`; the README's "Reverse proxy" section links them.
- **Q278** OmegaCD trusts `X-Forwarded-For` from the proxy's address alone: each override puts the proxy and the
  Control Plane on a network of their own, both at fixed addresses (proxy `.2`, Control Plane `.3` of
  `OMEGACD_PROXY_NET`, default `172.30.255`, a `/29`), so neither the network's gateway (Docker's own relays of
  loopback traffic) nor any other container is trusted, and no address is handed out twice. nginx replaces the header
  instead of appending to it, as Caddy and Traefik do. The Control Plane's port stays published on `127.0.0.1` only,
  for an Agent on the same machine (Q238). A proxy the operator already runs: trust its address or its network,
  knowing every container on that network is then trusted.
- **Q279** TLS: Caddy's automatic HTTPS (`OMEGACD_DOMAIN`), Traefik's Let's Encrypt resolver over the HTTP challenge
  (`OMEGACD_ACME_EMAIL`), nginx with a certificate in `OMEGACD_TLS_DIR` (certbot's names). nginx asks Docker's DNS
  again every 10 s, so a recreated Control Plane is found; its body limit is 5 MB, a webhook's.
- **Q280** `test/e2e/proxies.sh` runs the three side by side in front of the Compose Control Plane: https with http
  redirected, a Secure cookie, an API token, an Agent over `wss://` trusting the proxy's certificate
  (`OMEGACD_AGENT_CA_FILE`), the client's address from the proxy's header only (a client's own one changing nothing,
  `host allow` keeping and dropping the Agent by it), 75 s of quiet past nginx's 60 s idle timeout, and a recreated
  Control Plane. Certificates: Caddy's own for `localhost`, a test CA's for Traefik and nginx.
- **Q281** A proxy in front of a standalone Source Server: the README's TLS-passthrough note stays as it is, no
  example (`compose.yaml` keeps the two on one network).
- **Q282** `install.sh` offers no proxy; its closing line points at `deploy/proxy` and the README section.
- **Q283** Cloudflare needs nothing of OmegaCD: in front of the operator's proxy it passes WebSockets and API tokens;
  the README says how to restore the real client address (Cloudflare's ranges trusted by the proxy, or in
  `OMEGACD_TRUSTED_PROXIES`). No Tunnel example and no Cloudflare-specific configuration.
- **Q284** Cloudflare is tried by hand once, in M7-04's real-world run (proxied DNS in front of the proxy), not in
  the e2e suite: that would need an account, a domain and a token on every run.
- **Q285** With Cloudflare Access, the README says to keep it to the UI: a Bypass rule for the Agents'
  `/api/agents/`, `/api/webhooks/` and API-token calls, which can't log in with a browser, or a service token for the
  CLI.

## Secrets helper (before M6-08, 2026-11-22)

Building Q189–Q201:

- **Q286** `omegacd secrets init --host NAME` works in a checkout: the repository is the origin remote (`--repo-url`
  overrides), and it writes one rule per Application of that Host whose `repoURL` is that repository (compared without
  scheme, user and `.git`); an App of Apps gets none (its path holds definitions); `--path P` adds `^P/.*\.sops\.`.
- **Q287** In an existing `.sops.yaml` OmegaCD's rules replace those with the same `path_regex`, and new ones go first
  (SOPS takes the first match, so a catch-all at the end keeps working); other rules and comments stay.
- **Q288** `omegacd secrets rekey` needs no `sops` binary: the SOPS library, as `sops updatekeys` (same data key and
  values), with the person's key read where `sops` reads it (`SOPS_AGE_KEY`, `SOPS_AGE_KEY_FILE`, its keys file).
  It first refreshes OmegaCD's rules in `.sops.yaml` from the key list, then gives every `*.sops.*` file its rule's
  recipients; files no rule matches are listed and left.
- **Q289** A Host Key changes only when its Host enrolls again with a new state dir (reinstall, lost `host.key`);
  `rekey` with a person's key makes the files deployable again. No command rotates a Host Key. A Host with
  Applications gets there as Q127 says: its Applications forgotten (`app delete --forget`), the Host deleted and added
  again, the Applications created again; deleting it takes it off the keys that named it (Q291).
- **Q290** `omegacd keygen` writes by default where `sops` reads (corrects Q201's path): `$XDG_CONFIG_HOME/sops/age/keys.txt`,
  else the OS's config dir (`~/.config` on Linux, `~/Library/Application Support` on macOS). A file there with a key
  already: no new one, its public key printed (`--out FILE` for another, `--out -` stdout).
- **Q291** The key list: a table of keys (name, public key, all Hosts or not) and one of chosen Hosts per key, renamed
  and deleted with the Host; a key whose chosen Hosts are all deleted covers none, never all. Adding refuses the Master
  Key (Q192) and any Host's Host Key (rules get those already).
- **Q292** CLI: `omegacd secrets key add NAME age1… [--host H]...` (no `--host`: all Hosts; an existing name: changed),
  `secrets key list`, `secrets key remove NAME` (printing Q193's advice). UI: Settings → Encryption keys: list, add,
  edit, delete with the same advice, and Q191's warning when the list is empty.
- **Q293** Q196's warning: the Control Plane sends the expected recipients in the render request (a new optional proto
  field); the Source Server compares each `*.sops.*` file's recipients with them exactly: a missing key and a removed
  one both warn, naming the file and "run `omegacd secrets rekey`". None while the Host has no Host Key. A CI key
  that reads them belongs on the list.
- **Q294** `omegacd import` encrypts for the Host Key plus the keys allowed for that Host, refusing a Host-only set
  without `--host-only` (Q194, Q201); `--recipient` still replaces the set. M6-05 moves it to the Agent.
- **Q295** One small interface per secret source (`Init` writes rules, `Rekey` rekeys); SOPS ships, a dummy second one
  lives in tests; `--source` takes `sops` only in v0.2.
- **Q296** The Host card's "Copy .sops.yaml rule" and "for all Hosts" add the keys allowed for each Host, with Q201's
  warning when none covers it; the copied rule keeps its `apps/<host>/` example path.
- **Q297** `rekey` rekeys what it can, lists the files it can't open with the fix, and exits 1 when there are any.

## Initial admin password (before M6-11, 2026-11-22)

- **Q298** `OMEGACD_ADMIN_PASSWORD` goes: the admin's first password is always generated, never configured, and the
  first login must change it. A password in `.env` sat in plain text and outlived the first start without ever being
  changed.
- **Q299** Its own ticket, M6-11 (issue #161), right after M6-08.
- **Q300** The generated password is written once to `initial-admin-password` in the data dir (mode 0600) and the
  file is deleted when the password is changed; the log says only where it is, so Q46's one logged secret goes.
  `install.sh full` prints it at the end; by hand `docker compose exec omegacd cat /data/initial-admin-password`.
- **Q301** All of `OMEGACD_ADMIN_PASSWORD`'s code goes, with no warning: an install still setting it simply has it
  ignored, and an admin who exists keeps their password.
- **Q302** One shared e2e helper reads the file, logs in, changes the password and makes the API token; every e2e
  script, `deploy-compose.sh` and the README walkthrough use it.
- **Q311** `omegacd reset-admin-password`, run on the Control Plane's machine with its data dir (Compose:
  `docker compose exec omegacd omegacd reset-admin-password`; `.deb`: `sudo omegacd-reset-admin-password`, Q316), generates a
  new password into `initial-admin-password`, requires it changed at the next login and ends every session; API tokens
  keep working. A lost password has a way back.
- **Q312** While the file exists, every start logs at warn where it is ("log in as admin and change it"), never the
  password; after the change, nothing.
- **Q313** The file is never in `omegacd backup`; a restart before the first login keeps it and its password; if it
  can't be deleted after the change, the change still counts and the error names the path to delete by hand; an install
  whose generated password is only in its old log gets no file on upgrade (the log has it; Q311 covers the rest).
- **Q314** The login page shows a fixed hint where the first password is; no unauthenticated "setup pending" endpoint.
- **Q315** API tokens need no check of their own: one can be made only after logging in, which the must-change block
  already stops until the password is changed.
- **Q316** (corrects Q311's `.deb` line) Run from a shell, `omegacd reset-admin-password` has neither the unit's
  settings nor its user: as root it would leave the database's `-wal`/`-shm` files and the password file root's. The
  `.deb` ships `omegacd-reset-admin-password`, a few lines of shell running it with the unit's settings as `omegacd`
  (`runuser`): `sudo omegacd-reset-admin-password`. The command itself refuses root on a database another user owns,
  naming that wrapper.

## Import through the Agent (M6-05, 2026-11-23)

- **Q317** The importer splits where Q230 draws the line: the Agent's half lists the stacks, reads their files, decides
  config, data and secrets, rewrites the compose files and encrypts, and returns per stack its files, definition and
  report; the CLI's half checks for an existing `apps/<name>`, applies `--force` and `--dry-run`, writes the files and
  appends the definitions. The CLI sends the names already defined, so the Agent skips those stacks.
- **Q318** The CLI calls `POST /api/settings/hosts/{name}/import` (beside the other Host actions); the Control Plane relays an `ImportRequest` to that Host's
  Agent and waits for its answer, as `Diff` does; an offline or unapproved Host gets the usual error. `--timeout`
  (default 5m) bounds the wait.
- **Q319** One answer per stack; a stack whose files pass 6 MB fails ("too big to import through the Agent") instead
  of a new Agent → Control Plane blob transfer.
- **Q320** The CLI always sends the Host Key and the people's keys covering the Host, and `--host-only`; the Agent
  refuses to encrypt for its own Host Key alone (Q201's message) only when a stack has secrets, so a secret-free import
  needs no key list. `--recipient` still replaces the set, unchecked (Q294).
- **Q321** No local path: `import` always goes through the named Host's Agent (Q47), with the Agent's engine settings
  (rootless socket, Podman). Importing the machine you are on means enrolling its Agent first.
- **Q322** An Agent too old to import is told at once, from its Hello's version ("upgrade it to import"), instead of
  the request waiting for its timeout (Q62); a development build without a version is let through.
- **Q323** Issue #9: an `env_file`, Compose secret or config file under `../` is handled like one in the stack's
  folder: copied into the Application with its leading `../` dropped, encrypted when it holds secrets, the compose file
  pointing at the copy; a copy colliding with a file of the stack fails the stack, naming both.
- **Q324** A bind mount under `../` follows the same rules as one inside: a file (or read-only folder) up to 1 MB is
  config and copied, a writable or bigger folder is data with its absolute path on the host.
- **Q325** Data inside another tool's storage (`/var/lib/docker/volumes/`, `/var/lib/containers/storage/`, any
  volume's mountpoint the engine reports) fails the stack, naming the path and the volume: after the takeover it would
  vanish with that tool's cache (doco-cd's, issue #9).
- **Q326** Done when: the importer's tests pass through a fake Agent; an integration test imports through a real
  Agent; an e2e `import.sh` enrolls an Agent, imports hand-made stacks (one with `../` references, one with data in a
  volume) and takes them over; on Linux also through rootless Docker and Podman Hosts.

## Decrypted files as bind mounts (M6-10, 2026-11-23)

- **Q327** A relative bind source not in Git is accepted when a file from Git in its folder decrypts to it: one whose
  name contains `.sops.` and, with the first `.sops.` made `.`, is the source's name (`app.sops.yaml` → `app.yaml`).
  The rule lives once, in `secrets.DecryptedName`, used by the check and by the places that had copied it (decrypting,
  the work dir's pruning, the offline restore, the controller's key names). Anything else not in Git stays refused with
  the same message.
- **Q328** A plain file and the `.sops.` file that decrypts to it, both in Git (`app.yaml` beside `app.sops.yaml`), fail
  the render, naming both: decrypting would silently replace the file from Git (Q62).
- **Q329** No `:ro` required on a decrypted file's mount: as with a plain file from Git, a container's writes there last
  until the next Sync, which the README's data table says.
- **Q330** Tests: unit cases in the render's tests (decrypted source accepted, a `.sops.` file in another folder not
  counting, the Q328 conflict refused, the refusal message unchanged); `systemd.sh`'s app bind-mounts a plain file from
  Git and a decrypted file beside its Compose secret and reads all three, before and after the simulated reboot;
  `mounts.sh` keeps checking the refusal.
- **Q331** The README's Secrets example mounts a decrypted file beside `env_file` and `secrets:`, and its data table
  gains a row for it.

## Test pyramid with real Agents (M7-01, 2026-11-23)

- **Q332** The Control Plane driving the Agent on every engine: the Agent engines job runs every integration test of
  `agent`, `importer` and `engine` on each engine (rootful Docker, rootless Docker and rootless Podman in containers,
  the runner's own rootless Podman), not only `TestAgent*`; and one new integration test runs a real controller, hub,
  Source Server and Agent through an Application's life (create, Sync, drift and Self-Heal, Diff, Rollback, delete with
  volumes) on each. The e2e scripts stay on the runner's Docker: per engine they'd add ~20 minutes for what that test
  covers in-process.
- **Q333** `migrations.sh` on macOS: OrbStack's file sharing now and then serves a container started right after a
  rewrite the file's old content (the Agent's in-place write is correct; a fresh container sees it; never on Linux,
  where the engine reads the disk). Linux is where OmegaCD runs (Q61: macOS for development only), so there is no
  product change: on macOS the script skips the checks after a rewrite, naming the quirk, and Linux (CI, the gate) runs
  them all. The README's development notes say so.
- **Q334** Done when: the Agent engines job runs Q332's tests on all four engines, amd64 and arm64, and CI is green;
  `make e2e` is green on macOS with Q333's skip; the Linux gate passes.
## Ownership of Compose projects (M7-09, 2026-11-24)

Found on 2026-11-24: the e2e walkthrough's throwaway OmegaCD deployed an Application `whoami` to the same Docker as a
demo OmegaCD with an Application of that name; its Agent took the demo's container as its own (any OmegaCD's label
counted) and its delete removed it. In production two OmegaCDs, or two Hosts of one, on one engine would do the same,
and a delete with volumes would remove the other's data.

- **Q335** The Agent labels everything it creates for a project, containers and the volumes and networks Compose makes
  for it, with `dev.omegacd.owner=<Control Plane ID>/<Host name>` (Q341: the Control Plane ID alone): the Control Plane ID is random, made at its first
  start and kept in its database. It differs between two OmegaCDs and between two Hosts of one, and stays when a Host
  enrolls again with a new key (Q289).
- **Q336** A project whose containers carry another owner is never touched: a Sync, a Self-Heal or a delete of it is
  refused, naming the owner ("a Compose project whoami on this Host belongs to another OmegaCD (owner …): rename the
  Application, or set adopt: true to take it over"); `app delete --forget` still works, touching no container. A delete
  with volumes and Prune volumes remove only volumes with this owner.
- **Q337** Containers from before the owner label (OmegaCD's labels, no owner) are the Agent's own if its database has
  the Application, and the next Sync labels them; otherwise they are refused like a stack started by hand, and
  `adopt: true` takes them over. Docker can't relabel a container, so they get the label when Compose next recreates
  them; until then the database record is what makes them the Agent's own; adopt of another owner's project forces
  that recreate. Until now any OmegaCD's containers were taken silently.
- **Q338** A ticket of its own, M7-09, before M7-02: integration tests with two Agents on one engine and the same
  Application name (the second refused; the first's containers and volume untouched by the second's Sync, Self-Heal and
  delete with volumes; adopt taking over on purpose) and an e2e test with two OmegaCDs on one Docker.
- **Q339** The local e2e suite and a demo on the same Docker: the demo is stopped while the suite runs (the walkthrough
  uses the README's names); after M7-09 a collision is refused instead of destroying anything.
- **Q340** An Agent belongs to the first Control Plane that approves it, for good: it records that Control Plane's ID,
  which every Control Plane sends in its challenge, and refuses another one before enrolling (its invite stays unused),
  logging and telling it "this Agent belongs to OmegaCD <id>", which that Control Plane shows on the Host; it keeps its
  Applications running and self-healing meanwhile. A Control Plane restored from its backup keeps its ID; one rebuilt
  from nothing has a new one, which its Agents refuse: each is reinstalled with an empty state dir, a new Host Key and
  Q289's recovery (forget, add the Host again, rekey). This narrows Q117's recovery from nothing.
- **Q341** (corrects Q335) The owner is the Control Plane's ID alone, `dev.omegacd.owner=<Control Plane ID>`: Hosts are
  keyed by their name, which `host rename` changes, and Application names are unique in one OmegaCD, so two of its
  Hosts sharing an engine never collide, and an Application moved between them stays its own. The ID is 128 random
  bits made at the Control Plane's first start, unique, and never changed: no setting, rename or API sets it.
- **Q342** Recovery from nothing under Q340 (narrows Q117 and Q119's recovery path): the new Control Plane's Agents
  refuse it; each is reinstalled with an empty state dir (new keys and Host Key, secrets rekeyed) and enrolled with a
  new invite, and the App of Apps takes their running apps over with `adopt: true`, recreating their containers as
  its own, volumes and data kept. A backup avoids it. Q119's takeover without deploying stays for a Control Plane
  restored from an older backup that lacks an Application its Agent still runs; `recovery.sh` tests both.

## End-to-end suite on Control Plane + Agent (M7-02, 2026-11-26)

- **Q343** M7-02 is covered by the scripts M3–M6 wrote: every e2e script deploys through an Agent (v0.2 has no other
  way), and enrollment, offline Hosts, queued Syncs, offline rollbacks and the Control Plane's own project through its
  machine's Agent each have theirs (the ticket maps them). It closes with that map and no new code.
- **Q344** The gate in CI comes with M7-07: Forgejo Actions on the maintainer's runners, by Ubuntu and Debian on both
  architectures, one job at a time, others' pull requests after approval. No Hetzner servers are brought up from
  GitHub's CI; until M7-07 Debian is tested by the local gate before every push.

## Chaos tests for no data loss (M7-03, 2026-11-26)

- **Q345** The Agent Host rebooted while offline is the gate's real reboot of every server, which runs with no Control
  Plane (`systemd.sh`, Q249); the restore from a backup and the rebuild from nothing are `recovery.sh` (Q342). New is an
  e2e `chaos.sh` for the kills, whose apps keep data in a volume and whose containers are compared before and after.
- **Q346** The Control Plane killed (SIGKILL) mid-Sync, while the Agent deploys an app whose one-shot migration takes a
  few seconds: the Agent finishes, its report waits in its outbox, and the Control Plane restarted closes that Sync as
  Succeeded from it; the app runs with its data, an unchanged app's container is the same one.
- **Q347** The standalone Source Server killed while it renders a new Revision: that Sync fails saying why, the apps run
  on untouched, and once it is back the next Sync works. The Agent killed mid-deploy: that Sync stays Running while the
  Agent is gone, as it may yet report it from its outbox; back without a report, the Control Plane closes it as Unknown,
  saying the Agent may have been stopped during it; the Agent restored its apps with their data, and a new Sync
  succeeds.
- **Q348** The repo cache repairs itself (Q139): a read of the cached clone that fails (a commit, a tree, a file, a
  diff), or a cache that can't be opened for anything but not being there yet, makes the Source Server delete that
  folder, clone the Repository again and retry once, logging a warning naming the folder and the error; failing again,
  the error is returned as before, naming the folder. A failed fetch (network, credentials) never does: it is nearly
  always not the cache.
- **Q349** Done when `chaos.sh` passes on macOS and the four Linux servers (the kills and the damaged cache, every app
  running with its data, nothing recreated that didn't change); the ticket names `systemd.sh` and `recovery.sh` for the
  reboot, the restore and the rebuild.

## Real-world run (M7-04, 2026-11-27 – 2026-12-12)

- **Q350** M7-05's README rewrite first; M7-04's row 1 (a fresh install from the README) is also M7-05's done-when.
  (Superseded in practice: `v0.2.0-rc.1` was cut from `main` first, 2026-12-12.)
- **Q351** The run installs from a published `v0.2.0-rc.1`; fixes ship as new release candidates; row 11 upgrades from
  one rc to the next.
- **Q352** (superseded by Q357–Q363) The maintainer's own VPS runs the Control Plane with an Agent on it (Q104), a
  Linux machine at home behind NAT rootless Podman; the paid test servers are not used.
- **Q353** (superseded by Q364) Forgejo for the private Git repository over SSH and the private registry.
- **Q354** The stacks really running on the VPS; the v0.1 reference stack if that's thin.
- **Q355** Who does what: the exact commands per row in TESTING.md first (one PR); the maintainer runs the rows; each
  finding is a fix PR "M7-04 row N"; a last PR records the results and closes the ticket. The helion VPS (managed today
  by v0.1) is converted to v0.2 as rows 1, 2, 3 and 10, after a restic backup: v0.1 stops managing it first, a v0.2
  Agent there with its Host Key added to `.sops.yaml`, the App of Apps created again, its stacks taken over by name.
- **Q356** The Control Plane on a Cloudflare subdomain, proxied for row 1's Cloudflare run. (Then, 2026-12-12: it stays
  proxied, SSL mode Full (strict), the machine's own name DNS-only; Caddy trusts `CF-Connecting-IP` from Cloudflare's
  ranges alone, Q284.)
- **Q357** The real-world machines are their own stack in omegacd-testinfra (`realworld/`, own state, key and label);
  the gate machines' `make down` never touches them.
- **Q358** Bare but for the one engine the README asks for before `install.sh`; OmegaCD installed by hand (rows 1, 2).
- **Q359** `omegacd-rw-cp`: Debian 13 amd64 (cx23), Docker Engine and Compose, the Control Plane and its own Agent.
  `omegacd-rw-host`: Ubuntu 24.04 arm64 (cax11), rootless Podman. One engine per machine.
- **Q360** The Host's firewall lets in only the maintainer's SSH: its Agent connects out, as behind NAT. A real home
  machine later, perhaps a VM on TrueNAS.
- **Q361** `omegacd-rw.obleey.com`, DNS-only, proxied for row 1's Cloudflare run.
- **Q362** helion is converted from v0.1 once this proof of concept holds.
- **Q363** The machines replace Q352's own VPS for the Control Plane; created on 2026-12-12 in nbg1.
- **Q364** Git and the registry come from GitHub for M7-04, replacing Q353's Forgejo: the private repository
  `obleey/omegacd-realworld` over SSH with a read-only deploy key, and ghcr.io as the private registry, the path helion
  takes today. The maintainer's Forgejo (home-only, SSH off) comes with M7-07.
- **Q365** Scenario 1b: the Control Plane from the `.deb` (README Option 2: systemd, `/var/lib/omegacd`,
  `/etc/omegacd/keys`) on a gate server (`make up`), not on the long-lived machines, which keep the Compose install
  (Option 1, row 1). Its Agent through the `.deb` is already row 1's step 5.
- **Q366** Add Host doesn't guess the Host's OS: its note says `install.sh` asks how to install the Agent, systemd (the
  default where apt is, Debian and Ubuntu: the `.deb`'s service) or container (anywhere else), and for `sudo` where it
  needs root. The command stays without `OMEGACD_AGENT_INSTALL`.
- **Q367** A Host's copied `.sops.yaml` rule matches its Applications' files: one `path_regex` for their folders
  (`^(apps/a|apps/b)/.*\.sops\.`), as `omegacd secrets init` writes one per Application; with none, or one at the
  repository's root, every `.sops.` file (`\.sops\.`), with a comment to narrow it once several Hosts share the
  repository. No longer a placeholder that matches nothing.
- **Q368** Git over SSH in the Compose install: the Source Server says a missing or unreadable `known_hosts` in
  OmegaCD's words, with its path and `OMEGACD_SSH_KNOWN_HOSTS` (go-git's own error names `SSH_KNOWN_HOSTS`, which
  OmegaCD doesn't read); `deploy/compose.yaml` mounts `./known_hosts` read-only into the Source Server; `install.sh`
  full writes it if missing, never over one there, with GitHub's, GitLab's and Codeberg's published keys embedded and
  dated; README → Git access says where it is per install and how to add a host (ssh-keyscan, fingerprint checked).
  This replaces Q233's "no `known_hosts` file" for the Compose install.
- **Q369** (row 6) After a reboot rootless Podman leaves the containers that ran (no restart policy) in state `created`,
  and nothing starts them; the Agent took them for Progressing and its Restore did nothing. A container only created is
  Progressing only while a Sync of its Application runs on the Agent (the engine knows), else Degraded; Restore and
  Self-Heal treat a created container as not running, whatever its Health, so Compose brings it up, logged at Info
  ("restoring"). An App of Apps Sync still syncs only OutOfSync children (by design): a Synced child that is down
  shows Degraded, and Self-Heal or the next restore starts it.
- **Q370** (row 5) A pull a registry refused (Docker's "unauthorized", "no basic auth credentials", "pull access
  denied"; Podman's "invalid username/password", "requested access to the resource is denied") is said in OmegaCD's
  words before the engine's: "pulling IMAGE: HOST refused it (unauthorized): add a credential for HOST in Settings →
  Registry credentials", or, when a credential for HOST was sent, "HOST refused the credential for it: check it in
  Settings → Registry credentials". The images named are the project's still missing after the failure; with none
  missing the error stays as it was. Never the credential (Q62).
- **Q371** (row 4) In the Compose install the Control Plane's settings come from `.env`: `deploy/compose.yaml`'s
  `omegacd` service passes `OMEGACD_WEBHOOK_SECRET`, `OMEGACD_POLL_INTERVAL`, `OMEGACD_TRUSTED_PROXIES`,
  `OMEGACD_HISTORY_KEEP`, `OMEGACD_HISTORY_MAX_AGE`, `OMEGACD_LOG_LEVEL` and `OMEGACD_LOG_FORMAT` with empty defaults
  (each reads empty as unset), the Source Server the two log settings; the rest compose.yaml sets itself. A proxy
  override's `OMEGACD_TRUSTED_PROXIES` wins. `install.sh` full makes a webhook secret into `.env` when it has none
  (32 random bytes, hex, `.env` mode 0600), never prints it, says where it is, and keeps it on a rerun.
- **Q372** (row 1, first planned for M7-08) A failed login logs at Warn with the client address, as `clientIP`
  resolves it behind trusted proxies, and the username tried (its first 64 bytes), never the password (Q62); a login the
  throttle refuses (429) logs once per backoff, not per request.
- **Q373** (row 4, first planned for M7-08) A webhook refused (an unknown provider, a bad signature or Bearer, a body
  not in its format) logs at Warn with the provider, the client address and why, never the secret or the signature;
  an accepted one at Info with the provider, the repository URL (its user and password taken out, as the Source
  Server does) and the Applications it refreshes, or that no Application uses it.
- **Q374** (row 7) A rollback run on the Host (`omegacd agent rollback`) shows in History as "rolled back on HOST with
  omegacd agent rollback", not an empty message; a failed one keeps its error.
- **Q375** (row 7, docs) README → the Agent with systemd gives `omegacd agent rollback` for the rootless user unit
  too: `set -a; . ~/.config/omegacd/agent.env; set +a; omegacd agent rollback [APP [REVISION]]`.
- **Q376** (row 4) An App of Apps' Sync says what it did to its children, in History and the Control Plane's log:
  "synced to SHA; created a; updated b; c not in Git (Prune off)", or "…; pruned c (volumes kept)", names sorted;
  just "synced to SHA" when nothing changed. The Agent removes the App of Apps' folder in its work dir with its last
  child, only when empty.
- **Q377** (row 9) A connection refused or locking the Host never overwrites the Host's recorded facts (hostname,
  engine and version, OS/arch, work dir): the lock is decided before they are recorded, and an Agent refused for its
  version records only its version and why. The lock records each connection's own facts beside its address and
  since when, and the Hosts page shows them side by side, so whoever unlocks can tell the Host's Agent from a copy.
  README → Security: the Agent's state dir (`signing.key`, `host.key`, the cache of deployed Revisions, secrets still
  encrypted but readable with `host.key`) is as sensitive as the secrets; the lock only keeps a copy from the Control
  Plane.
- **Q378** (row 9) The Control Plane remembers the keys a Host delete revoked (its current and a rotation's previous
  key, in `revoked_keys`). Their Agent is told first "this Agent's Host NAME was deleted and its key revoked: add the
  Host again for a new invite"; with its used invite still set, that invite's refusal follows. A new invite enrolls it
  again as before.
- **Q379** (row 14) The Control Plane logs once at Warn when the standalone Source Server becomes unreachable and once
  at Info when it answers again, naming the configured address (`OMEGACD_SOURCE_SERVER`), never per call; the
  Application's Unknown message names that address first, gRPC's words after: "Source Server https://source-server:9090
  unreachable (OMEGACD_SOURCE_SERVER): …".
- **Q380** (row 14, a bug) An Agent's folder for an Application is its own also when this Control Plane's containers
  of that Application's Compose project run from it (the owner label, M7-09, and Compose's working_dir label), so an
  Agent reinstalled with its keys (M4-07), its database empty and its folders still in RAM, deploys into them again;
  the App of Apps' folder with it. Never for another OmegaCD's project or one without an owner.
- **Q381** (row 14) When the Source Server answers again, the Control Plane refreshes at once the Applications it left
  Unknown for that reason (and their Auto-Sync runs), instead of at the next poll.
- **Q382** (row 12) Every delete shows "Deleting" live from its start: the Application's view carries how it is
  deleted while the delete runs (as well as while it waits for an offline Host, Q83), and an event goes out as it
  starts, so a stack slow to stop shows it; a removal that fails clears it, its error shown as before.
- **Q383** (row 9) One Agent per machine. The Agent reads the machine's ID (`/etc/machine-id`, else
  `/var/lib/dbus/machine-id`; `OMEGACD_AGENT_MACHINE_ID_FILE` instead, for tests) and sends its sha256 in its Hello
  (field 11, `machine`; the ID itself never leaves the machine). `deploy/agent.yaml` mounts the Host's
  `/etc/machine-id` read-only (`OMEGACD_MACHINE_ID_FILE` picks another). The Control Plane records each Host's machine
  (that hash) and refuses an enrollment (before the invite is used, said on the invited Host) or a connection (said
  on the Host's Agent) whose machine is another Host's: "this machine already runs the Agent of Host NAME: one Agent
  per machine (Q383)". The same Host's Agent (reinstalled with its keys, a rotated key) is fine; a Host deleted frees
  its machine. An Agent without a machine (macOS, an older Agent) isn't checked, said at Info once per Host; the hash
  is logged at Debug only.
- **Q384** (row 10, the maintainer's decision A; replaces Q119's "a hand-started project is adopted as it is" for the
  Agent) A takeover (`adopt: true`) recreates once every container of the project that doesn't carry this Control
  Plane's owner label, a hand-started stack's too: Docker can't add a label to a running container, and one left
  unlabelled would be left behind by an owner-aware delete or Prune (M7-09). Named volumes and data paths stay; the
  next Sync recreates nothing for it. `omegacd import` says so for every stack.
- **Q385** (row 10) `omegacd import` without `--repo-url` gives the new definitions the repoURL the definitions file's
  entries already use when they all agree (the URL OmegaCD has a credential for), else the origin remote; where the
  origin differs from the file's, or the file has several, it says which it took.
- **Q386** (row 10) The import's warnings print a mount's source whole: `${OMEGACD_DATA:-omegacd-data}` is read up to
  the colon after its closing brace, not cut at its `:-`.
- **Q387** (row 10) The CLI says which server it talks to: `omegacd version` prints the server and its version; a
  table's output ends with "server URL (vX.Y.Z)" on stderr (JSON stays as it is); a v0.1 server answering a v0.2 call
  with 404 is named for what it is: "URL runs OmegaCD v0.1.x: this CLI is v0.2…".
- **Q388** (issue #62) helion (production data) is converted only after the v0.2.0 release (M7-08's security review
  done, a quiet week of use on an rc). Before it, without touching helion: a conversion runbook (read-only on helion;
  each step with its way back), a rehearsal on rw-cp with one of helion's stacks and dummy data (onlyoffice: Postgres +
  RabbitMQ), and a restic restore drill into a test volume.

## Settings in one file (M7-10, 2026-12-12 – 2026-12-13)

- **Q389** One `omegacd.yaml` with sections `controlPlane:`, `sourceServer:`, `agent:`; each process reads its own
  (`omegacd server` and `reset-admin-password` the first, `omegacd source-server` the second, `omegacd agent` and its
  `restore --files` and `rollback` the third). The .deb: `/etc/omegacd/omegacd.yaml`, root's, 0640 with the
  `omegacd-config` group its users are in; Compose: next to `compose.yaml`, mounted read-only at
  `/config/omegacd.yaml` (`OMEGACD_CONFIG`; beside the keys volume at `/etc/omegacd`, not in it), 0640 with the
  user's group, which the containers join (`OMEGACD_CONFIG_GID` in `.env`; as root, the image's group 10001); a user's
  Agent: `~/.config/omegacd/omegacd.yaml`, taken where it exists (a home the process can't look into counts as none),
  else the system's. `OMEGACD_CONFIG` names another, which must then exist; a file there but unreadable or invalid
  fails the start, naming it and why.
- **Q390** An environment variable overrides the file (an empty one counts as unset, as the processes always read
  them): a one-off override stays possible; `config show` names it as the source.
- **Q391** Secrets may be in the file, but a process refuses to start when others than its owner and the owner's group
  may read it, or the group may write it (allowed: 0600, 0640, 0400…), saying the path, its mode and the chmod; the
  Agent's decrypted files (0640 with its secret group, Q58) pass. Docker's folder made for a missing bind-mount source
  is refused naming the file to create.
- **Q392** camelCase keys: the variable's name without `OMEGACD_` and the section's own `AGENT_` or `SOURCE_`
  (`pollInterval` ↔ `OMEGACD_POLL_INTERVAL`; `workDir` ↔ `OMEGACD_AGENT_WORKDIR`, `dockerHost` ↔ `DOCKER_HOST`); a
  list is a value, joined with commas. An unknown section or key, or one twice, fails the start, naming its line and the
  nearest known one. `omegacd config show [--section NAME]` prints the settings in effect, secrets as `••••`, each with
  where it comes from.
- **Q393** Before v0.2.0 and before M7-05: the README documents the file only; `install.sh` writes `omegacd.yaml`
  (Compose's own variables — image, port, domain, `COMPOSE_FILE`, `OMEGACD_CADDYFILE`, `OMEGACD_CONFIG_GID` — stay in
  `.env`).
- **Q394** A self-managed Control Plane (Q104) keeps it in Git as `omegacd.sops.yaml`, only the secret keys
  (`webhookSecret`, `invite`) encrypted with SOPS's `encrypted_regex`, the MAC still covering every value; its Agent
  decrypts it into the RAM work dir, and the Control Plane never decrypts. `omegacd import` converts a running Control
  Plane's `omegacd.yaml` that way when the file holds known keys only (another file of that name is encrypted whole).
  A broken file is undone with `omegacd agent rollback omegacd REVISION` on the Host.
- **Q395** (changes Q390) The env files are dropped before v0.2.0: no `/etc/omegacd/omegacd.env`, `agent.env`,
  `~/.config/omegacd/agent.env`, nor OmegaCD's settings in Compose's `.env`; the units lose `EnvironmentFile=`, the
  .deb's paths move into its `omegacd.yaml`. Variables stay a deliberate override. `install.sh` (Compose's `.env`, a
  user's `agent.env`) and the .deb's postinst (`/etc/omegacd/*.env`) move them into `omegacd.yaml` once, keeping the
  values, saying which, then delete them (from `.env` only OmegaCD's keys). A process finding one of them in
  `/etc/omegacd` or `~/.config/omegacd` refuses to start, naming it, so no setting is lost without a word.
- **Q396** `omegacd config example` prints a whole commented `omegacd.yaml`: the three sections, every key with its
  default, what it does and its variable, commented out unless set, so the file changes nothing until a line is
  uncommented. `--update FILE` keeps FILE's lines and values and appends the keys new in this version, commented, under
  "# new in VERSION"; `--set`/`--env-file` set values (replacing the key's line), `--default` sets one only where the
  file doesn't, `--section` limits where. `install.sh` and the .deb write their files with it. The keys, defaults and
  comments are one table in `internal/config`, from which the check, `config show`, `config example`, the Agent's
  `--help` and README → Configuration's tables are made; a test fails when the README's differ.
- **Q397** `deploy/agent.yaml` is `deploy/compose.agent.yaml`: beside `omegacd.yaml`, "agent.yaml" read as the Agent's
  settings. `COMPOSE_FILE=compose.agent.yaml` in its folder's `.env`; `install.sh` removes an old `agent.yaml`.
- **Q398** The .deb runs a standalone Source Server, as Compose does: `omegacd-source-server.service`, its own user
  `omegacd-source` (in `omegacd-config`), data in `/var/lib/omegacd-source`, listening on 127.0.0.1:9090 only. The
  postinst makes the mTLS pair once (`/etc/omegacd/source-tls/server` the Source Server's alone, `client` the Control
  Plane's) and writes `controlPlane.sourceServer: https://127.0.0.1:9090` with its TLS dir into `omegacd.yaml` where
  the file doesn't set them. The Control Plane's unit `Wants=` it, so it runs where the Control Plane does, not on every
  Agent-only Host. An upgrade from an in-process install moves `source.key`, `credentials.age` and the Git cache
  (`repos`, `blobs`, `staging`) from `/var/lib/omegacd` once, saying so; purge keeps them.
- **Q399** `install.sh` colors its output on a terminal only (`[ -t 1 ]`, `[ -t 2 ]` for errors), never with
  `NO_COLOR` or `TERM=dumb`: a green ✓ for a step done, a yellow ! for what to know, a red ✗ for an error, bold for the
  address, the first password, the fingerprint and the next step; the texts stay as they were. `OMEGACD_COLOR=always`
  forces colors, a test hook. The .deb's postinst marks its messages the same way.
- **Q400** `deploy/compose.yaml` publishes the Control Plane's port on 127.0.0.1 only (`127.0.0.1:${OMEGACD_PORT}`):
  bound to every address, OmegaCD was reachable over plain http on the public address without a proxy, the first login
  unencrypted. The proxy overrides' own `ports: !override` went with it.
  The .deb too (finding 33): its unit's `OMEGACD_ADDR=:8080` is gone, its `omegacd.yaml` says `addr: 127.0.0.1:8080`,
  and its first install says to put a proxy in front or tunnel over SSH.
- **Q401** `install.sh` full asks for a domain for HTTPS (`OMEGACD_DOMAIN`; empty: none for now) and, given one, whether
  Cloudflare's proxy is in front (`OMEGACD_CLOUDFLARE=1`): it fetches `deploy/proxy`'s Caddy files of its release,
  writes `OMEGACD_DOMAIN`, `OMEGACD_CADDYFILE` and `COMPOSE_FILE=compose.yaml:proxy/caddy.yaml` into `.env`, starts
  everything and waits, two minutes at most, for `https://DOMAIN` to answer with a valid certificate; else it says the
  likely causes (the name's address and this machine's, ports 80 and 443, Cloudflare's SSL mode Full (strict)) and
  leaves it running. A rerun keeps the domain; a `COMPOSE_FILE` naming another proxy is kept, said. Done: "OmegaCD is
  at https://DOMAIN" in bold. `OMEGACD_HTTPS_WAIT` shortens the wait for tests.
- **Q402** Without a domain, `install.sh` prints how to reach OmegaCD safely from the user's computer: an SSH tunnel,
  then http://localhost:8080, never an http:// address on the network. Run over SSH, it takes the address and port
  the user reached from `SSH_CONNECTION` (`-p PORT` unless 22) and the login before sudo (`logname`, else `SUDO_USER`,
  else `id -un`): `ssh -p 4022 -L 8080:127.0.0.1:PORT USER@ADDRESS`; otherwise `YOUR_USER@THIS_SERVER`, saying what to
  fill in, with the default route's source address as a hint.
- **Q403** (finding 34) Add Host's address field starts with `controlPlane.publicURL` (`OMEGACD_PUBLIC_URL`, new: no
  earlier setting named the Control Plane's public address) where it is set, else the browser's origin; `install.sh`
  sets it to `https://DOMAIN` with a domain (Q401). The dialog warns next to the field when the address is loopback on
  another port than the Control Plane's own ("localhost:8090 looks like a tunnel or proxy on your computer"), or
  differs from the configured public one. `/api/version` carries both, `publicURL` and `port`: a public address and a
  port, nothing secret.

## Real-world run, findings 36–43 (M7-04, 2026-12-13)

The container Agent tried on `omegacd-rw-host` (rootless Podman, rc.2) didn't come back after a reboot (36–38); fixed
for rc.4 with what the run found beside it (39–42), and one more found while testing the fixes (43).

- (finding 36) With Podman, `install.sh` runs the container Agent with `podman compose` and `podman run`, no Docker CLI
  needed; with no Compose provider it names the package (`docker-compose-v2` on Ubuntu, `docker-compose` on Debian, or
  `podman-compose`). No `podman run` path of its own.
- (finding 37) `deploy/compose.agent.yaml` has `restart: always`: Podman's `podman-restart.service` starts only those
  at boot. `install.sh` enables it, lingering and the events-in-files drop-in for the container Agent too.
- (finding 38) A rootless engine's work dir is in RAM: `install.sh` writes `~/.config/user-tmpfiles.d/omegacd-agent.conf`,
  so the user's systemd makes it at boot (Podman doesn't make a bind mount's missing source; Docker does).
- (finding 39) `install.sh full` / `install.sh agent` (`sh -s agent` after a pipe) pick the mode; any other argument is
  refused with the usage.
- (finding 40) With an Agent installed the other way on the machine (systemd ↔ container, the same engine) holding
  keys and the new one none, `install.sh` offers to move its state (default yes, `OMEGACD_AGENT_MOVE=no` refuses):
  that Agent is stopped and disabled, its keys, database and cache copied, and its copy removed once the signing keys
  match, so the Host keeps its identity (Q383). The work dirs are the same path both ways. A disabled system unit
  stays off through a package upgrade.
- **Q428** (finding 41) While its Host is offline an Application keeps its last known Health (Q185), as decided; the
  views say the Host is offline as of the read, not of the last reconcile, and `app list` shows `Healthy (offline)`.
- (finding 42) The server, the Source Server and the Agent log `stopping` with the signal when one stops them.
- (finding 43) A container `podman-restart.service` can't start (an app whose files the Agent hasn't restored yet)
  fails the unit, and systemd then kills the containers it did start, the Agent's too: `install.sh` adds the drop-in
  `SuccessExitStatus=125` (`podman start`'s exit code), for the user units and the container Agent alike.

## Real-world run, findings 44–58 (M7-04, 2026-12-13)

rc.3 on the real-world machines (#62): the Agents and the Control Plane upgraded, the Control Plane imported to manage
itself (Q104), rows 16b–e, row 13 (recovery from a backup and from nothing). Order of that work: **Q431** rc.3 by
`install.sh` first, then the import; row 16a (an upgrade through Git) with rc.4. Row 13: **Q442** "nothing" is the
Control Plane's database and Master Key, the Source Server kept; **Q443** the README's order; **Q444** the Control Plane
taking itself over included; **Q445** run on rc.3.

- **Q432** (44) install.sh strips the color codes from the package's relayed lines (apt gives dpkg a terminal) where
  its own output has none.
- **Q433** (45) The postinst moves a lingering user's `~/.config/omegacd/agent.env` into their `omegacd.yaml`, as that
  user, before restarting their Agent; one it can't move leaves that Agent as it was, saying what to run.
- **Q434** (46) A start cancelled by a stop logs no WARN/ERROR for what failed only because of it (the engine's
  detection, the restore, Self-Heal); the `stopping` line says why, and the Agent ends there.
- **Q435** (35) install.sh restarts the Agent's unit only when its settings file changed or it isn't running; the
  package restarts a running one on its new binary.
- **Q436** (47) install.sh's `docker run` / `podman run` with `-q`.
- **Q437** (48) import lists an encrypted file once, as a secret: `omegacd.yaml → omegacd.sops.yaml (its secret keys
  only: webhookSecret, invite)`.
- **Q438** (49) Importing a Control Plane's stack: `OMEGACD_CONFIG_GID` in its `.env` is the Agent's secret group (the
  import runs on the Agent, which knows it); an Agent without one refuses the stack, naming what to set.
- **Q439** (50) `app sync --wait` on an App of Apps waits for its children that sync with it; those with Auto-Sync off
  and never synced are named, not waited for; a timeout says what it still waited for.
- **Q440** (51) import says where a stack ran from and that the folder is unused after the takeover but for its data
  folders; `install.sh full` refuses a Control Plane whose containers are `managed-by=omegacd`, pointing at Git.
- **Q441** (52) The Agent's reconnect wait doubles 1, 2, 4, 8 s, then stays at 15 s (was a minute), ±20 % jitter.
- (53) README: restoring into Compose's data volume, as uid 10001.
- (54) `omegacd login URL`: the token asked for without echo on a terminal, else read from stdin.
- (55) install.sh prints the running Agent's fingerprint, read from its log since it started, not an earlier one's.
- (56) import writes a `.sops.yaml` rule for the Host of a stack with secrets, so `secrets rekey` keeps them encrypted
  for its current keys.
- **Q449** (57) With `adopt: true`, the folders the adopted project's containers run from are the Agent's own,
  another OmegaCD's or ownerless, and with them its App of Apps' folder: recovery from nothing works as Q342 has it.
  Without adopt, Q380 stands. `recovery.sh` keeps the old work dir.
- **Q450** (58) compose-go's own log lines (logrus) go into each process's log at DEBUG, prefixed `compose:`: a
  variable from an encrypted `.env` is unset everywhere but on the Host. compose-go's global logger knows no
  Application, so the lines can't name one.
- **Q446**, **Q447** Toasts only for the viewer's own actions, only when they go wrong, like Argo CD's: #191 (M8).
- **Q429**, **Q430** UI sessions end after 30 minutes idle and 12 hours at most: #190 (M7-13).

## The gate's lost targets (Q448, 2026-12-14)

The gate on `62b9ab3` failed three targets with "exited with 1" and no failing test: the Mac slept with its lid closed
(`Clamshell Sleep` at 00:06, which `caffeinate -i` doesn't prevent), woke only for a minute now and then, and
`test/linux.sh` gave up on each target after 10 minutes without a connection while the servers ran on.

- **Q453** `test/linux.sh` waits for a lost connection however long it takes, saying so every 10 minutes (Ctrl-C stops
  it), then picks up the rest of the run's output and its exit code. The real reboot's setup and check run detached
  too, so a connection lost during either doesn't fail them.
- **Q454** Overnight, the gate runs as `caffeinate -s make gate` with the lid open: `-s` keeps the Mac awake on AC
  with the display off; a closed lid sleeps anyway without an external display.

## Real-world run on rc.4, findings 59–63 (M7-04, 2026-12-14)

rw-host's Agent moved from its user unit into a container on rootless Podman with rc.4's `install.sh`, then a real
reboot: the Agent didn't come back (62).

- **Q456** (finding 62) A user's `systemd-tmpfiles-setup.service` may be disabled (rw-host's was), so
  `~/.config/user-tmpfiles.d` never ran and Podman couldn't start the Agent's container at boot (its work dir, a bind
  mount's source, missing), which `SuccessExitStatus=125` hid. `install.sh` makes the work dir in the
  `podman-restart` drop-in instead (`ExecStartPre=/bin/mkdir -p -m 0750 WORKDIR`), and the drop-in logs when the
  Agent's container isn't running after it, without failing the unit (failing it would stop the containers it started,
  finding 43). The simulated reboot no longer runs tmpfiles; the gate's real reboot covers a container Agent on
  rootless Podman.
- **Q457** (findings 59, 60) `install.sh` doesn't choose rootful Docker for a container Agent when this user can't use
  its socket (not in the docker group, not root): the next engine is the default. Named anyway, it's refused saying
  how: the docker group, sudo, or another engine. "Checking Docker…" checks the engine answers (`docker info`).
- **Q458** (finding 61) With keys in both the systemd unit's state and the container's volume, `install.sh` refuses,
  naming both fingerprints and how to remove each, instead of starting a second Agent.
- **Q459** (finding 63) `podman compose`'s banner silenced (`PODMAN_COMPOSE_WARNING_LOGS=false`); after a move or an
  upgrade, an Agent the Control Plane approved already, `install.sh` says there's nothing to approve: it waits up to
  15 s for the Agent's log to say approved or waiting for an admin.
- **Q464** (finding 64, found on rw-nat, Q463) Rootful Docker disabled for a rootless one leaves its socket file:
  `install.sh` took it for an engine, installed the system unit and its Agent enrolled with no engine. Rootful Docker
  counts only while `docker.service` or `docker.socket` is active (where systemd is).
- **Q465** The README gets a "Rootless Docker" section: Debian's and Ubuntu's packages, rootful Docker disabled, the
  user's subordinate IDs and lingering, Docker's setup tool with Debian's contrib folder on `PATH`, and its user unit
  enabled where the tool stops before it.
- **Q463** A Host behind NAT for real: an OrbStack machine on the maintainer's Mac (`omegacd-nat`, Debian 13 arm64,
  rootless Docker), enrolled into rw-cp as `rw-nat`. On rc.4: the .deb user unit by `install.sh`, an app with a
  secret and a bind-mounted file, and through a restart of the machine (the restore unit before Docker, the app back
  with its files, the Agent reconnected): ✅ but for 64.
- **Q466** (finding 65, on rw-nat) A move carries the other install's agent settings that mean the same in both
  (`controlPlane`, `cacheRevisions`, `logLevel`, `workDirAllow`), the ones given over them; others it sets are named,
  not carried (a path such as `caFile`; `dockerHost` is each install's own). Moving into the user unit, the keys moved
  before the settings were checked, so a refusal left no Agent running: they move only once the settings hold.
- rw-nat on rc.4 (Q463): moved from the user unit into a container on rootless Docker and through a restart (the
  Agent's container started by Docker, the files restored, the app recreated, reconnected) ✅; both directions again
  with this branch's install.sh, the address carried ✅.
- A restore with the files missing recreates the app's containers (`internal/agent/offline.go`), so bind mounts
  re-attach to the restored files: by design, not a finding.

## The retest before v0.2.0 (M7-04, 2026-12-14)

Findings 36–63 changed install.sh, the .deb, the Agent's move and reboot, import and login: the rc.1–rc.3 results no
longer prove the release.

- **Q460** Frozen at rc.5 (findings 44–63): only fixes for what the retest finds go in after it. First the current
  machines upgrade from rc.4 to rc.5 (`install.sh` on both, the Control Plane through Git: rows 11, 16a), as real
  installs do, with what they carry (a moved Agent, an imported stack). Then a clean slate: `make rw-down`,
  `make rw-up`, rows 1–14 and 16 from the README only, rootless Docker on the Host, each recorded in TESTING.md with
  its date and rc. A finding: a fix, a new rc, its row run again and every row whose code the fix touched (an
  install.sh or .deb fix: rows 1, 2, 11). Row 15, a week of normal use, last on those machines; its rc becomes v0.2.0.
- **Q461** The current machines are deleted once the rc.5 upgrade on them has passed.
- **Q462** The clean slate outside the machines too: a new repository `omegacd-realworld-2` (the old one kept as the
  record), its webhook and deploy key made by the README's steps, the Cloudflare DNS record pointed at the new rw-cp by
  the maintainer, a new `omegacd login`; the maintainer's age key stays.

## The retest from a clean slate, findings 66–74 (M7-04, 2026-12-15)

rc.5 on the current machines first (Q460): rw-host's container Agent through a real reboot (finding 62 fixed), rw-cp
and its Control Plane through Git, rw-nat. Then `make rw-down`, the NAT machine deleted, `make rw-up` with a bare Host,
a new repository `omegacd-realworld-2`, and rows 1–10, 12–14, 16b/c/e from the README only; the Host with rootless
Docker, then rebuilt with rootful Docker for rows 2, 3, 6 and 8 again. All passed but for the findings below; 16a
(an upgrade through Git) waits for rc.6, 16d needs an Agent from before rc.3 (passed on rc.3), row 15 is last.

- **Q467** A clean slate for every machine, rw-nat included.
- **Q468** (67) A Cloudflare WAF rule that lets only some addresses reach OmegaCD must leave out
  `/.well-known/acme-challenge/`, or Caddy never gets its certificate: in the README's Cloudflare part and in
  `install.sh`'s likely causes.
- (66) Podman 4.9's "Executing external compose provider" banner: Podman's own, harmless; not fixed.
- **Q472** (68) `install.sh` agent mode leaves out the package's Control Plane lines (where it listens, the Source
  Server's certificates). Decided as "only when the Control Plane's unit is enabled"; built in `install.sh` instead:
  on a first install that unit is never enabled yet, so the postinst would have hidden them from `apt install` of a
  Control Plane too.
- **Q469** (69) The README's rootless Docker steps use Docker's own repository on Debian and Ubuntu alike: Ubuntu's
  `docker.io` has no rootless setup tool and its `docker-compose` is Compose v1. Run as written on rw-host.
- **Q470** rw-host rebuilt bare and given rootful Docker after the rootless rows; rows 2, 3, 6, 8 again on it.
- **Q473** (70) A Sync waiting for its Host names it once: "waiting for Host edge: its Agent is not connected"; the
  hub's errors say "its Agent".
- **Q474** (71) import resolves a mount's variables with the stack's `.env` before warning: none for a volume's name,
  an absolute path or a file it copied; a relative path it didn't copy is named with what it resolves to.
- **Q471** (72) An unreachable standalone Source Server is probed every 5 s, so what it left Unknown refreshes within
  seconds of it answering (Q381's `OnBack` had waited for the next poll: 116 s on rw-cp), a webhook lost meanwhile
  included.
- **Q475** (73) `app list` and `app get` show an Application waiting for its Host's Agent to remove it as Deleting,
  as the UI does.
- **Q476** (74) `omegacd backup` says what the tar holds: the Git credentials only with the built-in Source Server,
  else where the standalone one keeps them.
- **Q477** The tracker tidied (2026-12-15): #44 (M4-05, done in PR #125) closed; a milestone **After v0.2** holds the
  deferred tickets, reopened where they had been closed (#56 M6-04 Kubernetes, #87 M6-07 and #88 M7-06 RHEL family,
  #126 M4-12 Ubuntu 26.04); milestones M1–M6 closed; #9 closed (fixed by M6-05, Q323, Q324).
- **Q478** The order to v0.2.0: the 67–74 fixes, rc.6 and row 16a; M7-11 (`app set`) and M7-13 (UI sessions), small
  and decided, M7-13 changing the UI; M7-12 (HTTPS and proxies); M8-01–M8-04 and the toasts (#191) on the final
  behavior; M7-05 (docs and screenshots of the finished UI); M7-08 (the security review of the finished product); row
  15 (a week of normal use) on that rc; M8-05 (release notes) and M8-06 (v0.2.0). M7-07 (Forgejo) whenever suits.

## Sync Policy from the CLI (M7-11, 2026-12-15)

Built as grilled (Q421–Q425). Two notes from building it:
- **Q479** Q422 rested on a wrong reading of the UI: its switch kept Self-Heal on, inactive, when Auto-Sync went off
  (its form didn't check at all). Now one rule, as Prune volumes already had: turning Auto-Sync off turns Self-Heal
  off, in the switch, the form (Self-Heal disabled without Auto-Sync) and `app set --auto-sync=false`, which says
  so; the API's create and update refuse Self-Heal without Auto-Sync and Prune volumes without Prune. An Application
  from Git keeps being taken as written (Prune volumes without Prune dropped, Self-Heal without Auto-Sync inert), so a
  definitions file that worked before still does.
- Q423: a Child Application doesn't know its single definitions file (its App of Apps reads every one in its path), so
  the refusal names the App of Apps and that path in its repository.
- **Q480** (M7-04 finding 75) `app delete --forget` on a Child Application still in Git is refused, as a plain delete
  is: its App of Apps would create it again at its next Sync, on an offline Host in a loop. Not while that App of Apps
  is being deleted: forgetting a child on a Host gone for good is how its delete finishes.

## UI sessions (M7-13, 2026-12-15)

Built as grilled (Q429, Q430). How:
- The UI marks the API requests it makes within a minute of a click, a key or a back/forward navigation
  (`X-Omegacd-Active`); only those slide a session, to `sessionIdle` from now, never past its end (the login plus
  `sessionMax`, kept with the session in the database). Polling alone doesn't, so an idle tab's next request gets a
  401 and the UI's login page.
- An open stream (the live events, followed logs) checks its session every 15 s without sliding it and ends with it,
  so an idle tab doesn't keep receiving live state.
- Sessions from before the upgrade have no end: idle only, nobody logged out by the upgrade.

## HTTPS and proxies on real networks (M7-12, 2026-12-18)

Grilled on 2026-12-13 (Q404–Q420, Q426, Q427; in issue #187). Before building:
- **Q481** Q427's rule in a container: `compose.yaml` passes `OMEGACD_BIND`, the address its port is published on, into
  the Control Plane's container, which checks that address when it is set, else its own listen address. An unspecified
  address in a container without `OMEGACD_BIND` (a bare `docker run -p`) isn't checked: its exposure is `-p`'s, and it
  says so in its log.
- **Q482** A private CA reaches Add Host as a setting: `install.sh` (`internal`, `files`) writes
  `controlPlane.caFingerprint`, the SHA-256 fingerprint of `ca.pem`. With it set, Add Host's commands add
  `OMEGACD_AGENT_CA_FILE=/etc/omegacd/ca.pem` and say to copy `ca.pem` from the Control Plane's folder to the Host first,
  comparing the fingerprint; `install.sh` agent copies the file where its Agent reads it and writes `caFile`. The
  fingerprint is shown to logged-in users only, never downloaded (Q407).
- **Q483** One branch, a commit per part, one gate and one PR; the homelab rows (Q410) on the next rc, after the merge.
- **Q484** A Sync outlives its connection (refines Q346; found by the gate on e0ef4c9, `chaos` on ubuntu2404-arm64: the
  Control Plane killed 52 ms into a deploy, while the Agent asked it for the registries' credentials, failed the Sync).
  The Agent asks a request whose connection dropped (a file, the registries' credentials) again over the next
  connection approved, waiting up to 2 minutes for it: a Control Plane restarting, not one gone for good, as the Agent's
  lock stays held meanwhile (Self-Heal waits); none back by then fails the Sync, saying so. The Control Plane serves an
  Agent, besides the files of the Desired States sent on that connection, the files of a Sync still Running on its Host,
  from that Sync's kept render (Q120), so a Control Plane restarted mid-Sync serves them too; no other Host's files.
  Re-sending the Desired State instead was weighed: an Agent that finished meanwhile would deploy it twice.
- Built (2026-12-18):
  - `public` is Caddy's own choice (Let's Encrypt, ZeroSSL besides, its own CA for `localhost`); `OMEGACD_ACME_CA` takes
    `tls/public-acme.caddy` instead, through Compose's `${OMEGACD_ACME_CA:+-acme}`. Naming Let's Encrypt explicitly
    had taken `localhost` off Caddy's own CA.
  - `files` mounts the folder holding the certificate, the key and what their links point to (certbot's `live/` and
    `archive/`) at the same path; the reload after a renewal needs `--force`, Caddy skipping an unchanged config.
  - `omegacd-caddy:2.10-<version>` (Caddy 2.10, caddy-dns/cloudflare v0.2.4), its digest written into that release's
    `install.sh` and `SHA256SUMS`.
  - install.sh: `--remove-orphans`, so Caddy stops when a proxy of yours replaces it; `none` as the domain removes it;
    a domain given on a rerun turns `none` into `caddy`. Moving an Agent between systemd and a container doesn't carry
    its CA: give `OMEGACD_AGENT_CA_FILE` again.
  - e2e `https-modes`: `cloudflare-dns` against Cloudflare's real API with a token it refuses, not a stubbed DNS API
    (caddy-dns/cloudflare has no address to point elsewhere); "another machine" is an address on a Docker network of
    the test machine, its proxy's own requests not simulated.
- **Q493** (refines Q418; found by CI on PR #200, its runners behind NAT) A proxy on another machine at a public
  address is refused as well, not only this machine's address on the route to it: a machine behind NAT reaches a public
  proxy from a private address, and the plain http still crosses the internet. `OMEGACD_BIND_PUBLIC=yes` allows both.
- **Q494** (found by the gate on 4c3d36c: Debian 13's Docker 26 hands out the next address pool after a network is
  deleted, so late in a run a project's network took 172.30.0.0/16 and the Caddy network's fixed 172.30.255.0/29 no
  longer fitted) The fixed subnets leave Docker's default address pools (172.17-31.0.0/16, 192.168.0.0/16): the proxy's
  network is 172.16.255.0/29 (`OMEGACD_PROXY_NET`), `proxy/host.yaml`'s 172.16.253.0/24 (`OMEGACD_NET`); no network
  Docker numbers itself takes them, on any version, however many there are. An install whose proxy network is on the
  old default keeps it: install.sh writes `OMEGACD_PROXY_NET=172.30.255` into `.env` and says so, so an upgrade moves
  no network (an older Compose wouldn't recreate it). A subnet clash with a LAN or VPN on 172.16 stays the settings'.

## M8 design check (2026-12-18)

- **Q485** The toasts (#191, Q446) first, as **M8-07**, its own PR: M8-01 then walks the final behaviour. M7-04's rows
  wait for rc.7 (#200 merged): row 16a, M7-12's homelab rows (Q410); row 15 stays last (Q478).
- **Q486** Playwright, decided against in M5 (Q158), comes with M8-07: browser tests in `web/e2e` against the real
  binary, which also take M8-01's screenshots and run M8-02's accessibility check. `@playwright/test` pinned to nix's
  `playwright-driver` (1.65.2): on the Mac its browsers come from nix (`playwright-driver.browsers`), on the gate
  servers Playwright's own Chromium at that version, installed by omegacd-testinfra's role; the gate runs it on Linux.
  UI coverage stays out of Q96 (Q135).
- **Q487** M8-01 walks every screen locally: a Control Plane and Agents on OrbStack (rootful, rootless, a container
  Agent), each state (offline, locked, queued, errors) produced by a script, so its screenshots can be taken again.
- **Q488** Before/after screenshots are committed under `docs/screenshots/<ticket>/` and referenced in the PR.
- **Q489** Only v0.2.0 ships; v0.1 goes entirely (refines Q97, replaces Q8): at M8-06 the `v0.1.0-rc.*` GitHub
  releases, their tags and images, the `release-0.1` branch and every line of v0.1 code or docs left in the codebase
  are deleted, each deletion confirmed with the maintainer first. M8-05 writes v0.2.0's notes only.

## Toasts (M8-07, 2026-12-18)

- **Q490** Of the toasts for your own actions, those saying what the screen doesn't stay: a copy ("Command copied"),
  a Host's new key (its fingerprint), "Deleting …" waiting for an offline Host. "Sync cancelled", Sync Policy on/off
  and Add Host's "… cancelled" go: the screen itself changes.
- **Q491** Your own Syncs are this tab's: the IDs the Sync and Rollback requests return, kept in memory; their toast
  shows on whatever page the tab is on. Another tab's, Auto-Sync's, a webhook's, Self-Heal's or another user's never
  toast. A Sync that ended before its request returned toasts when the request does.
- **Q492** The Playwright check is an e2e script, `test/e2e/ui-toasts.sh`: it sets up a Control Plane, an Agent and a
  repository as the other scripts do, then runs Playwright against them; omegacd-testinfra installs node, pnpm and
  Playwright's Chromium on the gate servers.

## Release (rc.7, 2026-12-19)

- **Q495** (found checking rc.7's release) The release's `sed` filled `@CADDY_DIGEST@` in everywhere, also in the guard
  that stops an unreleased `install.sh` without an omegacd-caddy image, so rc.7's `install.sh` stopped every
  `cloudflare-dns` install. The guard's placeholder is split by quotes, which the shell reads the same and `sed` doesn't
  match. `make release-install` makes the released `install.sh` for the release workflow and for e2e `https-modes`,
  which installs `cloudflare-dns` with it: the file users download is tested, not only this checkout's.

## Row 16a's findings 75–77 (M7-04, 2026-12-19)

rw-cp upgraded itself rc.6 → rc.8 through Git (row 16a ✅, issue #62).

- **Q496** (75) After a takeover, `import` names the host's files that still hold in plain text what it encrypted: the
  original of each file it encrypted, and a compose file it moved a secret out of; `rm` them, the rest of the folder can
  stay a backup. rw-cp's `/opt/omegacd/omegacd.yaml` held the webhook secret in use. `import` runs on the Agent, which
  can't remove a user's files; the README's import section says it too.
- **Q497** (76) A spent invite stays in the Agent's `omegacd.yaml`: the Control Plane ignores it once the Host is
  enrolled, so it opens nothing. Said in the setting's help (the README's table); the Agent doesn't write its settings.
- **Q498** (77) A self-managed Control Plane's upgrade is the image tag in its `.env`, pushed and synced (README:96's
  bump, through Git); its other files change only when a release's notes say so, with the steps. For rc.8's
  `proxy/caddy.yaml` (Q494): `OMEGACD_PROXY_NET=172.30.255` in the stack's `.env` first, or Caddy's network moves;
  `import` doesn't pin it, as `install.sh` does, since nothing in an image-only upgrade moves it.

## The homelab rows' findings 78–82 (M7-04, 2026-12-20)

Q410's rows on `v0.2.0-rc.9` (issue #62): a Debian 13 VM on TrueNAS with an internal name in Technitium, Caddy
`internal` then `cloudflare-dns`, nginx on the machine, Traefik in Talos on another machine, an Agent elsewhere with
the private CA. Grilled on 2026-12-20, every answer the recommendation:

- **Q499** (78; refines Q407) The CLI trusts a private CA as the Agents do, by its fingerprint, not through the
  system's store. `install.sh` (`internal`, `files`) mounts `ca.pem` into the Control Plane (`proxy/ca.yaml`,
  `controlPlane.caFile`), which serves it read-only at `GET /api/ca.pem` and refuses to start when its SHA-256 isn't
  `caFingerprint`. `omegacd login` to a server the system doesn't trust fetches it, shows its fingerprint to compare
  with the one `install.sh` printed and asks; without a terminal `--ca-fingerprint` must match, else it is refused.
  The PEM is kept in `config.json` beside the server it is for. Downloaded on first contact only with the fingerprint
  checked by a person or given; the root isn't in the handshake (Caddy sends the leaf and an intermediate it renews).
- **Q500** (79) `install.sh` names Caddy in its certificate wait only when Caddy is the proxy; with a proxy of yours
  it says the proxy must answer.
- **Q501** (80) `OMEGACD_PROXY_IP` takes a comma-separated list of addresses or CIDRs (a proxy that runs on any of a
  cluster's nodes), each private (Q493); `OMEGACD_BIND` comes from the route to the first; the list is
  `trustedProxies`.
- **Q502** (81) `install.sh` recreates every container (`up --force-recreate`) whenever `COMPOSE_FILE` changes from
  what `.env` had (a switch of proxy, placement or certificate mode): Compose 5.8 recreating the network restarts an
  unchanged `source-server` on it without its service name, and every Application shows Unknown. Not `down`, as first
  decided: removing the networks lets Debian's Docker 26 hand the default network the subnet an install from before
  keeps for Caddy's (Q494), found by the e2e. The `down` for a switch to `host` (Q413's subnet) stays. Not with
  `OMEGACD_PROXY=own` (files of yours: install.sh doesn't choose them). An upgrade that adds a file is a switch too: an
  `internal` or `files`+`ca.pem` install upgrading to rc.10 gains `proxy/ca.yaml` (Q499), every container recreated once.
- **Q503** `install.sh`, given a domain that doesn't resolve publicly (an internal name), suggests `cloudflare-dns`
  first and says `internal` means giving its CA to every browser, CLI and Agent; `public` stays the default for a
  public name, and without a terminal for any name (a script's install doesn't change with a DNS lookup; found by the
  gate). "Publicly" is asked of Cloudflare's DNS over HTTPS (the machine's own resolver knows internal names); no
  curl, or no answer from it, counts as public: nothing suggested. The README's table puts `cloudflare-dns` before
  `internal`, with that advice.
- **Q504** (82) The README's proxies: a proxy in Kubernetes behind a LoadBalancer Service passes the client's
  address only with `externalTrafficPolicy: Local`; with `Cluster` OmegaCD logs a node's address (not its fault).
- **Q505** (Q460) The e2e (`https-modes`, `proxies`) checks each switch on the gate's servers; on the next rc one
  Hetzner server runs the placement switches as a row: Caddy → `host` → `machine` with two proxy addresses.
- **Q506** (refines Q478) Row 15, a week of normal use, is passed on the real-world stack's run 2026-12-15 → 12-20
  (4.7 days, rc.6 → rc.9 through Git, no error but that day's deliberate tests), by the maintainer's call, not on the
  final rc; the machines are then torn down (rw-cp, rw-host, the gate's four).
- **Q507** (refines Q486) Renovate leaves `@playwright/test` alone (`renovate.json`): its version is nix's
  `playwright-driver`'s, whose browsers the Mac uses, and testinfra's Chromium follows it; it moves by hand, with
  nix-config's bump and a `make configure` of the gate's servers. Renovate's 1.66.1 (#206) broke both, found by the gate
  on main before rc.10; put back to 1.65.2.

## Row 17e's finding 83 (M7-04, 2026-12-21)

Row 17e, the placement switches (Q505), passed on rc.10 on one Hetzner server; recorded in issue #62.

- **Q508** (83) `install.sh` with `OMEGACD_PROXY_AT=machine` prints the same ready nginx, Caddy and Traefik lines as
  with `host` (Q416), pointed at `OMEGACD_BIND:OMEGACD_PORT`; it printed only the address.
- **Q509** (Q505) `https-modes`' "another machine" is a Linux bridge with the proxy in a network namespace, not a
  Docker network: Docker masquerades what leaves its own networks, so the proxy's address never reached OmegaCD and the
  e2e could only check an untrusted X-Forwarded-For. It now checks a trusted proxy's client too, as row 17e did by hand.

## M8 tickets, how they're built (2026-12-21)

- **Q510** (refines Q487) M8-01's states and screenshots come from a Playwright spec, `web/e2e/screens.spec.ts`, run by
  an e2e script as `ui-toasts` is: it makes each state (empty, loading, errors, offline, locked, queued) and shoots every
  screen in light, dark and a phone's width into `docs/screenshots/m8-01/` (Q488); the gate runs it, so they can be
  taken again; M8-02 and M8-04 reuse it.
- **Q511** M8-02's automated check is `@axe-core/playwright` over every screen of that spec in both themes: no serious
  or critical violation, run by the gate. Phones: the spec's phone width, and one walk-through on the maintainer's
  phone, noted in TESTING.md.
- **Q512** M8-03 measures against a test-only load tool (Go, under `test/`, not shipped) that opens hundreds of Agent
  connections reporting simulated Applications; the numbers (bundle size, time to interactive, update latency with 200
  Applications) go into TESTING.md, before and after.
- **Q513** The UI keeps Catppuccin's Latte (light) and Mocha (dark); M8-04's "all flavors" reads "both themes".
- **Q514** (widens M8-01, takes M8-04) M8-01 fixes every finding of its walk, M8-04's visual work too (badges,
  colours, spacing, animations, Settings' heading spacing, the README's screenshots), in one PR that sets both done.
- **Q515** One name per state. A Sync for an offline Host is Waiting, its phase: the badge "Sync waiting", History and
  Last Sync "Waiting", the toast "Sync waiting for its Host"; GLOSSARY.md lists the phase. A Host not connected is
  Offline everywhere ("Host offline" on its Applications); the live-stream dot says Live or Reconnecting.
- **Q516** Every confirmation is the UI's Dialog (Settings' native `confirm()` goes). Credentials, keys and tokens are
  Deleted; only a Host is Revoked (its trust, GLOSSARY.md).
- **Q517** (refines Q487, Q510) The screens spec runs one Control Plane and one local Agent, as `ui-toasts` does: the
  engine never changes what a screen shows. What a gate run can't make for real (an expired invite, an outdated Agent,
  an unreachable Source Server) it fakes with Playwright's `page.route`.
- **Q518** (refines Q488) Committed screenshots are the before and after of each screen a finding changed, light, dark
  and a phone's width, taken on the Mac (nix's Chromium, one set of fonts) so they compare. The full set is written
  only with `OMEGACD_SCREENSHOTS=<dir>` and never committed; the gate runs the spec on every server for its checks.

## M8-02, accessibility and phones (2026-12-23)

Before it, axe-core on the demo's screens found four serious rules: `color-contrast` (Latte's accents as text, 2.4 to
3.06:1; Mocha's overlay grey 4.33), `link-name` (the logo at a phone's width), `link-in-text-block`,
`label-content-name-mismatch` (the Copy buttons).

- **Q519** Latte gets a darker text variant of each accent (`color-mix` with black) wherever an accent is text; the
  original stays for icons, dots, stripes and tints. Mocha keeps its accents; its overlay greys as text become
  `--subtext0`; Latte's `--subtext0` itself darkens 15% (it is only ever text). In Latte, text on a solid primary or
  danger button is white (Mocha's dark text passes). Catppuccin's look stays, WCAG AA holds.
- **Q520** `@axe-core/playwright` (a dev dependency) runs in `screens.spec.ts` at every state `shot()` marks, in Latte,
  Mocha and at a phone's width, screenshots or not; serious or critical violations fail it, so the gate checks them.
- **Q521** Beyond what axe finds: a skip link, Home/End on the tabs, a clear input focus ring, heading order, text for
  a screen reader where only colour means something (the Diff's dot, a Host card's stripe), links in running text
  underlined, axe's WCAG 2.2 `target-size` on (24 px), and one keyboard-only walk in the spec (log in, an Application,
  tabs by arrow keys, the Sync dialog closed with Escape, focus back on its button).
- **Q522** A disabled action says why where everyone can read it: the button stays focusable with
  `aria-disabled="true"`, its reason visible text beside it, joined by `aria-describedby`; `title` alone goes.
- **Q523** The real-phone walk runs against the demo from the branch on the Mac's LAN address (plain http on a LAN;
  the homelab VM behind https if login refuses it), by a checklist: log in, Applications, an Application's tabs, Sync,
  Logs, Hosts, Settings, both themes.
- **Q524** The phone is the user's own with its default browser, recorded in TESTING.md by model, OS and browser.
- **Q525** (from the phone walk) Fields are `max(1rem, 16px)` at a phone's width, so iOS Safari doesn't zoom in on
  them; the root font is 87.5%, not 14 px, so the UI grows with the reader's own font size (WCAG 1.4.4);
  `text-size-adjust: 100%`, so iOS doesn't enlarge long paragraphs on its own; every page's description is one plain
  line, as Applications' (Hosts' encryption help stays on each Host card and in the README).

## M8-03, performance (2026-12-23)

Before it: Shiki already loads lazily (the entry's JS about 54 KB gzip); every `app` event replaces the
Application in the live store and the Applications page recomputes its counts, groups and rows over all of them; a
browser's event buffer (64) drops what overflows silently; each status report reconciles, listing every Sync Operation
of its Application.

- **Q526** The load tool is a Go program under `test/load`: it makes the Hosts through the API (invite, approve), one
  local Git repository with a folder per Application, and one fake Agent per Host in one process, each doing the real
  handshake on `wire` and then sending status reports. 200 Hosts with one Application each (the Hosts page gets 200
  cards too); one Application changes every 100 ms across the fleet, as a real Agent reports on change; flags set both.
- **Q527** A Playwright script on the Mac takes the numbers with the load tool running, the median of 5: the first
  load's compressed bytes; time from navigation to all 200 tiles drawn, at the Mac's speed and at 4× CPU slowdown (a
  phone); update latency from the tool's local trigger flipping one Application's Health to its tile showing it, while
  the other updates go on. Before and after go into TESTING.md.
- **Q528** The gate runs the load tool briefly as an e2e (50 Hosts) and holds two
  ceilings that don't depend on the machine: the first load's JS under 80 KB gzip, update latency under 1 s. Time to
  interactive is recorded, not enforced.
- **Q529** When a browser's event buffer overflows, its backlog is dropped, a warning logged, and one `resync` event
  sent, on which the UI reloads its lists; no bigger buffer.
- **Q530** UI fixes in order, each kept only if the numbers show it: an update that changes nothing is ignored;
  events are batched into one store update per animation frame; the Applications page computes its counts and groups
  once per batch. No virtualization unless 200 tiles measure slow at 4× slowdown.
- **Q531** Server fixes only where the tool shows a cost: a limit on the Sync Operations a reconcile lists, no Git
  resolve on every report while an Application's files are missing; anything else the profile finds is asked first.
- **Q532** One committed spec measures: `web/e2e/perf.spec.ts`, run by `test/e2e/load.sh` (a Control Plane and the
  load tool). In the gate 50 Hosts and Q528's ceilings; with `OMEGACD_PERF=full` on the Mac 200 Hosts and the medians
  printed for TESTING.md, so the numbers come from code anyone reruns.
- **Q533** Tests: `load.sh` with `perf.spec.ts` end to end (the handshake, the ceilings, a dropped event reaching the
  UI as a resync); Go unit tests in `test/load` for its fleet setup (against an `httptest` Control Plane) and its
  schedule, the two together covering it; the overflow in a controller unit test (one `resync`, a warning logged); an
  unchanged update ignored in a node unit test; batching judged by the latency number; a store test for a limit only
  if the profile shows its cost. (Refined by Q535 and Q536: no unchanged-update test, as that fix isn't made; the
  fleet setup is driven by `load.sh` against the real binary, not an `httptest` copy of it; the server's overflow is
  a unit test, the UI's reload on a `resync` a browser test with the stream faked, since making a real stream fall
  behind takes filling the kernel's socket buffers.)

Found by the load tool (2026-12-23):

- **Q534** The store writes through a second pool of one connection: writes queue in Go, in order, reads stay side by
  side (WAL). With one unbounded pool, 200 Agents reporting at once (as after a restart) raced in SQLite's busy
  handler; 13 of 200 status reports waited out busy_timeout (5 s) and were dropped, and each stuck Agent's later
  reports waited behind it. The Agent's own database on each Host is opened the same way (an Agent writing for many
  Applications at once failed the same way, `TestDBWritesAtOnce`).
- **Q535** The UI is fast enough as it is (200 Applications on the Mac: first load 129.8 KB, 71.0 KB of it JS; every
  tile drawn in 104 ms, 405 ms at 4× slower CPU; an update in 46 ms), so none of Q530's fixes is made. A list that
  comes back keeps any Application or Host an event changed while it was in flight (replacing the whole list lost
  it), and one older than a list already applied is dropped.
- **Q536** `test/load` is test tooling like `test/coverage`, outside Q96's coverage (cmd/ and internal/): unit tests
  for its logic, `load.sh` driving it end to end.

## M7-05, documentation (2026-12-23)

Before it: the README already covered v0.2's install modes, Agents, the Source Server, proxies and the reinstall from
v0.1; it lacked the Agent's support table, a section on engines, users and file modes, and the security model's
trust boundaries, and named seven CLI commands and flags nowhere. SECURITY.md had none of the model.

- **Q537** A pass over the gaps, not a rewrite: what is missing is added, what is stale fixed (the "early, the API may
  still change" banner, a `v0.1.0` example, "v0.2 in development", links to a `deploy/agent.yaml` that doesn't exist).
  The banner says v0.2 is the first stable release; from v0.2.0 on, breaking changes come only in a minor version,
  announced in the release notes.
- **Q538** One README section, "Engines, users and files", from `docs/v0.2/user-ids.md`: the Agent's support table
  (Q61), rootful vs rootless, who owns which files and the decrypted secrets' modes per engine (Q58), the work dir in
  RAM or on disk and what a reboot does (Q19, Q59), data folders and `chown`, the "user 1000" convention, the Agent in
  a container, choosing an engine. The draft's part on encrypting for a Host repeats Secrets and goes; the draft is
  deleted and its links point at the section.
- **Q539** The security model lives in SECURITY.md: what a compromised Control Plane, Source Server or Agent can do; a
  rootful Docker socket is root on its Host, so a compromised Agent or Control Plane controls its rootful Hosts;
  rootless Docker or Podman keep it to the Agent's user; the state dirs' sensitivity. Supported versions: v0.2.x, not
  v0.1. The README's Security section keeps its list of what OmegaCD does, and links to the model.
- **Q540** ADRs are final through a Status line each and a dated amendment at the end, their decision text unchanged:
  0001 (no `ssh://` or TLS remote Hosts, Agents instead), 0003 (`release-0.1` frozen, Q97), 0004 (Compose and the
  `.deb` run the Source Server standalone by default), 0005 (refined by Q546: a compromised Control Plane holds no key
  that decrypts a secret, but it can deploy a container that reads a Host's Host Key, on any engine).
- **Q541** The README uses GLOSSARY.md's terms: "stack", "the server" for a Host or the Control Plane, "repo", "taken
  over" and "secret file" replaced, each hit read (Docker's own words stay). Concepts gains a line each for Agent,
  Control Plane, Source Server, Enrollment, Host Key and Master Key.
- **Q542** The CLI table gains what it lacked (`source-certs`, `config show|example`, `agent restore --files`, `agent
  rollback`, `reset-admin-password`, `--source sops`, `app rollback --no-health/--timeout`), and a unit test fails when
  a command the CLI dispatches is missing from it, as Q392's test holds the configuration tables. (The code review
  refined it: the test reads each command's usage line, so that line now names every flag, `import --repo-url` was
  missing; a second test holds `omegacd --help` to every command, which had left out `backup`; the table of the
  server, Agent and config commands, dispatched in `cmd/omegacd`, is kept by hand.)
- **Q543** The README's 11 pictures are shot again from the demo on the finished UI (after M7-13 and M8); none added.
- **Q544** ROADMAP.md: v0.2 done as of v0.2.0; v0.1's open leftovers made obsolete by v0.2 dropped, those the
  real-world run covered marked; the YAML configuration file moved out of v0.4 (it is `omegacd.yaml`); the move to
  Forgejo (M7-07) added with its public releases. RHEL, Ubuntu 26.04 and Kubernetes stay after v0.2.
- **Q545** Done when, "a new user installs from the README alone", is real-world row 1 again on the next rc (the README
  describes main, ahead of rc.10): this PR leaves M7-05 in progress for that row, run on a fresh Debian gate server
  after asking and recorded in TESTING.md. The v0.1 checklist's test 6 is marked superseded by it.
- **Q546** Found while writing SECURITY.md: the Agent deploys whatever Desired State the Control Plane hands it, and
  nothing signs it, so a compromised Control Plane can deploy a container that bind-mounts the Agent's state dir and
  reads `host.key`, and with it the Host's secrets, on every engine (rootless: container root is the Agent's own user,
  which owns the key). Write access to a Repository an Application deploys from carries the same power for its Host.
  M7-05 documents it as it is (SECURITY.md, ADR 0005's amendment, refining Q539 and Q540); the mitigation (the Agent
  refusing such mounts, `privileged`, host namespaces and the socket unless a Host allows them, or payloads the Source
  Server signs) is weighed in M7-08 and built under issue #217.

## A log stream for a quiet container (2026-12-23)

- **Q547** A log stream opened its response with the first line, so that a quick failure (an unknown container, an
  offline Host) still got its status code; a container that printed nothing, followed, never opened it, and the UI
  showed "Connecting…" for good. It now opens after 2 s without a line or an error as well, when followed (logged at debug), and a
  later error goes as an `error` event, as one after a line did. Rejected: a "started" message from the Agent (exact,
  but a protocol change on both sides for a status word) and a UI-only "no output yet" (the stream still never
  opened).
