# Secrets are decrypted only on the Agent

**Status:** accepted (v0.2); supersedes [ADR 0002](0002-per-host-keys-decrypted-in-control-plane.md)

An Agent generates its own age Host Key and decrypts Encrypted Secrets in memory, writing plaintext only into the Application's folder on its Host; the Control Plane ships ciphertext and holds public keys only. This supersedes ADR 0002, whose central decryption was a stopgap until Compose ran on the Host. Secret sources plug in behind one interface on the Agent (SOPS with age now; 1Password, Vault, OpenBao and others later), with their access credentials in the Agent's configuration, never in the Control Plane or Git.

## Consequences

- A compromised Control Plane can't read any secret; a compromised Host exposes only its own.
- The UI can't show decrypted values: it shows key names reported by the Agent.
- Losing a Host's state dir loses its Host Key: re-encrypt that Host's secrets for the new key (documented).

## Amended (2026-12-23, M7-05)

"A compromised Control Plane can't read any secret" holds for its own data only: it keeps no key that decrypts one. It decides what every Agent deploys, so it can deploy a container that reads a Host's Host Key, on any engine (Q546). [SECURITY.md](../../SECURITY.md#the-security-model) says so; issue [#217](https://github.com/obleey/omegacd/issues/217) narrows it.

## Amended (2026-12-27, #217)

An Application gets of its Host only what that Host's own settings allow it (`agent.allow`, Q568); the Agent's state
dir never. A compromised Control Plane deploys within that.
