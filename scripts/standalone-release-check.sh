#!/usr/bin/env bash
# Build a committed Core checkout and its exact source UI, without publishing.
set -euo pipefail
umask 022
root=$(git rev-parse --show-toplevel)
revision=$(git -C "$root" rev-parse HEAD)
unset COMPOSE_FILE COMPOSE_PROFILES COMPOSE_ENV_FILES COMPOSE_PATH_SEPARATOR
unset OCTOCONV_UI_IMAGE OPERATOR_CLIENT_IDS WORKSPACE_ORIGIN
export COMPOSE_PROJECT_NAME="octoconv-release-check-$(openssl rand -hex 10)"
export API_PORT=0 UI_PORT=0 FILES_PORT=${OCTOCONV_VERIFY_FILES_PORT:-28621}
export STANDALONE_SUBNET_PREFIX=${OCTOCONV_VERIFY_SUBNET:-10.196.220}
if [[ -n ${OCTOCONV_UI_REPO:-} ]]; then
    OCTOCONV_UI_REPO=$(cd "$OCTOCONV_UI_REPO" && pwd -P)
    export OCTOCONV_UI_REPO
fi
tmp=$(mktemp -d)
deploy="$tmp/core/deploy/standalone"
dc() { (cd "$deploy" && docker compose "$@"); }
cleanup() {
    local rc=$?
    if [[ -f "$deploy/.env" ]]; then
        if ! dc down --volumes --rmi local --timeout 20; then
            printf 'Cleanup failed. Preserved %s. Retry with\n' "$tmp" >&2
            printf 'cd %q && docker compose -p %q down --volumes --rmi local --timeout 20\n' \
                "$deploy" "$COMPOSE_PROJECT_NAME" >&2
            exit 1
        fi
    fi
    rm -rf "$tmp"
    if [[ "$rc" == 0 ]]; then
        printf '%s\n' "$report"
    fi
    exit "$rc"
}
trap cleanup EXIT
git clone --quiet --local --no-hardlinks --no-checkout "$root" "$tmp/core"
git -C "$tmp/core" checkout --quiet --detach "$revision"
cd "$tmp/core"
./octoconv install --profiles ui --timeout 600
grep -qx 'COMPOSE_FILE=compose.yaml:ui-source.yaml' "$deploy/.env"
# A second installation must preserve the original configuration and image.
cp "$deploy/.env" "$tmp/settings"
before=$(docker inspect --format '{{.Image}}' "$(dc ps -q ui)")
platform=$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$before")
[[ "$platform" =~ ^linux/(amd64|arm64)$ ]]
./octoconv install --timeout 600 | tee "$tmp/repeat"
cmp "$deploy/.env" "$tmp/settings"
grep -q 'Reusing local OctoConv UI from' "$tmp/repeat"
(cd "$deploy" && bash smoke.sh --ui) | tee "$tmp/smoke"
grep -qFx 'UI download matches verified storage bytes' "$tmp/smoke"
report=$(docker inspect "$(dc ps -q ui)" | python3 -c '
import json, re, sys
ui, = json.load(sys.stdin)
labels = ui["Config"]["Labels"]
revision = labels["org.opencontainers.image.revision"]
version = labels["org.opencontainers.image.version"]
tested = labels["io.octoconv.core.revision"]
if (ui["Image"] != sys.argv[2]
        or ui["Config"]["Image"] != "localhost/octoconv-ui:git-" + revision
        or labels["io.octoconv.ui-version"] != version
        or labels["io.octoconv.tested-core"] != tested
        or not re.fullmatch("[0-9a-f]{40}", revision)):
    sys.exit("UI provenance mismatch")
print(json.dumps(dict(core=sys.argv[1], ui=revision, version=version, tested_core=tested,
                      image_id=ui["Image"], platform=sys.argv[3]), sort_keys=True))
' "$revision" "$before" "$platform")
