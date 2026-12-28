#!/usr/bin/env bash
# End-to-end: the server, the Source Server and the Agent refusing to start on what they can't use (Q147): each exits
# with an Error line saying what is wrong and, where it can, what to do. The Agent with no engine to talk to starts and
# says so.
set -u
BIN=${OMEGACD_BIN:-$(cd "$(dirname "$0")/../.." && pwd)/bin/omegacd}
T=$(mktemp -d "${TMPDIR:-/tmp}/omegacd-e2eu.XXXX")
fail=0
check() { if eval "$2"; then echo "PASS  $1"; else echo "FAIL  $1"; fail=1; fi; }
cleanup() { kill $HOLD 2>/dev/null; wait $HOLD 2>/dev/null; rm -rf "$T"; }
trap cleanup EXIT

LIMIT=$(command -v timeout || command -v gtimeout) # macOS has neither by default: no limit there
# refuses NAME WANT ENV... -- ARGS: omegacd, started with ENV and ARGS, exits non-zero with WANT in an Error line; one
# that starts instead is stopped after a minute and fails (not a run waiting on it for ever)
refuses() {
  local name=$1 want=$2 envs=() out rc
  shift 2
  while [ $# -gt 0 ] && [ "$1" != -- ]; do envs+=("$1"); shift; done
  shift
  out=$(${LIMIT:+$LIMIT 60} env "${envs[@]}" "$BIN" "$@" 2>&1); rc=$?
  if [ $rc -ne 0 ] && printf '%s\n' "$out" | grep "level=ERROR" | grep -qF -- "$want"; then
    echo "PASS  $name"
  else
    echo "FAIL  $name (exit $rc)"; printf '%s\n' "$out" | tail -3 | sed 's/^/      /'; fail=1
  fi
}

"$BIN" keygen --out "$T/age.key" 2>/dev/null || { echo "FAIL  omegacd keygen"; exit 1; }
touch "$T/file"
# a port something else holds
python3 -c 'import socket,time; s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("127.0.0.1",18089)); s.listen(); time.sleep(600)' & HOLD=$!
sleep 0.5
data() { mktemp -d "$T/data.XXXX"; }
server() { echo OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA="$(data)" OMEGACD_AGE_KEY_FILE="$T/age.key"; }

# shellcheck disable=SC2046 # word splitting of server's assignments is the point
refuses "the server: a poll interval that isn't one" "OMEGACD_POLL_INTERVAL must be a duration" $(server) OMEGACD_POLL_INTERVAL=often --
refuses "the server: a Source Server address that isn't https://host:port" "want https://host:port" $(server) OMEGACD_SOURCE_SERVER=ftp://source --
d=$(data); echo "not age" > "$d/credentials.age"
refuses "the server: Git credentials it can't open" "its key?" OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA="$d" OMEGACD_AGE_KEY_FILE="$T/age.key" --
d=$(data); mkdir "$d/initial-admin-password"
refuses "the server: the first admin password it can't write (Q300)" "write the initial admin password" OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA="$d" OMEGACD_AGE_KEY_FILE="$T/age.key" --
refuses "the server: trusted proxies that aren't addresses" "invalid" $(server) OMEGACD_TRUSTED_PROXIES=everyone --
# a private CA served for omegacd login (Q499): refused unless it is the one caFingerprint names, said when served. A
# stand-in PEM: only its bytes' hash is compared (sha256 of "x")
printf -- '-----BEGIN CERTIFICATE-----\neA==\n-----END CERTIFICATE-----\n' > "$T/ca.pem"
CAFP=2D:71:16:42:B7:26:B0:44:01:62:7C:A9:FB:AC:32:F5:C8:53:0F:B1:90:3C:C4:DB:02:25:87:17:92:1A:48:81
refuses "the server: a CA file that isn't caFingerprint's (Q499)" "not controlPlane.caFingerprint's AA:BB" $(server) OMEGACD_CA_FILE="$T/ca.pem" OMEGACD_CA_FINGERPRINT=AA:BB --
env $(server) OMEGACD_CA_FILE="$T/ca.pem" OMEGACD_CA_FINGERPRINT=$CAFP "$BIN" > "$T/server.log" 2>&1 & pid=$!
for _ in $(seq 50); do grep -q "serving the private CA" "$T/server.log" && break; sleep 0.2; done
kill $pid; wait $pid
check "the server with its CA's file: served for omegacd login, said with its fingerprint (Q499)" \
  'grep -q "serving the private CA at /api/ca.pem.*fingerprint=$CAFP" "$T/server.log" || { cat "$T/server.log"; false; }'
# internal's ca.pem before Caddy made its CA: empty, no fingerprint yet; it starts, saying there is none to serve
: > "$T/empty.pem"
env $(server) OMEGACD_CA_FILE="$T/empty.pem" "$BIN" > "$T/server2.log" 2>&1 & pid=$!
for _ in $(seq 50); do grep -q "no private CA to serve yet" "$T/server2.log" && break; sleep 0.2; done
kill $pid; wait $pid
check "an empty CA file (Caddy's CA not made yet): it starts, saying so (Q499)" \
  'grep -q "no private CA to serve yet: controlPlane.caFile is empty" "$T/server2.log" || { cat "$T/server2.log"; false; }'
refuses "the server: its port taken" "address already in use" OMEGACD_ADDR=127.0.0.1:18089 OMEGACD_DATA="$(data)" OMEGACD_AGE_KEY_FILE="$T/age.key" --
cp "$T/age.key" "$T/open.key" && chmod 644 "$T/open.key"
refuses "the server: a Master Key others can read (C7)" "open.key is mode 0644: only its owner may read a key: chmod 600" \
  OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA="$(data)" OMEGACD_AGE_KEY_FILE="$T/open.key" --

refuses "the Source Server: no certificates" "omegacd source-certs makes them" OMEGACD_SOURCE_TLS_DIR="$T/none" OMEGACD_DATA="$(data)" -- source-server
"$BIN" source-certs --out "$T/tls" >/dev/null 2>&1
d=$(data); echo "not age" > "$d/credentials.age"
refuses "the Source Server: Git credentials it can't open" "its key?" OMEGACD_SOURCE_TLS_DIR="$T/tls" OMEGACD_DATA="$d" -- source-server
refuses "the Source Server: its port taken" "address already in use" OMEGACD_SOURCE_TLS_DIR="$T/tls" OMEGACD_DATA="$(data)" OMEGACD_SOURCE_ADDR=127.0.0.1:18089 -- source-server
d=$(data); cp "$T/age.key" "$d/source.key" && chmod 644 "$d/source.key"
refuses "the Source Server: its key others can read (C7)" "source.key is mode 0644: only its owner may read a key" OMEGACD_SOURCE_TLS_DIR="$T/tls" OMEGACD_DATA="$d" -- source-server

# the Agent, with an engine address nothing answers at: what is checked before it is asked fails first
agent() { echo DOCKER_HOST=tcp://127.0.0.1:1 OMEGACD_AGENT_STATE_DIR="$1" OMEGACD_AGENT_WORKDIR="$T/work"; }
refuses "the Agent: a state dir it can't create" "state dir: " $(agent "$T/file/state") --  agent
refuses "the Agent: a work dir it can't create" "work dir: " DOCKER_HOST=tcp://127.0.0.1:1 OMEGACD_AGENT_STATE_DIR="$T/s0" OMEGACD_AGENT_WORKDIR="$T/file/work" -- agent
mkdir -p "$T/s1" && echo "not a database" > "$T/s1/agent.db"
refuses "the Agent: a database that isn't one" "not a database" $(agent "$T/s1") -- agent
mkdir -p "$T/s2" && touch "$T/s2/cache"
refuses "the Agent: a cache it can't create" "cache" $(agent "$T/s2") -- agent
mkdir -p "$T/s3" && echo "not a key" > "$T/s3/host.key" && chmod 600 "$T/s3/host.key"
refuses "the Agent: a Host Key that isn't one" "host.key" $(agent "$T/s3") -- agent
mkdir -p "$T/s4" && env $(agent "$T/s4") "$BIN" agent rollback >/dev/null 2>&1 && chmod 644 "$T/s4/signing.key"
refuses "the Agent: a signing key others can read (Q77)" "chmod 600" $(agent "$T/s4") -- agent
mkdir -p "$T/sk" && cp "$T/age.key" "$T/sk/host.key" && chmod 644 "$T/sk/host.key"
refuses "the Agent: a Host Key others can read (C7)" "sk/host.key is mode 0644: only its owner may read a key: chmod 600" $(agent "$T/sk") -- agent
mkdir -p "$T/sw" && chmod 777 "$T/sw"
refuses "the Agent: a state dir others can write (C7)" "sw is mode 0777: others could replace its keys: chmod 700" $(agent "$T/sw") -- agent
mkdir -p "$T/s5" && env $(agent "$T/s5") "$BIN" agent rollback >/dev/null 2>&1
python3 -c 'import sqlite3,sys; d=sqlite3.connect(sys.argv[1]); d.execute("INSERT INTO apps (name, parent, revision, self_heal, prune, prune_volumes, updated_at) VALUES (\"web\", \"\", \"\", \"x\", 0, 0, 0)"); d.commit()' "$T/s5/agent.db"
refuses "the Agent: Applications it can't read" "s5/agent.db: sql: Scan error" $(agent "$T/s5") -- agent
refuses "the Agent: a CA file that isn't there" "OMEGACD_AGENT_CA_FILE" $(agent "$T/s6") OMEGACD_AGENT_CONTROL_PLANE=https://cp.example OMEGACD_AGENT_CA_FILE="$T/none.pem" -- agent

# no engine at the address: it starts all the same, says so, and stops when asked
env $(agent "$T/s7") "$BIN" agent > "$T/agent.log" 2>&1 & pid=$!
for _ in $(seq 50); do grep -q "omegacd agent running" "$T/agent.log" && break; sleep 0.2; done
kill $pid; wait $pid; rc=$?
check "the Agent without an engine to talk to says so, and runs" 'grep -q "level=WARN msg=\"no container engine reachable (DOCKER_HOST or the default socket)\"" "$T/agent.log" && grep -q "omegacd agent running" "$T/agent.log"'
check "and stops cleanly when asked, saying why (M7-04 finding 42)" \
  '[ $rc -eq 0 ] && grep -q "level=INFO msg=stopping reason=\"terminated signal received\"" "$T/agent.log"'
# stopped while it waits for an engine that doesn't answer (the held port): no warning about the engine, no start
env $(agent "$T/s8") DOCKER_HOST=tcp://127.0.0.1:18089 "$BIN" agent > "$T/agent2.log" 2>&1 & pid=$!
for _ in $(seq 50); do grep -q "dockerHost=tcp://127.0.0.1:18089" "$T/agent2.log" && break; sleep 0.2; done
sleep 0.5; kill $pid; wait $pid; rc=$?
check "stopped while waiting for its engine, it says so and stops, no engine warning (M7-04 finding 46, Q434)" \
  '[ $rc -eq 0 ] && grep -q "msg=stopping" "$T/agent2.log" && ! grep -qE "no container engine reachable|omegacd agent running" "$T/agent2.log"'

# omegacd.yaml (Q389–Q396): the settings file read, refused when others may read it, a key misspelt, an env file of before
unset XDG_CONFIG_HOME # the user's folder from HOME below (GitHub's runners set it, and it wins over HOME)
H=$T/home && mkdir -p "$H/.config/omegacd"
"$BIN" config example > "$T/example.yaml" 2>"$T/example.err"
check "config example prints the whole file, every key commented, setting nothing" \
  'grep -q "^  # pollInterval: 3m # " "$T/example.yaml" && ! grep -q "^  [a-zA-Z]*:" "$T/example.yaml" && [ ! -s "$T/example.err" ]'
"$BIN" config example --frobnicate > /dev/null 2>"$T/example.err"; rc=$?
check "config example: an unknown flag refused, with its usage" \
  '[ $rc -eq 1 ] && grep -q "^error: .*usage: omegacd config example" "$T/example.err"'
"$BIN" config example --set OMEGACD_POLL_INTERVAL=often > "$H/.config/omegacd/omegacd.yaml" 2>/dev/null
chmod 600 "$H/.config/omegacd/omegacd.yaml"
refuses "the server: its file's poll interval that isn't one, from the user's own file (Q389)" "OMEGACD_POLL_INTERVAL must be a duration" HOME="$H" $(server) --
out=$(HOME="$H" OMEGACD_POLL_INTERVAL=1m "$BIN" config show --section controlPlane 2>&1)
check "config show: the environment over the file (Q390, Q392)" 'echo "$out" | grep -q "pollInterval: *1m *# environment OMEGACD_POLL_INTERVAL"'
chmod 644 "$H/.config/omegacd/omegacd.yaml"
refuses "the Source Server: a settings file others may read (Q391)" "is mode 0644" HOME="$H" -- source-server
printf 'agent:\n  workdir: /w\n' > "$H/.config/omegacd/omegacd.yaml"; chmod 600 "$H/.config/omegacd/omegacd.yaml"
refuses "the Agent: a key misspelt, the nearest named (Q392)" "agent.workdir: no such setting; did you mean workDir?" HOME="$H" -- agent
rm "$H/.config/omegacd/omegacd.yaml" && touch "$H/.config/omegacd/agent.env"
refuses "the Agent: an env file of before, no longer read (Q395)" "agent.env is no longer read (Q395)" HOME="$H" -- agent

[ $fail -eq 0 ] && echo "ALL PASSED"
exit $fail
