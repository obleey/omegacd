#!/usr/bin/env bash
# End-to-end: HTTPS and proxies on real networks (M7-12) as install.sh sets them up, one Control Plane taken through each
# by a rerun: Caddy with OMEGACD_TLS internal (its CA as ca.pem, the fingerprint for Add Host, Q407, Q482), files
# (certbot's layout, a renewal served after Caddy's reload, Q420) and cloudflare-dns with a token Cloudflare refuses
# (the hint names it, the token in no log, Q409, Q62; the image as the release builds it, Q406); a proxy of yours on
# another machine (this one's private address bound, the proxy's alone trusted, Q412, Q418), installed on this machine
# (its network's fixed gateway trusted, Q413) or in a container (its network joined, Q414); no proxy, plain http on a
# private address (Q426); a public address refused by install.sh and by the Control Plane itself (Q427); an untrusted
# X-Forwarded-For logged once (Q415); the private CA served for `omegacd login`, trusted by its fingerprint (Q499); an
# internal name pointed at cloudflare-dns (Q503); several proxy addresses (Q501); every switch with the Source Server
# reachable by its name (Q502). "Another machine" is a network namespace on a Linux bridge of this machine's (Q509).
set -u # no pipefail: grep -q closing the pipe early must not fail a check
[ "$(uname)" = Linux ] || { echo "SKIP  Linux only: Docker's networks, a bridge and a network namespace of this machine's"; exit 0; }
if ! sudo -n true 2>/dev/null; then
  [ -z "${OMEGACD_TEST_ALL:-}" ] || { echo "FAIL  passwordless sudo, which the proxy's bridge and namespace need (Q509)"; exit 1; }
  echo "SKIP  no passwordless sudo"; exit 0
