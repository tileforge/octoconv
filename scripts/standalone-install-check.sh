#!/usr/bin/env bash
# Run only on a disposable Docker host. Never target a real deployment.
set -euo pipefail
umask 022
root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
upstream="$tmp/upstream"
app="$tmp/octoconv"
recovery="$tmp/recovery"
unset COMPOSE_PROFILES COMPOSE_FILE COMPOSE_ENV_FILES OPERATOR_CLIENT_IDS OCTOCONV_UI_IMAGE
suffix=$(openssl rand -hex 8)
export COMPOSE_PROJECT_NAME="octoconv-test-$suffix"
export API_PORT=28671 FILES_PORT=28672 STANDALONE_SUBNET_PREFIX=10.231.251
dc() { (cd "$app/deploy/standalone" && docker compose "$@"); }
cleanup() {
    local rc=$?
    if [[ -f "$app/deploy/standalone/compose.yaml" ]]; then
        dc down --volumes --timeout 15 || rc=1
    fi
    if [[ -f "$recovery/deploy/standalone/.env" ]]; then
        (cd "$recovery/deploy/standalone" && COMPOSE_PROJECT_NAME="octoconv-recovery-$suffix" docker compose down --volumes --timeout 15) || rc=1
    fi
    rm -rf "$tmp"
    exit "$rc"
}
trap cleanup EXIT

# Validate the actual source overlay without needing private Git access
# on public pull requests. The installer tests exercise the archive build.
(
    cd "$root/deploy/standalone"
    docker compose --env-file /dev/null -f compose.yaml -f ui-source.yaml --profile ui config --format json |
        python3 -c '
import json, re, sys
services = json.load(sys.stdin)["services"]
probe = services["postgres"]["healthcheck"]["test"]
assert probe[:4] == ["CMD", "pg_isready", "-h", "127.0.0.1"]
assert services["configure"]["depends_on"]["postgres"]["condition"] == "service_healthy"
ui = services["ui"]
assert ui["labels"]["io.octoconv.ui-source"] == "true"
assert not ui["labels"].get("io.octoconv.ui-image-override")
assert re.fullmatch(r"localhost/octoconv-ui:git-[0-9a-f]{40}", ui["image"])
assert re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", ui["labels"]["io.octoconv.ui-version"])
assert re.fullmatch(r"[0-9a-f]{40}", ui["labels"]["io.octoconv.tested-core"])
assert ui["pull_policy"] == "never" and "build" not in ui
assert set(ui["networks"]) == {"public"}
trust, = ui["volumes"]
assert trust["source"] == "ui-ca" and trust["target"] == "/etc/octoconv/trust" and trust["read_only"]
assert ui["ports"][0]["host_ip"] == "127.0.0.1"
'
)

# Grafana and Prometheus may start before Core. Docker must not give
# either one the private address Core uses for the metrics listener.
(
    cd "$root/deploy/standalone"
    docker compose --env-file /dev/null -f compose.yaml -f ui-source.yaml -f benchmark.yaml --profile ui config --format json |
        python3 -c '
import ipaddress, json, sys
cfg = json.load(sys.stdin)
core = cfg["services"]["core"]
ip = ipaddress.ip_address(core["networks"]["monitor"]["ipv4_address"])
network = cfg["networks"]["monitor"]
pool, = network["ipam"]["config"]
assert network["internal"] and ip in ipaddress.ip_network(pool["subnet"])
assert ip not in ipaddress.ip_network(pool["ip_range"])
assert core["environment"]["METRICS_ADDR"] == f"{ip}:9090"
'
)

