#!/usr/bin/env bash
# End-to-end: install.sh's output (Q399): colors only on a terminal, never with NO_COLOR or TERM=dumb. Its development
# copy stops at once with an error, which is enough to see its marks; OMEGACD_COLOR=always stands in for a terminal.
# Without an omegacd-caddy image, Caddy is refused (Q572); a release's copy refuses another version (E1) and a .deb other
# than its own (Q572).
set -u
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
fail=0
check() { if eval "$2"; then echo "PASS  $1"; else echo "FAIL  $1"; fail=1; fi; }
ESC=$(printf '\033')
inst() { env -u OMEGACD_VERSION -u NO_COLOR "$@" sh "$ROOT/deploy/install.sh" 2>&1 </dev/null; }

out=$(inst OMEGACD_MODE=agent)
check "not on a terminal: no color, the error's mark and text plain" '! echo "$out" | grep -q "$ESC" && echo "$out" | grep -q "^✗ error: this is the development copy"'
out=$(inst OMEGACD_COLOR=always OMEGACD_MODE=agent)
check "on a terminal: the error in red" 'echo "$out" | grep -q "${ESC}\[31m✗ error:${ESC}\[0m this is the development copy"'
out=$(inst OMEGACD_COLOR=always NO_COLOR=1 OMEGACD_MODE=agent)
check "NO_COLOR turns it off" '! echo "$out" | grep -q "$ESC"'
out=$(inst OMEGACD_COLOR=always TERM=dumb OMEGACD_MODE=agent)
check "and so does TERM=dumb" '! echo "$out" | grep -q "$ESC"'

# the development copy has no omegacd-caddy image to pin: Caddy, which runs it in every certificate mode, needs
# OMEGACD_CADDY_IMAGE, refused before anything is fetched or written (Q572)
T=$(mktemp -d) && trap 'rm -rf "$T"' EXIT
out=$(inst NO_COLOR=1 OMEGACD_VERSION=v0.0.1-e2e OMEGACD_MODE=full OMEGACD_DIR="$T/full" OMEGACD_PORT=18080 OMEGACD_PROXY=caddy \
  OMEGACD_DOMAIN=omegacd.example.com OMEGACD_TLS=public OMEGACD_CLOUDFLARE=N OMEGACD_CADDY_IMAGE= COMPOSE_PROJECT_NAME=e2e-install-output); rc=$?
check "the development copy: Caddy with OMEGACD_TLS=public stops without OMEGACD_CADDY_IMAGE, naming it" \
  '[ $rc -ne 0 ] && echo "$out" | grep -q "✗ error: this install.sh has no omegacd-caddy image: set OMEGACD_CADDY_IMAGE" && [ -z "$(ls -A "$T/full")" ] || { echo "$out" | tail -3; false; }'

# a release's copy installs its own version only: its image and files are pinned (E1)
make -s -C "$ROOT" release-install VERSION=v0.0.1-e2e CADDY_DIGEST=sha256:0 IMAGE_DIGEST=sha256:0 OUT="$T/install.sh"
out=$(env NO_COLOR=1 OMEGACD_VERSION=v0.0.2-e2e OMEGACD_MODE=agent sh "$T/install.sh" 2>&1 </dev/null); rc=$?
check "a release's install.sh refuses another version, naming that version's own" \
  '[ $rc -ne 0 ] && echo "$out" | grep -qF "this install.sh installs v0.0.1-e2e: for v0.0.2-e2e run its own, https://github.com/obleey/omegacd/releases/download/v0.0.2-e2e/install.sh"'

# and only the .deb whose sha256 it carries, whatever the SHA256SUMS beside it says (Q572); dpkg, apt-get, sudo and
# podman stand in, so it runs on any machine: apt-get records what it is given and fails, ending the run there
mkdir -p "$T/bin" "$T/dl"
printf '#!/bin/sh\necho amd64\n' > "$T/bin/dpkg"
printf '#!/bin/sh\necho "$*" >> "%s/apt.args"\nexit 1\n' "$T" > "$T/bin/apt-get"
printf '#!/bin/sh\nexec "$@"\n' > "$T/bin/sudo"
printf '#!/bin/sh\nexit 0\n' > "$T/bin/podman"
chmod +x "$T"/bin/*
DEB=$T/dl/omegacd_v0.0.1-e2e_linux_amd64.deb
echo "the release's package" > "$DEB"
make -s -C "$ROOT" release-install VERSION=v0.0.1-e2e CADDY_DIGEST=sha256:0 IMAGE_DIGEST=sha256:0 DEBS="$DEB" OUT="$T/install-deb.sh"
deb() {
  (cd "$T/dl" && { sha256sum ./*.deb 2>/dev/null || shasum -a 256 ./*.deb; } | sed 's| \./| |' > SHA256SUMS)
  : > "$T/apt.args"
  env -u OMEGACD_VERSION NO_COLOR=1 PATH="$T/bin:$PATH" OMEGACD_DOWNLOAD="file://$T/dl" OMEGACD_MODE=agent \
    OMEGACD_AGENT_INSTALL=systemd OMEGACD_AGENT_ENGINE=podman OMEGACD_AGENT_CONTROL_PLANE=http://127.0.0.1:1 \
    OMEGACD_AGENT_INVITE=omegacd-invite-e2e sh "$T/install-deb.sh" 2>&1 </dev/null
}
out=$(deb)
check "a release's install.sh gives apt its own .deb" \
  'grep -q "install -y -q .*/omegacd_v0.0.1-e2e_linux_amd64.deb" "$T/apt.args" && echo "$out" | grep -q "apt could not install" || { echo "$out" | tail -3; false; }'
echo "another package" > "$DEB"
out=$(deb)
check "and refuses another, though the SHA256SUMS beside it lists it" \
  '[ ! -s "$T/apt.args" ] && echo "$out" | grep -qF "✗ error: file://$T/dl/omegacd_v0.0.1-e2e_linux_amd64.deb isn'"'"'t the package of release v0.0.1-e2e: refused" || { echo "$out" | tail -3; false; }'

[ $fail -eq 0 ] && echo "ALL PASSED"
exit $fail
