#!/bin/sh
# OmegaCD installer (M6-01). Each GitHub Release has its own, which installs that release:
#
#   curl -fsSL https://github.com/obleey/omegacd/releases/latest/download/install.sh | sh
#
# full:  the Control Plane with its Source Server, with Docker Compose (Q233; Kubernetes after v0.2, Q276).
# agent: a Host's Agent (Q232): the .deb's systemd unit where apt is there, as the docker group's omegacd-agent with
#        rootful Docker or as you with rootless Docker or Podman (user unit, lingering); or in a container.
# Run it as the user whose container engine the Agent uses; it calls sudo only for what needs root (Q264).
#
# It asks for what it needs; for unattended installs set it instead (Q263):
#   OMEGACD_MODE                  full | agent
#   full:   OMEGACD_DIR (/opt/omegacd), OMEGACD_PORT (8080)
#   agent:  OMEGACD_AGENT_CONTROL_PLANE, OMEGACD_AGENT_INVITE   (Add Host fills both in)
#           OMEGACD_AGENT_INSTALL systemd (the default with apt) | container
#           OMEGACD_AGENT_ENGINE  docker | rootless-docker | podman (default: the first found, in that order)
#           container:            OMEGACD_AGENT_DIR (/opt/omegacd-agent; ~/omegacd-agent on a rootless engine), and
#                                 any of deploy/agent.yaml's settings (OMEGACD_AGENT_WORKDIR, OMEGACD_DOCKER_GID, …)
#   OMEGACD_VERSION, OMEGACD_IMAGE, OMEGACD_DOWNLOAD, OMEGACD_RAW: another version, image or place to fetch from
# Running it again upgrades to its version and keeps the keys and settings (Q267).
set -eu

RELEASE=@VERSION@ # the release workflow fills it in (Q266)
case ${OMEGACD_VERSION:-$RELEASE} in
@*) printf 'error: %s\n' "this is the development copy: use the install.sh of a release (https://github.com/obleey/omegacd/releases), or set OMEGACD_VERSION" >&2
	exit 1 ;;
