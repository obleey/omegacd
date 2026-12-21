#!/usr/bin/env bash
# The README's "Your first Application", word for word, against GitHub, on a throwaway OmegaCD: this machine's Agent
# enrolled as local, the name the examples use (Q110).
set -u
BIN=${OMEGACD_BIN:-$(cd "$(dirname "$0")/../.." && pwd)/bin/omegacd}
. "$(dirname "$0")/admin.sh"
T=$(mktemp -d "${TMPDIR:-/tmp}/omegacd-e2eh.XXXX")
API=http://127.0.0.1:18080/api
fail=0
check() { if eval "$2"; then echo "PASS  $1"; else echo "FAIL  $1"; fail=1; fi; }
# the README's names on this machine's engine: a Compose project of one already (a demo of yours, another OmegaCD's)
# the Agent rightly won't take over, which would fail the walkthrough for a reason that isn't its own
for p in hello whoami examples; do
  [ -z "$(docker ps -aq --filter label=com.docker.compose.project=$p)" ] && continue
  [ -z "${OMEGACD_TEST_ALL:-}" ] || { echo "FAIL  a Compose project $p is here already: the README's name"; rmdir "$T"; exit 1; }
  echo "SKIP  a Compose project $p is here already (the README's name): remove it to run this"; rmdir "$T"; exit 0
done
# a page that answers within 10 s: "Healthy" without a healthcheck means running, not yet serving
serves() { for _ in $(seq 20); do curl -s --max-time 2 "$1" | grep -q "$2" && return 0; sleep 0.5; done; return 1; }

"$BIN" keygen --out "$T/age.key" 2>/dev/null || { echo "FAIL  omegacd keygen"; exit 1; }
mkdir -p "$T/data"
OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA=$T/data OMEGACD_AGE_KEY_FILE=$T/age.key \
  OMEGACD_POLL_INTERVAL=1h "$BIN" > "$T/server.log" 2>&1 &
SRV=$!
cleanup() {
  for a in hello whoami examples; do "$BIN" app delete $a --volumes --yes >/dev/null 2>&1; done
  kill $SRV ${AGENT:-} 2>/dev/null; wait $SRV ${AGENT:-} 2>/dev/null; rm -rf "$T"
}
trap cleanup EXIT
for _ in $(seq 50); do curl -sf $API/version >/dev/null && break; sleep 0.2; done
admin_login "$API" "$T/data"
. "$(dirname "$0")/enroll.sh"; enroll local

# --- the README's CLI commands, verbatim
"$BIN" app create hello --repo https://github.com/obleey/omegacd --path examples/hello --host local --auto-sync >/dev/null
"$BIN" app wait hello --sync --health --timeout 3m >/dev/null 2>&1
check "hello Synced and Healthy" '"$BIN" app get hello -o json | python3 -c "import json,sys; a=json.load(sys.stdin); sys.exit(0 if a[\"syncStatus\"]==\"Synced\" and a[\"health\"]==\"Healthy\" else 1)"'
check "the page from Git is served on :8081" 'serves http://localhost:8081/ "Hello from OmegaCD"'
"$BIN" app delete hello --yes >/dev/null 2>&1
for _ in $(seq 30); do [ -z "$(docker ps -aq --filter label=dev.omegacd.application=hello)" ] && break; sleep 1; done
# OrbStack's macOS file sharing caches a path's file details for a moment after it is deleted; recreating the
# same app path within a second can mount a stale file (reproduced with plain docker run, Linux hosts unaffected)
sleep 5

# --- the declarative way: an App of Apps on examples/ creates hello from apps.yaml
"$BIN" app create examples --repo https://github.com/obleey/omegacd --path examples --kind apps >/dev/null
"$BIN" app sync examples --wait --timeout 3m >/dev/null 2>&1
check "App of Apps created hello from apps.yaml" '"$BIN" app get hello -o json | python3 -c "import json,sys; a=json.load(sys.stdin); sys.exit(0 if a[\"parent\"]==\"examples\" and a[\"autoSync\"] and a[\"selfHeal\"] else 1)"'
"$BIN" app wait hello --sync --health --timeout 3m >/dev/null 2>&1
check "and it serves the page again" 'serves http://localhost:8081/ "Hello from OmegaCD"'
if [ $fail -ne 0 ]; then
  echo "--- diagnostics"
  echo "page: $(curl -s --max-time 2 -o /dev/null -w '%{http_code}' http://localhost:8081/) $(curl -s --max-time 2 http://localhost:8081/ | head -c 120)"
  cid=$(docker ps -q --filter label=dev.omegacd.application=hello)
  echo "container: $cid $(docker inspect -f '{{.State.Status}} created={{.Created}}' $cid)"
  docker inspect -f '{{range .Mounts}}mount {{.Source}} -> {{.Destination}}{{"\n"}}{{end}}' $cid | sed "s#$T#\$T#"
  echo "work dir: $(ls -la $AGENT_WORK/hello 2>&1 | tr '\n' ' ' | sed "s#$T#\$T#g")"
  docker exec $cid ls -la /usr/share/nginx/html/ 2>&1 | tail -3
  grep "hello" "$T/server.log" | grep -v "INFO http" | cut -c1-200
fi
check "whoami (Auto-Sync off) was created as a child" '"$BIN" app get whoami -o json | python3 -c "import json,sys; a=json.load(sys.stdin); sys.exit(0 if a[\"parent\"]==\"examples\" and not a[\"autoSync\"] else 1)"'
"$BIN" app wait whoami --sync --health --timeout 3m >/dev/null 2>&1
check "the App of Apps Sync also deployed whoami on :8082" 'serves http://localhost:8082/ Hostname'
check "deployed by this machine's Agent, as its log says" 'grep -q "msg=deploy" "$AGENT_LOG"'

[ $fail -eq 0 ] && echo "ALL PASSED" || { echo "--- agent log"; tail -15 "$AGENT_LOG"; echo "--- server log"; tail -12 "$T/server.log"; }
exit $fail
