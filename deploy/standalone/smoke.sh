#!/usr/bin/env bash
# Against a disposable deployment. A client and job remain in its history.
set -euo pipefail
umask 077
tmp=$(mktemp -d)
dc() { docker compose "$@"; }
cleanup() {
    local rc=$?
    if [ -s "$tmp/client" ]; then
        id=$(awk '/^client id:/ {print $NF}' "$tmp/client")
        if [ -n "$id" ]; then
            if ! dc exec -T core /bin/sh /launcher clients revoke "$id" primary >/dev/null; then
                echo "Failed to revoke smoke client $id" >&2
                rc=1
            fi
        else
            echo "Missing smoke client ID, could not revoke its key" >&2
            rc=1
        fi
    fi
    rm -rf "$tmp"
    exit "$rc"
}
trap cleanup EXIT
# Ask the running services, including overrides read by Compose from .env.
if [[ $# == 0 ]]; then
    addr=$(dc port core 8090)
elif [[ $# == 1 && $1 == --ui ]]; then
    addr=$(dc port ui 8080)
else
    echo "Usage: bash smoke.sh [--ui]" >&2
    exit 2
fi
[[ "$addr" =~ ^127\.0\.0\.1:[0-9]+$ ]] || exit 1
api="http://$addr"
require_proxy=false
if [[ ${1:-} == --ui ]]; then
    # Discover the requirement independently of the response under test.
    # The published v0.4.0 image only supports direct storage downloads.
    require_proxy=$(dc config --format json | python3 -c 'import json,re,sys
ui=json.load(sys.stdin)["services"]["ui"]
source=(ui.get("labels") or {}).get("io.octoconv.ui-source") == "true"
tag=re.fullmatch(r"ghcr\.io/tileforge/octoconv-ui:v([0-9]+)\.([0-9]+)\.([0-9]+)(?:@sha256:[0-9a-f]{64})?",ui["image"])
promoted=tag and tuple(map(int,tag.groups())) > (0,4,0)
print("true" if source or promoted else "false")')
    curl --max-time 15 --noproxy '*' -fsS "$api/" -o "$tmp/index.html"
    grep -qi '<html' "$tmp/index.html"
    curl --max-time 15 --noproxy '*' -fsS "$api/healthz" -o /dev/null
    code=$(curl --max-time 15 --noproxy '*' -sS -o /dev/null -w '%{http_code}' "$api/v1/jobs")
    [[ "$code" == 401 ]] || { echo "Expected 401 without an API key, got $code" >&2; exit 1; }
fi
endpoint=$(dc exec -T core printenv S3_ENDPOINT)
[[ "$endpoint" =~ ^[a-z0-9.-]+:[0-9]+$ ]] || exit 1
binding=$(dc port storage "${endpoint##*:}")
[[ "$binding" =~ ^[0-9.]+:[0-9]+$ ]] || exit 1
dc exec -T core cat /identity/ca.crt > "$tmp/ca.crt"
dc exec -T core /bin/sh /launcher clients create "standalone-check-$(date +%s)" > "$tmp/client"
awk '/api key / {print "Authorization: ApiKey "$NF}' "$tmp/client" > "$tmp/header"
test -s "$tmp/header"
printf 'first' > "$tmp/a.txt"
printf 'second' > "$tmp/b.txt"
curl --max-time 15 --noproxy '*' --fail-with-body -sS -H "@$tmp/header" -F operation=archive -F target=zip \
  -F "file=@$tmp/a.txt" -F "file=@$tmp/b.txt" "$api/v1/jobs" > "$tmp/created"
id=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["job_id"])' < "$tmp/created")
for _ in {1..60}; do
    curl --max-time 15 --noproxy '*' -fsS -D "$tmp/headers" -H "@$tmp/header" "$api/v1/jobs/$id" > "$tmp/result"
    status=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["status"])' < "$tmp/result")
    case "$status" in
        done) break ;;
        failed|canceled) python3 -c 'import json,sys;print(json.load(sys.stdin).get("error_code"))' < "$tmp/result"; exit 1 ;;
    esac
    sleep 1
done
test "$status" = "done"
python3 -c 'import json,sys; url=json.load(sys.stdin)["download_url"]; assert url.startswith("https://"+sys.argv[1]+"/"); print("url = "+json.dumps(url))' "$endpoint" < "$tmp/result" |
curl --max-time 15 --noproxy '*' -fsS --resolve "$endpoint:${binding%:*}" --cacert "$tmp/ca.crt" --config - -o "$tmp/out.zip"
origin=$(awk 'tolower($1) == "x-octoconv-files-origin:" {gsub(/\r/, "", $2); print $2}' "$tmp/headers")
if [[ ${1:-} == --ui && ( "$require_proxy" == true || -n "$origin" ) ]]; then
    [[ "$origin" == "https://$endpoint" ]] || { echo "Missing or incorrect UI storage origin" >&2; exit 1; }
    # Preserve the signed query exactly. Keep it out of argv and stdout.
    python3 -c 'import json,sys
url=json.load(sys.stdin)["download_url"]
if not url.startswith(sys.argv[1]+"/octoconv/results/"): raise SystemExit("Unexpected result path")
print("url = "+json.dumps(sys.argv[2]+url[len(sys.argv[1]):]))' "$origin" "$api" < "$tmp/result" |
        curl -q --max-time 15 --noproxy '*' -fsS --config - -o "$tmp/ui.zip"
    cmp "$tmp/out.zip" "$tmp/ui.zip"
    echo "UI download matches verified storage bytes"
fi
python3 - "$tmp/out.zip" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1]) as archive:
    assert sorted(archive.namelist()) == ["a.txt", "b.txt"]
    assert archive.read("a.txt") == b"first" and archive.read("b.txt") == b"second"
print("ZIP and both members verified")
PY
