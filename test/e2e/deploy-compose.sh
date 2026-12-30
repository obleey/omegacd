#!/usr/bin/env bash
# End-to-end: deploy/compose.yaml and deploy/compose.agent.yaml as install.sh sets them up (M6-02, M6-01, Q269), with the image
# the Dockerfile makes around this checkout's binary: the Control Plane and its standalone Source Server, never root, their mTLS pair
# made once (Q231, Q236); the Agent in a container on host networking, as the omegacd user in the socket's group,
# reaching the Control Plane over loopback (Q238), finding its container without its hostname (Q235), taking back a
# work dir Docker made as root (Q237), refusing one mounted at another path (Q21); and, with the user's rootless
# Podman and rootless Docker (over https, Q252), the rootless variant as container root (Q240). The binary is
# OMEGACD_BIN on Linux; elsewhere a Linux build. install.sh is this checkout's, fetching from it; running it again
# moves to another image and keeps the keys (Q267); its development copy refuses to run.
set -u # no pipefail: grep -q closing the pipe early must not fail a check
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
BIN=${OMEGACD_BIN:-$ROOT/bin/omegacd}
D=${TMPDIR:-/tmp} T=$(mktemp -d "${D%/}/omegacd-e2ed.XXXX") # no //: the Agent's messages have the path cleaned
REPO=$T/repo CPD=$T/cp IMAGE=omegacd-e2e:compose CADDY=omegacd-e2e:caddy-compose CP=e2e-cp AG=e2e-agent API=http://127.0.0.1:18080/api
FJ=${OMEGACD_E2E_FORGEJO:-forgejo-forgejo-1} U=omegacd-e2ed # the Git server, as webhook.sh's: the image has no git
docker inspect "$FJ" >/dev/null 2>&1 || { echo "SKIP  no Forgejo container $FJ (set OMEGACD_E2E_FORGEJO)"; exit 0; }
mkdir -p "$REPO/web" "$T/bc"
fail=0
check() { if eval "$2"; then echo "PASS  $1"; else echo "FAIL  $1"; fail=1; fi; }
gitc() { git -C "$REPO" -c user.name=e2e -c user.email=e2e@local "$@"; }
cp_() { docker compose -p $CP -f "$CPD/compose.yaml" -f "$T/cp-cover.yaml" "$@"; }
ag() { docker compose -p $AG -f "$T/agent/compose.agent.yaml" -f "$T/agent-cover.yaml" "$@"; }
# setup PROJECT DIR FILE OVERRIDES SETTING=VALUE…: install.sh, this checkout's, its compose project and overrides given
setup() {
  local p=$1 d=$2 f=$3 o=$4; shift 4
  env COMPOSE_PROJECT_NAME="$p" COMPOSE_FILE="$d/$f:$o" OMEGACD_VERSION=v0.0.0-e2e OMEGACD_RAW="file://$ROOT/deploy" \
    OMEGACD_IMAGE=$IMAGE "$@" sh "$ROOT/deploy/install.sh" > "$T/install.out" 2>&1 </dev/null
}
agentlog() { docker logs $AG-agent-1 2>&1; }
waitfor() { for _ in $(seq $((${2:-30} * 5))); do eval "$1" && return 0; sleep 0.2; done; return 1; } # CMD [SECONDS]
PODMAN=unix://${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/podman/podman.sock DOCKERR=unix://${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/docker.sock
cleanup() {
  "$BIN" app delete web --yes >/dev/null 2>&1; "$BIN" app delete webp --yes >/dev/null 2>&1
  for p in web e2e-parity; do docker rm -f $(docker ps -aq --filter label=com.docker.compose.project=$p) >/dev/null 2>&1; done
  ag down -v >/dev/null 2>&1; docker rm -f $CP-caddy-1 >/dev/null 2>&1; cp_ down -v >/dev/null 2>&1
  docker volume rm ${CP}_caddy-data >/dev/null 2>&1; docker network rm ${CP}_omegacd-proxy >/dev/null 2>&1; docker rmi omegacd-e2e:compose2 >/dev/null 2>&1
  "$BIN" app delete webd --yes >/dev/null 2>&1; docker rm -f e2e-tlsfront e2e-selfmanaged >/dev/null 2>&1
  for sock in "$PODMAN" "$DOCKERR"; do # the rootless variants: the user's Podman (p) and Docker (d)
    [ -S "${sock#unix://}" ] || continue
    n=p; [ "$sock" = "$DOCKERR" ] && n=d
    DOCKER_HOST=$sock docker rm -f $(DOCKER_HOST=$sock docker ps -aq --filter label=com.docker.compose.project=web$n) >/dev/null 2>&1
    DOCKER_HOST=$sock docker compose -p e2e-agent$n -f "$T/agent$n/compose.agent.yaml" down -v >/dev/null 2>&1
    DOCKER_HOST=$sock docker rmi $IMAGE >/dev/null 2>&1
    rm -rf "${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/omegacd-e2e$n"
  done
  # what install.sh's rootless container Agent set up in the user's home (M7-04 findings 37, 38)
  rm -rf ~/.config/user-tmpfiles.d/omegacd-agent.conf ~/.config/systemd/user/podman-restart.service.d ~/.config/containers/containers.conf.d/omegacd-agent.conf
  systemctl --user disable podman-restart.service >/dev/null 2>&1; systemctl --user daemon-reload >/dev/null 2>&1
  docker rmi $IMAGE $CADDY >/dev/null 2>&1
  docker exec -u git "$FJ" forgejo admin user delete --username $U --purge >/dev/null 2>&1
  docker run --rm -v "$T:$T" busybox:1.38 rm -rf "$T/work" "$T/opt" >/dev/null 2>&1 # Docker made them as root
  rm -rf "$T"
}
trap cleanup EXIT

