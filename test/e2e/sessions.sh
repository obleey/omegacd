#!/usr/bin/env bash
# End-to-end: UI sessions (M7-13, Q429, Q430) on a real server with short limits (3 s idle, 8 s at most): the UI's
# polling alone doesn't keep a session, a user's requests (X-Omegacd-Active) do, never past its maximum; an API token
# isn't affected, and its stream ends once it is deleted; limits that aren't durations are refused at the start.
set -u # shellcheck disable=SC2034 # check reads out and rc through eval
BIN=${OMEGACD_BIN:-$(cd "$(dirname "$0")/../.." && pwd)/bin/omegacd}
. "$(dirname "$0")/admin.sh"
T=$(mktemp -d "${TMPDIR:-/tmp}/omegacd-e2es.XXXX")
API=http://127.0.0.1:18080/api
fail=0
check() { if eval "$2"; then echo "PASS  $1"; else echo "FAIL  $1"; fail=1; fi; }
mkdir -p "$T/data" && "$BIN" keygen --out "$T/age.key" 2>/dev/null || { echo "FAIL  omegacd keygen"; exit 1; }

LIMIT=$(command -v timeout || command -v gtimeout) # macOS has neither: a refusal ends by itself
out=$(OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA=$T/data OMEGACD_AGE_KEY_FILE=$T/age.key OMEGACD_SESSION_IDLE=0 ${LIMIT:+$LIMIT 20} "$BIN" 2>&1); rc=$?
check "a session limit that isn't a duration above 0 is refused at the start, saying so" \
  '[ $rc -ne 0 ] && echo "$out" | grep -q "OMEGACD_SESSION_IDLE must be a duration above 0"'
out=$(OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA=$T/data OMEGACD_AGE_KEY_FILE=$T/age.key OMEGACD_SESSION_MAX=soon ${LIMIT:+$LIMIT 20} "$BIN" 2>&1); rc=$?
check "and so is a maximum that isn't one" '[ $rc -ne 0 ] && echo "$out" | grep -q "OMEGACD_SESSION_MAX must be a duration above 0"'

OMEGACD_ADDR=127.0.0.1:18080 OMEGACD_DATA=$T/data OMEGACD_AGE_KEY_FILE=$T/age.key OMEGACD_SESSION_IDLE=3s OMEGACD_SESSION_MAX=8s \
  "$BIN" > "$T/server.log" 2>&1 &
SRV=$!
trap 'kill $SRV 2>/dev/null; wait $SRV 2>/dev/null; rm -rf "$T"' EXIT
for _ in $(seq 50); do curl -sf $API/version >/dev/null && break; sleep 0.2; done
admin_login "$API" "$T/data"
get() { curl -s -o /dev/null -w '%{http_code}' -b "$T/j" "$@" $API/apps; } # [HEADER...]: as the UI asks
login() { curl -sf -c "$T/j" -H 'Content-Type: application/json' -d "{\"username\":\"admin\",\"password\":\"$ADMIN_PW\"}" $API/auth/login >/dev/null; }

# polling alone, a request a second without the header: the session ends 3 s after the login all the same
login
codes=""; for _ in 1 2 3 4 5; do codes="$codes$(get) "; sleep 1; done
check "the UI's polling alone doesn't keep a session: it ends after sessionIdle (Q429)" '[ "${codes%% *}" = 200 ] && [ "$(get)" = 401 ]'

# a user's requests keep it going, past sessionIdle, until sessionMax
login; t0=$(date +%s)
codes=""; for _ in 1 2 3 4 5 6; do codes="$codes$(get -H 'X-Omegacd-Active: 1') "; sleep 1; done
check "a user's requests keep the session past sessionIdle (Q429)" '[ "$codes" = "200 200 200 200 200 200 " ]'
while [ $(( $(date +%s) - t0 )) -lt 9 ]; do get -H 'X-Omegacd-Active: 1' >/dev/null; sleep 1; done
check "and it ends at sessionMax after its login, active or not (Q430)" '[ "$(get -H "X-Omegacd-Active: 1")" = 401 ]'
check "an API token isn't affected" '[ "$(curl -s -o /dev/null -w "%{http_code}" -H "Authorization: Bearer $OMEGACD_TOKEN" $API/apps)" = 200 ]'
# Q572: a stream opened by an API token ends once the token is deleted, checked as a session's (every 15 s)
tok=$(curl -sf -H "Authorization: Bearer $OMEGACD_TOKEN" -H 'Content-Type: application/json' -d '{"name":"stream"}' $API/settings/tokens)
curl -sN -H "Authorization: Bearer $(echo "$tok" | python3 -c 'import json,sys; print(json.load(sys.stdin)["plaintext"])')" \
  $API/events > "$T/events" 2>/dev/null &
EV=$!
sleep 1
curl -sf -o /dev/null -X DELETE -H "Authorization: Bearer $OMEGACD_TOKEN" \
  $API/settings/tokens/"$(echo "$tok" | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"]["id"])')"
for _ in $(seq 25); do kill -0 $EV 2>/dev/null || break; sleep 1; done
check "a stream opened by an API token ends once the token is deleted (Q572)" \
  '! kill -0 $EV 2>/dev/null && grep -q "^: connected" "$T/events" && grep -q "stream ended: its session or API token is no longer valid" "$T/server.log"'
kill $EV 2>/dev/null; wait $EV 2>/dev/null
check "a route's parameters don't change who may call it" \
  '[ "$(curl -s --path-as-is -o /dev/null -w "%{http_code}" -X PUT -d "{}" "$API/settings/encryption-keys/x%2F..%2F..%2F..%2F..")" = 401 ]'
hdr=$(curl -s -D - -o /dev/null "${API%/api}/")
check "the UI isn't to be framed or sniffed" \
  'echo "$hdr" | grep -qi "^x-content-type-options: nosniff" && echo "$hdr" | grep -qi "^content-security-policy: frame-ancestors .none."'
burst=()
for _ in $(seq 20); do
  curl -s -o /dev/null -w '%{http_code}\n' -H 'Content-Type: application/json' -d '{"username":"admin","password":"wrong"}' $API/auth/login >> "$T/burst" &
  burst+=($!)
done
wait "${burst[@]}" # only the logins: the server runs in the background too
check "20 wrong logins at once get one guess past the backoff" '[ "$(grep -c 401 "$T/burst")" = 1 ] && [ "$(grep -c 429 "$T/burst")" = 19 ]'
check "no password or token in the log (Q62)" '! grep -qF -e "$ADMIN_PW" -e "$OMEGACD_TOKEN" "$T/server.log"'

[ $fail -eq 0 ] && echo "ALL PASSED" || tail -20 "$T/server.log"
exit $fail
