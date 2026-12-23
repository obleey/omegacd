#!/usr/bin/env bash
# Runs the whole test suite (make test-all) on the Linux Hosts OmegaCD supports (Q61): Ubuntu 24.04 and Debian 13,
# amd64 and arm64, each a Hetzner server with the same tests and engines; the gate before every push.
#   test/linux.sh [--reboot] [--only "CMD"] [TARGET...]   (default: all at once; each one's log in $TMPDIR)
# The servers come from ../omegacd-testinfra (OMEGACD_TESTINFRA): OpenTofu creates them, Ansible sets them up (Docker,
# Compose, Podman, Go, sops, the test user omegacd); `make up`, `make ip` (after this Mac's address changed) and
# `make down` there. This script copies the repository to each one (rsync, ~/omegacd) and runs the suite there.
# --only runs CMD (in the repository) instead of the whole suite: to rerun the part that failed, on the target it
# failed on, while fixing. Before a push, the whole suite on every target. The whole suite ends with a real reboot of
# the server (the Agent's systemd units, Q249); --reboot adds it after CMD too (make gate).
# A target that fails is stopped (and cleaned) at its first failure; the others go on. Each run cleans up before and
# after itself: everything but Forgejo and the image cache. The suite runs on the server apart from the ssh session
# (detached): a dropped connection reconnects and the run goes on.
set -eu
repo=$(cd "$(dirname "$0")/.." && pwd)
infra=${OMEGACD_TESTINFRA:-$(dirname "$repo")/omegacd-testinfra}
all="ubuntu2404-amd64 ubuntu2404-arm64 debian13-amd64 debian13-arm64"
engines="rootful rootless podman host-podman"

# on TARGET COMMAND...: runs a command on the target's server as the test user; asroot as root. Each word is quoted for
# the remote shell, so a command arrives as written
on() { local t=$1; shift; ssh -F "$infra/ssh_config" -o ServerAliveInterval=30 "omegacd-test-$t" "$(printf '%q ' "$@")"; }
asroot() { local t=$1; shift; ssh -F "$infra/ssh_config" -o ServerAliveInterval=30 -l root "omegacd-test-$t" "$(printf '%q ' "$@")"; }

