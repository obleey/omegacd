#!/bin/sh
# OmegaCD installer (M6-01). Each GitHub Release has its own, which installs that release:
#
#   curl -fsSL https://github.com/obleey/omegacd/releases/latest/download/install.sh | sh [-s full|agent]
#
# full:  the Control Plane with its Source Server, with Docker Compose (Q233; Kubernetes after v0.2, Q276).
# agent: a Host's Agent (Q232): the .deb's systemd unit where apt is there, as the docker group's omegacd-agent with
#        rootful Docker or as you with rootless Docker or Podman (user unit, lingering); or in a container.
# Run it as the user whose container engine the Agent uses; it calls sudo only for what needs root (Q264).
#
# It asks for what it needs; for unattended installs set it instead (Q263):
#   OMEGACD_MODE                  full | agent (or the first argument)
#   full:   OMEGACD_DIR (/opt/omegacd), OMEGACD_PORT (8080), OMEGACD_DOMAIN (none), OMEGACD_CLOUDFLARE (1: behind its proxy)
#           OMEGACD_PROXY: caddy (the default with a domain) | external (OMEGACD_PROXY_AT machine with OMEGACD_PROXY_IP,
#           host, or container with OMEGACD_PROXY_NETWORK) | none (OMEGACD_BIND: 127.0.0.1 or a private address)
#           with a domain, OMEGACD_TLS: public (Let's Encrypt over 80/443; OMEGACD_ACME_CA another ACME server) |
#           cloudflare-dns (CLOUDFLARE_API_TOKEN) | internal (Caddy's own CA) | files (OMEGACD_TLS_CERT, OMEGACD_TLS_KEY,
#           OMEGACD_TLS_CA: the CA that issued them, or none for a public one)
#   agent:  OMEGACD_AGENT_CONTROL_PLANE, OMEGACD_AGENT_INVITE   (Add Host fills both in)
#           OMEGACD_AGENT_CA_FILE: OmegaCD's private CA (ca.pem from its folder), copied where the Agent reads it
#           OMEGACD_AGENT_INSTALL systemd (the default with apt) | container
#           OMEGACD_AGENT_ENGINE  docker | rootless-docker | podman (default: the first found, in that order)
#           container:            OMEGACD_AGENT_DIR (/opt/omegacd-agent; ~/omegacd-agent on a rootless engine), and
#                                 any of deploy/compose.agent.yaml's (OMEGACD_AGENT_WORKDIR, OMEGACD_DOCKER_GID, …)
#           OMEGACD_AGENT_MOVE    yes (default) | no: an Agent installed the other way here (systemd or container)
#                                 has its keys moved to this one, and is stopped; no refuses to install a second one
#   OMEGACD_IMAGE, OMEGACD_DOWNLOAD, OMEGACD_RAW: another image or place to fetch from; OMEGACD_VERSION only for the
#   development copy: a release's install.sh installs its own version
# Running it again upgrades to its version and keeps the keys and settings (Q267); with the Agent installed the other
# way, it moves the Agent's keys and database over (M7-04 finding 40). OmegaCD's settings are in omegacd.yaml
# (Q389, Q395, Q396): next to compose.yaml or compose.agent.yaml, /etc/omegacd/ with the .deb, ~/.config/omegacd/ as a
# user; an older install's env files move into it once. On a terminal its output has colors; NO_COLOR turns them off
# (Q399; OMEGACD_COLOR=always forces them, for tests).
set -eu

# colors on a terminal (FD) only, never with NO_COLOR or TERM=dumb (Q399)
colors() {
	[ -z "${NO_COLOR:-}" ] && [ "${TERM:-}" != dumb ] && { [ "${OMEGACD_COLOR:-}" = always ] || [ -t "$1" ]; }
}
if colors 1; then G=$(printf '\033[32m') Y=$(printf '\033[33m') B=$(printf '\033[1m') N=$(printf '\033[0m'); else G='' Y='' B='' N=''; fi
if colors 2; then R=$(printf '\033[31m') RN=$(printf '\033[0m'); else R='' RN=''; fi
say() { printf '%s\n' "$*"; }
ok() { printf '%s✓%s %s\n' "$G" "$N" "$*"; }                    # a step done
warn() { printf '%s!%s %s\n' "$Y" "$N" "$*"; }                  # worth knowing
bold() { printf '%s%s%s\n' "$B" "$*" "$N"; }                    # what to note or do next
die() { printf '%s✗ error:%s %s\n' "$R" "$RN" "$*" >&2; exit 1; }

RELEASE=@VERSION@ # the release workflow fills it in (Q266)
case ${OMEGACD_VERSION:-$RELEASE} in
@*) die "this is the development copy: use the install.sh of a release (https://github.com/obleey/omegacd/releases), or set OMEGACD_VERSION" ;;
esac
VERSION=${OMEGACD_VERSION:-$RELEASE}
# a release's copy pins its own image and files: another version is that version's install.sh
case $RELEASE in @*) ;; *) [ "$VERSION" = "$RELEASE" ] ||
	die "this install.sh installs $RELEASE: for $VERSION run its own, https://github.com/obleey/omegacd/releases/download/$VERSION/install.sh" ;;