# The public repository won't contain a PR until it merges. Serve that exact
# tree as a local Git origin and produce the next revision there as well.
mkdir "$upstream"
git -C "$root" archive HEAD | tar -xf - -C "$upstream"
git -C "$upstream" init --quiet -b main
git -C "$upstream" config user.email test@example.invalid
git -C "$upstream" config user.name "Standalone CI"
git -C "$upstream" add -f .
git -C "$upstream" commit -qm "test(deploy): prepare installation fixture"
export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.file://$upstream.insteadOf"
export GIT_CONFIG_VALUE_0=https://github.com/tileforge/octoconv.git
cd "$tmp"
python3 -I - install --profiles imagepdf < "$upstream/octoconv"
cd "$app"
./octoconv status
umask 077
env_file=deploy/standalone/.env
grep -qx 'COMPOSE_PROFILES=imagepdf' "$env_file"
printf '\n# Local settings must survive an upgrade\n' >> "$env_file"
cp "$env_file" "$tmp/settings"
dc exec -T core cat /identity/ca.crt > "$tmp/ca.crt"
dc exec -T core cat /identity/archive.id > "$tmp/archive.id"
# Exercise the same stdin-only client tool the browser installer invokes.
# The workflow uses the public API-only deployment without a UI checkout.
operator=$(python3 -c 'import uuid; print(uuid.uuid4())')
first_admin() {
    python3 -c 'import json, secrets; print(json.dumps({"login":"setup.admin","password":secrets.token_urlsafe(24)}))' |
        dc exec -T -e OPERATOR_CLIENT_IDS="$operator" -e WORKSPACE_ORIGIN=http://127.0.0.1:8080 \
            core /bin/sh /launcher clients init-admin
}
first_admin
if first_admin 2>"$tmp/duplicate"; then
    echo 'Repeated first-admin creation succeeded' >&2
    exit 1
fi
grep -q 'initial setup refused' "$tmp/duplicate"
# A lost host response can be retried only for the original operator.
resume=$(python3 -c 'import json,secrets,sys
print(json.dumps({"login":"retry.admin","password":secrets.token_urlsafe(24),"resume_id":sys.argv[1]}))' "$operator" |
    dc exec -T -e OPERATOR_CLIENT_IDS="$operator" -e WORKSPACE_ORIGIN=http://127.0.0.1:8080 \
        core /bin/sh /launcher clients init-admin)
test "$resume" = already-created
test "$(dc exec -T postgres psql -U octo -d octo_db -Atc "
    SELECT count(*) FROM clients c JOIN workspace_users u ON c.id=u.client_id
    WHERE c.id='$operator' AND c.operator_protected AND c.api_key_hash IS NULL
        AND c.api_key_hash_secondary IS NULL AND u.login='setup.admin' AND u.role='admin' AND u.enabled")" = 1
dc exec -T core /bin/sh /launcher clients create persistence-check > "$tmp/client"
awk '/^api key / {print "Authorization: ApiKey "$NF}' "$tmp/client" > "$tmp/header"
test -s "$tmp/header"
base="http://127.0.0.1:$API_PORT"
api() { curl --fail --silent --show-error --noproxy '*' --max-time 15 -H "@$tmp/header" "$@"; }
printf 'persist me' > "$tmp/first.txt"
printf 'test' > "$tmp/second.txt"
api -F operation=archive -F target=zip -F "file=@$tmp/first.txt" -F "file=@$tmp/second.txt" \
    "$base/v1/jobs" > "$tmp/created"
job=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["job_id"])' < "$tmp/created")
for _ in {1..60}; do
    api "$base/v1/jobs/$job" > "$tmp/result"
    state=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["status"])' < "$tmp/result")
    [[ "$state" == "done" ]] && break
    sleep 1
done
test "$state" = "done"

# A second install must reuse the first identities and configuration.
./octoconv install
dc exec -T core octoconv worker disable archive
before=$(dc ps -q core)
printf '\nLABEL io.octoconv.test=updated\n' >> "$upstream/deploy/standalone/Dockerfile"
git -C "$upstream" commit -qam "test(deploy): change Core image for the upgrade"
./octoconv update
test "$(git rev-parse HEAD)" = "$(git -C "$upstream" rev-parse HEAD)"
test "$before" != "$(dc ps -q core)"
cmp "$env_file" "$tmp/settings"
dc exec -T core cat /identity/ca.crt | cmp - "$tmp/ca.crt"
dc exec -T core cat /identity/archive.id | cmp - "$tmp/archive.id"
dc exec -T core octoconv worker list --json | python3 -c '
import json, sys
workers = {w["role"]: w for w in json.load(sys.stdin)}
assert workers["imagepdf"]["ready_sessions"] >= 1
assert workers["archive"]["dispatch"] == "disabled"
'
# The deployment gate is independent of operator pauses.
test "$(dc exec -T core octoconv installer-gate archive close)" = ok
dc run --rm --no-deps -T configure
test "$(dc exec -T postgres psql -U octo -d octo_db -Atc "
    SELECT installer_paused AND operator_paused AND dispatch_enabled FROM worker_identities
    WHERE worker_id='$(cat "$tmp/archive.id")'")" = t