# stop ends any test run on the target, one aborted or left over, and clears what tests leave in the engines: every
# Compose project but Forgejo's, the remote-Host tests' docker:dind containers, the rootless engines (recreated fresh by
# engines.sh), unused networks and volumes, the tests' temp dirs, the containers of the user's own Podman and rootless
# Docker, the systemd test's units and user (before every run, and after it, passed or failed). Kept: Forgejo and the image cache. The pkill patterns are bracketed so they don't match this command itself.
stop() {
  asroot "$1" bash -c '
    pkill -x make; pkill -f "[t]est/e2e/run.sh"; pkill -f "[t]est/e2e/systemd.sh"; pkill -f "^/usr/local/go/bin/[g]o (test|vet|build)"
    pkill -f "[.]test -test[.]" # the compiled test binaries go test runs: they outlive go test itself
    pkill -f "bin/[o]megacd-(arm64|amd64)"; pkill -f "omegacd/bin/[o]megacd"; sleep 1
    for id in $(docker ps -aq --filter label=com.docker.compose.project); do
      [ "$(docker inspect -f "{{index .Config.Labels \"com.docker.compose.project\"}}" "$id")" = forgejo ] || docker rm -f "$id"
    done
    docker ps -aq --filter ancestor=docker:29-dind | xargs -r docker rm -f
    docker rm -f omegacd-it-rootless omegacd-it-podman
    docker network prune -f --filter "label!=com.docker.compose.project=forgejo" # a stopped Forgejo keeps its network
    docker volume ls -q | grep -v "^forgejo_" | xargs -r docker volume rm -f
    rm -rf /tmp/omegacd-engines /tmp/omegacd-e2e* /tmp/Test* /tmp/agent-it-*
    true' >/dev/null 2>&1
  on "$1" bash -c 'export XDG_RUNTIME_DIR=/run/user/$(id -u); podman rm -af; podman volume prune -f; podman network prune -f
    DOCKER_HOST=unix://$XDG_RUNTIME_DIR/docker.sock docker ps -aq | xargs -r env DOCKER_HOST=unix://$XDG_RUNTIME_DIR/docker.sock docker rm -f
    ! grep -qs "REBOOT\" = clean" ~/omegacd/test/e2e/systemd.sh || OMEGACD_E2E_REBOOT=clean bash ~/omegacd/test/e2e/systemd.sh; true' >/dev/null 2>&1
}

run() {
  local t=$1
  if ! grep -qx "Host omegacd-test-$t" "$infra/ssh_config" 2>/dev/null; then
    echo "no server omegacd-test-$t: make up in $infra" >&2; return 1
  fi
  on "$t" true 2>/dev/null || { echo "can't reach omegacd-test-$t: make ip in $infra (this Mac's address changed?)" >&2; return 1; }
  tools "$t" || return 1
  stop "$t"
  # the repository as it is here, built web UI included; not node_modules, binaries, or what tests left
  rsync -a --delete --exclude /web/node_modules/ --exclude /bin/ --exclude /cover/ -e "ssh -F $infra/ssh_config" "$repo/" "omegacd-test-$t:omegacd/"
  local cmd="make test-all ENGINES='$engines'"
  [ -n "$only" ] && cmd=$only
  echo "=== $t: $cmd"
  # a login shell: Go on the PATH; TMPDIR on the server's disk; the user's runtime dir for its rootless Podman
  detached "$t" "export TMPDIR=/tmp XDG_RUNTIME_DIR=/run/user/\$(id -u) ENGINES='$engines'; cd ~/omegacd && $cmd" || return 1
  [ -z "$reboot" ] || reboot "$t"
}

# tools TARGET: the server's Go, pnpm and Chromium are the ones go.mod and web/package.json name now. Ansible installs
# them from the repository as it was at make configure, so a bump since (Renovate's) would fail the run an hour in
tools() {
  local t=$1 bad
  bad=$(on "$t" bash -lc '[ "$(go env GOVERSION 2>&1)" = "go$1" ] || echo "Go: $(go env GOVERSION 2>&1), go.mod: go$1"
    [ "$(pnpm --version 2>&1)" = "$2" ] || echo "pnpm: $(pnpm --version 2>&1), web/package.json: $2"
    case $3 in "" | *[!0-9.]*) echo "Playwright: \"$3\" in web/package.json, not an exact version"; exit 0 ;; esac
    d=$(npx -y "playwright@$3" install --dry-run chromium 2>&1 | sed -n "s/.*Install location: *//p")
    [ -n "$d" ] || echo "Playwright $3: no install locations from npx"
    for p in $d; do [ -d "$p" ] || echo "Playwright $3: no $p"; done' _ \
    "$(sed -n 's/^go //p' "$repo/go.mod")" \
    "$(sed -n 's/.*"packageManager": "pnpm@\([^"+]*\)[^"]*".*/\1/p' "$repo/web/package.json")" \
    "$(sed -n 's/.*"@playwright\/test": "\([^"]*\)".*/\1/p' "$repo/web/package.json")" 2>&1) || bad="$bad${bad:+
}can't check its tools"
  [ -z "$bad" ] && return 0
  echo "=== $t: set up for another version of this repository: make configure in $infra" >&2
  echo "$bad" | sed 's/^/  /' >&2
  return 1
}

# reach TARGET: waits for the target's ssh however long it takes, saying so every 10 minutes (Ctrl-C stops it): the run
# on the server goes on while this Mac sleeps or its network is down, so a lost connection is never a failure (Q453)
reach() { local n=0; until on "$1" true 2>/dev/null; do sleep 10; n=$((n + 1)); [ $((n % 60)) -ne 0 ] || echo "=== $1: still no connection, waiting"; done; }

# detached TARGET CMD: runs CMD (in a login shell) on the server apart from this ssh session, and follows its output
# here. A dropped connection (this Mac's network) doesn't end the run: it reconnects and goes on from the last byte it
# got. ~/omegacd-run.rc holds the run's exit code once it has ended; stop's pkill ends it like any other run.
detached() {
  local t=$1 got=$logs/omegacd-test-$1.got rc s
  : >"$got"
  on "$t" bash -c 'cd ~ && rm -f omegacd-run.log omegacd-run.rc
    setsid nohup bash -c '\''bash -lc "$1" >~/omegacd-run.log 2>&1; echo $? >~/omegacd-run.rc'\'' _ "$1" </dev/null >/dev/null 2>&1 &
    echo $! >omegacd-run.pid' _ "$2" || return 1
  while :; do
    on "$t" bash -c 'cd ~; tail -c +$(($1 + 1)) -F omegacd-run.log 2>/dev/null & p=$!
      while [ ! -f omegacd-run.rc ] && kill -0 "$(cat omegacd-run.pid)" 2>/dev/null; do sleep 2; done; sleep 2; kill $p' \
      _ "$(wc -c <"$got")" | tee -a "$got"
    # 0: it has ended (its exit code); 10: still running, only the connection dropped; 11: it died; 255: no connection
    s=0 rc=$(on "$t" bash -c 'cd ~; [ -f omegacd-run.rc ] && { cat omegacd-run.rc; exit 0; }
      kill -0 "$(cat omegacd-run.pid)" 2>/dev/null && exit 10; exit 11' 2>/dev/null) || s=$?
    case $s in
    0) break ;;
    10) echo "=== $t: reconnected"; continue ;;
    11) echo "=== $t: the run ended without an exit code"; return 1 ;;
    esac
    echo "=== $t: lost the connection, reconnecting"
    reach "$t"
  done
  rm -f "$got"
  return "$rc"
}

# After the suite, one real reboot (Q249): the system unit and the rootless Docker user unit, an app each, must come
# back with their files before the engines start them, which only a boot shows (systemd.sh simulates it in the suite).
# With the binary the suite built: rsync leaves bin/ alone, so no bin/omegacd on a new server.
reboot() {
  local t=$1 e2e="export TMPDIR=/tmp XDG_RUNTIME_DIR=/run/user/\$(id -u) OMEGACD_BIN=~/omegacd/bin/omegacd-\$(go env GOARCH); cd ~/omegacd && OMEGACD_E2E_REBOOT"
  echo "=== $t: a real reboot"
  detached "$t" "$e2e=setup bash test/e2e/systemd.sh" || return 1
  asroot "$t" systemctl reboot || true # the connection drops
  sleep 20
  reach "$t"
  detached "$t" "$e2e=check bash test/e2e/systemd.sh"
}

only="" reboot=1 # the whole suite ends with a real reboot; a command of --only doesn't, unless --reboot
while [ $# -gt 0 ]; do
  case $1 in
  --only) only=${2:?--only needs a command}; [ "$reboot" = forced ] || reboot=""; shift 2 ;;
  --reboot) reboot=forced; shift ;;
  *) break ;;
  esac
