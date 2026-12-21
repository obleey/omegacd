#!/usr/bin/env bash
# End-to-end: Live / Desired / Compose diff through a real server, Git repo, SOPS and Docker.
set -u  # no pipefail: grep -q closing the pipe early must not fail a check
BIN=${OMEGACD_BIN:-$(cd "$(dirname "$0")/../.." && pwd)/bin/omegacd}
. "$(dirname "$0")/admin.sh"
T=$(mktemp -d "${TMPDIR:-/tmp}/omegacd-e2ec.XXXX")
REPO=$T/repo; API=http://127.0.0.1:18080/api
mkdir -p "$REPO/sec" "$T/data"
fail=0
check() { if eval "$2"; then echo "PASS  $1"; else echo "FAIL  $1"; fail=1; fi; }
gitc() { git -C "$REPO" -c user.name=e2e -c user.email=e2e@local "$@"; }

"$BIN" keygen --out "$T/age.key" 2>/dev/null || { echo "FAIL  omegacd keygen"; exit 1; }

OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA=$T/data OMEGACD_AGE_KEY_FILE=$T/age.key \
  OMEGACD_POLL_INTERVAL=1h "$BIN" > "$T/server.log" 2>&1 &
SRV=$!
cleanup() { "$BIN" app delete e2e-sec --volumes --yes >/dev/null 2>&1; kill $SRV ${AGENT:-} 2>/dev/null; wait $SRV ${AGENT:-} 2>/dev/null; rm -rf "$T"; }
trap cleanup EXIT
for _ in $(seq 50); do curl -sf $API/version >/dev/null && break; sleep 0.2; done
admin_login "$API" "$T/data"
. "$(dirname "$0")/enroll.sh"; enroll box # the Control Plane's machine, a Host like any other (Q104)
diffjson() { curl -sf -H "Authorization: Bearer $OMEGACD_TOKEN" $API/apps/e2e-sec/diff; }
field() { python3 -c "import json,sys; print(json.load(sys.stdin)['$1'])"; }

# encrypted for the Agent's Host Key (RCPT, from enroll), not the Master Key
cat > "$REPO/sec/compose.yaml" <<'EOF'
services:
  web:
    image: busybox:1.36
    command: ["sh", "-c", "echo $$PW_LEN; sleep 3600"]
    environment:
      DB_PASSWORD: ${DB_PASSWORD}
EOF
printf 'DB_PASSWORD=sup3r-s3cret-value\n' > "$T/plain.env"
SOPS_AGE_RECIPIENTS=$RCPT sops --encrypt --input-type dotenv --output-type dotenv "$T/plain.env" > "$REPO/sec/.sops.env"
check "secret is encrypted in Git" '! grep -q sup3r "$REPO/sec/.sops.env"'
gitc init -q -b main && gitc add -A && gitc commit -qm init

"$BIN" app create e2e-sec --repo "$REPO" --path sec --host box >/dev/null
# M7-11 (Q421-Q425): its Sync Policy from the CLI, only the flags given, the UI's rules checked by the server
out=$("$BIN" app set e2e-sec --self-heal 2>&1); rc=$?
check "app set: Self-Heal without Auto-Sync refused, saying so (Q422)" '[ $rc -ne 0 ] && echo "$out" | grep -q "Self-Heal needs Auto-Sync"'
out=$("$BIN" app set e2e-sec --prune-volumes 2>&1); rc=$?
check "app set: Prune volumes without Prune refused, saying so (Q422)" '[ $rc -ne 0 ] && echo "$out" | grep -q "Prune volumes needs Prune"'
"$BIN" app set e2e-sec --prune --prune-volumes >/dev/null 2>&1
check "app set: each flag changes only itself, app get shows the policy (Q421, Q425)" \
  '"$BIN" app get e2e-sec | grep -q "^Sync policy: *prune (volumes yes)$" && [ "$("$BIN" app get e2e-sec -o json | python3 -c "import json,sys; a=json.load(sys.stdin); print(a[\"autoSync\"], a[\"selfHeal\"])")" = "False False" ]'
"$BIN" app set e2e-sec --prune=false --prune-volumes=false >/dev/null 2>&1
check "app set: =false turns them off again, a manual policy said so" '"$BIN" app get e2e-sec | grep -q "^Sync policy: *manual"'
D=$(diffjson)
check "before the first Sync: Desired shown, Live empty" '[ -n "$(echo "$D" | field desired)" ] && [ -z "$(echo "$D" | field live)" ]'
check "Desired is the compose file exactly as in Git" '[ "$(echo "$D" | field desired)" = "$(cat "$REPO/sec/compose.yaml")" ]'
check "the secret appears nowhere in the response" '! echo "$D" | grep -q sup3r'

