#!/usr/bin/env bash
# Run from a Core checkout. Never adopt a user's Compose settings or volumes.
set -euo pipefail
umask 077
cd "$(dirname "$0")/.."
root=$PWD
tmp=$(mktemp -d "${TMPDIR:-/tmp}/oc-search.XXXXXXXX")
project="octoconv-search-$(openssl rand -hex 8)"
export STANDALONE_SUBNET_PREFIX="10.$((100 + RANDOM % 100)).$((1 + RANDOM % 250))"
export COMPOSE_PROFILES="" OPERATOR_CLIENT_IDS="" WORKSPACE_ORIGIN=""
export API_PORT FILES_PORT UI_PORT
read -r API_PORT FILES_PORT UI_PORT < <(python3 -I - <<'PY'
import socket
ports = [socket.socket() for _ in range(3)]
for port in ports:
    port.bind(('127.0.0.1', 0))
print(*(p.getsockname()[1] for p in ports))
PY
)
files=(-f "$root/deploy/standalone/compose.yaml")
dc() { docker compose --env-file /dev/null -p "$project" "${files[@]}" "$@"; }
cleanup() {
    local rc=$?
    if [[ "${SEARCH_SMOKE_KEEP:-0}" == 1 && "$rc" == 0 ]]; then
        echo "Kept disposable stack. Credentials in $tmp/client. Run bash $tmp/cleanup to remove."
    else
        dc down --volumes --rmi local --timeout 15 >"$tmp/down.log" 2>&1 || {
            echo "Cleanup failed for $project. Inspect $tmp/down.log." >&2
            exit 1
        }
        rm -rf "$tmp"
    fi
    exit "$rc"
}
trap cleanup EXIT
launch() {
    dc up --build -d --wait --wait-timeout 300 >"$tmp/launch.log" 2>&1 || {
        tail -12 "$tmp/launch.log" >&2
        return 1
    }
}
verify() { python3 -E -B scripts/search_smoke/verify.py "$tmp" "$1"; }
launch
dc exec -T core /bin/sh /launcher clients create library >"$tmp/client"
dc exec -T core /bin/sh /launcher clients create other >"$tmp/other"
verify default
OPERATOR_CLIENT_IDS=$(awk '/^client id:/ {print $NF}' "$tmp/client")
files+=(-f "$root/deploy/standalone/accounts.yaml" -f "$root/deploy/standalone/search.yaml")
launch
verify hashes
COMPOSE_PROFILES=cad-fingerprint
if [[ -n "${SEARCH_SMOKE_UI_IMAGE:-}" ]]; then
    export OCTOCONV_UI_IMAGE="$SEARCH_SMOKE_UI_IMAGE"
    COMPOSE_PROFILES=ui,cad-fingerprint
fi
launch
dc exec -T cad-fingerprint /opt/venv/bin/python -IB - <scripts/search_smoke/solids.py >/dev/null
dc cp cad-fingerprint:/tmp/solids/. "$tmp/"
dc exec -T cad-fingerprint cat /identity/manifest.json |
    cmp - cmd/standalone/manifests/manifest-cad-fingerprint.json
verify geometry
dc stop search
verify outage
dc start --wait --wait-timeout 90 search
verify recovery
for service in search search-db; do
    test "$(docker inspect --format '{{len .HostConfig.PortBindings}}' "$(dc ps -q "$service")")" = 0
done
dc exec -T search cat /run/search/token >"$tmp/token"
dc exec -T search cat /run/database/password >"$tmp/password"
dc logs --no-color >"$tmp/logs"
verify logs
if [[ "${SEARCH_SMOKE_KEEP:-0}" == 1 ]]; then
    echo "API http://127.0.0.1:$API_PORT"
    if [[ -n "${SEARCH_SMOKE_UI_IMAGE:-}" ]]; then echo "UI http://127.0.0.1:$UI_PORT"; fi
    {
        printf 'set -eu\nexport COMPOSE_PROFILES=%q\n' "$COMPOSE_PROFILES"
        printf '%q ' docker compose --env-file /dev/null -p "$project" "${files[@]}" down --volumes --rmi local
        printf '\nrm -rf %q\n' "$tmp"
    } >"$tmp/cleanup"
fi