esac
DOWNLOAD=${OMEGACD_DOWNLOAD:-https://github.com/obleey/omegacd/releases/download/$VERSION}
RAW=${OMEGACD_RAW:-https://raw.githubusercontent.com/obleey/omegacd/$VERSION/deploy}
IMAGE=${OMEGACD_IMAGE:-ghcr.io/obleey/omegacd:${VERSION#v}@@IMAGE_DIGEST@} # the release's image by its digest (E1)
# the placeholder split by quotes, as CADDY_IMAGE's (Q495): the development copy pulls by tag
case $IMAGE in *@'IMAGE'_DIGEST@) IMAGE=${IMAGE%%@*} ;; esac
# Caddy for OMEGACD_PROXY=caddy, every OMEGACD_TLS: with caddy-dns/cloudflare and the fixes since Caddy's own image,
# built with this release, its digest pinned (Q406, Q572)
CADDY_IMAGE=${OMEGACD_CADDY_IMAGE:-ghcr.io/obleey/omegacd-caddy:2.11-$VERSION@@CADDY_DIGEST@}

have() { command -v "$1" >/dev/null 2>&1; }
asroot() { if [ "$(id -u)" = 0 ]; then "$@"; else sudo "$@"; fi; }
# own DIR: DIR there and writable by this user, made with sudo and handed over where it can't be (a folder in /opt, Q264)
own() {
	{ mkdir -p "$1" 2>/dev/null && [ -w "$1" ]; } && return
	{ asroot mkdir -p "$1" && asroot chown "$(id -u):$(id -g)" "$1"; } || die "cannot create $1"
}

# ask VAR "question" default: keeps VAR when set, else asks on the terminal (also when piped from curl)
ask() {
	eval "cur=\${$1:-}"
	if [ -n "$cur" ]; then return; fi
	# shellcheck disable=SC2034 # ans is read by the eval below
	if (: >/dev/tty) 2>/dev/null; then # a terminal to ask on, also when piped from curl
		printf '%s [%s]: ' "$2" "$3" >/dev/tty
		read -r ans </dev/tty || ans=
	else
		ans=
	fi
	eval "$1=\${ans:-\$3}"
}

# secret VAR "question": keeps VAR when set, else asks on the terminal without echoing the answer
secret() {
	eval "cur=\${$1:-}"
	if [ -n "$cur" ] || ! (: >/dev/tty) 2>/dev/null; then return; fi
	printf '%s: ' "$2" >/dev/tty
	stty -echo </dev/tty 2>/dev/null || true
	# shellcheck disable=SC2034 # ans is read by the eval below
	read -r ans </dev/tty || ans=
	stty echo </dev/tty 2>/dev/null || true
	printf '\n' >/dev/tty
	eval "$1=\$ans"
}

# dotenv NAME: NAME's value in .env of the current folder, the last line of it ("" when none): a rerun's default
dotenv() { sed -n "s/^$1=//p" .env 2>/dev/null | tail -1; }

# common PATH...: the deepest folder holding them all
common() {
	c=$(dirname "$1")
	shift
	for p; do
		until [ "$c" = / ] || case $p in "$c"/*) true ;; *) false ;; esac; do c=$(dirname "$c"); done
	done
	echo "$c"
}

# real PATH: PATH with its symlinks resolved, as root where this user may not look
real() { readlink -f "$1" 2>/dev/null | grep . || asroot readlink -f "$1"; }

# fingerprint_of PEM: a certificate's SHA-256 fingerprint as openssl prints it (AB:CD:…), "" without openssl
fingerprint_of() { have openssl && openssl x509 -noout -fingerprint -sha256 -in "$1" 2>/dev/null | sed 's/.*=//'; }

fetch() { # url file
	if have curl; then curl -fsSL "$1" -o "$2"; elif have wget; then wget -qO "$2" "$1"; else die "need curl or wget"; fi
}

# getdeploy PATH FILE: PATH of this release's repository (deploy/…, packaging/…) into FILE, checked against the sha256
# the release wrote into this script (E1), FILE untouched when it doesn't match; the development copy has none to check
DEPLOY_SUMS='@DEPLOY_SUMS@'
getdeploy() {
	fetch "${RAW%/deploy}/$1" "$2.new" || die "could not fetch ${RAW%/deploy}/$1"
	case $DEPLOY_SUMS in @*) mv "$2.new" "$2" && return ;; esac
	want=
	for e in $DEPLOY_SUMS; do [ "${e#*:}" != "$1" ] || want=${e%%:*}; done
	got=$( (sha256sum "$2.new" 2>/dev/null || shasum -a 256 "$2.new") | cut -d' ' -f1)
	[ -n "$want" ] && [ "$got" = "$want" ] || { rm -f "$2.new"; die "${RAW%/deploy}/$1 isn't the file of release $VERSION: refused"; }
	mv "$2.new" "$2"
}

# settings FILE ARG...: omegacd.yaml FILE updated in place by oc config example --update - ARG... (Q396), its inode kept
# for the containers' read-only mount of it, owner-only until shared; a new one is the whole commented example. oc is
# the omegacd binary: the image's for a Compose install, the package's otherwise
settings() {
	f=$1
	shift
	[ -e "$f" ] || (umask 077 && : >"$f")
	{ (umask 077 && oc config example --update - "$@" <"$f" >"$f.new") && cat "$f.new" >"$f" && rm -f "$f.new"; } ||
		die "could not write $f"
}
oc_image() { cli run -q --rm -i "$IMAGE" "$@"; } # -q: no pull progress (Q436)

# public_ip: this machine's address towards the internet (the default route's source); "" where it can't tell (Q402)
public_ip() { ip route get 1.1.1.1 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p'; }

# tunnel PORT: the SSH tunnel to OmegaCD on PORT from the computer of whoever runs this (Q402): over SSH, the address
# and port they reached and their login (before sudo); otherwise what to fill in
tunnel() {
	if [ -n "${SSH_CONNECTION:-}" ]; then
		# shellcheck disable=SC2086 # client address, its port, this server's address and port
		set -- "$1" $SSH_CONNECTION
		u=$(logname 2>/dev/null) || u=
		u=${u:-${SUDO_USER:-$(id -un)}}
		p=
		[ "$5" = 22 ] || p="-p $5 "
		bold "  ssh ${p}-L 8080:127.0.0.1:$1 $u@$4    then open http://localhost:8080"
	else
		bold "  ssh -L 8080:127.0.0.1:$1 YOUR_USER@THIS_SERVER    then open http://localhost:8080"
		ip=$(public_ip)
		say "  YOUR_USER: your login here; THIS_SERVER: this machine's address as you reach it${ip:+ (its public one looks like $ip)}"
	fi
}

# https DOMAIN IP MODE: waits, bounded, for Caddy's https://DOMAIN to answer with a valid certificate (Q401), else says
# the likely causes for the certificate's MODE (Q409) and leaves everything running; OMEGACD_HTTPS_WAIT (seconds, 120)
# and OMEGACD_HTTPS_PORT (Caddy's, 443) are for tests. public goes through DNS, as everyone does; the others ask this machine's Caddy (a name only your
# network may know), checked against ca.pem when OmegaCD's CA is private
https() {
	have curl || { warn "no curl to check https://$1 with: open it yourself"; return 0; }
	say "Waiting for https://$1 (its certificate)…"
	set -- "$1" "$2" "${3:-public}"
	i=0
	until if [ "$3" = public ] || [ "$3" = external ]; then curl -fsS --max-time 5 "https://$1/api/version" | grep -q '"version"'; else
		hp=${OMEGACD_HTTPS_PORT:-443}
		curl -fsS -o /dev/null --max-time 5 --resolve "$1:$hp:127.0.0.1" ${CA:+--cacert "$CA"} "https://$1:$hp/api/version"
	fi 2>/dev/null; do
		i=$((i + 5))
		if [ $i -ge "${OMEGACD_HTTPS_WAIT:-120}" ]; then
			# no Caddy here with a proxy of yours: its certificate is yours (Q500)
			w=; [ "$3" = external ] || w="; Caddy keeps trying (cd $OMEGACD_DIR && docker compose logs caddy)"
			warn "https://$1 doesn't answer with a valid certificate yet$w. Likely:"
			case $3 in
			public)
				res=$(getent ahostsv4 "$1" 2>/dev/null | awk 'NR == 1 { print $1 }')
				warn "  $1 resolves to ${res:-nothing}, this machine's public address is ${2:-unknown}: they must be the same (or Cloudflare's, proxied);"
				warn "  ports 80 and 443 must be open to the internet; behind Cloudflare, its SSL/TLS mode must be Full (strict), and a"
				warn "  WAF or access rule must let Let's Encrypt reach /.well-known/acme-challenge/ (README -> Reverse proxy)."
				;;
			cloudflare-dns)
				log=$(docker compose logs caddy 2>&1)
				if printf '%s' "$log" | grep -qi -e 'invalid api token' -e 'authentication error' -e 'invalid request headers' -e 'code.\{0,4\}\(6003\|9109\|10000\)'; then
					warn "  Cloudflare refused CLOUDFLARE_API_TOKEN in $OMEGACD_DIR/.env: make one with Zone -> DNS -> Edit (README -> Reverse proxy), then run install.sh again."
				elif printf '%s' "$log" | grep -qi -e 'zone'; then
					warn "  no zone for $1 that CLOUDFLARE_API_TOKEN can edit: the token's Zone Resources must include the zone $1 is in."
				else
					warn "  CLOUDFLARE_API_TOKEN needs Zone -> DNS -> Edit on the zone $1 is in; Let's Encrypt checks its _acme-challenge record."
				fi
				;;
			internal) warn "  Caddy's own CA: its log says why (no inbound port or public DNS is needed)." ;;
			external) warn "  your proxy must answer https://$1 and forward it to $TARGET, passing WebSockets (README -> Reverse proxy); $1 must resolve to it." ;;
			files) warn "  the certificate ($OMEGACD_TLS_CERT) must be for $1 and match its key${CA:+, and ca.pem must be the CA that issued it}." ;;
			esac
			return 0
		fi
		sleep 5
	done
	bold "OmegaCD is at https://$1"
	[ "$3" = public ] || [ "$3" = external ] || getent ahosts "$1" >/dev/null 2>&1 ||
		warn "$1 doesn't resolve on this machine: point it at this machine in your DNS, for browsers and Hosts."
	[ -z "$CA" ] || bold "Its CA is $OMEGACD_DIR/ca.pem, SHA-256 fingerprint $(fingerprint_of "$CA"): give it to browsers; each Host's Agent gets it too, Add Host says how (Q407)."
}

# proxy_configs: ready lines for the common proxies, forwarding to TARGET (Q416, on another machine too: Q508)
proxy_configs() {
	bold "Point your proxy at $TARGET, passing WebSockets (the Agents' connection and the UI's live view), /metrics kept to this machine (Q572), for instance:"
	# shellcheck disable=SC2016 # nginx's variables, printed as they are
	say '  nginx:   location / { proxy_pass '"$TARGET"'; proxy_http_version 1.1; proxy_set_header Upgrade $http_upgrade; proxy_set_header Connection $http_connection; proxy_set_header Host $host; proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for; proxy_set_header X-Forwarded-Proto $scheme; proxy_read_timeout 1h; proxy_buffering off; } location = /metrics { return 404; }'
	say "  Caddy:   ${OMEGACD_DOMAIN:-omegacd.example.com} {"
	say "             respond /metrics 404"
	say "             reverse_proxy ${TARGET#http://}"
	say "           }"
	say "  Traefik: a file provider's service, loadBalancer.servers url $TARGET (README -> Reverse proxy has all three in full)"
}

# external_next: what a proxy of yours forwards to, and who OmegaCD then trusts to name a client (Q412-Q414); TARGET is
# that address, for https's hints
external_next() {
	case $OMEGACD_PROXY_AT in
	machine)
		TARGET=http://$OMEGACD_BIND:$OMEGACD_PORT
		proxy_configs
		bold "OmegaCD trusts its X-Forwarded-For from $OMEGACD_PROXY_IP alone."
		warn "Between the proxy and OmegaCD it is plain http: keep that network private (Q418)."
		;;
	host)
		TARGET=http://127.0.0.1:$OMEGACD_PORT
		proxy_configs
		warn "OmegaCD trusts X-Forwarded-For from its network's gateway, where Docker forwards the port from: any process on this machine can name a client to it (Q413)."
		;;
	container)
		TARGET=http://omegacd:8080
		bold "In your proxy, forward to $TARGET: OmegaCD joined the network $OMEGACD_PROXY_NETWORK as omegacd."
		warn "OmegaCD trusts X-Forwarded-For from $OMEGACD_PROXY_SUBNET: every container on $OMEGACD_PROXY_NETWORK can name a client to it (Q414)."
		;;
	esac
}

# internal_ca: Caddy's own CA's root (OMEGACD_TLS=internal) as ca.pem, made at its first start and kept in its data;
# its fingerprint in omegacd.yaml for Add Host (Q482), the Control Plane restarted to read both, when it changed (Q407)
internal_ca() {
	i=0
	until docker compose exec -T caddy cat /data/caddy/pki/authorities/local/root.crt >ca.pem.new 2>/dev/null && [ -s ca.pem.new ]; do
		i=$((i + 1))
		[ $i -lt 30 ] || { rm -f ca.pem.new; warn "Caddy made no CA yet: run install.sh again once it did (docker compose logs caddy)"; return 0; }
		sleep 2
	done
	if cmp -s ca.pem.new ca.pem; then rm -f ca.pem.new && return 0; fi
	chmod 0644 ca.pem.new && mv ca.pem.new ca.pem
	settings omegacd.yaml --section controlPlane --set "OMEGACD_CA_FINGERPRINT=$(fingerprint_of ca.pem)"
	# restarted: Docker mounts ca.pem anew at each start, the new file then (Q499)
	docker compose restart omegacd >/dev/null 2>&1 || warn "could not restart omegacd: docker compose restart omegacd"
}

# share FILE: FILE 0640 for the containers, which join its group (OMEGACD_CONFIG_GID, printed); as root, the image's
# own group (uid 10001)
share() {
	chmod 0640 "$1"
	if [ "$(id -u)" = 0 ]; then chgrp 10001 "$1" && echo 10001; else id -g; fi
}

# moved FILE NAME...: --set NAME=VALUE for each NAME FILE has, the last line of it, one per line (moving them into
# omegacd.yaml, Q395)
moved() {
	f=$1
	shift
	for n in "$@"; do grep "^$n=" "$f" 2>/dev/null | tail -1; done
}

# configured FILE: its agent: section names a Control Plane (only that section has the key)
CONFIGURED='^[[:space:]]+controlPlane:[[:space:]]*[^[:space:]#]'

# known_hosts: the published SSH host keys of the common Git hosts (Q368), checked 2026-12-12: GitHub's from
# `gh api meta` (api.github.com/meta), GitLab's from docs.gitlab.com/user/gitlab_com/#ssh-known_hosts-entries,
# Codeberg's by ssh-keyscan, matching the fingerprints on docs.codeberg.org/security/ssh-fingerprint/
known_hosts() {
	cat <<'EOF'
github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
github.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBEmKSENjQEezOmxkZMy7opKgwFB9nkt5YRrYMjNuG5N87uRgg6CLrbo5wAdT/y6v0mKV0U2w0WZ2YB/++Tpockg=
github.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQCj7ndNxQowgcQnjshcLrqPEiiphnt+VTTvDP6mHBL9j1aNUkY4Ue1gvwnGLVlOhGeYrnZaMgRK6+PKCUXaDbC7qtbW8gIkhL7aGCsOr/C56SJMy/BCZfxd1nWzAOxSDPgVsmerOBYfNqltV9/hWCqBywINIR+5dIg6JTJ72pcEpEjcYgXkE2YEFXV1JHnsKgbLWNlhScqb2UmyRkQyytRLtL+38TGxkxCflmO+5Z8CSSNY7GidjMIZ7Q4zMjA2n1nGrlTDkzwDCsw+wqFPGQA179cnfGWOWRVruj16z6XyvxvjJwbz0wQZ75XK5tKSb7FNyeIEs4TT4jk+S4dhPeAUC5y+bDYirYgM4GC7uEnztnZyaVWQ7B381AK4Qdrwt51ZqExKbQpTUNn+EjqoTwvqNj4kqx5QUCI0ThS/YkOxJCXmPUWZbhjpCg56i+2aB6CmK2JGhn57K5mj0MNdBXA4/WnwH6XoPWJzK5Nyu2zB3nAZp+S5hpQs+p1vN1/wsjk=
gitlab.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAfuCHKVTjquxvt6CM6tdG4SLp1Btn/nOeHHE5UOzRdf
gitlab.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBFSMqzJeV9rUzU4kWitGjeR4PWSa29SPqJ1fVkhtj3Hw9xjLVXVYrU9QlYWrOLXBpQ6KWjbjTDTdDkoohFzgbEY=
gitlab.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQCsj2bNKTBSpIYDEGk9KxsGh3mySTRgMtXL583qmBpzeQ+jqCMRgBqB98u3z++J1sKlXHWfM9dyhSevkMwSbhoR8XIq/U0tCNyokEi/ueaBMCvbcTHhO7FcwzY92WK4Yt0aGROY5qX2UKSeOvuP4D6TPqKF1onrSzH9bx9XUf2lEdWT/ia1NEKjunUqu1xOB/StKDHMoX4/OKyIzuS0q/T1zOATthvasJFoPrAjkohTyaDUz2LN5JoH839hViyEG82yB+MjcFV5MU3N1l1QL3cVUCh93xSaua1N85qivl+siMkPGbO5xR/En4iEY6K2XPASUEMaieWVNTRCtJ4S8H+9
codeberg.org ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIIVIC02vnjFyL+I4RHfvIGNtOgJMe769VTF1VR4EB3ZB
codeberg.org ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBL2pDxWr18SoiDJCGZ5LmxPygTlPu+cCKSkpqkvCyQzl5xmIMeKNdfdBpfbCGDPoZQghePzFZkKJNR/v9Win3Sc=
codeberg.org ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQC8hZi7K1/2E2uBX8gwPRJAHvRAob+3Sn+y2hxiEhN0buv1igjYFTgFO2qQD8vLfU/HT/P/rqvEeTvaDfY1y/vcvQ8+YuUYyTwE2UaVU5aJv89y6PEZBYycaJCPdGIfZlLMmjilh/Sk8IWSEK6dQr+g686lu5cSWrFW60ixWpHpEVB26eRWin3lKYWSQGMwwKv4LwmW3ouqqs4Z4vsqRFqXJ/eCi3yhpT+nOjljXvZKiYTpYajqUC48IHAxTWugrKe1vXWOPxVXXMQEPsaIRc2hpK+v1LmfB7GnEGvF1UAKnEZbUuiD9PBEeD5a1MZQIzcoPWCrTxipEpuXQ5Tni4mN
EOF
}

# private ADDR: loopback, or an address of a private network (Q418): 10/8, 172.16/12, 192.168/16, or 100.64/10 (a
# provider's shared range, Tailscale's)
private() {
	case $1 in
	127.* | 10.* | 192.168.* | 172.1[6-9].* | 172.2[0-9].* | 172.3[01].* | 100.6[4-9].* | 100.[7-9][0-9].* | 100.1[01][0-9].* | 100.12[0-7].*) return 0 ;;
	esac
	return 1
}

# public_name NAME: NAME resolves on the internet (asked of Cloudflare's DNS over HTTPS), or that can't be told here
public_name() {
	have curl || return 0
	r=$(curl -fsS --max-time 5 -H 'accept: application/dns-json' "https://cloudflare-dns.com/dns-query?name=$1&type=A" 2>/dev/null) || return 0
	case $r in *'"Answer"'*) return 0 ;; esac
	return 1
}

# bindable ADDR: refused unless private, or with OMEGACD_BIND_PUBLIC=yes (Q418, Q427: the Control Plane checks it too)
bindable() {
	private "$1" || [ "${OMEGACD_BIND_PUBLIC:=$(dotenv OMEGACD_BIND_PUBLIC)}" = yes ] ||
		die "$1 is a public address: OmegaCD would serve plain http on the internet. Use a private network, or set OMEGACD_BIND_PUBLIC=yes to do it anyway (Q418)"
}

# proxy_external: where a reverse proxy of yours is (Q412-Q414): another machine, which reaches OmegaCD on this one's
# address on their network, trusted alone; installed on this machine; or a container on its Docker
proxy_external() {
	ask OMEGACD_PROXY_AT "Where is that proxy: machine (another machine), host (installed on this one), container (in this machine's Docker)" "$(dotenv OMEGACD_PROXY_AT | grep . || echo machine)"
	case $OMEGACD_PROXY_AT in
	machine)
		ask OMEGACD_PROXY_IP "The proxy's address, as this machine sees it (a proxy that runs on any of several machines, a cluster's nodes: all of them, comma-separated, or a CIDR)" "$(dotenv OMEGACD_PROXY_IP)"
		OMEGACD_PROXY_IP=$(printf '%s' "$OMEGACD_PROXY_IP" | tr -d ' ')
		[ -n "$OMEGACD_PROXY_IP" ] || die "OMEGACD_PROXY_IP: the proxy's address"
		# a public proxy address is the internet between them, even when this machine's own address is a private one
		# behind NAT, as on most clouds (Q493); each of them (Q501)
		first=
		for a in $(printf '%s' "$OMEGACD_PROXY_IP" | tr ',' ' '); do
			bindable "${a%/*}"
			first=${first:-${a%/*}}
		done
		OMEGACD_BIND=${OMEGACD_BIND:-$(ip -4 route get "$first" 2>/dev/null | sed -n 's/.* src \([0-9.]*\).*/\1/p')}
		[ -n "$OMEGACD_BIND" ] || die "no route to $first: set OMEGACD_BIND to this machine's address on the proxy's network"
		bindable "$OMEGACD_BIND"
		;;
	host) ;;
	container)
		ask OMEGACD_PROXY_NETWORK "The proxy's Docker network (docker network ls)" "$(dotenv OMEGACD_PROXY_NETWORK)"
		OMEGACD_PROXY_SUBNET=$(docker network inspect -f '{{range .IPAM.Config}}{{.Subnet}} {{end}}' "$OMEGACD_PROXY_NETWORK" 2>/dev/null | awk '{ print $1 }')
		[ -n "$OMEGACD_PROXY_SUBNET" ] || die "no Docker network ${OMEGACD_PROXY_NETWORK:-(none given)} with a subnet here (docker network ls)"
		;;
	*) die "OMEGACD_PROXY_AT is machine, host or container, not $OMEGACD_PROXY_AT" ;;
	esac
}

