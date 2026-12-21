#!/usr/bin/env bash
# End-to-end in a browser (M8-07, Q446, Q491, Q492): a Control Plane, an enrolled Agent and a repository with two apps,
# then Playwright (web/e2e/toasts.spec.ts) logs in to the UI: Syncs started elsewhere never toast; the tab's own toast
# only when they go wrong (Failed, Waiting for its Host, a refused request), never when they succeed.
set -u
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
BIN=${OMEGACD_BIN:-$ROOT/bin/omegacd}
. "$(dirname "$0")/admin.sh"
T=$(mktemp -d "${TMPDIR:-/tmp}/omegacd-e2eu.XXXX")
REPO=$T/repo API=http://127.0.0.1:18080/api
mkdir -p "$REPO/good" "$REPO/bad" "$T/data"
gitc() { git -C "$REPO" -c user.name=e2e -c user.email=e2e@local "$@"; }
PIDS=()
cleanup() {
  for p in good bad; do
    docker rm -f $(docker ps -aq --filter label=com.docker.compose.project=$p) >/dev/null 2>&1
    docker network rm ${p}_default >/dev/null 2>&1
  done
  kill ${PIDS[@]+"${PIDS[@]}"} 2>/dev/null; wait 2>/dev/null; [ -n "${KEEP:-}" ] || rm -rf "$T"
}
trap cleanup EXIT
waitfor() { for _ in $(seq 100); do grep -qF -- "$2" "$1" 2>/dev/null && return 0; sleep 0.1; done; return 1; }

"$BIN" keygen --out "$T/age.key" 2>/dev/null || { echo "FAIL  omegacd keygen"; exit 1; } # age-keygen 1.4 makes post-quantum keys by default
OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA=$T/data OMEGACD_AGE_KEY_FILE=$T/age.key OMEGACD_POLL_INTERVAL=1h \
  "$BIN" > "$T/server.log" 2>&1 &
PIDS+=($!)
for _ in $(seq 50); do curl -sf $API/version >/dev/null && break; sleep 0.2; done
admin_login "$API" "$T/data"

INVITE=$("$BIN" host add edge | grep -o 'omegacd-invite-[0-9a-f]*' | head -1)
env -i PATH="$PATH" ${GOCOVERDIR:+GOCOVERDIR=$GOCOVERDIR} HOME="$T/edge" XDG_RUNTIME_DIR="$T/edge/run" \
  ${DOCKER_HOST:+DOCKER_HOST=$DOCKER_HOST} OMEGACD_AGENT_CONTROL_PLANE=$OMEGACD_SERVER OMEGACD_AGENT_INVITE="$INVITE" \
  "$BIN" agent >> "$T/agent.log" 2>&1 &
AGENT=$!
PIDS+=($AGENT)
waitfor "$T/agent.log" "waiting for an admin to approve"
"$BIN" host approve edge "$(grep -o 'fingerprint=SHA256:[A-Za-z0-9+/]*' "$T/agent.log" | head -1 | cut -d= -f2)" >/dev/null
waitfor "$T/agent.log" "connected to the Control Plane, approved"

printf 'services:\n  web:\n    image: busybox:1.36\n    command: ["sleep", "3600"]\n' > "$REPO/good/compose.yaml"
# a registry nothing listens on: its pull is refused at once
printf 'services:\n  web:\n    image: 127.0.0.1:1/omegacd-e2e/missing:1\n' > "$REPO/bad/compose.yaml"
gitc init -q -b main && gitc add -A && gitc commit -qm v1
for a in good bad; do "$BIN" app create $a --repo "$REPO" --path $a --host edge >/dev/null; done

cd "$ROOT/web" || exit 1
[ -d node_modules/@playwright/test ] || pnpm install --frozen-lockfile >/dev/null
# a failure's trace stays in $T/playwright with KEEP=1
ADMIN_PW=$ADMIN_PW AGENT_PID=$AGENT REPO=$REPO PLAYWRIGHT_OUTPUT=$T/playwright pnpm exec playwright test toasts 2>&1; rc=$?
[ $rc -eq 0 ] && echo "ALL PASSED" || { tail -30 "$T/server.log"; tail -30 "$T/agent.log"; }
exit $rc
