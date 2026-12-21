#!/usr/bin/env bash
# Run against a disposable Standalone installation with both PDF profiles.
set -euo pipefail
umask 077
fixtures="$(cd "$(dirname "$0")/../../internal/e2e/testdata" && pwd)"
tmp="$(mktemp -d)"
dc() { docker compose "$@"; }
cleanup() {
    local rc=$?
    if [[ -s "$tmp/client" ]]; then
        local client
        client=$(awk '/^client id:/ {print $NF}' "$tmp/client")
        if [[ -z "$client" ]] || ! dc exec -T core /bin/sh /launcher clients revoke "$client" primary >/dev/null; then
            echo "Failed to revoke the temporary client key" >&2
            rc=1
        fi
    fi
    rm -rf "$tmp"
    exit "$rc"
}
trap cleanup EXIT
command -v pdfinfo >/dev/null
address=$(dc port core 8090)
[[ "$address" =~ ^127\.0\.0\.1:[0-9]+$ ]]
api="http://$address/v1"
endpoint=$(dc exec -T core printenv S3_ENDPOINT)
[[ "$endpoint" =~ ^[a-z0-9.-]+:[0-9]+$ ]]
binding=$(dc port storage "${endpoint##*:}")
[[ "$binding" =~ ^[0-9.]+:[0-9]+$ ]]
dc exec -T core cat /identity/ca.crt > "$tmp/ca.crt"
dc exec -T core /bin/sh /launcher clients create "pdf-check-$(date +%s)" > "$tmp/client"
awk '/api key / {print "Authorization: ApiKey "$NF}' "$tmp/client" > "$tmp/header"
test -s "$tmp/header"

check_pdf() {
    local ext=$1 id status
    curl -q --max-time 20 --noproxy '*' -fsS -H "@$tmp/header" -F operation=convert \
        -F target=pdf -F "file=@$fixtures/sample.$ext" "$api/jobs" > "$tmp/job"
    id=$(python3 -c 'import json,sys,uuid; print(uuid.UUID(json.load(sys.stdin)["job_id"]))' < "$tmp/job")
    for _ in {1..90}; do
        curl -q --max-time 15 --noproxy '*' -fsS -H "@$tmp/header" "$api/jobs/$id" > "$tmp/result"
        status=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["status"])' < "$tmp/result")
        case "$status" in
            done) break ;;
            failed|canceled) echo "$ext job $id ended with $status" >&2; return 1 ;;
        esac
        sleep 1
    done
    [[ "$status" == "done" ]] || { echo "Timed out waiting for $id" >&2; return 1; }
    python3 -c 'import json,sys
url=json.load(sys.stdin)["download_url"]
if not url.startswith("https://"+sys.argv[1]+"/"): raise SystemExit("Unexpected storage host")
print("url = "+json.dumps(url))' "$endpoint" < "$tmp/result" |
        curl -q --max-time 20 --noproxy '*' -fsS --resolve "$endpoint:${binding%:*}" \
            --cacert "$tmp/ca.crt" --config - -o "$tmp/output.pdf"
    LC_ALL=C pdfinfo "$tmp/output.pdf" > "$tmp/info"
    grep -Eq '^Pages:[[:space:]]+1$' "$tmp/info"
    echo "$ext to PDF verified"
}
check_pdf png
check_pdf odt
