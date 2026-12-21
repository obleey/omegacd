#!/usr/bin/env bash
# The engines the Agent's integration tests run against besides the local Docker (M2-06): rootless Docker and
# rootless Podman, each in a privileged container that sees ROOT at the same path, as an Agent's work dir must be.
#   test/engines.sh up ROOT    starts them (idempotent) and waits until they answer
#   test/engines.sh down       removes them
# They listen on 127.0.0.1:23750 (rootless Docker) and 127.0.0.1:23751 (rootless Podman), without TLS: tests only.
set -eu
case ${1:-} in
up)
  root=${2:?usage: test/engines.sh up ROOT}
  mkdir -p "$root"
  # Both engines run as uid 1000 inside their containers, while the tests write as the runner's user; a real rootless
  # Agent is its engine's own user. A default ACL lets uid 1000 use whatever the tests create under root, writing too
  # (a container writing into a bind mount): its named entry wins over a folder's "other" bits, so rx would leave
  # even a 0777 folder read-only to it where the runner's user isn't uid 1000 (CI)
  if [ "$(uname)" = Linux ]; then
    command -v setfacl >/dev/null || sudo apt-get -o DPkg::Lock::Timeout=300 install -y -q acl >/dev/null
    setfacl -m u:1000:rwx "$root" && setfacl -d -m u:1000:rwx "$root"
  fi
  # existing ones are reused, and started if a reboot stopped them
  docker start omegacd-it-rootless omegacd-it-podman >/dev/null 2>&1 || true
  docker container inspect omegacd-it-rootless >/dev/null 2>&1 ||
    docker run -d --name omegacd-it-rootless --privileged -p 127.0.0.1:23750:2375 -e DOCKER_TLS_CERTDIR= \
      -v "$root:$root" docker:29-dind-rootless >/dev/null
  # slirp4netns, not pasta, on every machine: in a container started by Docker, Debian 13's AppArmor profile for pasta
  # refuses Podman's signals to it (they carry Docker's runtime label, runc). Ubuntu's own Podman uses slirp4netns too;
  # pasta is tested natively, by Debian's own Podman (host-podman). Built once (the image cache survives cleanups)
  docker image inspect omegacd-test-podman >/dev/null 2>&1 || docker build -q -t omegacd-test-podman - >/dev/null <<'EOF'
FROM quay.io/podman/stable:v5
RUN dnf -y -q install slirp4netns && mkdir -p /etc/containers/containers.conf.d && \
  printf '[network]\ndefault_rootless_network_cmd = "slirp4netns"\n' > /etc/containers/containers.conf.d/slirp4netns.conf
USER podman
EOF
  docker container inspect omegacd-it-podman >/dev/null 2>&1 ||
    docker run -d --name omegacd-it-podman --privileged -p 127.0.0.1:23751:8888 \
      -v "$root:$root" omegacd-test-podman podman system service --time=0 tcp:0.0.0.0:8888 >/dev/null
  for port in 23750 23751; do
    for i in $(seq 120); do DOCKER_HOST=tcp://127.0.0.1:$port docker version >/dev/null 2>&1 && break; sleep 1; done
    DOCKER_HOST=tcp://127.0.0.1:$port docker version >/dev/null || {
      echo "engine on $port did not come up; its log:" >&2
      docker logs --tail 30 "$([ $port = 23750 ] && echo omegacd-it-rootless || echo omegacd-it-podman)" >&2
      exit 1
    }
  done
  # the tests' images, pulled once by this machine's engine (its cache survives cleanups) and copied into each engine in
  # a container: four engines pulling from Docker Hub on every run fail now and then on its token server
  for image in busybox busybox:1.36 busybox:1.37 busybox:1.38 nginx:alpine nginx:1.29-alpine; do
    docker image inspect "$image" >/dev/null 2>&1 || docker pull -q "$image" >/dev/null
    for port in 23750 23751; do
      DOCKER_HOST=tcp://127.0.0.1:$port docker image inspect "$image" >/dev/null 2>&1 ||
        docker save "$image" | DOCKER_HOST=tcp://127.0.0.1:$port docker load -q >/dev/null
    done
  done
  ;;
down) docker rm -f omegacd-it-rootless omegacd-it-podman >/dev/null 2>&1 || true ;;
*) echo "usage: test/engines.sh up ROOT | down" >&2; exit 2 ;;
esac
