#!/usr/bin/env bash
# Every screen in every state, in a browser (M8-01, Q510, Q517): a Control Plane and a repository with two apps, then
# Playwright (web/e2e/screens.spec.ts) walks the UI from empty, enrolling and approving one Agent, locking, cutting
# and queueing for it, and checks what each screen says. With OMEGACD_SCREENSHOTS=DIR it also shoots each one, light,
# dark and a phone's width, into DIR (Q518).
set -u
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
BIN=${OMEGACD_BIN:-$ROOT/bin/omegacd}
. "$(dirname "$0")/admin.sh"
T=$(mktemp -d "${TMPDIR:-/tmp}/omegacd-e2es.XXXX")
REPO=$T/repo API=http://127.0.0.1:18080/api
mkdir -p "$REPO/good" "$REPO/bad" "$T/data"
gitc() { git -C "$REPO" -c user.name=e2e -c user.email=e2e@local "$@"; }
cleanup() {
  # the Agents the spec started write their PIDs here
  [ -f "$T/pids" ] && kill $(cat "$T/pids") 2>/dev/null
  kill $SRV 2>/dev/null; wait 2>/dev/null
  for p in good bad; do
    docker rm -f $(docker ps -aq --filter label=com.docker.compose.project=$p) >/dev/null 2>&1
    docker network rm ${p}_default >/dev/null 2>&1
  done
  [ -n "${KEEP:-}" ] || rm -rf "$T"
}
trap cleanup EXIT

"$BIN" keygen --out "$T/age.key" 2>/dev/null || { echo "FAIL  omegacd keygen"; exit 1; }
OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA=$T/data OMEGACD_AGE_KEY_FILE=$T/age.key OMEGACD_POLL_INTERVAL=1h \
  "$BIN" > "$T/server.log" 2>&1 &
SRV=$!
for _ in $(seq 50); do curl -sf $API/version >/dev/null && break; sleep 0.2; done
curl -sf $API/version >/dev/null || { echo "FAIL  the Control Plane didn't start"; tail -20 "$T/server.log"; exit 1; }
admin_login "$API" "$T/data"

printf 'services:\n  web:\n    image: busybox:1.36\n    command: ["sleep", "3600"]\n' > "$REPO/good/compose.yaml"
# a registry nothing listens on: its pull is refused at once
printf 'services:\n  web:\n    image: 127.0.0.1:1/omegacd-e2e/missing:1\n' > "$REPO/bad/compose.yaml"
gitc init -q -b main && gitc add -A && gitc commit -qm v1

cd "$ROOT/web" || exit 1
[ -d node_modules/@playwright/test ] || pnpm install --frozen-lockfile >/dev/null
[ -z "${OMEGACD_SCREENSHOTS:-}" ] || mkdir -p "$OMEGACD_SCREENSHOTS"
# a failure's trace stays in $T/playwright with KEEP=1
BIN=$BIN T=$T REPO=$REPO ADMIN_PW=$ADMIN_PW PLAYWRIGHT_OUTPUT=$T/playwright pnpm exec playwright test screens 2>&1; rc=$?
[ $rc -eq 0 ] && echo "ALL PASSED" || { tail -30 "$T/server.log"; for f in "$T"/*.log; do [ "$f" = "$T/server.log" ] || { echo "--- $f"; tail -20 "$f"; }; done; }
exit $rc