"$BIN" app sync e2e-sec --wait --timeout 2m >/dev/null 2>&1
check "container got the real secret" '[ "$(docker exec $(docker ps -q --filter label=dev.omegacd.application=e2e-sec) printenv DB_PASSWORD)" = sup3r-s3cret-value ]'
D=$(diffjson)
check "after Sync: Live equals Desired" '[ "$(echo "$D" | field live)" = "$(echo "$D" | field desired)" ] && [ -n "$(echo "$D" | field live)" ]'
check "Live is the deployed file as written, no secret" '! echo "$D" | grep -q sup3r && [ "$(echo "$D" | field live)" = "$(cat "$REPO/sec/compose.yaml")" ]'
# while Synced, so Auto-Sync has nothing to start: a Sync it started would still run when the cleanup stops the Agent
"$BIN" app set e2e-sec --auto-sync --self-heal >/dev/null 2>&1
check "app set: Auto-Sync and Self-Heal on together (M7-11)" '"$BIN" app get e2e-sec | grep -q "^Sync policy: *auto-sync, self-heal$"'
out=$("$BIN" app set e2e-sec --auto-sync=false 2>&1)
check "app set: Auto-Sync off takes Self-Heal along, saying so (Q479)" \
  'echo "$out" | grep -q "Self-Heal off with Auto-Sync" && "$BIN" app get e2e-sec | grep -q "^Sync policy: *manual"'

sed -i.bak 's/busybox:1.36/busybox:1.37/' "$REPO/sec/compose.yaml" && rm "$REPO/sec/compose.yaml.bak"; gitc commit -qam bump
"$BIN" app refresh e2e-sec >/dev/null 2>&1
D=$(diffjson)
check "after a push: Live still the deployed image" 'echo "$D" | field live | grep -q "image: busybox:1.36"'
check "Desired has the new image" 'echo "$D" | field desired | grep -q "image: busybox:1.37"'
check "and nothing else differs" '[ "$(diff <(echo "$D" | field live) <(echo "$D" | field desired) | grep -c "^[<>]")" = 2 ]'

check "no warnings while secrets come from \${VAR}" '[ -z "$(echo "$D" | python3 -c "import json,sys; print(json.load(sys.stdin).get(\"warnings\") or \"\")")" ]'
printf '      API_TOKEN: abc123\n' >> "$REPO/sec/compose.yaml"; gitc commit -qam "plain token"
"$BIN" app refresh e2e-sec >/dev/null 2>&1
D=$(diffjson)
check "a literal API_TOKEN is warned about" 'echo "$D" | python3 -c "import json,sys; w=json.load(sys.stdin).get(\"warnings\") or []; sys.exit(0 if len(w)==1 and w[0].startswith(\"web: API_TOKEN is in plain text in compose.yaml\") else 1)"'

# login on a terminal (M7-04 finding 54): the token asked for without echo, typed into a pseudo-terminal (util-linux's
# script), kept for the next command
if script --version 2>/dev/null | grep -q util-linux; then
  H=$T/tty-home && mkdir -p "$H"
  out=$( (sleep 1; printf '%s\n' "$OMEGACD_TOKEN") | env -u OMEGACD_TOKEN -u OMEGACD_SERVER -u XDG_CONFIG_HOME HOME="$H" \
    script -qec "$BIN login $OMEGACD_SERVER" /dev/null 2>&1)
  check "login on a terminal asks for the token without echoing it, and keeps it (M7-04 finding 54)" \
    '! echo "$out" | grep -qF "$OMEGACD_TOKEN" && env -u OMEGACD_TOKEN -u OMEGACD_SERVER -u XDG_CONFIG_HOME HOME="$H" "$BIN" app list >/dev/null || { echo "$out" | tail -3; false; }'
fi

check "the logs are at debug and hold no secret (Q62)" 'grep -q level=DEBUG "$T/server.log" && ! grep -qF -e sup3r-s3cret-value -e "$ADMIN_FIRST_PW" -e "$ADMIN_PW" -e "$OMEGACD_TOKEN" "$T/server.log" "$AGENT_LOG"'

check "deployed by the Agent of the Control Plane's machine, as its log says (Q104)" 'grep -q "msg=deploy" "$AGENT_LOG"'

[ $fail -eq 0 ] && echo "ALL PASSED" || { echo "--- agent log"; tail -15 "$AGENT_LOG"; echo "--- server log"; tail -15 "$T/server.log"; echo "$D" | head -c 2000; }
exit $fail