esac
VERSION=${OMEGACD_VERSION:-$RELEASE}
DOWNLOAD=${OMEGACD_DOWNLOAD:-https://github.com/obleey/omegacd/releases/download/$VERSION}
RAW=${OMEGACD_RAW:-https://raw.githubusercontent.com/obleey/omegacd/$VERSION/deploy}
IMAGE=${OMEGACD_IMAGE:-ghcr.io/obleey/omegacd:${VERSION#v}}

say() { printf '%s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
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

fetch() { # url file
	if have curl; then curl -fsSL "$1" -o "$2"; elif have wget; then wget -qO "$2" "$1"; else die "need curl or wget"; fi
}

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

install_compose() {
	have docker || die "Docker is not installed (https://docs.docker.com/engine/install/)"
	docker compose version >/dev/null 2>&1 || die "the Docker Compose plugin is missing"
	docker info >/dev/null 2>&1 || die "cannot reach the Docker engine (running? permission for this user?)"

	ask OMEGACD_DIR "Install folder (compose.yaml, .env)" /opt/omegacd
	port=$(sed -n 's/^OMEGACD_PORT=//p' "$OMEGACD_DIR/.env" 2>/dev/null | tail -1) # a rerun's default: the port it has
	ask OMEGACD_PORT "Port for the web UI" "${port:-8080}"
	own "$OMEGACD_DIR"
	cd "$OMEGACD_DIR"
	fetch "$RAW/compose.yaml" compose.yaml
	# the Control Plane makes its Master Key at its first start, in the omegacd-keys volume, and keeps it (Q115); a rerun
	# sets the image and the port and keeps the rest of .env, such as OMEGACD_DOMAIN and COMPOSE_FILE (Q267); a webhook
	# secret is made once, never printed (Q371), so .env is the owner's alone
	(
		umask 077
		{
			[ ! -f .env ] || sed -e '/^OMEGACD_IMAGE=/d' -e '/^OMEGACD_PORT=/d' -e '/^OMEGACD_WEBHOOK_SECRET=$/d' .env
			echo "OMEGACD_IMAGE=$IMAGE"
			echo "OMEGACD_PORT=$OMEGACD_PORT"
			grep -qs '^OMEGACD_WEBHOOK_SECRET=.' .env || echo "OMEGACD_WEBHOOK_SECRET=$(od -An -tx1 -N32 /dev/urandom | tr -d ' \n')"
		} >.env.new
	) && chmod 0600 .env.new && mv .env.new .env
	# Git over SSH checks the Git host's key here, mounted into the Source Server (Q368); one already there is kept
	if [ ! -e known_hosts ]; then known_hosts >known_hosts.new && mv known_hosts.new known_hosts; fi
	docker compose up -d --pull missing

	say "Waiting for OmegaCD..."
	i=0
	until docker compose logs omegacd 2>&1 | grep -q "omegacd listening"; do
		i=$((i + 1))
		[ $i -lt 60 ] || die "OmegaCD did not start; see: cd $OMEGACD_DIR && docker compose logs omegacd"
		sleep 2
	done
	# the first password, until it is changed at the first login (Q300); none on a rerun after that
	pw=$(docker compose exec -T omegacd cat /data/initial-admin-password 2>/dev/null)

	say ""
	say "OmegaCD $VERSION is running. On this machine it listens on http://127.0.0.1:$OMEGACD_PORT"
	say "Everyone else reaches it through a TLS reverse proxy: put one in front before exposing it; deploy/proxy has Caddy, Traefik and nginx (README -> Reverse proxy)."
	if [ -n "$pw" ]; then say "Initial admin password: $pw   (log in as admin and change it; until then it is also in /data/initial-admin-password)"; fi
	say "Back up its Master Key (age.key in the omegacd-keys volume) apart from your backups."
	say "Its settings are in $OMEGACD_DIR/.env (README -> Configuration), the webhook secret too (OMEGACD_WEBHOOK_SECRET, README -> Webhooks)."
	say "Git over SSH: $OMEGACD_DIR/known_hosts holds the Git hosts' keys (GitHub, GitLab, Codeberg); add yours there (README -> Git access)."
	say "Next: open the UI and add a Host (Hosts -> Add Host), this machine too if Applications should run on it."
}

# --- agent mode

RT=${XDG_RUNTIME_DIR:-/run/user/$(id -u)}
# engines: the ones found, in the Agent's own order (Q103); root has no rootless engine
engines() {
	[ -S /var/run/docker.sock ] && printf 'docker '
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

# deb: the release's package for this machine, checked against the release's SHA256SUMS, installed or upgraded
deb() {
	arch=$(dpkg --print-architecture)
	name=omegacd_${VERSION}_linux_$arch.deb
	tmp=$(mktemp -d)
	trap 'rm -rf "$tmp"' EXIT
	fetch "$DOWNLOAD/$name" "$tmp/$name"
	fetch "$DOWNLOAD/SHA256SUMS" "$tmp/SHA256SUMS"
	(cd "$tmp" && grep " $name\$" SHA256SUMS | sha256sum -c - >/dev/null) || die "$name doesn't match the release's SHA256SUMS"
	chmod 0755 "$tmp" && chmod 0644 "$tmp/$name" # apt reads it as its own user
	say "Installing $name"
	asroot env DEBIAN_FRONTEND=noninteractive apt-get install -y -q "$tmp/$name" >/dev/null || die "apt could not install $name"
}

# settings FILE: the Agent's settings given, as an env file; nothing when none were given (a rerun keeps the file)
settings() {
	[ -n "${OMEGACD_AGENT_CONTROL_PLANE:-}" ] || return 0
	printf 'OMEGACD_AGENT_CONTROL_PLANE=%s\nOMEGACD_AGENT_INVITE=%s\n' "$OMEGACD_AGENT_CONTROL_PLANE" "${OMEGACD_AGENT_INVITE:-}"
}

# fingerprint CMD...: the Agent's key fingerprint from the log CMD prints, waited for
fingerprint() {
	i=0
	until fp=$("$@" 2>/dev/null | grep -o 'fingerprint=SHA256:[A-Za-z0-9+/]*' | tail -1 | cut -d= -f2) && [ -n "$fp" ]; do
		i=$((i + 1))
		[ $i -lt 30 ] || die "the Agent logged no fingerprint; see its log"
		sleep 1
	done
	say ""
	say "The Agent runs. Approve it in OmegaCD's UI (Hosts) if its fingerprint is: $fp"
}

agent_systemd() {
	have apt-get || die "no apt here: install the Agent in a container (OMEGACD_AGENT_INSTALL=container)"
	deb
	if [ "$ENGINE" = docker ]; then
		if [ -n "${OMEGACD_AGENT_CONTROL_PLANE:-}" ]; then
			settings | asroot install -m 0640 -g omegacd-agent /dev/stdin /etc/omegacd/agent.env
		fi
		asroot test -f /etc/omegacd/agent.env || die "no /etc/omegacd/agent.env: set OMEGACD_AGENT_CONTROL_PLANE and OMEGACD_AGENT_INVITE"
		asroot systemctl start omegacd-agent
		fingerprint asroot journalctl -u omegacd-agent -o cat -n 200
		return
	fi
	# a rootless engine: the package's user units, as this user, from boot without a login
	mkdir -p ~/.config/omegacd
	if [ -n "${OMEGACD_AGENT_CONTROL_PLANE:-}" ]; then
		(umask 077 && { settings; echo "DOCKER_HOST=unix://$(socket "$ENGINE")"; } >~/.config/omegacd/agent.env)
	fi
	[ -f ~/.config/omegacd/agent.env ] || die "no ~/.config/omegacd/agent.env: set OMEGACD_AGENT_CONTROL_PLANE and OMEGACD_AGENT_INVITE"
	loginctl enable-linger "$(id -un)" 2>/dev/null || sudo loginctl enable-linger "$(id -un)"
	if [ "$ENGINE" = podman ]; then
		# Self-Heal reads events from a file, and logs go to capped files (Q246); containers with restart: always come
		# back at boot, after the restore unit put their files back (Q59)
		mkdir -p ~/.config/containers/containers.conf.d
		cp /usr/share/omegacd/containers.conf.d/omegacd-agent.conf ~/.config/containers/containers.conf.d/
		systemctl --user stop podman.service 2>/dev/null || true
		systemctl --user enable --now podman.socket >/dev/null 2>&1
		systemctl --user enable podman-restart.service >/dev/null 2>&1
	fi
	systemctl --user daemon-reload
	systemctl --user enable omegacd-agent-restore.service >/dev/null 2>&1
	systemctl --user enable omegacd-agent.service >/dev/null 2>&1
	systemctl --user restart omegacd-agent.service
	fingerprint journalctl --user -u omegacd-agent -o cat -n 200
}

agent_container() {
	have docker || die "the docker command is missing"
	sock=$(socket "$ENGINE")
	export DOCKER_HOST="unix://$sock"
	docker compose version >/dev/null 2>&1 || die "the Docker Compose plugin is missing"
	if [ "$ENGINE" = docker ]; then
		ask OMEGACD_AGENT_DIR "Install folder (agent.yaml, .env)" /opt/omegacd-agent
		gid=${OMEGACD_DOCKER_GID:-$(stat -L -c %g "$sock")}
	else
		# Q252: rootless Docker's host network has a loopback of its own
		case $ENGINE:${OMEGACD_AGENT_CONTROL_PLANE:-} in
		rootless-docker:http://127.* | rootless-docker:http://localhost*)
			die "with rootless Docker the Agent's container can't reach $OMEGACD_AGENT_CONTROL_PLANE: give OmegaCD's https:// address, or install the Agent with systemd (OMEGACD_AGENT_INSTALL=systemd)" ;;
		esac
		ask OMEGACD_AGENT_DIR "Install folder (agent.yaml, .env)" "$HOME/omegacd-agent"
	fi
	own "$OMEGACD_AGENT_DIR"
	cd "$OMEGACD_AGENT_DIR"
	fetch "$RAW/agent.yaml" agent.yaml
	if [ -n "${OMEGACD_AGENT_CONTROL_PLANE:-}" ] || [ ! -f .env ]; then
		{
			settings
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
		} >.env.new
		(umask 077 && mv .env.new .env)
	else # a rerun: the new version's image, the rest kept
		sed "s#^OMEGACD_IMAGE=.*#OMEGACD_IMAGE=$IMAGE#" .env >.env.new && mv .env.new .env
	fi
	grep -q '^OMEGACD_AGENT_CONTROL_PLANE=' .env || die "set OMEGACD_AGENT_CONTROL_PLANE and OMEGACD_AGENT_INVITE"
	docker compose up -d --pull missing
	fingerprint docker compose logs agent
}

install_agent() {
	ask OMEGACD_AGENT_CONTROL_PLANE "OmegaCD's address, as this machine reaches it (Add Host shows it)" ""
	[ -z "$OMEGACD_AGENT_CONTROL_PLANE" ] || ask OMEGACD_AGENT_INVITE "Invite (from Add Host)" ""
	found=$(engines)
	[ -n "$found" ] || die "no container engine found: install Docker or Podman first (on Debian with its recommended packages, as apt does by default)"
	if [ -z "${OMEGACD_AGENT_ENGINE:-}" ]; then
		first=${found%% *}
		if [ "$found" != "$first " ]; then ask OMEGACD_AGENT_ENGINE "Engine for the Agent (${found% })" "$first"; fi
		ENGINE=${OMEGACD_AGENT_ENGINE:-$first}
	else
		ENGINE=$OMEGACD_AGENT_ENGINE
	fi
	case " $found" in *" $ENGINE "*) ;; *) die "engine $ENGINE not found here (found: ${found% })" ;; esac
	def=container
	have apt-get && def=systemd
	ask OMEGACD_AGENT_INSTALL "Install the Agent with (systemd / container)" "$def"
	say "Installing the Agent $VERSION for $ENGINE ($OMEGACD_AGENT_INSTALL)"
	case $OMEGACD_AGENT_INSTALL in
	systemd) agent_systemd ;;
	container) agent_container ;;
	*) die "OMEGACD_AGENT_INSTALL must be systemd or container" ;;
	esac
}

ask OMEGACD_MODE "Install (full: OmegaCD itself / agent: a Host's Agent)" full
case $OMEGACD_MODE in
full) install_compose ;;
agent) install_agent ;;
*) die "OMEGACD_MODE must be full or agent" ;;
esac