done
targets=${*:-$all}
for t in $targets; do
  case " $all " in *" $t "*) ;; *) echo "unknown target $t; targets: $all" >&2; exit 2 ;; esac
done
# the servers test the UI built here: one older than its sources tests code that isn't in the checkout
stale=$(find "$repo/web/src" "$repo/web/static" "$repo/web/package.json" "$repo/web/pnpm-lock.yaml" \
  "$repo/web/vite.config.ts" "$repo/web/tsconfig.json" \
  -newer "$repo/web/build/index.html" -type f 2>/dev/null | head -1)
[ -f "$repo/web/build/index.html" ] && [ -z "$stale" ] ||
  { echo "web/build is missing or older than its sources${stale:+ (${stale#"$repo/"})}: make web first" >&2; exit 2; }
logs=${TMPDIR:-/tmp}
# A monitor, not a wait: every few seconds it reads each running target's log; a target's first failure (a test, a
# package, an e2e script, make) stops that target at once, inside its machine too, and the others go on.
failed='^--- FAIL|^FAIL|^✗ |^make: \*\*\*'
running=() queue=($targets)
# a new file each run: processes left from an aborted one keep writing to the old one, not into this run's log
launch() { rm -f "$logs/omegacd-test-$1.log"; { trap - INT TERM; run "$1"; } > "$logs/omegacd-test-$1.log" 2>&1 & running+=("$1:$!"); }
fill() { while [ ${#queue[@]} -gt 0 ]; do launch "${queue[0]}"; queue=("${queue[@]:1}"); done; }
failures=()
fail() { # target $1 (pid $2) failed: it stops, the others go on
  echo "=== $1: FAILED (log: $logs/omegacd-test-$1.log): $3"
  kill "$2" 2>/dev/null || true # it may have ended by itself already (make stops after a failed step)
  wait "$2" 2>/dev/null || true
  stop "$1"
  failures+=("$1")
}
# Ctrl-C stops the servers' work too, not only the ssh sessions that started it (kill: Ctrl-C may have ended them)
trap 'echo "=== interrupted: stopping ${running[*]+${running[*]%%:*}}"; for e in ${running[@]+"${running[@]}"}; do kill "${e#*:}" 2>/dev/null || true; stop "${e%%:*}" & done; wait; exit 130' INT TERM
fill
while [ ${#running[@]} -gt 0 ]; do
  sleep 5
  still=()
  for e in "${running[@]}"; do
    t=${e%%:*} pid=${e#*:} log=$logs/omegacd-test-${e%%:*}.log
    if hit=$(grep -aE -m1 "$failed" "$log"); then fail "$t" "$pid" "$hit"; continue; fi
    if kill -0 "$pid" 2>/dev/null; then still+=("$e"); continue; fi
    if wait "$pid"; then echo "=== $t: passed (log: $log)"; stop "$t"; else fail "$t" "$pid" "exited with $?"; fi
  done
  running=(${still[@]+"${still[@]}"}) # empty-safe under set -u in macOS's bash 3.2 too
  fill
done
[ ${#failures[@]} -eq 0 ] || { echo "=== failed: ${failures[*]}; fix with --only, then the whole suite again before a push"; exit 1; }
