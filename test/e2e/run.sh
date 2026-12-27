#!/usr/bin/env bash
# End-to-end tests: each script starts a throwaway OmegaCD (on 127.0.0.1:18080) against the local Docker engine,
# drives it through the CLI and API, and removes everything it created. Run them one at a time (make e2e).
#
# Needs: docker with compose, git, curl, python3, sops (keys from omegacd keygen: age-keygen 1.4 makes post-quantum
# ones); node and pnpm, and Playwright's Chromium for ui-toasts.sh, ui-screens.sh and load.sh (on the Mac
# PLAYWRIGHT_BROWSERS_PATH from nix's playwright-driver.browsers, Q486), Go for load.sh; readme-walkthrough.sh fetches
# this repository from GitHub; webhook.sh needs a running Forgejo (OMEGACD_E2E_FORGEJO, default forgejo-forgejo-1;
# start one with docker compose -f test/e2e/forgejo.yaml up -d) and skips without.
# systemd.sh installs the Agent's units and a user (Linux with systemd and passwordless sudo; skipped elsewhere).
# OMEGACD_BIN picks the binary (default bin/omegacd); name scripts to run only those: run.sh secrets adopt
set -u
cd "$(dirname "$0")"
# at debug, the most a log says: the scripts holding known secrets check that none of them is in it (Q62)
export OMEGACD_LOG_LEVEL=${OMEGACD_LOG_LEVEL:-debug}
scripts=("$@")
[ ${#scripts[@]} -gt 0 ] || scripts=(install-output admin-password sessions mounts compose-views secrets secrets-helper migrations child-rollback adopt import readme-walkthrough webhook source-server source-paths recovery payloads agent enrollment agent-sync agent-ops agent-self policy ownership chaos deploy-compose proxies https-modes old-database startup systemd ui-toasts ui-screens load)
failed=()
for s in "${scripts[@]}"; do
	out=$(bash "./${s%.sh}.sh" 2>&1)
	last=$(printf '%s\n' "$out" | tail -1)
	case $last in
	"ALL PASSED") printf '✓ %s\n' "$s" ;;
	SKIP*) printf '· %s: %s\n' "$s" "${last#SKIP  }" ;;
	*)
		printf '✗ %s\n' "$s"
		printf '%s\n' "$out" | sed 's/^/    /' # all of it: what a failing check prints is the cause
		failed+=("$s")
		;;
	esac
done
[ ${#failed[@]} -eq 0 ] || { echo "failed: ${failed[*]}"; exit 1; }
