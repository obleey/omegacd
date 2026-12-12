#!/usr/bin/env bash
# End-to-end: install.sh's output (Q399): colors only on a terminal, never with NO_COLOR or TERM=dumb. Its development
# copy stops at once with an error, which is enough to see its marks; OMEGACD_COLOR=always stands in for a terminal.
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

[ $fail -eq 0 ] && echo "ALL PASSED"
exit $fail
