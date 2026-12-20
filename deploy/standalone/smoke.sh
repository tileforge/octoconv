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
addr=$(dc port core 8090)
[[ "$addr" =~ ^127\.0\.0\.1:[0-9]+$ ]] || exit 1
api="http://$addr"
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
    curl --max-time 15 --noproxy '*' -fsS -H "@$tmp/header" "$api/v1/jobs/$id" > "$tmp/result"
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
python3 - "$tmp/out.zip" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1]) as archive:
    assert sorted(archive.namelist()) == ["a.txt", "b.txt"]
    assert archive.read("a.txt") == b"first" and archive.read("b.txt") == b"second"
print("ZIP and both members verified")
PY
