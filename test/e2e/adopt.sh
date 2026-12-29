#!/usr/bin/env bash
# Adopting running, hand-started Compose stacks: refused without adopt; adopted, every container is recreated once and
# carries this OmegaCD's owner label (Q384), a stack mounting a file from its folder keeps serving; named volumes stay.
set -u
BIN=${OMEGACD_BIN:-$(cd "$(dirname "$0")/../.." && pwd)/bin/omegacd}
. "$(dirname "$0")/admin.sh"
T=$(mktemp -d "${TMPDIR:-/tmp}/omegacd-e2ea.XXXX")
API=http://127.0.0.1:18080/api
fail=0
check() { if eval "$2"; then echo "PASS  $1"; else echo "FAIL  $1"; fail=1; fi; }
gitc() { git -C "$T/repo" -c user.name=e2e -c user.email=e2e@local "$@"; }

# two stacks, as someone would have them on a server: a) images + a named volume, b) plus a config file mount
mkdir -p "$T/stacks/adopt-a" "$T/stacks/adopt-b" "$T/repo/adopt-a" "$T/repo/adopt-b"
cat > "$T/stacks/adopt-a/compose.yaml" <<'EOF'
services:
  app:
    image: busybox:1.36
    command: ["sleep", "3600"]
    volumes: [data:/data]
    restart: unless-stopped
volumes:
  data: {}
EOF
cat > "$T/stacks/adopt-b/compose.yaml" <<'EOF'
services:
  web:
    image: nginx:1.29-alpine
    volumes: ["./site.conf:/etc/nginx/conf.d/default.conf:ro"]
    restart: unless-stopped
EOF
# 127.0.0.1, not localhost: inside the container localhost is IPv6 first and this server listens on IPv4
printf 'server { listen 80; location / { return 200 "adopted\\n"; } }\n' > "$T/stacks/adopt-b/site.conf"
for s in adopt-a adopt-b; do (cd "$T/stacks/$s" && docker compose -p $s up -d --quiet-pull >/dev/null 2>&1); cp "$T/stacks/$s"/* "$T/repo/$s/"; done
gitc init -q -b main && gitc add -A && gitc commit -qm stacks

ids() { docker ps -q --no-trunc --filter label=com.docker.compose.project=$1 | sort | tr '\n' ' '; }
serves() { for _ in $(seq 15); do [ "$(docker exec $(docker ps -q --filter label=com.docker.compose.project=adopt-b) wget -qO- http://127.0.0.1/ 2>&1)" = adopted ] && return 0; sleep 1; done; return 1; }
before_a=$(ids adopt-a); before_b=$(ids adopt-b)
check "adopt-b serves before the takeover" serves
docker exec $(docker ps -q --filter label=com.docker.compose.project=adopt-a) sh -c 'echo written-by-hand > /data/marker'

"$BIN" keygen --out "$T/age.key" 2>/dev/null || { echo "FAIL  omegacd keygen"; exit 1; }
mkdir -p "$T/data"
OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA=$T/data OMEGACD_AGE_KEY_FILE=$T/age.key \
  OMEGACD_POLL_INTERVAL=1h "$BIN" > "$T/server.log" 2>&1 &
SRV=$!
cleanup() {
  for s in adopt-a adopt-b; do "$BIN" app delete $s --volumes --yes >/dev/null 2>&1; done
  kill $SRV ${AGENT:-} 2>/dev/null; wait $SRV ${AGENT:-} 2>/dev/null # before what's left goes: its Self-Heal
  for s in adopt-a adopt-b; do docker compose -p $s down -v >/dev/null 2>&1; done
  rm -rf "$T"
}
trap cleanup EXIT
for _ in $(seq 50); do curl -sf $API/version >/dev/null && break; sleep 0.2; done
admin_login "$API" "$T/data"
. "$(dirname "$0")/enroll.sh"; AGENT_IMPORT=true AGENT_ADOPT=true enroll box # the Control Plane's machine, a Host like any other (Q104)
# import reads the stacks running there through its Agent (M6-05; import.sh does the rest)
out=$(cd "$T/repo" && "$BIN" import --host box --repo-url https://git.example.com/stacks.git --recipient "$("$BIN" keygen --out - 2>/dev/null | grep -o "age1[a-z0-9]*" | head -1)" --dry-run adopt-a adopt-b 2>&1)
check "import --dry-run finds both hand-started stacks on the Host" 'echo "$out" | grep -q adopt-a && echo "$out" | grep -q adopt-b'

H=(-H "Authorization: Bearer $OMEGACD_TOKEN" -H 'X-Requested-With: omegacd' -H 'Content-Type: application/json')
for s in adopt-a adopt-b; do
  # the Agent checks its Host at the first Sync, not at create
  "$BIN" app create $s --repo "$T/repo" --path $s --host box >/dev/null 2>&1
  out=$("$BIN" app sync $s --wait --timeout 3m 2>&1)
  check "$s: its first Sync is refused without adopt" 'echo "$out" | grep -q "not managed by omegacd"'
  # adopt set on the existing app, as its error says (Q102), then a Sync takes the project over
  curl -sf "${H[@]}" $API/apps/$s | python3 -c 'import json,sys; a=json.load(sys.stdin); a["adopt"]=True; print(json.dumps(a))' |
    curl -sf -X PUT "${H[@]}" -d @- $API/apps/$s >/dev/null
  "$BIN" app sync $s --wait --timeout 3m >/dev/null 2>&1
  check "$s: Synced and Healthy after the takeover" '"$BIN" app get $s -o json | python3 -c "import json,sys; a=json.load(sys.stdin); sys.exit(0 if a[\"syncStatus\"]==\"Synced\" and a[\"health\"]==\"Healthy\" else 1)"'
done
after_a=$(ids adopt-a); after_b=$(ids adopt-b)
check "adopt-a (images + named volume) is recreated once, to carry the owner label (Q384)" '[ -n "$after_a" ] && [ "$before_a" != "$after_a" ]'
check "adopt-b (mounts a file from its folder) is recreated once" '[ -n "$after_b" ] && [ "$before_b" != "$after_b" ]'
unowned() { for s in adopt-a adopt-b; do docker ps -aq --filter label=com.docker.compose.project=$s | while read -r c; do
  [ -n "$(docker inspect -f "{{index .Config.Labels \"dev.omegacd.owner\"}}" "$c")" ] || echo "$c"; done; done; }
check "every container of both carries this OmegaCD's owner label (Q384)" '[ -z "$(unowned)" ]'
again_a=$(ids adopt-a); "$BIN" app sync adopt-a --wait --timeout 3m >/dev/null 2>&1
check "once: the next Sync recreates nothing" '[ "$(ids adopt-a)" = "$again_a" ]'
check "adopt-b serves the same config after the takeover" serves
check "adopt-a's named volume is kept, with its data" '[ "$(docker volume ls -q --filter name=adopt-a_data | wc -l | tr -d " ")" = 1 ] &&
  [ "$(docker exec $(docker ps -q --filter label=com.docker.compose.project=adopt-a) cat /data/marker)" = written-by-hand ]'

check "deployed by the Agent of the Control Plane's machine, as its log says (Q104)" 'grep -q "msg=deploy" "$AGENT_LOG"'

[ $fail -eq 0 ] && echo "ALL PASSED" || { echo "--- agent log"; tail -15 "$AGENT_LOG"; echo "--- server log"; tail -12 "$T/server.log"; }
exit $fail
