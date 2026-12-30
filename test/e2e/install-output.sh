#!/usr/bin/env bash
# End-to-end: install.sh's output (Q399): colors only on a terminal, never with NO_COLOR or TERM=dumb. Its development
# copy stops at once with an error, which is enough to see its marks; OMEGACD_COLOR=always stands in for a terminal.
# A release's copy refuses another version (E1).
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

# a release's copy installs its own version only: its image and files are pinned (E1)
T=$(mktemp -d) && trap 'rm -rf "$T"' EXIT
make -s -C "$ROOT" release-install VERSION=v0.0.1-e2e CADDY_DIGEST=sha256:0 IMAGE_DIGEST=sha256:0 OUT="$T/install.sh"
out=$(env NO_COLOR=1 OMEGACD_VERSION=v0.0.2-e2e OMEGACD_MODE=agent sh "$T/install.sh" 2>&1 </dev/null); rc=$?
check "a release's install.sh refuses another version, naming that version's own" \
  '[ $rc -ne 0 ] && echo "$out" | grep -qF "this install.sh installs v0.0.1-e2e: for v0.0.2-e2e run its own, https://github.com/obleey/omegacd/releases/download/v0.0.2-e2e/install.sh"'

[ $fail -eq 0 ] && echo "ALL PASSED"
exit $fail
