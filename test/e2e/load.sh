#!/usr/bin/env bash
# The UI under load (M8-03, Q526–Q528, Q532): a Control Plane and test/load's fleet of simulated Agents, a Host and an
# Application each, one changing every 100 ms; then Playwright (web/e2e/perf.spec.ts) measures the first load, the time
# until every tile is drawn and an update's latency, and holds the ceilings. 50 Hosts here; OMEGACD_PERF=full on the
# Mac: 200 and the medians of 5 for TESTING.md.
set -u
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
BIN=${OMEGACD_BIN:-$ROOT/bin/omegacd}
. "$(dirname "$0")/admin.sh"
T=$(mktemp -d "${TMPDIR:-/tmp}/omegacd-e2el.XXXX")
API=http://127.0.0.1:18080/api HOSTS=50
[ "${OMEGACD_PERF:-}" = full ] && HOSTS=200
mkdir -p "$T/data"
cleanup() {
  kill $LOAD $SRV 2>/dev/null; wait 2>/dev/null
  [ -n "${KEEP:-}" ] || rm -rf "$T"
}
LOAD="" SRV=""
trap cleanup EXIT

(cd "$ROOT" && go build -o "$T/load" ./test/load) || { echo "FAIL  build test/load"; exit 1; }
"$BIN" keygen --out "$T/age.key" 2>/dev/null || { echo "FAIL  omegacd keygen"; exit 1; }
OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA=$T/data OMEGACD_AGE_KEY_FILE=$T/age.key OMEGACD_POLL_INTERVAL=1h \
  "$BIN" > "$T/server.log" 2>&1 &
SRV=$!
for _ in $(seq 50); do curl -sf $API/version >/dev/null && break; sleep 0.2; done
curl -sf $API/version >/dev/null || { echo "FAIL  the Control Plane didn't start"; tail -20 "$T/server.log"; exit 1; }
admin_login "$API" "$T/data"

"$T/load" -hosts $HOSTS -dir "$T" -trigger 127.0.0.1:18099 > "$T/load.log" 2>&1 &
LOAD=$!
for _ in $(seq 300); do grep -q '^ready' "$T/load.log" && break; kill -0 $LOAD 2>/dev/null || break; sleep 0.2; done
grep -q '^ready' "$T/load.log" || { echo "FAIL  the fleet didn't come up"; cat "$T/load.log"; tail -20 "$T/server.log"; exit 1; }
echo "ok    $(cat "$T/load.log")"

cd "$ROOT/web" || exit 1
[ -d node_modules/@playwright/test ] || pnpm install --frozen-lockfile >/dev/null
LOAD_TRIGGER=http://127.0.0.1:18099 HOSTS=$HOSTS ADMIN_PW=$ADMIN_PW PLAYWRIGHT_OUTPUT=$T/playwright \
  pnpm exec playwright test perf 2>&1; rc=$?
kill -0 $LOAD 2>/dev/null || { echo "FAIL  the fleet stopped"; cat "$T/load.log"; rc=1; }
# every status report kept: a fleet reporting at once lost some to "database is locked" (Q534)
lost=$(grep -c "keep an agent's status report" "$T/server.log")
[ "$lost" -eq 0 ] && echo "ok    no status report lost" || { echo "FAIL  $lost status reports lost"; rc=1; }
[ $rc -eq 0 ] && echo "ALL PASSED" || tail -30 "$T/server.log"
exit $rc