test "$(dc exec -T core octoconv installer-gate archive open)" = ok
dc exec -T core octoconv worker status archive --json |
    python3 -c 'import json,sys; assert json.load(sys.stdin)["dispatch"] == "disabled"'
dc exec -T core octoconv worker enable archive

# Use a fresh project and the original client key to read the original ZIP.
# The source and recovery installations must never serve the same identities.
export OCTOCONV_BACKUP_DIR="$tmp/backups"
export OCTOCONV_BACKUP_IDENTITY="$tmp/identity"
export OCTOCONV_BACKUP_RECIPIENTS="$tmp/recipients"
age-keygen -o "$OCTOCONV_BACKUP_IDENTITY" 2>/dev/null
age-keygen -y "$OCTOCONV_BACKUP_IDENTITY" > "$OCTOCONV_BACKUP_RECIPIENTS"
# Simulate an interruption between symlink and rename in ensureLeaf.
dc exec -T renew /bin/sh -ec '
    cd /provision/archive
    pending=65d313e8-bd21-47fb-b631-115f544ac964
    ln -s "$pending" "current-$pending"
    test -L current
'
python3 -I scripts/standalone_backup.py create
python3 -I scripts/standalone_backup.py list
archives=("$OCTOCONV_BACKUP_DIR"/*.tar.gz.age)
test "${#archives[@]}" = 1
python3 -I scripts/standalone_backup.py verify "${archives[0]}"
api "$base/v1/jobs/$job" > "$tmp/result"
dc down --timeout 30
# The public launcher is bind-mounted and read by the unprivileged
# configure container. Keep umask 077 for keys and all recovery data.
(umask 022 && git clone --quiet --no-hardlinks "$upstream" "$recovery")
test -n "$(find "$recovery/deploy/standalone/launch.sh" -perm -004 -print)"
(
    cd "$recovery"
    export COMPOSE_PROJECT_NAME="octoconv-recovery-$suffix"
    python3 -I scripts/standalone_backup.py restore "${archives[0]}" --project "$COMPOSE_PROJECT_NAME"
    test -z "$(cd deploy/standalone && docker compose ps -q)"
    ./octoconv install
    cd deploy/standalone
    docker compose exec -T core cat /identity/ca.crt | cmp - "$tmp/ca.crt"
    docker compose exec -T core cat /identity/archive.id | cmp - "$tmp/archive.id"
    docker compose exec -T renew /bin/sh -ec '
        cd /provision/archive
        test -L current && test ! -L current-65d313e8-bd21-47fb-b631-115f544ac964
    '
)
api "$base/v1/jobs/$job" > "$tmp/result"
python3 - "$tmp/result" "$FILES_PORT" <<'PY' |
import json, sys
result = json.load(open(sys.argv[1]))
assert result["status"] == "done"
url = result["download_url"]
assert url.startswith("https://files.localhost:" + sys.argv[2] + "/")
print("url = " + json.dumps(url))
PY
curl --max-time 15 --noproxy '*' -fsS --resolve "files.localhost:$FILES_PORT:127.0.0.1" \
    --cacert "$tmp/ca.crt" --config - -o "$tmp/recovered.zip"
python3 - "$tmp/recovered.zip" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1]) as archive:
    assert archive.read("first.txt") == b"persist me"
    assert archive.read("second.txt") == b"test"
PY
echo "Verified retained settings, CA, worker UUID, pause, client key, job and both ZIP members"
(cd "$recovery/deploy/standalone" && COMPOSE_PROJECT_NAME="octoconv-recovery-$suffix" bash smoke.sh)