# the image: the Dockerfile's last stage around this checkout's Linux binary, built with -cover when the suite measures
LBIN=$BIN
if [ "$(uname)" != Linux ]; then
  LBIN=$T/omegacd-linux
  (cd "$ROOT" && CGO_ENABLED=0 GOOS=linux GOARCH=$(docker version -f '{{.Server.Arch}}') go build -o "$LBIN" ./cmd/omegacd) ||
    { echo "FAIL  build a Linux binary"; exit 1; }
fi
cp "$LBIN" "$T/bc/omegacd"
docker pull -q busybox:1.38 >/dev/null
# omegacd-caddy, which install.sh's Caddy runs (Q572), built meanwhile for the run with a domain below
docker build -q -t $CADDY -f "$ROOT/deploy/proxy/caddy.Dockerfile" "$ROOT/deploy/proxy" > "$T/caddy-build.log" 2>&1 &
CBUILD=$!
check "the image builds from the Dockerfile" 'docker buildx build -q --load --build-context go="$T/bc" -t $IMAGE "$ROOT" >/dev/null 2>&1'

# coverage where the e2e binary writes it, by the containers' users too
cover() {
  [ -n "${GOCOVERDIR:-}" ] || return 0
  chmod a+rwx "$GOCOVERDIR"
  printf '    environment: {GOCOVERDIR: %s}\n    volumes: ["%s:%s"]\n' "$GOCOVERDIR" "$GOCOVERDIR" "$GOCOVERDIR"
}
{
  echo "services:"
  echo "  source-certs:"; cover
  echo "  source-server:"; cover; echo '    extra_hosts: ["git.localhost:host-gateway"]'
  printf '  omegacd:\n    environment: {OMEGACD_LOG_LEVEL: debug, OMEGACD_POLL_INTERVAL: 1h%s}\n' \
    "${GOCOVERDIR:+, GOCOVERDIR: $GOCOVERDIR}"
  [ -z "${GOCOVERDIR:-}" ] || printf '    volumes: ["%s:%s"]\n' "$GOCOVERDIR" "$GOCOVERDIR"
} > "$T/cp-cover.yaml"
{
  printf 'services:\n  agent:\n    environment: {OMEGACD_LOG_LEVEL: debug%s}\n' "${GOCOVERDIR:+, GOCOVERDIR: $GOCOVERDIR}"
  [ -z "${GOCOVERDIR:-}" ] || printf '    volumes: ["%s:%s"]\n' "$GOCOVERDIR" "$GOCOVERDIR"
} > "$T/agent-cover.yaml"

out=$(env -u OMEGACD_VERSION OMEGACD_MODE=agent sh "$ROOT/deploy/install.sh" 2>&1 </dev/null); rc=$?
check "install.sh's development copy refuses, pointing at a release's (Q266)" '[ $rc -ne 0 ] && echo "$out" | grep -q "development copy: use the install.sh of a release"'
out=$(env -u OMEGACD_MODE OMEGACD_VERSION=v0.0.0-e2e sh "$ROOT/deploy/install.sh" bogus 2>&1 </dev/null); rc=$?
check "install.sh refuses an argument other than full or agent (M7-04 finding 39)" '[ $rc -ne 0 ] && echo "$out" | grep -q "usage: install.sh \[full|agent\]"'
out=$(env -u OMEGACD_MODE OMEGACD_VERSION=v0.0.0-e2e OMEGACD_AGENT_CONTROL_PLANE=https://cp.example OMEGACD_AGENT_INVITE=x OMEGACD_AGENT_ENGINE=none \
  sh "$ROOT/deploy/install.sh" agent 2>&1 </dev/null); rc=$?
