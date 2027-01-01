#!/usr/bin/env bash
# End-to-end: #217's policy (Q552, Q556, Q559, Q568). Through a real Control Plane and Agent, a Desired State using
# what the Host doesn't allow it is refused, the Sync naming what and the entry that would allow it; what no entry
# allows stays refused with one; a file the Agent reads must be in the Application's folder; a .env that doesn't
# parse is named with its line, never its content; network_mode, a named AppArmor profile and a namespace by path are
# checked like the rest; a FIFO where a file is named fails the Sync at once; an allowed volume mounting a filesystem
# of the Host's needs privileged too; a bind under another Application's writable folder is refused (Q572).
set -u # no pipefail: grep -q closing the pipe early must not fail a check
BIN=${OMEGACD_BIN:-$(cd "$(dirname "$0")/../.." && pwd)/bin/omegacd}
T=$(mktemp -d "${TMPDIR:-/tmp}/omegacd-e2ep.XXXX")
REPO=$T/repo API=http://127.0.0.1:18080/api APP=e2e-policy
mkdir -p "$REPO/web" "$T/data"
fail=0
check() { if eval "$2"; then echo "PASS  $1"; else echo "FAIL  $1"; fail=1; fi; }
gitc() { git -C "$REPO" -c user.name=e2e -c user.email=e2e@local "$@"; }
cleanup() {
  "$BIN" app delete $APP --yes >/dev/null 2>&1
  "$BIN" app delete e2e-policy-w --yes >/dev/null 2>&1
  "$BIN" app delete e2e-policy-hand --yes >/dev/null 2>&1; docker compose -p e2e-policy-hand down >/dev/null 2>&1
  kill $SRV ${AGENT:-} 2>/dev/null; wait $SRV ${AGENT:-} 2>/dev/null; rm -rf "$T"
}
trap cleanup EXIT

"$BIN" keygen --out "$T/age.key" 2>/dev/null || { echo "FAIL  omegacd keygen"; exit 1; }
OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA=$T/data OMEGACD_AGE_KEY_FILE=$T/age.key \
  OMEGACD_POLL_INTERVAL=1h "$BIN" > "$T/server.log" 2>&1 &