fi
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
BIN=${OMEGACD_BIN:-$ROOT/bin/omegacd}
D=${TMPDIR:-/tmp} T=$(mktemp -d "${D%/}/omegacd-e2eh.XXXX")
BUSY=e2e-https-busy CPD=$T/cp IMAGE=omegacd-e2e:https CADDY=omegacd-e2e:caddy CP=e2e-https DOM=omegacd-e2e.home.arpa
LANNET=e2e-https-lan LAN=172.16.251.1 PX=172.16.251.2 PXNS=e2e-https-px PXNET=e2e-https-proxy # their network, this machine on it, the proxy
mkdir -p "$T/bc" "$T/le/live/x" "$T/le/archive/x" "$T/tls"
fail=0
check() { if eval "$2"; then echo "PASS  $1"; else echo "FAIL  $1"; fail=1; fi; }
waitfor() { for _ in $(seq $((${2:-30} * 5))); do eval "$1" && return 0; sleep 0.2; done; return 1; } # CMD [SECONDS]
cp_() { docker compose -p $CP --project-directory "$CPD" -f "$CPD/compose.yaml" "$@"; }
# setup FILES SETTING=VALUE…: this checkout's install.sh (or $INSTALL) in full mode on $CPD, with Compose's files given
# (Caddy on the test's own port, omegacd-caddy as built here: a release's install.sh pins its own)
setup() {
  local f=$1 caddy=OMEGACD_CADDY_IMAGE=$CADDY; shift
  [ -z "${INSTALL:-}" ] || caddy=
  env COMPOSE_PROJECT_NAME=$CP COMPOSE_FILE="$f" OMEGACD_VERSION=v0.0.0-e2e OMEGACD_RAW="file://$ROOT/deploy" OMEGACD_IMAGE=$IMAGE \
    OMEGACD_MODE=full OMEGACD_DIR="$CPD" OMEGACD_PORT=18080 OMEGACD_HTTPS_PORT=18443 OMEGACD_HTTPS_WAIT=60 SSH_CONNECTION= $caddy "$@" \
    sh "${INSTALL:-$ROOT/deploy/install.sh}" > "$T/install.out" 2>&1 </dev/null
}
envof() { docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' $CP-omegacd-1 | sed -n "s/^$1=//p"; }
logs() { docker logs $CP-omegacd-1 2>&1; }
# login XFF ADDRESS [px]: a failed login there with X-Forwarded-For XFF, which OmegaCD logs with the client it took;
# px: sent from the proxy's machine
login() { ${3:-} curl -s -o /dev/null -H 'Content-Type: application/json' -H "X-Forwarded-For: $1" -d '{"username":"e2e-nobody","password":"wrong"}' "http://$2/api/auth/login"; }
px() { sudo ip netns exec $PXNS "$@"; }
# named: the Source Server has its service name on OmegaCD's network, so OmegaCD reaches it (Q502)
named() { docker inspect -f '{{range .NetworkSettings.Networks}}{{.DNSNames}}{{end}}' $CP-source-server-1 | grep -qw source-server; }
served() { openssl s_client -connect 127.0.0.1:18443 -servername $DOM </dev/null 2>/dev/null | openssl x509 -noout -serial; }
cleanup() {
  cp_ down -v >/dev/null 2>&1
  docker network rm $PXNET $BUSY ${CP}_omegacd-proxy >/dev/null 2>&1 # Caddy's, which compose.yaml alone leaves
  sudo -n ip netns del $PXNS 2>/dev/null; sudo -n ip link del $LANNET 2>/dev/null
  docker rmi $IMAGE $CADDY >/dev/null 2>&1
  rm -rf "$T"
}
trap cleanup EXIT

# the images: OmegaCD's around this checkout's binary, and omegacd-caddy as the release builds it
cp "$BIN" "$T/bc/omegacd"
check "the image builds from the Dockerfile" 'docker buildx build -q --load --build-context go="$T/bc" -t $IMAGE "$ROOT" >/dev/null 2>&1'
check "omegacd-caddy builds, with Cloudflare's DNS provider (Q406)" \
  'docker build -q -t $CADDY -f "$ROOT/deploy/proxy/caddy.Dockerfile" "$ROOT/deploy/proxy" >/dev/null 2>&1 && docker run --rm $CADDY caddy list-modules | grep -qx dns.providers.cloudflare'
printf 'services:\n  caddy:\n    ports: !override ["127.0.0.1:18443:443"]\n' > "$T/ports.yaml"
CADDYF=compose.yaml:proxy/caddy.yaml CAF=proxy/ca.yaml

# --- internal: Caddy's own CA, its root as ca.pem, its fingerprint in omegacd.yaml and in an invite; Docker has handed
# out 172.30.0.0/16 already, as it does after a dozen networks, and the proxy's network is outside its pools (Q494)
docker network create --subnet 172.30.0.0/16 $BUSY >/dev/null
# a name the internet doesn't know: cloudflare-dns offered at a terminal (`script` gives the install one; empty answers
# piped in take what's offered, a timeout should it still wait), internal's cost said (Q503), and stopped for want of a
# token before anything is installed
out=$(env OMEGACD_VERSION=v0.0.0-e2e OMEGACD_MODE=full OMEGACD_DIR="$T/fresh" OMEGACD_PORT=18080 OMEGACD_PROXY=caddy OMEGACD_DOMAIN=$DOM OMEGACD_RAW="file://$ROOT/deploy" \
  sh -c 'printf "\n\n\n\n\n" | timeout 120 script -qec "sh $0" /dev/null' "$ROOT/deploy/install.sh" 2>&1 </dev/null); rc=$?
check "an internal name gets cloudflare-dns offered at a terminal, internal said to need its CA everywhere (Q503)" \
  '[ $rc -ne 0 ] && echo "$out" | grep -q "$DOM doesn.t resolve on the internet: cloudflare-dns gets it a Let.s Encrypt certificate" &&
   echo "$out" | grep -q "\[cloudflare-dns\]: " && echo "$out" | grep -q "OMEGACD_TLS=cloudflare-dns needs CLOUDFLARE_API_TOKEN" || { echo "$out"; false; }'
setup "$CADDYF:$CAF:$T/ports.yaml" OMEGACD_PROXY=caddy OMEGACD_DOMAIN=$DOM OMEGACD_TLS=internal
FP=$(openssl x509 -noout -fingerprint -sha256 -in "$CPD/ca.pem" 2>/dev/null | sed 's/.*=//')
check "internal: install.sh says OmegaCD is at https://$DOM, checked against Caddy's CA in ca.pem (Q405, Q407)" \
  'grep -q "OmegaCD is at https://$DOM" "$T/install.out" && curl -sf --cacert "$CPD/ca.pem" --resolve $DOM:18443:127.0.0.1 https://$DOM:18443/api/version | grep -q version || { cat "$T/install.out"; false; }'
check "and Caddy runs omegacd-caddy, OMEGACD_CADDY_IMAGE in .env, in this mode too (Q572)" \
  'grep -qx "OMEGACD_CADDY_IMAGE=$CADDY" "$CPD/.env" && [ "$(docker inspect -f {{.Config.Image}} $CP-caddy-1)" = $CADDY ]'
check "and prints ca.pem's SHA-256 fingerprint, which omegacd.yaml has as caFingerprint (Q407, Q482)" \
  '[ -n "$FP" ] && grep -q "fingerprint $FP" "$T/install.out" && grep -q "^  caFingerprint: $FP" "$CPD/omegacd.yaml" && grep -qx OMEGACD_TLS=internal "$CPD/.env"'
ADMIN_FIRST_PW=$(sed -n 's/^Initial admin password: \([^ ]*\) .*/\1/p' "$T/install.out")
. "$(dirname "$0")/admin.sh"; admin_login http://127.0.0.1:18080/api ""
check "OmegaCD serves ca.pem for omegacd login, the same file (Q499)" \
  'curl -sf --cacert "$CPD/ca.pem" --resolve $DOM:18443:127.0.0.1 https://$DOM:18443/api/ca.pem | cmp -s - "$CPD/ca.pem" && envof OMEGACD_CA_FILE | grep -qx /config/ca.pem &&
   logs | grep -q "serving the private CA at /api/ca.pem.*fingerprint=$FP"'
# the CLI where nothing trusts Caddy's CA: a container with no system CAs, $DOM pointed at this machine's Caddy
cli() { docker run --rm --network host --add-host $DOM:127.0.0.1 -v "$BIN:/omegacd:ro" -e XDG_CONFIG_HOME=/tmp -e OMEGACD_TOKEN busybox:1.38 sh -c "$1" </dev/null 2>&1; }
out=$(cli "/omegacd login https://$DOM:18443")
check "omegacd login: an untrusted private CA refused with no terminal, its fingerprint named for --ca-fingerprint (Q499)" \
  'echo "$out" | grep -q "certificate is from a private CA with SHA-256 fingerprint $FP: if it is the one install.sh printed, log in again with --ca-fingerprint $FP" || { echo "$out"; false; }'
out=$(cli "/omegacd login --ca-fingerprint $FP https://$DOM:18443 && /omegacd app list")
check "with the fingerprint: logged in, the CA kept for the next command (Q499)" \
  'echo "$out" | grep -q "Logged in to https://$DOM:18443 as admin" && echo "$out" | grep -q "^NAME" || { echo "$out"; false; }'
out=$("$BIN" host add box 2>&1)
check "host add names ca.pem for the Agent, with its fingerprint to compare (Q482)" \
  'echo "$out" | grep -q "copy ca.pem from OmegaCD.s folder to the Host as /etc/omegacd/ca.pem" && echo "$out" | grep -q "$FP" && echo "$out" | grep -q "OMEGACD_AGENT_CA_FILE=/etc/omegacd/ca.pem OMEGACD_AGENT_CONTROL_PLANE=" || { echo "$out"; false; }'
STARTED=$(docker inspect -f '{{.State.StartedAt}}' $CP-omegacd-1)
setup "$CADDYF:$CAF:$T/ports.yaml"
check "a rerun keeps the mode and Caddy's CA, and doesn't restart OmegaCD for it" \
  '[ "$(openssl x509 -noout -fingerprint -sha256 -in "$CPD/ca.pem" | sed "s/.*=//")" = "$FP" ] && grep -qx OMEGACD_TLS=internal "$CPD/.env" &&
   [ "$(docker inspect -f "{{.State.StartedAt}}" $CP-omegacd-1)" = "$STARTED" ] || { cat "$T/install.out"; false; }'
check "the proxy's network outside Docker's default pools, 172.30.0.0/16 taken meanwhile (Q494)" \
  '[ "$(docker network inspect -f "{{range .IPAM.Config}}{{.Subnet}}{{end}}" ${CP}_omegacd-proxy)" = 172.16.255.0/29 ] && [ "$(envof OMEGACD_TRUSTED_PROXIES)" = 172.16.255.2 ]'
# an install from before Q494, its proxy's network on the old default, keeps it on a rerun; 172.30.0.0/17 held while
# it is made, so Docker can't number the project's own network 172.30.0.0/16 over it (Debian's Docker 26, in rotation)
docker network rm $BUSY >/dev/null; (cd "$CPD" && docker compose -p $CP down --remove-orphans >/dev/null 2>&1) # .env's COMPOSE_FILE: Caddy's network too
docker network create --subnet 172.30.0.0/17 $BUSY >/dev/null
setup "$CADDYF:$CAF:$T/ports.yaml" OMEGACD_PROXY_NET=172.30.255 || { echo "    the install from before failed:"; sed 's/^/    /' "$T/install.out"; } # as the old default made it; not in .env
docker network rm $BUSY >/dev/null
setup "$CADDYF:$CAF:$T/ports.yaml"
check "an install from before keeps its proxy's network on 172.30.255.0/29, written into .env, saying so (Q494)" \
  'grep -qx OMEGACD_PROXY_NET=172.30.255 "$CPD/.env" && grep -q "stays on 172.30.255.0/29, as it was" "$T/install.out" &&
   [ "$(envof OMEGACD_TRUSTED_PROXIES)" = 172.30.255.2 ] || { cat "$T/install.out" "$CPD/.env"; docker network inspect -f "{{range .IPAM.Config}}{{.Subnet}}{{end}}" ${CP}_omegacd-proxy; false; }'

# --- files: certbot's layout (live/ links to archive/), the CA that issued it for the Agents; a renewal served after a reload
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=e2e-ca -keyout "$T/tls/ca.key" -out "$T/tls/ca.pem" 2>/dev/null
printf 'subjectAltName=DNS:%s\n' $DOM > "$T/tls/san.cnf"
issue() { # N: certbot's Nth certificate, live/ pointing at it
  openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj /CN=$DOM -keyout "$T/le/archive/x/privkey$1.pem" -out "$T/tls/c.csr" 2>/dev/null
  openssl x509 -req -in "$T/tls/c.csr" -CA "$T/tls/ca.pem" -CAkey "$T/tls/ca.key" -CAcreateserial -days 1 -extfile "$T/tls/san.cnf" -out "$T/le/archive/x/fullchain$1.pem" 2>/dev/null
  ln -sfn "../../archive/x/fullchain$1.pem" "$T/le/live/x/fullchain.pem" && ln -sfn "../../archive/x/privkey$1.pem" "$T/le/live/x/privkey.pem"
}
issue 1
setup "$CADDYF:proxy/caddy-files.yaml:$CAF:$T/ports.yaml" OMEGACD_TLS=files OMEGACD_TLS_CERT="$T/le/live/x/fullchain.pem" \
  OMEGACD_TLS_KEY="$T/le/live/x/privkey.pem" OMEGACD_TLS_CA="$T/tls/ca.pem"
check "files: Caddy serves your certificate, read where it is: its folder with archive/ mounted (Q405, Q420)" \
  'grep -q "OmegaCD is at https://$DOM" "$T/install.out" && grep -qx "OMEGACD_TLS_DIR=$T/le" "$CPD/.env" && [ "$(served)" = "$(openssl x509 -noout -serial -in "$T/le/archive/x/fullchain1.pem")" ] || { cat "$T/install.out"; false; }'
check "and ca.pem is the CA that issued it, its fingerprint in omegacd.yaml (Q407, Q482)" \
  'cmp -s "$CPD/ca.pem" "$T/tls/ca.pem" && grep -q "^  caFingerprint: $(openssl x509 -noout -fingerprint -sha256 -in "$T/tls/ca.pem" | sed "s/.*=//")" "$CPD/omegacd.yaml"'
issue 2
cp_ exec -T caddy caddy reload --config /etc/caddy/Caddyfile --force >/dev/null 2>&1
check "a renewal is served after the reload the README gives the renewal's hook (Q420)" \
  'waitfor "[ \"\$(served)\" = \"\$(openssl x509 -noout -serial -in \"$T/le/archive/x/fullchain2.pem\")\" ]" 10'

# --- cloudflare-dns: a token Cloudflare refuses, named; the token in no log
TOKEN=e2e$(openssl rand -hex 18)
setup "$CADDYF:proxy/caddy-cloudflare-dns.yaml:$T/ports.yaml" OMEGACD_DOMAIN=omegacd-e2e.example.com OMEGACD_TLS=cloudflare-dns \
  CLOUDFLARE_API_TOKEN=$TOKEN OMEGACD_HTTPS_WAIT=30
check "cloudflare-dns: Caddy runs omegacd-caddy with the token from .env, 0600, Caddy's alone (Q406)" \
  '[ "$(docker inspect -f {{.Config.Image}} $CP-caddy-1)" = $CADDY ] && grep -qx "CLOUDFLARE_API_TOKEN=$TOKEN" "$CPD/.env" && [ "$(stat -c %a "$CPD/.env")" = 600 ] && [ -z "$(envof CLOUDFLARE_API_TOKEN)" ] || { cat "$T/install.out"; false; }'
check "a public CA now: no ca.pem, no caFingerprint left for Add Host (Q482)" '[ ! -e "$CPD/ca.pem" ] && ! grep -q "^  caFingerprint: [0-9A-F]" "$CPD/omegacd.yaml"'
check "no certificate in time: the token and its zone named, no port advice (Q409)" \
  'grep -q "CLOUDFLARE_API_TOKEN needs Zone -> DNS -> Edit on the zone omegacd-e2e.example.com is in" "$T/install.out" && ! grep -q "ports 80 and 443" "$T/install.out" || { cat "$T/install.out"; docker logs $CP-caddy-1 2>&1 | tail -5; false; }'
# Let's Encrypt refuses example.com's names before Caddy asks Cloudflare: a stand-in logs what caddy-dns/cloudflare
# says of a refused token (libdns/cloudflare: "got error status: HTTP %d: %+v", Cloudflare's errors) and of a zone
printf 'services:\n  caddy:\n    image: busybox:1.38\n    command: ["sh", "-c", "echo \x27%s\x27 >&2; exec sleep 3600"]\n' \
  'could not get certificate: presenting for challenge: got error status: HTTP 400: [{Code:6003 Message:Invalid request headers}]' > "$T/cf-token.yaml"
setup "$CADDYF:proxy/caddy-cloudflare-dns.yaml:$T/ports.yaml:$T/cf-token.yaml" OMEGACD_HTTPS_WAIT=5
check "a token Cloudflare refuses is named as the cause (Q409)" 'grep -q "Cloudflare refused CLOUDFLARE_API_TOKEN" "$T/install.out" || { cat "$T/install.out"; false; }'
sed -i "s/got error status: HTTP 400: \[{Code:6003 Message:Invalid request headers}\]/expected 1 zone, got 0 for example.com./" "$T/cf-token.yaml"
setup "$CADDYF:proxy/caddy-cloudflare-dns.yaml:$T/ports.yaml:$T/cf-token.yaml" OMEGACD_HTTPS_WAIT=5
check "and a zone the token can't edit, as no zone for the name (Q409)" 'grep -q "no zone for omegacd-e2e.example.com that CLOUDFLARE_API_TOKEN can edit" "$T/install.out" || { cat "$T/install.out"; false; }'
check "the token is in no output or log (Q62)" '! { cat "$T/install.out"; logs; } | grep -qF "$TOKEN"'
# install.sh as a release ships it (the release's own make target) pins its omegacd-caddy image; this checkout's,
# without one, stops (Q495: rc.7's guard matched its own filled-in digest)
DIGEST=sha256:$(printf '0%.0s' $(seq 64))
make -s -C "$ROOT" release-install VERSION=v0.0.0-e2e CADDY_DIGEST=$DIGEST IMAGE_DIGEST=$DIGEST OUT="$T/install.sh"
INSTALL="$T/install.sh" setup "$CADDYF:proxy/caddy-cloudflare-dns.yaml:$T/ports.yaml" OMEGACD_TLS=cloudflare-dns \
  CLOUDFLARE_API_TOKEN=$TOKEN OMEGACD_HTTPS_WAIT=5
check "a released install.sh: cloudflare-dns with the omegacd-caddy image it pins (Q406, Q495)" \
  '! grep -q "has no omegacd-caddy image" "$T/install.out" &&
   grep -qx "OMEGACD_CADDY_IMAGE=ghcr.io/obleey/omegacd-caddy:2.11-v0.0.0-e2e@$DIGEST" "$CPD/.env" || { cat "$T/install.out"; false; }'
check "and its own image by digest, unless OMEGACD_IMAGE says otherwise (E1)" \
  'grep -qF "IMAGE=\${OMEGACD_IMAGE:-ghcr.io/obleey/omegacd:\${VERSION#v}@$DIGEST}" "$T/install.sh"'
# the deploy files it fetches are the release's, by the sha256 it carries: one changed is refused, the one there kept
mkdir -p "$T/changed" && cp -R "$ROOT/deploy" "$T/changed/" && echo "# changed" >> "$T/changed/deploy/compose.yaml"
was=$(cksum < "$CPD/compose.yaml")
INSTALL="$T/install.sh" setup "$CADDYF:proxy/caddy-cloudflare-dns.yaml:$T/ports.yaml" OMEGACD_TLS=cloudflare-dns \
  CLOUDFLARE_API_TOKEN=$TOKEN OMEGACD_HTTPS_WAIT=5 OMEGACD_RAW="file://$T/changed/deploy"
check "a released install.sh refuses a deploy file that isn't its release's, keeping the one there (E1)" \
  'grep -q "file://$T/changed/deploy/compose.yaml isn'"'"'t the file of release v0.0.0-e2e: refused" "$T/install.out" &&
   [ "$(cksum < "$CPD/compose.yaml")" = "$was" ] && [ ! -e "$CPD/compose.yaml.new" ] || { cat "$T/install.out"; false; }'
setup "$CADDYF:$CAF:$T/ports.yaml" OMEGACD_TLS=internal OMEGACD_CADDY_IMAGE=
check "this checkout's install.sh, no image built for it: Caddy stops in any mode, naming OMEGACD_CADDY_IMAGE (Q406, Q572)" \
  'grep -q "this install.sh has no omegacd-caddy image: set OMEGACD_CADDY_IMAGE" "$T/install.out" || { cat "$T/install.out"; false; }'

# --- a proxy on another machine: this machine's address on their network bound, the proxy's alone trusted; a public one
# refused. Their network a Linux bridge, the proxy's machine a network namespace on it: Docker masquerades what leaves
# its own networks, so a proxy on one would reach OmegaCD as the gateway (Q509); a killed run's left first
sudo ip netns del $PXNS 2>/dev/null; sudo ip link del $LANNET 2>/dev/null
check "their network: a Linux bridge here, the proxy's machine a network namespace on it (Q509)" \
  'sudo ip link add $LANNET type bridge && sudo ip addr add $LAN/24 dev $LANNET && sudo ip link set $LANNET up &&
   sudo ip netns add $PXNS && sudo ip link add e2e-https-v type veth peer name v0 netns $PXNS &&
   sudo ip link set e2e-https-v master $LANNET up && sudo ip -n $PXNS addr add $PX/24 dev v0 && sudo ip -n $PXNS link set v0 up'
out=$(env COMPOSE_PROJECT_NAME=$CP OMEGACD_VERSION=v0.0.0-e2e OMEGACD_RAW="file://$ROOT/deploy" OMEGACD_IMAGE=$IMAGE OMEGACD_MODE=full OMEGACD_DIR="$CPD" \
  OMEGACD_PORT=18080 OMEGACD_PROXY=external OMEGACD_PROXY_AT=machine OMEGACD_PROXY_IP=1.1.1.1 OMEGACD_DOMAIN=none sh "$ROOT/deploy/install.sh" 2>&1 </dev/null); rc=$?
check "external: a proxy reached over a public address is refused, plain http on the internet (Q418)" \
  '[ $rc -ne 0 ] && echo "$out" | grep -q "1.1.1.1 is a public address: OmegaCD would serve plain http on the internet" && grep -qx OMEGACD_TLS=cloudflare-dns "$CPD/.env" || { echo "$out"; false; }'
out=$(env COMPOSE_PROJECT_NAME=$CP OMEGACD_VERSION=v0.0.0-e2e OMEGACD_RAW="file://$ROOT/deploy" OMEGACD_IMAGE=$IMAGE OMEGACD_MODE=full OMEGACD_DIR="$CPD" \
  OMEGACD_PORT=18080 OMEGACD_PROXY=external OMEGACD_PROXY_AT=machine OMEGACD_PROXY_IP="$PX, 1.1.1.1" OMEGACD_DOMAIN=none sh "$ROOT/deploy/install.sh" 2>&1 </dev/null); rc=$?
check "and one public address among several (Q501)" '[ $rc -ne 0 ] && echo "$out" | grep -q "1.1.1.1 is a public address" || { echo "$out"; false; }'
setup compose.yaml OMEGACD_PROXY=external OMEGACD_PROXY_AT=machine OMEGACD_PROXY_IP=$PX OMEGACD_DOMAIN=none
check "external on another machine: this machine's address on its network bound, the proxy's alone trusted, Caddy gone (Q412)" \
  'named && grep -qx OMEGACD_BIND=$LAN "$CPD/.env" && [ "$(docker port $CP-omegacd-1 8080)" = $LAN:18080 ] && [ "$(envof OMEGACD_TRUSTED_PROXIES)" = $PX ] &&
   grep -q "Point your proxy at http://$LAN:18080" "$T/install.out" && [ -z "$(docker ps -aq --filter name=$CP-caddy-1)" ] && ! grep -q "^OMEGACD_DOMAIN=" "$CPD/.env" || { cat "$T/install.out"; false; }'
check "and warns it is plain http between them (Q418), the Control Plane too, at its start (Q427)" \
  'grep -q "plain http: keep that network private" "$T/install.out" && logs | grep -q "serving plain http on $LAN (OMEGACD_BIND)"'
check "and prints configs for nginx, Caddy and Traefik, pointed at that address (Q508)" \
  'grep -q "nginx:   location / { proxy_pass http://$LAN:18080; proxy_http_version 1.1; proxy_set_header Upgrade" "$T/install.out" &&
   grep -q "proxy_buffering off; } location = /metrics { return 404; }" "$T/install.out" && grep -q "Caddy:   omegacd.example.com {" "$T/install.out" &&
   grep -q "^ *respond /metrics 404$" "$T/install.out" && grep -q "^ *reverse_proxy $LAN:18080$" "$T/install.out" &&
   grep -q "Traefik: a file provider.s service, loadBalancer.servers url http://$LAN:18080" "$T/install.out" || { cat "$T/install.out"; false; }'
login 198.51.100.9 $LAN:18080; login 198.51.100.8 $LAN:18080
check "an X-Forwarded-For from another address is ignored, said once, naming that address (Q415)" \
  '[ "$(logs | grep -c "X-Forwarded-For from an address not in trustedProxies")" = 1 ] && logs | grep "not in trustedProxies" | grep -q "from=[0-9]" &&
   ! logs | grep -q "from=$PX" && ! logs | grep "login failed" | grep -q "client=198.51.100" || { logs | grep -e trustedProxies -e "login failed"; false; }'
login 198.51.100.7 $LAN:18080 px
check "and the proxy's own, from its machine: its X-Forwarded-For taken as the client, no warning (Q412, Q509)" \
  'logs | grep "login failed" | grep -q "client=198.51.100.7" && [ "$(logs | grep -c "not in trustedProxies")" = 1 ] ||
   { logs | grep -e trustedProxies -e "login failed"; false; }'

# --- a proxy installed on this machine: the network's fixed gateway trusted, configs printed
setup compose.yaml:proxy/host.yaml OMEGACD_PROXY=external OMEGACD_PROXY_AT=host OMEGACD_DOMAIN=$DOM OMEGACD_HTTPS_WAIT=5
check "external on this machine: OmegaCD's network on a fixed subnet, recreated for it, said, its gateway trusted, on loopback again (Q413, Q502)" \
  'named && [ "$(docker network inspect -f "{{range .IPAM.Config}}{{.Subnet}}{{end}}" ${CP}_default)" = 172.16.253.0/24 ] && [ "$(envof OMEGACD_TRUSTED_PROXIES)" = 172.16.253.1 ] &&
   grep -q "proxy/host.yaml fixes it on 172.16.253.0/24: recreating it" "$T/install.out" &&
   [ "$(docker port $CP-omegacd-1 8080)" = 127.0.0.1:18080 ] && ! grep -q "^OMEGACD_BIND=" "$CPD/.env" || { cat "$T/install.out"; false; }'
login 198.51.100.9 127.0.0.1:18080
check "a proxy here is trusted: its X-Forwarded-For taken as the client, no warning (Q413)" \
  'logs | grep "login failed" | grep -q "client=198.51.100.9" && ! logs | grep -q "not in trustedProxies" || { logs | grep -e trustedProxies -e "login failed"; false; }'
check "no proxy of yours answering in time: that said, not Caddy, which isn't there (Q500)" \
  'grep -q "https://$DOM doesn.t answer with a valid certificate yet. Likely:" "$T/install.out" && ! grep -q "Caddy keeps trying" "$T/install.out" &&
   grep -q "your proxy must answer https://$DOM" "$T/install.out" || { cat "$T/install.out"; false; }'
check "and install.sh prints configs for nginx, Caddy and Traefik, and that any local process is trusted (Q413, Q416)" \
  'grep -q "nginx:   location / { proxy_pass http://127.0.0.1:18080; proxy_http_version 1.1; proxy_set_header Upgrade" "$T/install.out" && grep -q "Caddy:   " "$T/install.out" &&
   grep -q "Traefik: " "$T/install.out" && grep -q "any process on this machine can name a client" "$T/install.out"'

# --- back to another machine, a proxy that runs on any of several (a cluster's nodes): an address and a network, a
# space after the comma; the switch away from host that left the Source Server without its name (Q502), both trusted (Q501)
setup compose.yaml OMEGACD_PROXY=external OMEGACD_PROXY_AT=machine OMEGACD_PROXY_IP="$PX, 172.16.251.0/24" OMEGACD_DOMAIN=none
check "external on another machine again, from host: the Source Server reachable by its name, both proxies trusted (Q501, Q502)" \
  'named && [ "$(envof OMEGACD_TRUSTED_PROXIES)" = "$PX,172.16.251.0/24" ] && [ "$(docker port $CP-omegacd-1 8080)" = $LAN:18080 ] &&
   grep -q "Its Compose files change (compose.yaml:proxy/host.yaml -> compose.yaml): every container recreated" "$T/install.out" || { cat "$T/install.out"; docker inspect -f "{{range .NetworkSettings.Networks}}{{.DNSNames}}{{end}}" $CP-source-server-1; false; }'

# --- a proxy in a container: its network joined, OmegaCD there as omegacd, its subnet trusted
docker network create $PXNET >/dev/null
setup compose.yaml:proxy/external.yaml OMEGACD_PROXY=external OMEGACD_PROXY_AT=container OMEGACD_PROXY_NETWORK=$PXNET
SUB=$(docker network inspect -f '{{range .IPAM.Config}}{{.Subnet}}{{end}}' $PXNET)
check "external in a container: OmegaCD joins its network as omegacd, the network's subnet trusted (Q414)" \
  'named && grep -qx "OMEGACD_PROXY_SUBNET=$SUB" "$CPD/.env" && [ "$(envof OMEGACD_TRUSTED_PROXIES)" = "$SUB" ] && grep -q "forward to http://omegacd:8080" "$T/install.out" &&
   docker run --rm --network $PXNET busybox:1.38 wget -qO- http://omegacd:8080/api/version | grep -q version || { cat "$T/install.out"; false; }'
out=$(env COMPOSE_PROJECT_NAME=$CP OMEGACD_VERSION=v0.0.0-e2e OMEGACD_RAW="file://$ROOT/deploy" OMEGACD_IMAGE=$IMAGE OMEGACD_MODE=full OMEGACD_DIR="$CPD" \
  OMEGACD_PORT=18080 OMEGACD_PROXY=external OMEGACD_PROXY_AT=container OMEGACD_PROXY_NETWORK=e2e-none-such sh "$ROOT/deploy/install.sh" 2>&1 </dev/null); rc=$?
check "a network that isn't there is refused, naming it" '[ $rc -ne 0 ] && echo "$out" | grep -q "no Docker network e2e-none-such"'

# --- no proxy: plain http on a private address, said; Agents elsewhere pointed at Caddy's own CA
setup compose.yaml OMEGACD_PROXY=none OMEGACD_BIND=$LAN
check "none on your network: bound to its private address, plain http warned, Agents pointed at internal (Q426)" \
  'curl -sf http://$LAN:18080/api/version | grep -q version && grep -q "travel unencrypted on your network to http://$LAN:18080" "$T/install.out" &&
   grep -q "OMEGACD_TLS=internal" "$T/install.out" && [ "$(docker port $CP-omegacd-1 8080)" = $LAN:18080 ] || { cat "$T/install.out"; false; }'
setup compose.yaml OMEGACD_PROXY=none OMEGACD_BIND=127.0.0.1
check "and back to this machine only: the SSH tunnel (Q402)" 'grep -q "Only this machine reaches it" "$T/install.out" && [ "$(docker port $CP-omegacd-1 8080)" = 127.0.0.1:18080 ]'

# --- the Control Plane's own rule (Q427), the .deb's way: its listen address
"$BIN" keygen --out "$T/age.key" 2>/dev/null || { echo "FAIL  omegacd keygen"; exit 1; }
out=$(OMEGACD_ADDR=0.0.0.0:18097 OMEGACD_DATA=$T/d2 OMEGACD_AGE_KEY_FILE=$T/age.key timeout 20 "$BIN" 2>&1); rc=$?
check "the Control Plane refuses to listen on every address, public ones too (Q427)" \
  '[ $rc -ne 0 ] && [ $rc -ne 124 ] && echo "$out" | grep -q "OMEGACD_ADDR=0.0.0.0:18097 listens on every address of this machine" || { echo "$out" | tail -3; false; }'
out=$(OMEGACD_ADDR=0.0.0.0:18097 OMEGACD_BIND_PUBLIC=yes OMEGACD_DATA=$T/d2 OMEGACD_AGE_KEY_FILE=$T/age.key timeout 5 "$BIN" 2>&1)
check "unless OMEGACD_BIND_PUBLIC=yes, then saying it serves plain http (Q427)" 'echo "$out" | grep -q "serving plain http on 0.0.0.0:18097 (OMEGACD_ADDR).*on a public address too"'

check "no password or token in the logs (Q62)" '! cp_ logs 2>&1 | grep -qF -e "$ADMIN_FIRST_PW" -e "$ADMIN_PW" -e "$OMEGACD_TOKEN"'

[ $fail -eq 0 ] && echo "ALL PASSED" || { echo "--- control plane log"; logs | tail -10; echo "--- caddy log"; docker logs $CP-caddy-1 2>&1 | tail -8; }
exit $fail