check "and takes the mode from one: agent (M7-04 finding 39)" '[ $rc -ne 0 ] && echo "$out" | grep -q "engine none not found here"'
# a user who can't use rootful Docker's socket (nobody): not offered it for a container, told why when naming it
if [ "$(uname)" = Linux ] && [ -S /var/run/docker.sock ] && sudo -n true 2>/dev/null; then
  nob() { sudo -u nobody env HOME=/nonexistent OMEGACD_VERSION=v0.0.0-e2e OMEGACD_MODE=agent OMEGACD_AGENT_INSTALL=container \
    OMEGACD_AGENT_CONTROL_PLANE=https://cp.example OMEGACD_AGENT_INVITE=x "$@" sh -s < "$ROOT/deploy/install.sh" 2>&1; }
  out=$(nob OMEGACD_AGENT_ENGINE=docker); rc=$?
  check "install.sh: rootful Docker named for a container by a user who can't use it, refused saying how (M7-04 findings 59, 60)" \
    '[ $rc -ne 0 ] && echo "$out" | grep -q "nobody can.t use Docker (/var/run/docker.sock): add it to the docker group"'
  if command -v podman >/dev/null; then
    out=$(nob)
    check "and not chosen for it: Podman is (M7-04 finding 59)" 'echo "$out" | grep -q "Installing the Agent v0.0.0-e2e for podman (container)"'
  fi
fi
# rootful Docker stopped, its socket file left (disabled for a rootless one): not an engine (M7-04 finding 64); a
# systemctl saying every unit is inactive stands in for it, and an install folder under a file (not even root can make
# it) stops install.sh before it writes anything
if [ "$(uname)" = Linux ] && [ -S /var/run/docker.sock ]; then
  mkdir -p "$T/stopped" && printf '#!/bin/sh\nexit 3\n' > "$T/stopped/systemctl" && chmod +x "$T/stopped/systemctl" && touch "$T/afile"
  out=$(env PATH="$T/stopped:$PATH" OMEGACD_AGENT_DIR="$T/afile/agent" OMEGACD_VERSION=v0.0.0-e2e OMEGACD_MODE=agent OMEGACD_AGENT_INSTALL=container \
    OMEGACD_AGENT_CONTROL_PLANE=https://cp.example OMEGACD_AGENT_INVITE=x sh "$ROOT/deploy/install.sh" 2>&1 </dev/null)
  check "install.sh: rootful Docker whose service is stopped isn't an engine, its socket file left (M7-04 finding 64)" \
    '! echo "$out" | grep -q "for docker (" && echo "$out" | grep -qE "for (rootless-docker|podman) \(|no container engine found" || { echo "$out" | tail -5; false; }'
fi

# the Control Plane's folder: on Linux in one only root may write to, as /opt is (M7-04 row 1)
if [ "$(uname)" = Linux ]; then docker run --rm -v "$T:$T" busybox:1.38 mkdir "$T/opt" && CPD=$T/opt/omegacd; fi
setup $CP "$CPD" compose.yaml "$T/cp-cover.yaml" OMEGACD_MODE=full OMEGACD_DIR="$CPD" OMEGACD_PORT=18080 SSH_CONNECTION=
[ "$(uname)" != Linux ] ||
  check "install.sh full makes its folder with sudo where the user may not, and hands it over (M7-04 row 1)" \
    '[ "$(stat -c %u "$CPD")" = "$(id -u)" ] && [ "$(stat -c %u "$T/opt")" = 0 ] || { cat "$T/install.out"; false; }'
check "install.sh full brings up deploy/compose.yaml's Control Plane and Source Server, naming the next step (Q233)" \
  'waitfor "curl -sf $API/version >/dev/null" && grep -q "add a Host" "$T/install.out" || { cat "$T/install.out"; false; }'
check "it names the address on this machine, which alone reaches it without a proxy, not a hostname (M7-04 row 1, Q411)" \
  'grep -q "listens on http://127.0.0.1:18080" "$T/install.out" && grep -q "Only this machine reaches it" "$T/install.out" && grep -qx OMEGACD_PROXY=none "$CPD/.env"'
check "its port on loopback only: no plain http from the network (Q400)" '[ "$(docker port $CP-omegacd-1 8080)" = 127.0.0.1:18080 ]'
nohttp() { [ -z "$(grep -oE "http://[^ /]+" "$T/install.out" | grep -v -e "^http://127.0.0.1:18080$" -e "^http://localhost:8080$")" ]; }
check "without a domain, not over SSH, it says how to reach it through an SSH tunnel, what to fill in, and no other http:// address (Q402)" \
  'grep -q "ssh -L 8080:127.0.0.1:18080 YOUR_USER@THIS_SERVER    then open http://localhost:8080" "$T/install.out" && nohttp || { cat "$T/install.out"; false; }'
setup $CP "$CPD" compose.yaml "$T/cp-cover.yaml" OMEGACD_MODE=full OMEGACD_DIR="$CPD" SSH_CONNECTION="198.51.100.7 51234 203.0.113.5 4022"
ME=$(logname 2>/dev/null) || ME=
ME=${ME:-${SUDO_USER:-$(id -un)}}
check "run over SSH, the tunnel to the address and port reached, as the login user (Q402)" \
  'grep -q "ssh -p 4022 -L 8080:127.0.0.1:18080 $ME@203.0.113.5    then open" "$T/install.out" && nohttp || { cat "$T/install.out"; false; }'
check "install.sh full writes known_hosts with the common Git hosts' keys (Q368)" \
  'grep -q "^github.com ssh-ed25519 " "$CPD/known_hosts" && grep -q "^gitlab.com " "$CPD/known_hosts" && grep -q "^codeberg.org " "$CPD/known_hosts"'
check "and compose.yaml mounts it read-only into the Source Server, where it reads it (Q368)" \
  '[ "$(docker inspect -f "{{range .Mounts}}{{if eq .Destination \"/etc/omegacd/known_hosts\"}}{{.RW}}{{end}}{{end}}" $CP-source-server-1)" = false ] &&
   docker exec $CP-source-server-1 grep -q "^github.com " /etc/omegacd/known_hosts'
# Q440: a Control Plane imported into OmegaCD (its containers labelled managed-by=omegacd) is upgraded through Git, never
# taken back by install.sh full; a stand-in container of its project carries the label
was=$(docker inspect -f '{{.Id}}' $CP-omegacd-1)
docker run -d --name e2e-selfmanaged --label managed-by=omegacd --label com.docker.compose.project=$CP \
  --label com.docker.compose.service=omegacd busybox:1.38 sleep 120 >/dev/null
out=$(env COMPOSE_PROJECT_NAME=$CP OMEGACD_VERSION=v0.0.0-e2e OMEGACD_RAW="file://$ROOT/deploy" OMEGACD_IMAGE=$IMAGE \
  OMEGACD_MODE=full OMEGACD_DIR="$CPD" sh "$ROOT/deploy/install.sh" 2>&1 </dev/null); rc=$?
docker rm -f e2e-selfmanaged >/dev/null
check "install.sh full refuses a Control Plane OmegaCD manages itself, pointing at Git, leaving it running (Q440)" \
  '[ $rc -ne 0 ] && echo "$out" | grep -q "OmegaCD manages this Control Plane itself.*upgrade it through Git" && [ "$(docker inspect -f "{{.Id}}" $CP-omegacd-1)" = "$was" ] || { echo "$out"; false; }'
WHS=$(sed -n 's/^  webhookSecret: \([0-9a-f]*\) .*/\1/p' "$CPD/omegacd.yaml")
show() { docker exec $CP-omegacd-1 omegacd config show --section controlPlane 2>&1; }
check "install.sh full makes a webhook secret in omegacd.yaml (0640, the group the containers join), never printed (Q371, Q393)" \
  '[ ${#WHS} = 64 ] && [ "$(ls -l "$CPD/omegacd.yaml" | cut -c1-10)" = "-rw-r-----" ] && [ "$(ls -l "$CPD/.env" | cut -c1-10)" = "-rw-------" ] &&
   ! grep -q WEBHOOK_SECRET "$CPD/.env" && grep -qx "OMEGACD_CONFIG_GID=$(id -g)" "$CPD/.env" && ! grep -qF "$WHS" "$T/install.out" && grep -q "webhook secret too" "$T/install.out"'
check "the file is the whole commented example otherwise, which sets nothing else (Q396)" \
  'grep -q "^  # pollInterval: 3m # " "$CPD/omegacd.yaml" && grep -q "^agent: # " "$CPD/omegacd.yaml" && [ "$(grep -c "^  [a-zA-Z]*:" "$CPD/omegacd.yaml")" = 1 ]'
check "install.sh writes no color where its output isn't a terminal (Q399)" '! grep -q "$(printf "\033")" "$T/install.out"'
check "the Control Plane and the Source Server read it, mounted read-only, as their uid 10001 (Q389)" \
  'cp_ logs omegacd 2>&1 | grep -q "msg=settings file=/config/omegacd.yaml section=controlPlane fromFile=\[webhookSecret\]" &&
   cp_ logs source-server 2>&1 | grep -q "msg=settings file=/config/omegacd.yaml section=sourceServer" &&
   [ "$(docker inspect -f "{{range .Mounts}}{{if eq .Destination \"/config/omegacd.yaml\"}}{{.RW}}{{end}}{{end}}" $CP-omegacd-1)" = false ]'
check "omegacd config show names the file as the secret's source, masked; the environment as the poll interval's (Q392)" \
  'show | grep -q "webhookSecret: *•••• *# file" && show | grep -q "pollInterval: *1h *# environment OMEGACD_POLL_INTERVAL" && ! show | grep -qF "$WHS" || { show; false; }'
check "so it doesn't warn that none is set" '! cp_ logs omegacd 2>&1 | grep -q "OMEGACD_WEBHOOK_SECRET is unset"'
hook() { curl -s -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $1" -d '{"repoURL":"https://example.com/none.git"}' $API/webhooks/generic; }
check "a generic webhook with it is accepted, with another refused (Q371)" '[ "$(hook "$WHS")" = 202 ] && [ "$(hook "wrong-$WHS")" = 401 ]'
check "neither runs as root: the image's omegacd user (Q236)" \
  '[ "$(docker exec $CP-omegacd-1 id -u)" = 10001 ] && [ "$(docker exec $CP-source-server-1 id -u)" = 10001 ]'
check "the Control Plane uses the standalone Source Server (Q231)" 'cp_ logs omegacd 2>&1 | grep -q "using the standalone source server.*url=https://source-server:9090"'
check "and made its Master Key itself, in its keys volume (Q115)" 'cp_ logs omegacd 2>&1 | grep -q "created the Master Key.*path=/etc/omegacd/age.key"'
CA=$(docker run --rm -v ${CP}_source-tls:/c busybox:1.38 cat /c/ca.pem | cksum)
MK=$(docker run --rm -v ${CP}_omegacd-keys:/k busybox:1.38 cat /k/age.key | cksum)

ADMIN_FIRST_PW=$(sed -n 's/^Initial admin password: \([^ ]*\) .*/\1/p' "$T/install.out")
check "install.sh full prints the first admin password, the one in the data volume's file (Q300)" \
  '[ -n "$ADMIN_FIRST_PW" ] && [ "$(cp_ exec -T omegacd cat /data/initial-admin-password)" = "$ADMIN_FIRST_PW" ]'
. "$(dirname "$0")/admin.sh"; admin_login "$API" ""
check "the first login changed it, and its file is gone" '! cp_ exec -T omegacd test -e /data/initial-admin-password'

# Q391: a settings file others may read is refused, saying so (M7-10 row e); an unknown key too, the nearest named (Q392)
chmod 0644 "$CPD/omegacd.yaml"
out=$(OMEGACD_CONFIG="$CPD/omegacd.yaml" "$BIN" config show 2>&1)
check "omegacd refuses omegacd.yaml readable by others, naming it, its mode and the chmod (Q391)" \
  'echo "$out" | grep -q "settings file $CPD/omegacd.yaml is mode 0644: .*chmod 600 $CPD/omegacd.yaml"'
if [ "$(uname)" = Linux ]; then # OrbStack's file sharing shows a mode changed a moment ago late
  out=$(cp_ run --rm --no-deps -T omegacd 2>&1)
  check "and so does the Control Plane's container, the file as mounted (Q391)" 'echo "$out" | grep -q "settings file /config/omegacd.yaml is mode 0644: .*chmod 600 /config/omegacd.yaml"'
fi
chmod 0640 "$CPD/omegacd.yaml"
cp "$CPD/omegacd.yaml" "$T/omegacd.yaml.good"
awk '{ print } /^sourceServer:/ { print "  pollIntervall: 1m" }' "$T/omegacd.yaml.good" > "$CPD/omegacd.yaml"
out=$(OMEGACD_CONFIG="$CPD/omegacd.yaml" "$BIN" source-server 2>&1)
check "and an unknown key, naming the nearest (Q392)" 'echo "$out" | grep -q "sourceServer.pollIntervall: no such setting; did you mean"'
cat "$T/omegacd.yaml.good" > "$CPD/omegacd.yaml" # in place, as the running containers mount it

# the Agent in a container, through install.sh: a .env with the Control Plane, the invite and the socket's group (the
# engine's view of it: OrbStack's differs from macOS's)
INVITE=$("$BIN" host add box | grep -o 'omegacd-invite-[0-9a-f]*' | head -1)
GID=$(docker run --rm -v /var/run/docker.sock:/s busybox:1.38 stat -c %g /s)
# each Host's Agent a machine of its own, as on separate machines (Q383: one Agent per machine)
for m in box boxp boxd; do echo "e2e-machine-$m-$$" > "$T/machine-$m"; chmod 0644 "$T/machine-$m"; done
agent() { # SETTING=VALUE…: install.sh agent, the container on rootful Docker
  setup $AG "$T/agent" compose.agent.yaml "$T/agent-cover.yaml" OMEGACD_MODE=agent OMEGACD_AGENT_INSTALL=container \
    OMEGACD_AGENT_ENGINE=docker OMEGACD_AGENT_DIR="$T/agent" OMEGACD_DOCKER_GID="$GID" OMEGACD_AGENT_WORKDIR="$T/work" \
    OMEGACD_MACHINE_ID_FILE="$T/machine-box" "$@"
}
agent OMEGACD_AGENT_CONTROL_PLANE=http://127.0.0.1:18080 OMEGACD_AGENT_INVITE="$INVITE"
check "install.sh agent writes omegacd.yaml's agent: section, Compose's variables in .env, and prints the Agent's fingerprint (Q393)" \
  'grep -q "^  invite: $INVITE #" "$T/agent/omegacd.yaml" && grep -q "^  controlPlane: http://127.0.0.1:18080 #" "$T/agent/omegacd.yaml" &&
   [ "$(ls -l "$T/agent/omegacd.yaml" | cut -c1-10)" = "-rw-r-----" ] && ! grep -q OMEGACD_AGENT_INVITE "$T/agent/.env" && grep -qx "OMEGACD_DOCKER_GID=$GID" "$T/agent/.env" &&
   grep -qx COMPOSE_FILE=compose.agent.yaml "$T/agent/.env" && ! grep -q "$(printf "\033")" "$T/install.out" && grep -q "if its fingerprint is: SHA256:" "$T/install.out" || { cat "$T/install.out"; false; }'
check "deploy/compose.agent.yaml starts the Agent, on host networking, and it enrolls over loopback (Q238)" 'waitfor "agentlog | grep -q \"waiting for an admin to approve\""'
FP=$(agentlog | grep -o 'fingerprint=SHA256:[A-Za-z0-9+/]*' | head -1 | cut -d= -f2)
"$BIN" host approve box "$FP" >/dev/null
check "and is approved" 'waitfor "agentlog | grep -q \"connected to the Control Plane, approved\""'
check "as the omegacd user, in the socket's group (Q236)" \
  '[ "$(docker exec $AG-agent-1 id -u)" = 10001 ] && docker exec $AG-agent-1 id -G | tr " " "\n" | grep -qx "$GID"'
check "it found its own container though its hostname is the Host's (Q235)" \
  '[ "$(docker inspect -f "{{.Config.Hostname}}" $AG-agent-1)" = "$(docker run --rm --network host busybox:1.38 hostname)" ] && ! agentlog | grep -q "can.t inspect this container"'

printf 'services:\n  web:\n    image: busybox:1.38\n    command: ["sh", "-c", "cat /conf.txt; sleep 3600"]\n    volumes: ["./conf.txt:/conf.txt:ro"]\n' > "$REPO/web/compose.yaml"
echo "conf from git" > "$REPO/web/conf.txt"
fj() { docker exec -u git "$FJ" forgejo "$@"; }
fj admin user delete --username $U --purge >/dev/null 2>&1
fj admin user create --username $U --password "$(openssl rand -hex 12)" --email e2ed@example.com --must-change-password=false >/dev/null 2>&1
FTOK=$(fj admin user generate-access-token --username $U --token-name e2e-$RANDOM --scopes write:repository,write:user --raw 2>/dev/null | tail -1)
curl -sf -H "Authorization: token $FTOK" -H 'Content-Type: application/json' -d '{"name":"deploy","default_branch":"main"}' \
  http://git.localhost/api/v1/user/repos >/dev/null
gitc init -q -b main && gitc add -A && gitc commit -qm init && gitc push -q "http://$U:$FTOK@git.localhost/$U/deploy.git" main
check "the test repository is on Forgejo" '[ -n "$FTOK" ] && git ls-remote "http://git.localhost/$U/deploy.git" main | grep -q main'
"$BIN" app create web --repo http://git.localhost/$U/deploy.git --path web --host box >/dev/null
out=$("$BIN" app sync web --wait --timeout 3m 2>&1); rc=$?
shown() { docker logs "$(docker ps -q --filter label=com.docker.compose.project=web)" 2>&1 | head -1; }
check "it deploys an Application with a bind-mounted file from Git" '[ $rc -eq 0 ] && waitfor "[ \"\$(shown)\" = \"conf from git\" ]"'

connected() { agentlog | grep -c "connected to the Control Plane, approved"; }
n=$(connected)
docker tag $IMAGE omegacd-e2e:compose2 # a newer release, as far as install.sh can tell
# settings the user added since, and a Git host's key: a rerun keeps them (M7-04 row 1, Q267, Q368); an older install's
# settings in .env move into omegacd.yaml once (Q395), the user's edits to it kept (Q396)
echo "MY_SETTING=kept" >> "$CPD/.env"
printf 'OMEGACD_WEBHOOK_SECRET=%s\nOMEGACD_HISTORY_KEEP=50\n' "$WHS" >> "$CPD/.env"
sed -e 's/^  webhookSecret: .*/  # webhookSecret:/' -e 's/^  # historyMaxAge: .*/  historyMaxAge: 720h # mine/' "$T/omegacd.yaml.good" > "$CPD/omegacd.yaml"
echo "git.example.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl" >> "$CPD/known_hosts"
# with a domain now (Q401): Caddy in front, on ports of the test's own; no certificate a client trusts here (*.localhost
# gets Caddy's own CA), so the wait ends saying the likely causes
printf 'services:\n  caddy:\n    ports: !override ["127.0.0.1:18443:443"]\n' > "$T/caddy-ports.yaml"
check "omegacd-caddy builds from caddy.Dockerfile" 'wait $CBUILD || { tail -5 "$T/caddy-build.log"; false; }'
setup $CP "$CPD" compose.yaml "$CPD/proxy/caddy.yaml:$T/caddy-ports.yaml:$T/cp-cover.yaml" OMEGACD_MODE=full OMEGACD_DIR="$CPD" \
  OMEGACD_IMAGE=omegacd-e2e:compose2 OMEGACD_DOMAIN=omegacd-e2e.localhost OMEGACD_HTTPS_WAIT=5 OMEGACD_CADDY_IMAGE=$CADDY
check "install.sh full with a domain sets up Caddy: the domain, its Caddyfile and COMPOSE_FILE in .env, public kept without a terminal though the name is internal (Q401, Q503)" \
  'grep -qx OMEGACD_DOMAIN=omegacd-e2e.localhost "$CPD/.env" && grep -qx OMEGACD_CADDYFILE=Caddyfile "$CPD/.env" &&
   grep -qx OMEGACD_TLS=public "$CPD/.env" && grep -q "omegacd-e2e.localhost doesn.t resolve on the internet: cloudflare-dns gets it" "$T/install.out" &&
   grep -qx COMPOSE_FILE=compose.yaml:proxy/caddy.yaml "$CPD/.env" && [ -f "$CPD/proxy/Caddyfile.cloudflare" ] &&
   grep -q "^  publicURL: https://omegacd-e2e.localhost #" "$CPD/omegacd.yaml" && curl -s $API/version | grep -q "\"publicURL\":\"https://omegacd-e2e.localhost\"" &&
   (cd "$CPD" && env -u COMPOSE_FILE -u COMPOSE_PROJECT_NAME docker compose -p $CP ps --services 2>/dev/null) | grep -qx caddy || { cat "$T/install.out"; false; }'
check "and, the certificate not valid in time, says the likely causes, a WAF rule too, and leaves it running (Q401, M7-04 finding 67)" \
  'grep -q "https://omegacd-e2e.localhost doesn.t answer with a valid certificate yet" "$T/install.out" && grep -q "ports 80 and 443 must be open" "$T/install.out" &&
   grep -q "Full (strict)" "$T/install.out" && grep -q "/.well-known/acme-challenge/" "$T/install.out" && ! grep -q "OmegaCD is at https://" "$T/install.out" && [ -n "$(docker ps -q --filter name=$CP-caddy-1)" ] || { cat "$T/install.out"; false; }'
check "and doesn't print the tunnel then (Q402)" '! grep -q "ssh -L" "$T/install.out"'
check "install.sh full run again moves to the new image, keeping the Master Key (Q267)" \
  '[ "$(docker inspect -f "{{.Config.Image}}" $CP-omegacd-1)" = omegacd-e2e:compose2 ] && [ "$(docker run --rm -v ${CP}_omegacd-keys:/k busybox:1.38 cat /k/age.key | cksum)" = "$MK" ] || { cat "$T/install.out"; false; }'
check "and keeps the rest of .env, its port too when not given, and known_hosts as it was (M7-04 row 1, Q368)" \
  'grep -qx MY_SETTING=kept "$CPD/.env" && [ "$(grep -c "^OMEGACD_IMAGE=" "$CPD/.env")" = 1 ] &&
   grep -qx OMEGACD_IMAGE=omegacd-e2e:compose2 "$CPD/.env" && grep -qx OMEGACD_PORT=18080 "$CPD/.env" && grep -q "^git.example.com " "$CPD/known_hosts" &&
   ! grep -q WEBHOOK_SECRET "$CPD/.env" || { sed "s/=.*/=…/" "$CPD/.env"; false; }'
check "and omegacd.yaml with the user's edit, .env's settings moved into it, once, saying so (Q395, Q396)" \
  'grep -qx "  historyMaxAge: 720h # mine" "$CPD/omegacd.yaml" && grep -q "^  historyKeep: 50 #" "$CPD/omegacd.yaml" && grep -q "^  webhookSecret: $WHS #" "$CPD/omegacd.yaml" &&
   [ "$(grep -c webhookSecret "$CPD/omegacd.yaml")" = 1 ] && ! grep -q -e HISTORY_KEEP -e WEBHOOK "$CPD/.env" &&
   grep -q "moved OMEGACD_WEBHOOK_SECRET OMEGACD_HISTORY_KEEP from .env into omegacd.yaml" "$T/install.out" &&
   show | grep -q "historyKeep: *50 *# file" || { sed "s/: .*/: …/" "$CPD/omegacd.yaml"; cat "$T/install.out"; false; }'
check "the webhook secret still the one the Git host has (Q371)" '[ "$(hook "$WHS")" = 202 ]'
check "recreated, the two keep their certificates (Q231)" '[ "$(docker run --rm -v ${CP}_source-tls:/c busybox:1.38 cat /c/ca.pem | cksum)" = "$CA" ]'
# a Sync while the Agent is still reconnecting is queued, and --wait doesn't wait for that; its backoff, not reset by a
# connection shorter than a minute, can be some 40 s by now
waitfor "[ \$(connected) -gt $n ]" 90
out=$("$BIN" app sync web --wait --timeout 3m 2>&1); rc=$?
check "and still trust each other: a Sync renders through the Source Server" '[ $rc -eq 0 ] || { echo "$out" >&2; false; }'

echo OMEGACD_LOG_LEVEL=warn >> "$T/agent/.env" # an older install's setting in .env: moved (Q395)
agent OMEGACD_IMAGE=omegacd-e2e:compose2 # run again without the settings: the new image, the used invite kept
check "install.sh agent run again moves to the new image; with its used invite still in omegacd.yaml, it reconnects by its key" \
  'waitfor "[ \$(connected) -gt 0 ]" 90 && [ "$(docker inspect -f "{{.Config.Image}}" $AG-agent-1)" = omegacd-e2e:compose2 ] && grep -q "^  invite: $INVITE #" "$T/agent/omegacd.yaml" || { cat "$T/install.out"; false; }'
check "the older .env's log level moved into omegacd.yaml; the environment winning over it (Q390, Q395)" \
  'grep -q "^  logLevel: warn #" "$T/agent/omegacd.yaml" && ! grep -q LOG_LEVEL "$T/agent/.env" &&
   docker exec $AG-agent-1 omegacd config show --section agent | grep -q "logLevel: *debug *# environment OMEGACD_LOG_LEVEL"'
check "the Agent read its section, the invite masked in config show (Q392)" \
  'agentlog | grep -q "msg=settings file=/config/omegacd.yaml section=agent" && docker exec $AG-agent-1 omegacd config show --section agent | grep -q "invite: *•••• *# file" &&
   ! docker exec $AG-agent-1 omegacd config show | grep -qF "$INVITE"'

# Q237: after a reboot its RAM work dir is gone and Docker makes the bind mount's source again, owned by root
ag stop >/dev/null 2>&1
docker run --rm -v "$T:$T" busybox:1.38 rm -rf "$T/work"
ag start >/dev/null 2>&1
# as root through Docker: the work dir is the omegacd user's now, 0750, closed to this test's user
back() { docker run --rm -v "$T:$T" busybox:1.38 test -f "$T/work/web/conf.txt"; }
check "a work dir Docker made as root is given back to the Agent's user, and the app's files restored" 'waitfor back'
if [ "$(uname)" = Linux ]; then
  check "its owner the omegacd user, through Docker" '[ "$(stat -c %u "$T/work")" = 10001 ] && agentlog | grep -q "the work dir isn.t the Agent.s user.s"'
  # the helper runs the Agent's own image: one untagged since (pruned, say) can't, and the Agent says so
  docker run --rm -v "$T:$T" busybox:1.38 mkdir "$T/rootwork"
  docker tag $IMAGE omegacd-e2e:untagged
  id=$(docker create --network host --user omegacd --group-add "$GID" -v /var/run/docker.sock:/var/run/docker.sock \
    -v "$T/rootwork:$T/rootwork" -e OMEGACD_AGENT_WORKDIR="$T/rootwork" -e OMEGACD_AGENT_STATE_DIR=/tmp/state \
    ${GOCOVERDIR:+-e GOCOVERDIR=$GOCOVERDIR -v $GOCOVERDIR:$GOCOVERDIR} omegacd-e2e:untagged agent)
  docker rmi omegacd-e2e:untagged >/dev/null
  out=$(docker start -a "$id" 2>&1); docker rm -f "$id" >/dev/null
  check "a work dir it can't give back is an error, the cause said" 'echo "$out" | grep -q "work dir $T/rootwork: own $T/rootwork: .*omegacd-e2e:untagged"'
fi

run() { docker run --rm --user omegacd --group-add "$GID" ${GOCOVERDIR:+-e GOCOVERDIR=$GOCOVERDIR -v $GOCOVERDIR:$GOCOVERDIR} \
  -e OMEGACD_AGENT_STATE_DIR=/tmp/state "$@" 2>&1; }
mkdir -p "$T/elsewhere"
out=$(run --network host -l com.docker.compose.project=e2e-parity -v /var/run/docker.sock:/var/run/docker.sock \
  -v "$T/elsewhere:$T/parity" -e OMEGACD_AGENT_WORKDIR="$T/parity" $IMAGE agent)
check "a work dir mounted from another path is refused, the fix said (Q21)" 'echo "$out" | grep -q "the work dir $T/parity is $T/elsewhere on the host.*same path on both sides"'
out=$(run -e OMEGACD_AGENT_WORKDIR=/tmp/work $IMAGE agent)
check "without the engine's socket it says it can't check its work dir" 'echo "$out" | grep -q "can.t inspect this container"'
out=$(docker run --rm --user 0:0 -v /var/run/docker.sock:/var/run/docker.sock ${GOCOVERDIR:+-e GOCOVERDIR=$GOCOVERDIR -v $GOCOVERDIR:$GOCOVERDIR} $IMAGE agent 2>&1)
check "root in a rootful engine's container is refused (Q240)" 'echo "$out" | grep -q "refusing to run as root"'
out=$(docker run --rm --user 0:0 -e OMEGACD_LOG_LEVEL=debug ${GOCOVERDIR:+-e GOCOVERDIR=$GOCOVERDIR -v $GOCOVERDIR:$GOCOVERDIR} $IMAGE agent 2>&1)
check "and where it can't ask the engine whether it's rootless, logged" 'echo "$out" | grep -q "engine unreachable: not taken for rootless" && echo "$out" | grep -q "refusing to run as root"'

# Q240: the rootless variant, as container root, with the user's own rootless Podman and rootless Docker
RT=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
# rootless ENGINE N SOCKET URL INSTALL-ENGINE [OVERRIDE]: install.sh's Agent as container root there, approved, deploying
rootless() {
  local engine=$1 n=$2 sock=$3 url=$4 ie=$5 extra=${6:-}
  docker save $IMAGE | DOCKER_HOST=$sock docker load >/dev/null 2>&1
  local invite; invite=$("$BIN" host add box$n | grep -o 'omegacd-invite-[0-9a-f]*' | head -1)
  agr() { DOCKER_HOST=$sock docker compose -p e2e-agent$n -f "$T/agent$n/compose.agent.yaml" -f "$T/agent-cover.yaml" ${extra:+-f "$extra"} "$@"; }
  rlog() { agr logs agent 2>&1; }
  setup e2e-agent$n "$T/agent$n" compose.agent.yaml "$T/agent-cover.yaml${extra:+:$extra}" OMEGACD_MODE=agent OMEGACD_AGENT_INSTALL=container \
    OMEGACD_AGENT_ENGINE=$ie OMEGACD_AGENT_DIR="$T/agent$n" OMEGACD_AGENT_WORKDIR="$RT/omegacd-e2e$n" \
    OMEGACD_AGENT_CONTROL_PLANE="$url" OMEGACD_AGENT_INVITE="$invite" OMEGACD_MACHINE_ID_FILE="$T/machine-box$n"
  check "$engine: install.sh writes the rootless values, container root and the user's socket (Q240, Q265)" \
    'grep -qx OMEGACD_AGENT_USER=0:0 "$T/agent$n/.env" && grep -qx "OMEGACD_DOCKER_SOCK=${sock#unix://}" "$T/agent$n/.env" || { cat "$T/install.out"; false; }'
  check "$engine: the Agent runs as container root, the user on the Host (Q240)" \
    'waitfor "rlog | grep -q \"running as root in a rootless engine.s container\"" && waitfor "rlog | grep -q \"waiting for an admin to approve\"" 90 || { rlog | tail -8 >&2; false; }'
  "$BIN" host approve box$n "$(rlog | grep -o 'fingerprint=SHA256:[A-Za-z0-9+/]*' | head -1 | cut -d= -f2)" >/dev/null
  waitfor "rlog | grep -q \"connected to the Control Plane, approved\"" 90 # else the Sync is queued, and --wait returns
  "$BIN" app create web$n --repo http://git.localhost/$U/deploy.git --path web --host box$n >/dev/null
  out=$("$BIN" app sync web$n --wait --timeout 3m 2>&1); rc=$?
  check "$engine: and deploys through the user's engine" '[ $rc -eq 0 ] && [ -f "$RT/omegacd-e2e$n/web$n/conf.txt" ] || { echo "$out" >&2; rlog | tail -5 >&2; false; }'
  check "$engine: restart: always; on Podman its work dir made at boot by podman-restart, Docker makes its own (M7-04 findings 37, 38, 62)" \
    '[ "$(DOCKER_HOST=$sock docker inspect -f "{{.HostConfig.RestartPolicy.Name}}" e2e-agent$n-agent-1)" = always ] && [ ! -e ~/.config/user-tmpfiles.d/omegacd-agent.conf ] &&
     { [ "$ie" != podman ] || grep -qx "ExecStartPre=/bin/mkdir -p -m 0750 $RT/omegacd-e2e$n" ~/.config/systemd/user/podman-restart.service.d/omegacd.conf; }'
}
if [ "$(uname)" = Linux ] && { [ -S "${PODMAN#unix://}" ] || [ -n "${OMEGACD_TEST_ALL:-}" ]; }; then
  rootless "rootless Podman" p "$PODMAN" http://127.0.0.1:18080 podman
fi
# Q252: rootless Docker's host network has a loopback of its own, so its Agent takes the Control Plane's https:// URL,
# here a TLS front on this server's own address with a private CA
if [ "$(uname)" = Linux ] && { [ -S "${DOCKERR#unix://}" ] || [ -n "${OMEGACD_TEST_ALL:-}" ]; }; then
  # the default route's source: hostname -I's order isn't fixed, and a Docker bridge's gateway first (172.19.0.1 on one
  # gate run) is, inside rootless Docker, its own network's: refused
  IP=$(ip -4 route get 1.1.1.1 | awk '{for (i = 1; i < NF; i++) if ($i == "src") print $(i + 1)}')
  mkdir -p "$T/tls" && (cd "$T/tls" &&
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=e2e-ca -keyout ca.key -out ca.pem &&
    openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=e2e -keyout front.key -out front.csr &&
    printf 'subjectAltName=IP:%s\n' "$IP" > san.cnf &&
    openssl x509 -req -in front.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days 1 -extfile san.cnf -out front.crt &&
    cat front.crt front.key > front.pem && chmod 0644 front.pem ca.pem) >/dev/null 2>&1
  docker run -d --name e2e-tlsfront --network host -v "$T/tls:/tls:ro" alpine/socat:1.8.0.3 \
    "openssl-listen:18443,bind=$IP,fork,reuseaddr,cert=/tls/front.pem,verify=0" tcp:127.0.0.1:18080 >/dev/null 2>&1
  waitfor "curl -sf --cacert $T/tls/ca.pem https://$IP:18443/api/version >/dev/null" # listening, before the Agent dials
  printf 'services:\n  agent:\n    environment: {OMEGACD_AGENT_CA_FILE: /etc/omegacd-ca.pem}\n    volumes: ["%s:/etc/omegacd-ca.pem:ro"]\n' "$T/tls/ca.pem" > "$T/agentd-ca.yaml"
  out=$(env OMEGACD_VERSION=v0.0.0-e2e OMEGACD_MODE=agent OMEGACD_AGENT_INSTALL=container OMEGACD_AGENT_ENGINE=rootless-docker \
    OMEGACD_AGENT_DIR="$T/agentx" OMEGACD_AGENT_CONTROL_PLANE=http://127.0.0.1:18080 sh "$ROOT/deploy/install.sh" 2>&1 </dev/null); rc=$?
  check "rootless Docker: install.sh refuses a Control Plane on loopback for the container, naming the user unit (Q252)" \
    '[ $rc -ne 0 ] && echo "$out" | grep -q "can.t reach http://127.0.0.1:18080.*OMEGACD_AGENT_INSTALL=systemd" && [ ! -e "$T/agentx" ]'
  rootless "rootless Docker" d "$DOCKERR" "https://$IP:18443" rootless-docker "$T/agentd-ca.yaml"
fi

check "no password, webhook secret or invite in the logs (Q62)" '! { cp_ logs 2>&1; agentlog; } | grep -qF -e "$ADMIN_FIRST_PW" -e "$ADMIN_PW" -e "$WHS" -e "$INVITE"'

[ $fail -eq 0 ] && echo "ALL PASSED" || {
  echo "--- agent log"; agentlog | tail -15; echo "--- control plane log"; cp_ logs omegacd 2>&1 | tail -10
  for n in p d; do [ ! -f "$T/agent$n/.env" ] || { echo "--- rootless agent $n"; [ $n = p ] && sock=$PODMAN || sock=$DOCKERR
    DOCKER_HOST=$sock docker compose -p e2e-agent$n -f "$T/agent$n/compose.agent.yaml" logs agent 2>&1 | tail -15; }; done
  docker logs e2e-tlsfront 2>&1 | tail -5
}
exit $fail