# bind_lan: no proxy (Q426): this machine only, through an SSH tunnel, or plain http on a private network
bind_lan() {
	ask OMEGACD_BIND "Listen on: 127.0.0.1 (this machine only, an SSH tunnel) or this machine's address on your network (plain http)" "$(dotenv OMEGACD_BIND | grep . || echo 127.0.0.1)"
	bindable "$OMEGACD_BIND"
}

install_compose() {
	say "Checking Docker…"
	have docker || die "Docker is not installed (https://docs.docker.com/engine/install/)"
	docker compose version >/dev/null 2>&1 || die "the Docker Compose plugin is missing"
	docker info >/dev/null 2>&1 || die "cannot reach the Docker engine (running? permission for this user?)"
	# a Control Plane imported into OmegaCD manages itself: upgraded through Git, never taken back here (Q440)
	[ -z "$(docker ps -aq --filter label=managed-by=omegacd --filter "label=com.docker.compose.project=${COMPOSE_PROJECT_NAME:-omegacd}" --filter label=com.docker.compose.service=omegacd)" ] ||
		die "OmegaCD manages this Control Plane itself (imported: its containers are labelled managed-by=omegacd): upgrade it through Git, its image in the stack's .env there (README -> Configuration), not with install.sh"

	ask OMEGACD_DIR "Install folder (compose.yaml, omegacd.yaml, .env)" /opt/omegacd
	port=$(sed -n 's/^OMEGACD_PORT=//p' "$OMEGACD_DIR/.env" 2>/dev/null | tail -1) # a rerun's default: the port it has
	ask OMEGACD_PORT "Port for the web UI" "${port:-8080}"
	# HTTPS for the domain given (Q401): Caddy's, or a proxy of yours (Q411); a rerun keeps what it has
	dom=$(sed -n 's/^OMEGACD_DOMAIN=//p' "$OMEGACD_DIR/.env" 2>/dev/null | tail -1)
	ask OMEGACD_DOMAIN "Domain for HTTPS (empty: none for now; none: remove it)" "$dom"
	[ "$OMEGACD_DOMAIN" != none ] || OMEGACD_DOMAIN=
	own "$OMEGACD_DIR"
	cd "$OMEGACD_DIR"
	oldfiles=$(dotenv COMPOSE_FILE) # before this run rewrites .env: a switch recreates every container (Q502)
	# what is in front of it (Q411): Caddy here, a proxy of yours, or none; COMPOSE_FILE naming another file of yours
	# (deploy/proxy's nginx or Traefik, as before) is kept as it is
	case $(dotenv COMPOSE_FILE) in
	"" | compose.yaml | *proxy/caddy.yaml* | *proxy/host.yaml* | *proxy/external.yaml*)
		def=$(dotenv OMEGACD_PROXY)
		[ -n "$def" ] || case $(dotenv COMPOSE_FILE) in *proxy/caddy.yaml*) def=caddy ;; esac
		# a domain given now needs a proxy, Caddy unless said; none without one
		case $def:$OMEGACD_DOMAIN in :?* | none:?*) def=caddy ;; :* | caddy:) def=none ;; esac
		ask OMEGACD_PROXY "In front of it: caddy (HTTPS here for the domain), external (a reverse proxy of yours), none (this machine only, or plain http on your network)" "$def"
		;;
	*)
		warn "COMPOSE_FILE in .env names a proxy of your own ($(dotenv COMPOSE_FILE)): kept as it is"
		OMEGACD_PROXY=own
		;;
	esac
	case $OMEGACD_PROXY in
	caddy) [ -n "$OMEGACD_DOMAIN" ] || die "Caddy needs a domain (OMEGACD_DOMAIN) its certificate is for" ;;
	none) [ -z "$OMEGACD_DOMAIN" ] || die "HTTPS for $OMEGACD_DOMAIN needs a proxy: OMEGACD_PROXY caddy or external" ;;
	external) proxy_external ;;
	own) ;;
	*) die "OMEGACD_PROXY is caddy, external or none, not $OMEGACD_PROXY" ;;
	esac
	[ "$OMEGACD_PROXY" != none ] || bind_lan
	if [ "$OMEGACD_PROXY" = caddy ]; then
		# how its certificate comes (Q405); a rerun keeps the mode and what it was given. A name the internet doesn't know
		# gets cloudflare-dns suggested: a public certificate all the same, where internal's CA must be given to every
		# browser, CLI and Agent (Q503). Only as the answer offered at a terminal: with none, public stays, so a script's
		# install doesn't change with a DNS lookup
		tls=$(dotenv OMEGACD_TLS)
		if [ -z "$tls" ] && [ -z "${OMEGACD_TLS:-}" ]; then
			tls=public
			if ! public_name "$OMEGACD_DOMAIN"; then
				if (: >/dev/tty) 2>/dev/null; then tls=cloudflare-dns; fi
				say "$OMEGACD_DOMAIN doesn't resolve on the internet: cloudflare-dns gets it a Let's Encrypt certificate all the same, if its zone is on Cloudflare; internal means giving Caddy's CA to every browser, CLI and Agent (Q503)."
			fi
		fi
		ask OMEGACD_TLS "Certificate: public (Let's Encrypt over ports 80/443), cloudflare-dns (Let's Encrypt through Cloudflare's DNS, no inbound ports, also for a name only your network knows), internal (Caddy's own CA: each browser, CLI and Agent is given it), files (your certificate and key)" "$tls"
		case $OMEGACD_TLS in
		public | cloudflare-dns) ;;
		internal | files) have openssl || die "OMEGACD_TLS=$OMEGACD_TLS needs openssl, for its CA's fingerprint the Hosts compare (Q407)" ;;
		*) die "OMEGACD_TLS is public, cloudflare-dns, internal or files, not $OMEGACD_TLS" ;;
		esac
		if [ "$OMEGACD_TLS" = cloudflare-dns ]; then
			CLOUDFLARE_API_TOKEN=${CLOUDFLARE_API_TOKEN:-$(dotenv CLOUDFLARE_API_TOKEN)}
			secret CLOUDFLARE_API_TOKEN "Cloudflare API token, with Zone -> DNS -> Edit on the zone of $OMEGACD_DOMAIN (not shown)"
			[ -n "$CLOUDFLARE_API_TOKEN" ] || die "OMEGACD_TLS=cloudflare-dns needs CLOUDFLARE_API_TOKEN (README -> Reverse proxy)"
		fi
		if [ "$OMEGACD_TLS" = files ]; then
			ask OMEGACD_TLS_CERT "Certificate file, the full chain (PEM)" "$(dotenv OMEGACD_TLS_CERT)"
			ask OMEGACD_TLS_KEY "Its key file (PEM)" "$(dotenv OMEGACD_TLS_KEY)"
			ask OMEGACD_TLS_CA "The CA certificate that issued it, for the Agents (none: a public CA)" "$(if [ -s ca.pem ]; then echo "$PWD/ca.pem"; else echo none; fi)"
			for f in "$OMEGACD_TLS_CERT" "$OMEGACD_TLS_KEY"; do
				case $f in /*) ;; *) die "OMEGACD_TLS_CERT and OMEGACD_TLS_KEY are absolute paths, not $f" ;; esac
				test -f "$f" || asroot test -f "$f" || die "no file $f" # certbot's live/ is root's alone
			done
			# their folder with what their symlinks point to (certbot's archive/), mounted where they are (Q420)
			OMEGACD_TLS_DIR=$(common "$OMEGACD_TLS_CERT" "$OMEGACD_TLS_KEY" "$(real "$OMEGACD_TLS_CERT")" "$(real "$OMEGACD_TLS_KEY")")
			[ "$OMEGACD_TLS_DIR" != / ] || die "keep the certificate and key under one folder (and what their links point to): Caddy mounts it"
			if [ "$OMEGACD_TLS_CA" = none ]; then
				rm -f ca.pem # a public CA: none for the Agents
			elif [ "$OMEGACD_TLS_CA" != "$PWD/ca.pem" ]; then
				[ "$(fingerprint_of "$OMEGACD_TLS_CA")" ] || die "$OMEGACD_TLS_CA is no PEM certificate"
				cp "$OMEGACD_TLS_CA" ca.pem.new && chmod 0644 ca.pem.new && mv ca.pem.new ca.pem
			fi
		fi
		[ "$OMEGACD_TLS" = files ] || [ "$OMEGACD_TLS" = internal ] || rm -f ca.pem # a public CA's (Q407)
		if [ "$OMEGACD_TLS" = public ] || [ "$OMEGACD_TLS" = cloudflare-dns ]; then
			cf=N
			[ "$(dotenv OMEGACD_CADDYFILE)" != Caddyfile.cloudflare ] || cf=y
			ask OMEGACD_CLOUDFLARE "Behind Cloudflare's proxy? [y/N]" "$cf"
		else
			OMEGACD_CLOUDFLARE=N # Cloudflare's proxy checks the certificate against public CAs: not a private one
		fi
		# every mode runs omegacd-caddy (Q572). The placeholder split by quotes: the release's sed fills in CADDY_IMAGE's
		# default, not this one (Q495)
		case $CADDY_IMAGE in *@'CADDY'_DIGEST@*) die "this install.sh has no omegacd-caddy image: set OMEGACD_CADDY_IMAGE" ;; esac
	fi
	getdeploy "deploy/compose.yaml" compose.yaml
	proxy= # Caddy, from deploy/proxy
	[ "$OMEGACD_PROXY" != caddy ] || proxy=caddy
	files=compose.yaml
	case $OMEGACD_PROXY:${OMEGACD_PROXY_AT:-} in
	external:host) mkdir -p proxy && getdeploy "deploy/proxy/host.yaml" proxy/host.yaml && files=compose.yaml:proxy/host.yaml ;;
	external:container) mkdir -p proxy && getdeploy "deploy/proxy/external.yaml" proxy/external.yaml && files=compose.yaml:proxy/external.yaml ;;
	esac
	if [ -n "$proxy" ]; then
		mkdir -p proxy/tls
		for f in caddy.yaml caddy-files.yaml caddy-cloudflare-dns.yaml Caddyfile Caddyfile.cloudflare; do getdeploy "deploy/proxy/$f" "proxy/$f"; done
		for f in public public-acme cloudflare-dns internal files; do getdeploy "deploy/proxy/tls/$f.caddy" "proxy/tls/$f.caddy"; done
		caddyfile=Caddyfile
		case $OMEGACD_CLOUDFLARE in y* | Y* | 1) caddyfile=Caddyfile.cloudflare ;; esac
		files=compose.yaml:proxy/caddy.yaml
		case $OMEGACD_TLS in
		cloudflare-dns) files=$files:proxy/caddy-cloudflare-dns.yaml ;;
		files) files=$files:proxy/caddy-files.yaml ;;
		esac
		# a private CA served for omegacd login (Q499): mounted from the start, internal's empty until Caddy made it
		if [ "$OMEGACD_TLS" = internal ] || [ -s ca.pem ]; then
			[ -e ca.pem ] || : >ca.pem
			getdeploy "deploy/proxy/ca.yaml" proxy/ca.yaml
			files=$files:proxy/ca.yaml
		fi
	fi
	# OmegaCD's settings are in omegacd.yaml, mounted read-only (Q389): a rerun keeps the file and its edits, adds the
	# keys new in this version, commented (Q396), and moves the settings an older install kept in .env into it once
	# (Q395); a webhook secret is made once, never printed (Q371). .env keeps Compose's own variables
	oc() { oc_image "$@"; }
	keys="OMEGACD_WEBHOOK_SECRET OMEGACD_POLL_INTERVAL OMEGACD_TRUSTED_PROXIES OMEGACD_HISTORY_KEEP OMEGACD_HISTORY_MAX_AGE OMEGACD_LOG_LEVEL OMEGACD_LOG_FORMAT"
	set -- --section controlPlane,sourceServer --default "OMEGACD_WEBHOOK_SECRET=$(od -An -tx1 -N32 /dev/urandom | tr -d ' \n')"
	# shellcheck disable=SC2086 # keys: one name each
	old=$(moved .env $keys)
	while IFS= read -r l; do [ -z "$l" ] || set -- "$@" --set "$l"; done <<EOF
$old
EOF
	[ -z "$OMEGACD_DOMAIN" ] || set -- "$@" --default "OMEGACD_PUBLIC_URL=https://$OMEGACD_DOMAIN" # Add Host's default (Q403)
	# a private CA's fingerprint, for Add Host (Q482); none on a public CA. internal's is set once Caddy made its CA
	if [ -n "$proxy" ] && [ -s ca.pem ]; then
		set -- "$@" --set "OMEGACD_CA_FINGERPRINT=$(fingerprint_of ca.pem)"
	elif grep -qs '^ *caFingerprint: *[0-9A-F]' omegacd.yaml; then
		set -- "$@" --set OMEGACD_CA_FINGERPRINT= # now a public CA's, or no Caddy
	fi
	settings omegacd.yaml "$@"
	gid=$(share omegacd.yaml)
	# the proxy's network left Docker's default address pools for 172.16.255.0/29 (Q494): an install that has it on
	# the old default keeps it there, written into .env, so an upgrade moves nobody's network
	keepnet=
	if [ -z "$(dotenv OMEGACD_PROXY_NET)" ] && [ "$(docker network inspect -f '{{range .IPAM.Config}}{{.Subnet}}{{end}}' \
		"$(docker compose config 2>/dev/null | sed -n 's/^name: //p')_omegacd-proxy" 2>/dev/null)" = 172.30.255.0/29 ]; then
		keepnet=172.30.255
		say "The proxy's network stays on 172.30.255.0/29, as it was: OMEGACD_PROXY_NET in .env (Q494)"
	fi
	# the Control Plane makes its Master Key at its first start, in the omegacd-keys volume, and keeps it (Q115); a rerun
	# sets the image, the port and the settings file's group and keeps the rest of .env, such as OMEGACD_DOMAIN and
	# COMPOSE_FILE (Q267)
	(
		umask 077
		{
			[ ! -f .env ] || grep -v -e '^OMEGACD_IMAGE=' -e '^OMEGACD_PORT=' -e '^OMEGACD_CONFIG_GID=' .env |
				if [ "$OMEGACD_PROXY" != own ]; then # what's in front is written below, as asked
					grep -v -e '^OMEGACD_DOMAIN=' -e '^OMEGACD_CADDYFILE=' -e '^COMPOSE_FILE=' -e '^OMEGACD_TLS=' -e '^OMEGACD_TLS_CERT=' \
						-e '^OMEGACD_TLS_KEY=' -e '^OMEGACD_TLS_DIR=' -e '^CLOUDFLARE_API_TOKEN=' -e '^OMEGACD_CADDY_IMAGE=' -e '^OMEGACD_ACME_CA=' \
						-e '^OMEGACD_PROXY=' -e '^OMEGACD_PROXY_AT=' -e '^OMEGACD_PROXY_IP=' -e '^OMEGACD_PROXY_NETWORK=' -e '^OMEGACD_PROXY_SUBNET=' \
						-e '^OMEGACD_BIND=' -e '^OMEGACD_BIND_PUBLIC='
				else cat; fi |
				grep -v -e "^OMEGACD_WEBHOOK_SECRET=" -e "^OMEGACD_POLL_INTERVAL=" -e "^OMEGACD_TRUSTED_PROXIES=" -e "^OMEGACD_HISTORY_KEEP=" \
					-e "^OMEGACD_HISTORY_MAX_AGE=" -e "^OMEGACD_LOG_LEVEL=" -e "^OMEGACD_LOG_FORMAT=" || true
			echo "OMEGACD_IMAGE=$IMAGE"
			echo "OMEGACD_PORT=$OMEGACD_PORT"
			echo "OMEGACD_CONFIG_GID=$gid"
			[ -z "$keepnet" ] || echo "OMEGACD_PROXY_NET=$keepnet"
			if [ "$OMEGACD_PROXY" != own ]; then
				printf 'OMEGACD_PROXY=%s\nCOMPOSE_FILE=%s\n' "$OMEGACD_PROXY" "$files"
				[ -z "$OMEGACD_DOMAIN" ] || printf 'OMEGACD_DOMAIN=%s\n' "$OMEGACD_DOMAIN"
				[ -z "${OMEGACD_PROXY_AT:-}" ] || [ "$OMEGACD_PROXY" != external ] || printf 'OMEGACD_PROXY_AT=%s\n' "$OMEGACD_PROXY_AT"
				case $OMEGACD_PROXY:${OMEGACD_PROXY_AT:-} in
				external:machine) printf 'OMEGACD_PROXY_IP=%s\nOMEGACD_BIND=%s\n' "$OMEGACD_PROXY_IP" "$OMEGACD_BIND" ;;
				external:container) printf 'OMEGACD_PROXY_NETWORK=%s\nOMEGACD_PROXY_SUBNET=%s\n' "$OMEGACD_PROXY_NETWORK" "$OMEGACD_PROXY_SUBNET" ;;
				none:*) printf 'OMEGACD_BIND=%s\n' "$OMEGACD_BIND" ;;
				esac
				[ "${OMEGACD_BIND_PUBLIC:-}" != yes ] || echo OMEGACD_BIND_PUBLIC=yes
			fi
			if [ -n "$proxy" ]; then
				printf 'OMEGACD_CADDYFILE=%s\nOMEGACD_TLS=%s\nOMEGACD_CADDY_IMAGE=%s\n' "$caddyfile" "$OMEGACD_TLS" "$CADDY_IMAGE"
				acme=${OMEGACD_ACME_CA:-$(dotenv OMEGACD_ACME_CA)}
				[ -z "$acme" ] || [ "$OMEGACD_TLS" != public ] || printf 'OMEGACD_ACME_CA=%s\n' "$acme"
				[ "$OMEGACD_TLS" != cloudflare-dns ] || printf 'CLOUDFLARE_API_TOKEN=%s\n' "$CLOUDFLARE_API_TOKEN"
				[ "$OMEGACD_TLS" != files ] || printf 'OMEGACD_TLS_CERT=%s\nOMEGACD_TLS_KEY=%s\nOMEGACD_TLS_DIR=%s\n' "$OMEGACD_TLS_CERT" "$OMEGACD_TLS_KEY" "$OMEGACD_TLS_DIR"
			fi
		} >.env.new
	) && chmod 0600 .env.new && mv .env.new .env
	[ -z "$old" ] || ok "moved $(printf '%s\n' "$old" | cut -d= -f1 | tr '\n' ' ')from .env into omegacd.yaml (Q395)"
	# Git over SSH checks the Git host's key here, mounted into the Source Server (Q368); one already there is kept
	if [ ! -e known_hosts ]; then known_hosts >known_hosts.new && mv known_hosts.new known_hosts; fi
	# another proxy, placement or certificate mode: its files change, and with them maybe the network's settings. Compose
	# recreating that network restarts an unchanged source-server on it without its service name, so every Application
	# shows Unknown (Q502): every container recreated, none of the networks removed (a down could hand Docker 26's pool
	# the subnet an install from before keeps for Caddy's network, Q494)
	recreate=
	if [ "$OMEGACD_PROXY" != own ] && [ -n "$oldfiles" ] && [ "$oldfiles" != "$files" ]; then
		say "Its Compose files change ($oldfiles -> $files): every container recreated (OmegaCD down a moment)"
		recreate=--force-recreate
	fi
	# an older Compose (Debian 13's 2.26) keeps a network whose settings changed: proxy/host.yaml's subnet wouldn't take
	# and OmegaCD would trust a gateway the proxy's requests don't come from (Q413); down recreates it, volumes kept
	if [ "$files" = compose.yaml:proxy/host.yaml ]; then
		want="$(dotenv OMEGACD_NET | grep . || echo 172.16.253).0/24"
		net="$(docker compose config 2>/dev/null | sed -n 's/^name: //p')_default"
		have=$(docker network inspect -f '{{range .IPAM.Config}}{{.Subnet}} {{end}}' "$net" 2>/dev/null | awk '{ print $1 }')
		if [ -n "$have" ] && [ "$have" != "$want" ]; then
			say "OmegaCD's network $net is on $have, proxy/host.yaml fixes it on $want: recreating it (OmegaCD down a moment)"
			docker compose down --remove-orphans
		fi
	fi
	# shellcheck disable=SC2086 # recreate: one flag or none
	docker compose up -d --pull missing --remove-orphans $recreate # Caddy gone with it, for a proxy of yours

	say "Starting OmegaCD…"
	i=0
	until docker compose logs omegacd 2>&1 | grep -q "omegacd listening"; do
		i=$((i + 1))
		[ $i -lt 60 ] || die "OmegaCD did not start; see: cd $OMEGACD_DIR && docker compose logs omegacd"
		sleep 2
	done
	# the first password, until it is changed at the first login (Q300); none on a rerun after that
	pw=$(docker compose exec -T omegacd cat /data/initial-admin-password 2>/dev/null) || pw= # none: changed at the first login
	[ -z "$proxy" ] || [ "$OMEGACD_TLS" != internal ] || internal_ca
	CA=
	[ -z "$proxy" ] || [ ! -s ca.pem ] || CA=ca.pem

	say ""
	ok "OmegaCD $VERSION is running."
	bind=${OMEGACD_BIND:-127.0.0.1}
	bold "It listens on http://$bind:$OMEGACD_PORT"
	case $OMEGACD_PROXY in
	caddy) https "$OMEGACD_DOMAIN" "$(public_ip)" "$OMEGACD_TLS" ;;
	external)
		external_next
		[ -z "$OMEGACD_DOMAIN" ] || https "$OMEGACD_DOMAIN" "" external # Q415: through your proxy, as everyone reaches it
		;;
	none)
		if [ "$bind" = 127.0.0.1 ]; then
			# Q402: no plain http over the network; an SSH tunnel from your computer until there is a domain
			say "Only this machine reaches it. From your computer, through an SSH tunnel:"
			tunnel "$OMEGACD_PORT"
			say "For HTTPS, run install.sh again with a domain (OMEGACD_DOMAIN): Caddy gets its certificate, from Let's Encrypt or its own CA (README -> Reverse proxy)."
		else
			# Q426: plain http on a private network, said
			warn "No proxy: logins, API tokens and everything else travel unencrypted on your network to http://$bind:$OMEGACD_PORT."
			warn "Agents on other machines connect over https only: for them, run install.sh again with a name your network knows, OMEGACD_PROXY=caddy and OMEGACD_TLS=internal (Caddy's own CA)."
		fi
		;;
	own) say "Everyone else reaches it through your proxy, which COMPOSE_FILE in $OMEGACD_DIR/.env names." ;;
	esac
	if [ -n "$pw" ]; then bold "Initial admin password: $pw   (log in as admin and change it; until then it is also in /data/initial-admin-password)"; fi
	warn "Back up its Master Key (age.key in the omegacd-keys volume) apart from your backups."
	say "Its settings are in $OMEGACD_DIR/omegacd.yaml (README -> Configuration), the webhook secret too (webhookSecret, README -> Webhooks); omegacd config show prints them: cd $OMEGACD_DIR && docker compose exec omegacd omegacd config show"
	say "Git over SSH: $OMEGACD_DIR/known_hosts holds the Git hosts' keys (GitHub, GitLab, Codeberg); add yours there (README -> Git access)."
	bold "Next: open the UI and add a Host (Hosts -> Add Host), this machine too if Applications should run on it."
}

# --- agent mode

RT=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
# engines: the ones found, in the Agent's own order (Q103); root has no rootless engine. Rootful Docker only while its
# service or socket unit runs, where systemd says: its socket file outlives a Docker disabled for a rootless one
# (M7-04 finding 64)
engines() {
	[ -S /var/run/docker.sock ] && { ! have systemctl || systemctl is-active -q docker.service || systemctl is-active -q docker.socket; } &&
		printf 'docker '
	[ "$(id -u)" = 0 ] && return
	[ -S "$RT/docker.sock" ] && printf 'rootless-docker '
	{ [ -S "$RT/podman/podman.sock" ] || have podman; } && printf 'podman '
	return 0
}
socket() { # ENGINE: its socket
	case $1 in
	docker) echo /var/run/docker.sock ;;
	rootless-docker) echo "$RT/docker.sock" ;;
	podman) echo "$RT/podman/podman.sock" ;;
	esac
}
# cli, compose: the Agent's engine's own commands, Docker's by default; a Podman Host needs no Docker CLI (M7-04
# finding 36): podman compose runs a provider it finds (docker-compose or podman-compose)
cli() {
	case ${ENGINE:-docker} in
	podman) podman "$@" ;;
	*) DOCKER_HOST="unix://$(socket "${ENGINE:-docker}")" docker "$@" ;;
	esac
}
compose() { if [ "${ENGINE:-}" = podman ]; then PODMAN_COMPOSE_WARNING_LOGS=false podman compose "$@"; else cli compose "$@"; fi; }

# podman_restart [WORKDIR]: podman-restart.service starts the containers with restart: always at boot (M7-04 finding
# 37). One that can't start yet, its files still to be restored by the Agent, mustn't fail it: systemd would kill what
# it started, the Agent's container too (podman start exits 125). With the container Agent's WORKDIR, in RAM: made
# first, its bind mount's source (Podman doesn't make one), and the Agent's container not running said in the unit's
# log, not failing it, for the same reason (finding 62: a user's tmpfiles may never run)
podman_restart() {
	mkdir -p ~/.config/systemd/user/podman-restart.service.d
	{
		printf '[Service]\nSuccessExitStatus=125\n'
		[ -z "${1:-}" ] || printf '%s\n' "ExecStartPre=/bin/mkdir -p -m 0750 $1" \
			"ExecStartPost=-/bin/sh -c '/usr/bin/podman ps -q --filter label=com.docker.compose.project=${VOL%_omegacd-agent} --filter label=com.docker.compose.service=agent | grep -q . || { echo the OmegaCD Agent container did not start, see podman logs ${VOL%_omegacd-agent}-agent-1 >&2; exit 1; }'"
	} >~/.config/systemd/user/podman-restart.service.d/omegacd.conf
	systemctl --user daemon-reload 2>/dev/null || true
	systemctl --user enable podman-restart.service >/dev/null 2>&1 || warn "podman-restart.service not enabled: containers won't start at boot"
}

# The Agent's state (its keys, database, cache): the system unit's on rootful Docker, the user unit's on a rootless
# engine, or the container's volume; st runs a command with the rights the unit's state dir needs
statedir() { if [ "$ENGINE" = docker ]; then echo /var/lib/omegacd-agent; else echo "${XDG_DATA_HOME:-$HOME/.local/share}/omegacd-agent"; fi; }
st() { if [ "$ENGINE" = docker ]; then asroot "$@"; else "$@"; fi; }
VOL=${COMPOSE_PROJECT_NAME:-omegacd-agent}_omegacd-agent
# carry FROM: the Agent installed the other way here (FROM systemd or container), whose keys are about to move here:
# its settings that mean the same in this install, as NAME=VALUE lines for --set, the ones given over them; the others
# it sets are named, not carried: a path or socket of the other install (M7-04 finding 65)
carry() {
	if [ "$1" = systemd ]; then
		st test -f "$(statedir)/signing.key" 2>/dev/null || return 0
		if [ "$ENGINE" = docker ]; then f=/etc/omegacd/omegacd.yaml; else f=${XDG_CONFIG_HOME:-$HOME/.config}/omegacd/omegacd.yaml; fi
	else
		cli volume inspect "$VOL" >/dev/null 2>&1 || return 0
		f=$(cli ps -aq --filter "label=com.docker.compose.project=${VOL%_omegacd-agent}" --filter label=com.docker.compose.service=agent | head -1)
		[ -n "$f" ] && f=$(cli inspect -f '{{index .Config.Labels "com.docker.compose.project.working_dir"}}' "$f") && [ -n "$f" ] || return 0
		f=$f/omegacd.yaml
	fi
	asroot cat "$f" 2>/dev/null | awk '/^[^ #]/ { a = ($1 == "agent:") }
		a && /^  [a-zA-Z]+:/ { k = $1; sub(/:$/, "", k); v = $2; gsub(/^"|"$/, "", v)
			if (k == "controlPlane") print "OMEGACD_AGENT_CONTROL_PLANE=" v
			else if (k == "cacheRevisions") print "OMEGACD_AGENT_CACHE_REVISIONS=" v
			else if (k == "logLevel") print "OMEGACD_LOG_LEVEL=" v
			else if (k == "workDirAllow") print "OMEGACD_AGENT_WORKDIR_ALLOW=" v
			else if (k != "invite" && k != "dockerHost") print "!" k }' | while IFS= read -r l; do
		case $l in
		!*) warn "not carried from the other install's $f: agent.${l#!} (set it again here if this install needs it)" >&2 ;;
		*) echo "$l" ;;
		esac
	done
}
# keyfp DIR|VOLUME: the fingerprint written into its signing key, if it has one
keyfp() {
	if [ "$1" = "$VOL" ]; then cli run --rm --user 0:0 -v "$VOL:/v:ro" --entrypoint cat "$IMAGE" /v/signing.key 2>/dev/null
	else st cat "$1/signing.key" 2>/dev/null; fi | sed -n 's/^# fingerprint: //p'
}
# key DIR|VOLUME: the checksum of the signing key in the unit's state dir, or in the container's volume
key() {
	if [ "$1" = "$VOL" ]; then cli run --rm --user 0:0 -v "$VOL:/v:ro" --entrypoint cat "$IMAGE" /v/signing.key | cksum
	else st cat "$1/signing.key" | cksum; fi
}
# move FROM: the Agent installed the other way on this machine, FROM systemd or container, with the same engine, has
# keys, and the one being installed none: its state moves here, that Agent stopped first and its copy removed once the
# keys match, so the Host keeps its identity: a new key on the same machine is refused (Q383, M7-04 finding 40)
move() {
	dir=$(statedir)
	# both with keys: two Agents, which one is this Host's only its owner knows (M7-04 finding 61)
	if st test -f "$dir/signing.key" 2>/dev/null && cli volume inspect "$VOL" >/dev/null 2>&1 && [ -n "$(keyfp "$VOL")" ]; then
		case $ENGINE in
		docker) rmd="sudo rm -rf $dir" rmv="docker volume rm $VOL" ;;
		podman) rmd="rm -rf $dir" rmv="podman volume rm $VOL" ;;
		*) rmd="rm -rf $dir" rmv="DOCKER_HOST=unix://$(socket "$ENGINE") docker volume rm $VOL" ;;
		esac
		die "two Agents' keys on this machine, and one Agent per machine (Q383): the systemd unit's in $dir ($(keyfp "$dir")) and the container's in volume $VOL ($(keyfp "$VOL")). Keep the one OmegaCD's Hosts page shows for this Host, remove the other ($rmd, or $rmv), then run this again"
	fi
	if [ "$1" = systemd ]; then
		st test -f "$dir/signing.key" 2>/dev/null && ! cli volume inspect "$VOL" >/dev/null 2>&1 || return 0
		was="the systemd unit's Agent, its state in $dir"
	else
		have "$([ "$ENGINE" = podman ] && echo podman || echo docker)" && cli volume inspect "$VOL" >/dev/null 2>&1 &&
			! st test -f "$dir/signing.key" 2>/dev/null || return 0
		was="the container's Agent, its state in volume $VOL"
	fi
	ask OMEGACD_AGENT_MOVE "This machine has an Agent installed another way ($was): move its keys to this one, stopping it (yes/no)" yes
	[ "$OMEGACD_AGENT_MOVE" = yes ] ||
		die "one Agent per machine (Q383): stop $was and remove its state, or move it (OMEGACD_AGENT_MOVE=yes)"
	if [ "$1" = systemd ]; then
		if [ "$ENGINE" = docker ]; then # not started again by a package upgrade either
			asroot systemctl disable --now omegacd-agent.service omegacd-agent-restore.service >/dev/null 2>&1 || true
			! have deb-systemd-helper || asroot deb-systemd-helper disable omegacd-agent.service omegacd-agent-restore.service >/dev/null 2>&1 || true
		else
			systemctl --user disable --now omegacd-agent.service omegacd-agent-restore.service >/dev/null 2>&1 || true
		fi
		owner=10001:10001 # the image's omegacd user; container root, the user on the Host, with a rootless engine (Q240)
		[ "$ENGINE" = docker ] || owner=0:0
		cli volume create --label "com.docker.compose.project=${VOL%_omegacd-agent}" --label com.docker.compose.volume=omegacd-agent "$VOL" >/dev/null &&
			st tar -C "$dir" -cf - . | cli run --rm -i --user 0:0 -v "$VOL:/v" --entrypoint sh "$IMAGE" -c "tar -xf - -C /v && chown -R $owner /v && chmod 700 /v" &&
			[ "$(key "$dir")" = "$(key "$VOL")" ] || die "could not move $dir into volume $VOL: both kept, the old Agent stopped"
		st rm -rf "$dir"
	else
		ids=$(cli ps -aq --filter "label=com.docker.compose.project=${VOL%_omegacd-agent}" --filter label=com.docker.compose.service=agent)
		# shellcheck disable=SC2086 # one ID per word
		[ -z "$ids" ] || cli rm -f $ids >/dev/null
		st mkdir -p "$dir" && cli run --rm --user 0:0 -v "$VOL:/v:ro" --entrypoint tar "$IMAGE" -C /v -cf - . | st tar -xf - -C "$dir" &&
			{ [ "$ENGINE" != docker ] || asroot chown -R omegacd-agent:omegacd-agent "$dir"; } && st chmod 700 "$dir" &&
			[ "$(key "$dir")" = "$(key "$VOL")" ] || die "could not move volume $VOL into $dir: both kept, the old Agent stopped"
		cli volume rm "$VOL" >/dev/null
	fi
	ok "moved the Agent's keys and database from $was, which is stopped: the Host keeps its identity (M7-04 finding 40)"
}

# deb: the release's package for this machine, checked against the sha256 the release wrote into this script (Q572),
# not a SHA256SUMS fetched beside it; the development copy has none, and checks the SHA256SUMS. Installed or upgraded
DEB_SUMS='@DEB_SUMS@'
deb() {
	arch=$(dpkg --print-architecture)
	name=omegacd_${VERSION}_linux_$arch.deb
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	fetch "$DOWNLOAD/$name" "$tmp/$name"
	case $DEB_SUMS in
	@*)
		fetch "$DOWNLOAD/SHA256SUMS" "$tmp/SHA256SUMS"
		(cd "$tmp" && grep " $name\$" SHA256SUMS | sha256sum -c - >/dev/null) || die "$name doesn't match the release's SHA256SUMS"
		;;
	*)
		want=
		for e in $DEB_SUMS; do [ "${e#*:}" != "$name" ] || want=${e%%:*}; done
		got=$( (sha256sum "$tmp/$name" 2>/dev/null || shasum -a 256 "$tmp/$name") | cut -d' ' -f1)
		[ -n "$want" ] && [ "$got" = "$want" ] || die "$DOWNLOAD/$name isn't the package of release $VERSION: refused"
		;;
	esac
	chmod 0755 "$tmp" && chmod 0644 "$tmp/$name" # apt reads it as its own user
	say "Installing ${name}…"
	# apt's own daily run (apt-daily, unattended-upgrades) may hold dpkg's lock, on a fresh server most of all: waited
	# for, up to 5 minutes, not failed on at once
	asroot env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 install -y -q "$tmp/$name" >"$tmp/apt.log" 2>&1 ||
		{ tail -5 "$tmp/apt.log" >&2; die "apt could not install $name"; }
	# what the package did: settings moved (Q395); its colors, as apt gave dpkg a terminal, only where this output has
	# them (Q432). Its Control Plane's lines (where it listens, the Source Server's certificates) not: this installs an
	# Agent (M7-04 finding 68, Q472; apt install of the package itself still shows them)
	grep 'omegacd: ' "$tmp/apt.log" | grep -v -e 'its Control Plane' -e "the Source Server's certificates" |
		if colors 1; then cat; else sed "s/$(printf '\033')\[[0-9;]*m//g"; fi || true
	ok "installed $name"
}

# given: --set for the Agent's settings given, one per line; nothing when none were (a rerun keeps the file's).
# CAFILE: where agent_ca put OmegaCD's private CA, for the Agent's caFile
given() {
	[ -z "${OMEGACD_AGENT_CONTROL_PLANE:-}" ] ||
		printf 'OMEGACD_AGENT_CONTROL_PLANE=%s\nOMEGACD_AGENT_INVITE=%s\n' "$OMEGACD_AGENT_CONTROL_PLANE" "${OMEGACD_AGENT_INVITE:-}"
	[ -z "${CAFILE:-}" ] || printf 'OMEGACD_AGENT_CA_FILE=%s\n' "$CAFILE"
}

# agent_ca DEST [asroot]: OMEGACD_AGENT_CA_FILE, OmegaCD's private CA (Q407, Q482), copied to DEST where this install's
# Agent reads it (as root for a folder of root's), its fingerprint said, to compare with Add Host's; CAFILE set to DEST.
# Nothing without one: a rerun keeps the one it has
agent_ca() {
	CAFILE=
	[ -n "${OMEGACD_AGENT_CA_FILE:-}" ] || return 0
	[ -f "$OMEGACD_AGENT_CA_FILE" ] || die "no $OMEGACD_AGENT_CA_FILE: copy ca.pem from OmegaCD's folder there first (Add Host says so)"
	grep -q 'BEGIN CERTIFICATE' "$OMEGACD_AGENT_CA_FILE" || die "$OMEGACD_AGENT_CA_FILE is no PEM certificate"
	if [ "$OMEGACD_AGENT_CA_FILE" != "$1" ]; then
		{ ${2:-} mkdir -p "$(dirname "$1")" && ${2:-} cp "$OMEGACD_AGENT_CA_FILE" "$1" && ${2:-} chmod 0644 "$1"; } || die "could not copy $OMEGACD_AGENT_CA_FILE to $1"
	fi
	CAFILE=$1
	fp=$(fingerprint_of "$1")
	ok "the Agent trusts OmegaCD's private CA, $1${fp:+, SHA-256 fingerprint $fp}: compare it with the one Add Host shows"
}

# restart BEFORE AFTER SYSTEMCTL...: the Agent's unit restarted when its settings file changed (its checksums BEFORE
# and AFTER) or it isn't running; left alone otherwise, as the package's upgrade restarted it on its new binary (M7-04
# finding 35, Q435). since: when the running Agent started, for its fingerprint (finding 55)
restart() {
	b=$1 a=$2
	shift 2
	if [ "$b" != "$a" ] || ! "$@" -q is-active omegacd-agent.service; then "$@" restart omegacd-agent.service; fi
	since=$("$@" show -p ExecMainStartTimestamp --value omegacd-agent.service | cut -d' ' -f2-)
}

# fingerprint CMD...: the Agent's key fingerprint from the log CMD prints, waited for; an Agent the Control Plane
# approved already (moved, upgraded) has nothing to approve, which its log says within seconds (M7-04 finding 63)
fingerprint() {
	i=0
	until fp=$("$@" 2>/dev/null | grep -o 'fingerprint=SHA256:[A-Za-z0-9+/]*' | tail -1 | cut -d= -f2) && [ -n "$fp" ]; do
		i=$((i + 1))
		[ $i -lt 30 ] || die "the Agent logged no fingerprint; see its log"
		sleep 1
	done
	say ""
	i=0
	until "$@" 2>/dev/null | grep -qE 'connected to the Control Plane, approved|waiting for an admin to approve' || [ $i -ge 15 ]; do
		i=$((i + 1))
		sleep 1
	done
	if "$@" 2>/dev/null | grep -q 'connected to the Control Plane, approved'; then
		ok "The Agent runs, connected as the Host it was (fingerprint $fp): nothing to approve."
		return
	fi
	ok "The Agent runs."
	bold "Next: approve it in OmegaCD's UI (Hosts) if its fingerprint is: $fp"
}

agent_systemd() {
	have apt-get || die "no apt here: install the Agent in a container (OMEGACD_AGENT_INSTALL=container)"
	deb
	carried=$(carry container)
	# the keys move only once this install's settings hold: a refusal leaves the other Agent running
	if [ "$ENGINE" = docker ]; then
		# /etc/omegacd/omegacd.yaml, root's, read through the omegacd-config group: the package made it, moving an older
		# agent.env into it (Q395); the settings given go into its agent: section
		f=/etc/omegacd/omegacd.yaml
		before=$(asroot cat "$f" 2>/dev/null | cksum)
		agent_ca /etc/omegacd/ca.pem asroot
		set -- --section agent
		while IFS= read -r l; do [ -z "$l" ] || set -- "$@" --set "$l"; done <<EOF
$carried
$(given)
EOF
		# shellcheck disable=SC2016 # expanded by the root shell
		asroot sh -c 'umask 077 && omegacd config example --update "$0" "$@" >"$0.new" && cat "$0.new" >"$0" && rm -f "$0.new"' "$f" "$@" ||
			die "could not write $f"
		asroot grep -qsE "$CONFIGURED" "$f" || die "no Control Plane in $f: set OMEGACD_AGENT_CONTROL_PLANE and OMEGACD_AGENT_INVITE"
		move container
		asroot systemctl enable omegacd-agent.service omegacd-agent-restore.service >/dev/null 2>&1
		restart "$before" "$(asroot cat "$f" | cksum)" asroot systemctl
		fingerprint asroot journalctl -u omegacd-agent -o cat --since "$since"
		return
	fi
	# a rootless engine: the package's user units, as this user, from boot without a login; its settings in
	# ~/.config/omegacd/omegacd.yaml, owner-only, an older agent.env moved into it once (Q395)
	mkdir -p ~/.config/omegacd
	before=$(cat ~/.config/omegacd/omegacd.yaml 2>/dev/null | cksum)
	agent_ca "$HOME/.config/omegacd/ca.pem"
	oc() { omegacd "$@"; }
	set -- --section agent --default "DOCKER_HOST=unix://$(socket "$ENGINE")"
	[ ! -f ~/.config/omegacd/agent.env ] || set -- "$@" --env-file ~/.config/omegacd/agent.env
	while IFS= read -r l; do [ -z "$l" ] || set -- "$@" --set "$l"; done <<EOF
$carried
$(given)
EOF
	settings ~/.config/omegacd/omegacd.yaml "$@"
	if [ -f ~/.config/omegacd/agent.env ]; then
		rm ~/.config/omegacd/agent.env
		ok "moved ~/.config/omegacd/agent.env's settings into ~/.config/omegacd/omegacd.yaml (Q395)"
	fi
	grep -qsE "$CONFIGURED" ~/.config/omegacd/omegacd.yaml ||
		die "no Control Plane in ~/.config/omegacd/omegacd.yaml: set OMEGACD_AGENT_CONTROL_PLANE and OMEGACD_AGENT_INVITE"
	move container
	loginctl enable-linger "$(id -un)" 2>/dev/null || sudo loginctl enable-linger "$(id -un)"
	if [ "$ENGINE" = podman ]; then
		# Self-Heal reads events from a file, and logs go to capped files (Q246); containers with restart: always come
		# back at boot, after the restore unit put their files back (Q59)
		mkdir -p ~/.config/containers/containers.conf.d
		cp /usr/share/omegacd/containers.conf.d/omegacd-agent.conf ~/.config/containers/containers.conf.d/
		systemctl --user stop podman.service 2>/dev/null || true
		systemctl --user enable --now podman.socket >/dev/null 2>&1
		podman_restart
	fi
	systemctl --user daemon-reload
	systemctl --user enable omegacd-agent-restore.service >/dev/null 2>&1
	systemctl --user enable omegacd-agent.service >/dev/null 2>&1
	restart "$before" "$(cksum <~/.config/omegacd/omegacd.yaml)" systemctl --user
	fingerprint journalctl --user -u omegacd-agent -o cat --since "$since"
}

agent_container() {
	sock=$(socket "$ENGINE")
	export DOCKER_HOST="unix://$sock"
	if [ "$ENGINE" = podman ]; then
		say "Checking Podman…"
		systemctl --user enable --now podman.socket >/dev/null 2>&1 || true # the API the provider and the Agent use
		podman compose version >/dev/null 2>&1 ||
			die "podman compose finds no provider: install docker-compose-v2 (Ubuntu), docker-compose (Debian) or podman-compose"
	else
		say "Checking Docker…"
		have docker || die "the docker command is missing"
		docker compose version >/dev/null 2>&1 || die "the Docker Compose plugin is missing"
		cli info >/dev/null 2>&1 || die "Docker doesn't answer at $sock: is it running? (M7-04 finding 60)"
	fi
	if [ "$ENGINE" = docker ]; then
		ask OMEGACD_AGENT_DIR "Install folder (compose.agent.yaml, omegacd.yaml, .env)" /opt/omegacd-agent
		gid=${OMEGACD_DOCKER_GID:-$(stat -L -c %g "$sock")}
	else
		# Q252: rootless Docker's host network has a loopback of its own
		case $ENGINE:${OMEGACD_AGENT_CONTROL_PLANE:-} in
		rootless-docker:http://127.* | rootless-docker:http://localhost*)
			die "with rootless Docker the Agent's container can't reach $OMEGACD_AGENT_CONTROL_PLANE: give OmegaCD's https:// address, or install the Agent with systemd (OMEGACD_AGENT_INSTALL=systemd)" ;;
		esac
		ask OMEGACD_AGENT_DIR "Install folder (compose.agent.yaml, omegacd.yaml, .env)" "$HOME/omegacd-agent"
	fi
	own "$OMEGACD_AGENT_DIR"
	cd "$OMEGACD_AGENT_DIR"
	getdeploy "deploy/compose.agent.yaml" compose.agent.yaml
	getdeploy "deploy/compose.agent-ca.yaml" compose.agent-ca.yaml
	agent_ca "$PWD/ca.pem" # mounted by compose.agent-ca.yaml, named in COMPOSE_FILE while it is there (Q482)
	CAFILE=
	cfiles=compose.agent.yaml
	[ ! -s ca.pem ] || cfiles=compose.agent.yaml:compose.agent-ca.yaml
	rm -f agent.yaml # its name before (Q397)
	# its settings in omegacd.yaml (Q389, mounted read-only), the ones an older install's .env had moved into it once
	# (Q395), the given ones over them; .env keeps Compose's own variables
	oc() { oc_image "$@"; }
	set -- --section agent
	old=$(moved .env OMEGACD_AGENT_CONTROL_PLANE OMEGACD_AGENT_INVITE OMEGACD_LOG_LEVEL)
	carried=$(carry systemd)
	while IFS= read -r l; do [ -z "$l" ] || set -- "$@" --set "$l"; done <<EOF
$carried
$old
$(given)
EOF
	settings omegacd.yaml "$@"
	cgid=$(share omegacd.yaml)
	(
		umask 077
		if [ -n "${OMEGACD_AGENT_CONTROL_PLANE:-}" ] || [ ! -f .env ]; then
			{
				echo "COMPOSE_FILE=$cfiles"
				echo "OMEGACD_IMAGE=$IMAGE"
				if [ "$ENGINE" = docker ]; then
					echo "OMEGACD_DOCKER_GID=$gid"
				else # the engine's root in a container is this user on the Host (Q240)
					echo "OMEGACD_AGENT_USER=${OMEGACD_AGENT_USER:-0:0}"
					echo "OMEGACD_DOCKER_GID=${OMEGACD_DOCKER_GID:-0}"
					echo "OMEGACD_DOCKER_SOCK=$sock"
					echo "OMEGACD_AGENT_WORKDIR=${OMEGACD_AGENT_WORKDIR:-$RT/omegacd}"
				fi
				[ "$ENGINE" != docker ] || [ -z "${OMEGACD_AGENT_WORKDIR:-}" ] || echo "OMEGACD_AGENT_WORKDIR=$OMEGACD_AGENT_WORKDIR"
				echo "OMEGACD_CONFIG_GID=$cgid"
			} >.env.new
		else # a rerun: the new version's image, the rest kept
			{
				grep -v -e '^COMPOSE_FILE=' -e '^OMEGACD_IMAGE=' -e '^OMEGACD_CONFIG_GID=' -e '^OMEGACD_AGENT_CONTROL_PLANE=' \
					-e '^OMEGACD_AGENT_INVITE=' -e '^OMEGACD_LOG_LEVEL=' .env || true
				printf 'COMPOSE_FILE=%s\nOMEGACD_IMAGE=%s\nOMEGACD_CONFIG_GID=%s\n' "$cfiles" "$IMAGE" "$cgid"
			} >.env.new
		fi
	) && mv .env.new .env
	[ -z "$old" ] || ok "moved $(printf '%s\n' "$old" | cut -d= -f1 | tr '\n' ' ')from .env into omegacd.yaml (Q395)"
	grep -qsE "$CONFIGURED" omegacd.yaml ||
		die "no Control Plane in $OMEGACD_AGENT_DIR/omegacd.yaml: set OMEGACD_AGENT_CONTROL_PLANE and OMEGACD_AGENT_INVITE"
	if [ "$ENGINE" != docker ]; then
		# a rootless engine runs at boot only with lingering; its runtime dir is RAM, the work dir in it gone after a
		# reboot, and Podman doesn't make a bind mount's source as Docker does: podman-restart makes it (M7-04 findings
		# 38, 62); tmpfiles, which did before, runs only where the user's systemd-tmpfiles-setup is enabled
		loginctl enable-linger "$(id -un)" 2>/dev/null || sudo loginctl enable-linger "$(id -un)" ||
			warn "lingering is off for $(id -un): the Agent starts only once $(id -un) logs in"
		w=$(sed -n 's/^OMEGACD_AGENT_WORKDIR=//p' .env | tail -1)
		w=${w:-$RT/omegacd}
		mkdir -p "$w"
		rm -f ~/.config/user-tmpfiles.d/omegacd-agent.conf # an rc.4 install's
	fi
	if [ "$ENGINE" = podman ]; then
		# Self-Heal reads events from a file, logs go to capped files (Q246); podman-restart starts the containers with
		# restart: always at boot (M7-04 finding 37)
		mkdir -p ~/.config/containers/containers.conf.d
		getdeploy packaging/containers.conf.d/omegacd-agent.conf ~/.config/containers/containers.conf.d/omegacd-agent.conf
		systemctl --user stop podman.service 2>/dev/null || true # its next start reads it
		podman_restart "$w"
	fi
	move systemd
	compose up -d --pull missing
	fingerprint compose logs agent
}

install_agent() {
	case ${OMEGACD_AGENT_CA_FILE:-/} in /*) ;; *) OMEGACD_AGENT_CA_FILE=$PWD/$OMEGACD_AGENT_CA_FILE ;; esac
	ask OMEGACD_AGENT_CONTROL_PLANE "OmegaCD's address, as this machine reaches it (Add Host shows it)" ""
	[ -z "$OMEGACD_AGENT_CONTROL_PLANE" ] || ask OMEGACD_AGENT_INVITE "Invite (from Add Host)" ""
	found=$(engines)
	[ -n "$found" ] || die "no container engine found: install Docker or Podman first (on Debian with its recommended packages, as apt does by default)"
	if [ -z "${OMEGACD_AGENT_ENGINE:-}" ]; then
		# the first this user can use: rootful Docker only with its socket, or as the .deb's unit (M7-04 finding 59)
		first=
		for e in $found; do
			[ "$e" != docker ] || [ -w /var/run/docker.sock ] || { have apt-get && [ "${OMEGACD_AGENT_INSTALL:-systemd}" = systemd ]; } || continue
			first=$e && break
		done
		first=${first:-${found%% *}}
		if [ "$found" != "$first " ]; then ask OMEGACD_AGENT_ENGINE "Engine for the Agent (${found% })" "$first"; fi
		ENGINE=${OMEGACD_AGENT_ENGINE:-$first}
	else
		ENGINE=$OMEGACD_AGENT_ENGINE
	fi
	case " $found" in *" $ENGINE "*) ;; *) die "engine $ENGINE not found here (found: ${found% })" ;; esac
	def=container
	have apt-get && def=systemd
	ask OMEGACD_AGENT_INSTALL "Install the Agent with (systemd / container)" "$def"
	[ "$ENGINE:$OMEGACD_AGENT_INSTALL" != docker:container ] || [ -w /var/run/docker.sock ] ||
		die "$(id -un) can't use Docker (/var/run/docker.sock): add it to the docker group (sudo usermod -aG docker $(id -un), then log in again), run this with sudo, or choose another engine (OMEGACD_AGENT_ENGINE)"
	say "Installing the Agent $VERSION for $ENGINE ($OMEGACD_AGENT_INSTALL)…"
	case $OMEGACD_AGENT_INSTALL in
	systemd) agent_systemd ;;
	container) agent_container ;;
	*) die "OMEGACD_AGENT_INSTALL must be systemd or container" ;;
	esac
}

# the mode as the first argument too (sh -s agent after a pipe), nothing else (M7-04 finding 39)
case $#:${1:-} in
0:) ;;
1:full | 1:agent) OMEGACD_MODE=$1 ;;
*) die "usage: install.sh [full|agent] (other settings come from the environment, see its top)" ;;
esac
ask OMEGACD_MODE "Install (full: OmegaCD itself / agent: a Host's Agent)" full
case $OMEGACD_MODE in
full) install_compose ;;
agent) install_agent ;;
*) die "OMEGACD_MODE must be full or agent" ;;
esac