SRV=$!
for _ in $(seq 50); do curl -sf $API/version >/dev/null && break; sleep 0.2; done
. "$(dirname "$0")/admin.sh"; admin_login "$API" "$T/data"
. "$(dirname "$0")/enroll.sh"; enroll box
STATE=$T/box/.local/share/omegacd-agent
SOCK=${DOCKER_HOST:-unix:///var/run/docker.sock}; SOCK=${SOCK#unix://}
# restart the Agent with these settings, enrolled already
restart() {
  kill $AGENT; wait $AGENT 2>/dev/null; : > "$AGENT_LOG"
  env -i PATH="$PATH" ${GOCOVERDIR:+GOCOVERDIR=$GOCOVERDIR} HOME="$T/box" XDG_RUNTIME_DIR="$T/box/run" \
    ${DOCKER_HOST:+DOCKER_HOST=$DOCKER_HOST} OMEGACD_LOG_LEVEL=debug OMEGACD_AGENT_CONTROL_PLANE=$OMEGACD_SERVER \
    OMEGACD_AGENT_MACHINE_ID_FILE="$T/box/machine-id" "$@" "$BIN" agent >> "$AGENT_LOG" 2>&1 &
  AGENT=$!
  for _ in $(seq 100); do grep -q "connected to the Control Plane, approved" "$AGENT_LOG" && break; sleep 0.1; done
}

printf 'services:\n  web:\n    image: busybox:1.36\n    command: ["sleep", "3600"]\n' > "$REPO/web/compose.yaml"
gitc init -q -b main && gitc add -A && gitc commit -qm ok
"$BIN" app create $APP --repo "$REPO" --path web --host box >/dev/null
# deploy SERVICE_LINES [TOP_LEVEL]: the Application's compose file with them, synced; OUT and RC are the Sync's
deploy() {
  printf 'services:\n  web:\n    image: busybox:1.36\n    command: ["sleep", "3600"]\n%b%b' "$1" "${2:-}" > "$REPO/web/compose.yaml"
  gitc add -A && gitc commit -qm "$RANDOM" && "$BIN" app refresh $APP >/dev/null 2>&1
  OUT=$("$BIN" app sync $APP --wait --no-health --timeout 2m 2>&1); RC=$?
}
refused() { [ $RC -ne 0 ] && echo "$OUT" | grep -qF -- "$1" || { echo "$OUT" >&2; false; }; }

deploy "    volumes: [\"$STATE:/s\"]\n"
check "a bind of the Agent's state dir is refused, no setting allowing it" 'refused "the Agent'"'"'s state dir: no setting allows it"'
deploy "    privileged: true\n"
check "privileged is refused, naming the entry that would allow it" 'refused "privileged" && refused "apps: [$APP]" && refused "privileged: true"'
deploy "    volumes: [\"$SOCK:/var/run/docker.sock\"]\n"
check "a bind of the engine's socket is refused" 'refused "the engine'"'"'s socket" && refused "socket: true"'
deploy "    use_api_socket: true\n"
check "use_api_socket is refused, naming the entry that would allow it" 'refused "use_api_socket" && refused "socket: true"'
deploy "    provider: {type: e2e-none}\n"
check "a provider: service is refused, no setting allowing it" 'refused "provider: no setting allows it"'
printf 'TOKEN=e2e-outside-value\n' > "$T/outside.env"
deploy "    env_file: [\"$T/outside.env\"]\n"
check "an env_file outside the folder is refused before it is read, nothing of it told" \
  'refused "outside the Application'"'"'s folder" && ! echo "$OUT" | grep -q "e2e-outside-value"'
KEYLINE=$(sed -n 2p "$STATE/signing.key")
deploy "    env_file: [\"$STATE/signing.key\"]\n"
check "an env_file of the Agent's signing key is refused, the key told nowhere" \
  'refused "outside the Application'"'"'s folder" && ! echo "$OUT" | grep -qF -- "$KEYLINE" && ! grep -qF -- "$KEYLINE" "$T/server.log" "$AGENT_LOG"'
echo 'services: {other: {image: busybox:1.36}}' > "$T/outside.yaml"
deploy "" "include: [\"$T/outside.yaml\"]\n"
check "an include from outside the folder is refused" 'refused "outside the Application'"'"'s folder"'
printf 'services: {i: {image: busybox:1.36}}\n' > "$REPO/web/inc.yaml"
deploy "" "include: [{path: ./inc.yaml, env_file: \"$T/outside.env\"}]\n"
check "an include's env_file outside the folder is refused" 'refused "outside the Application'"'"'s folder"'
rm "$REPO/web/inc.yaml"
deploy "    pre_start: [{command: [\"true\"], privileged: true}]\n"
check "a privileged pre_start hook is refused" 'refused "pre_start 1: privileged"'
deploy "    security_opt: [\"label=type:spc_t\"]\n"
check "an option turning confinement off is refused, naming the entry that would allow it" 'refused "confinement off" && refused "privileged: true"'
deploy "    security_opt: [\"apparmor=e2e-profile\"]\n"
check "an AppArmor profile other than the runtime's default is refused, naming privileged" 'refused "confinement off or changed" && refused "privileged: true"'
deploy "    pid: \"ns:/proc/1/ns/pid\"\n"
check "a namespace by its path is refused, no setting allowing it" 'refused "the pid namespace ns:/proc/1/ns/pid: no setting allows it"'
deploy "    network_mode: e2e-policy-other_internal\n"
check "network_mode naming another project's network is refused, naming the networks entry" \
  'refused "network_mode e2e-policy-other_internal" && refused "networks:" && refused "- e2e-policy-other_internal"'
# a container of the last Revision makes a FIFO where the next one names an env_file, again as soon as the Agent
# deletes what isn't in Git: refused at once, not waited on
mkdir -p "$REPO/web/data" && touch "$REPO/web/data/.keep"
deploy "  w:\n    image: busybox:1.36\n    volumes: [\"./data:/data\"]\n    command: [\"sh\", \"-c\", \"while :; do mkfifo /data/x.env 2>/dev/null; done\"]\n"
check "a container making a FIFO in its folder deploys" '[ $RC -eq 0 ] || { echo "$OUT" >&2; false; }'
for _ in $(seq 100); do [ -p "$AGENT_WORK/$APP/data/x.env" ] && break; sleep 0.1; done
deploy "    env_file: [{path: ./data/x.env, required: false}]\n"
check "a FIFO where an env_file is named fails the Sync, naming it" 'refused "x.env is not a regular file"'
docker rm -f $APP-w-1 >/dev/null 2>&1; rm -r "$REPO/web/data"
# an env_file under the project's own writable bind: its writer stops before the load, and it deploys
printf 'A=1\n' > "$REPO/web/app.env"
deploy "    volumes: [\".:/app\"]\n    env_file: [app.env]\n"
check "an env_file under the project's own writable bind deploys" '[ $RC -eq 0 ] || { echo "$OUT" >&2; false; }'
deploy "    volumes: [\".:/app\"]\n    env_file: [app.env]\n    environment: {B: \"2\"}\n"
check "and deploys again with that writer running" '[ $RC -eq 0 ] || { echo "$OUT" >&2; false; }'
rm "$REPO/web/app.env"
ln -s b "$REPO/web/a"; ln -s "$STATE" "$REPO/web/b"
deploy "    volumes: [\"./a:/a\"]\n"
check "a bind of a link chain leading out of the folder is refused where the Revision is made, the link named" \
  'refused "symlink b -> $STATE points outside the app path"'
rm "$REPO/web/a" "$REPO/web/b"
printf 'A=1\nPASS WORD=e2e-hush-value\n' > "$REPO/web/.env"
deploy ""
check "a .env that doesn't parse is named with its line, its content told nowhere (C4)" \
  'refused ".env doesn'"'"'t parse as KEY=value (line 2)" && ! grep -qF e2e-hush-value "$T/server.log" "$AGENT_LOG" && ! echo "$OUT" | grep -qF e2e-hush-value'
printf 'A=1\nPASSWORD=e2e-hush-value${x\n' > "$REPO/web/.env"
deploy ""
check "a .env with a \${ compose can't fill in is named alone, the value told nowhere (Q572)" \
  'refused ".env doesn'"'"'t parse as KEY=value, or a" && ! grep -qF e2e-hush-value "$T/server.log" "$AGENT_LOG" && ! echo "$OUT" | grep -qF e2e-hush-value && ! "$BIN" app history $APP -o json | grep -qF e2e-hush-value'
rm "$REPO/web/.env"

# adopting a project OmegaCD didn't start: only while the Host's settings allow it
mkdir -p "$T/hand" && printf 'services:\n  web:\n    image: busybox:1.36\n    command: ["sleep", "3600"]\n' > "$T/hand/compose.yaml"
(cd "$T/hand" && docker compose -p e2e-policy-hand up -d >/dev/null 2>&1)
mkdir -p "$REPO/hand" && cp "$T/hand/compose.yaml" "$REPO/hand/" && gitc add -A && gitc commit -qm hand
"$BIN" app create e2e-policy-hand --repo "$REPO" --path hand --host box --adopt >/dev/null
OUT=$("$BIN" app sync e2e-policy-hand --wait --no-health --timeout 2m 2>&1); RC=$?
check "adopt: true is refused while the Host's settings don't allow adopting" 'refused "set adopt: true in the agent: section of this Host'"'"'s omegacd.yaml"'

# allowed by its entry; what no entry allows stays refused with every one
allow_file "$T/box" '[{"apps":["'$APP'"],"privileged":true},{"apps":["*"],"binds":["/"],"socket":true,"volumes":["'$APP'_media"]}]'
restart OMEGACD_AGENT_ADOPT=true
OUT=$("$BIN" app sync e2e-policy-hand --wait --no-health --timeout 2m 2>&1); RC=$?
check "adopt: true takes it over once they allow it, the Agent warning so" \
  '[ $RC -eq 0 ] && grep -q "adopting projects OmegaCD didn.t start allowed" "$AGENT_LOG" || { echo "$OUT" >&2; false; }'
"$BIN" app delete e2e-policy-hand --yes >/dev/null 2>&1
(cd "$T/hand" && docker compose -p e2e-policy-hand down >/dev/null 2>&1)
deploy "    privileged: true\n"
check "privileged, once the Host's settings allow it for the Application, deploys" '[ $RC -eq 0 ] || { echo "$OUT" >&2; false; }'
deploy "    volumes: [\"$SOCK:/var/run/docker.sock\"]\n"
check "the engine's socket, once allowed, deploys" '[ $RC -eq 0 ] || { echo "$OUT" >&2; false; }'
deploy "    volumes: [\"$STATE:/s\"]\n"
check "the state dir stays refused with binds: [/] allowed" 'refused "the Agent'"'"'s state dir: no setting allows it"'
deploy "    volumes: [media:/v]\n" "volumes:\n  media:\n    driver_opts: {type: overlay, device: overlay, o: \"lowerdir=$STATE:$T\"}\n"
check "an allowed volume mounting a filesystem of the Host's needs privileged in its entry too" \
  'refused "a disk or filesystem of the Host'"'"'s: privileged too" && refused "privileged: true"'
# another Application writes a folder that holds one this one binds
mkdir -p "$T/srv/media" "$REPO/writer"
printf 'services:\n  w:\n    image: busybox:1.36\n    command: ["sleep", "3600"]\n    volumes: ["%s:/srv"]\n' "$T/srv" > "$REPO/writer/compose.yaml"
gitc add -A && gitc commit -qm writer
"$BIN" app create e2e-policy-w --repo "$REPO" --path writer --host box >/dev/null
OUT=$("$BIN" app sync e2e-policy-w --wait --no-health --timeout 2m 2>&1) || echo "$OUT" >&2
deploy "    volumes: [\"$T/srv/media:/m:ro\"]\n"
check "a bind under a folder another Application's container writes is refused, naming it" \
  'refused "which container e2e-policy-w-w-1 of project e2e-policy-w can write"'

[ $fail -eq 0 ] && echo "ALL PASSED" || { echo "--- server log"; tail -20 "$T/server.log"; echo "--- agent log"; tail -20 "$AGENT_LOG"; }
exit $fail
