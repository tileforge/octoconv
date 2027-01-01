#!/usr/bin/env bash
# Worker protocol tests reset tables. Never reuse the developer's database.
set -euo pipefail
# Keep live-service tests opt-in through direct go test invocations only.
unset DATABASE_URL E2E_BASE_URL E2E_S3_DIAL_ADDR E2E_WEBHOOK_HOST
unset REDIS_ADDR S3_ENDPOINT S3_ACCESS_KEY S3_SECRET_KEY API_KEY_SALT WEBHOOK_SIGNING_SECRET
unset OCTOCONV_MCP_HTTP_LIVE MCP_HTTP_ENDPOINT MCP_HTTP_API_KEY OCTOCONV_RUNNER_LATENCY_LIVE

# The Go test driver invokes this wrapper once per package. A queued job
# left by a quota test must never be picked up by a protocol test.
if [[ ${1:-} == --package ]]; then
    shift
    db="test_$$"
    docker exec "$TEST_PG_CONTAINER" createdb -U postgres "$db"
    export DATABASE_URL="postgres://postgres:$POSTGRES_PASSWORD@$TEST_PG_ADDR/$db?sslmode=disable"
    unset POSTGRES_PASSWORD TEST_PG_CONTAINER TEST_PG_ADDR
    exec "$@"
fi

go -C workertelemetry test ./...
go -C workerpreview test ./...
python3 -B -m unittest discover -s scripts -p 'test_standalone*.py'
python3 -B scripts/test_release_images.py

POSTGRES_PASSWORD=$(python3 -c 'import secrets; print(secrets.token_hex(24))')
export POSTGRES_PASSWORD
cid=$(docker run --rm -d -e POSTGRES_PASSWORD -p 127.0.0.1::5432 \
    --tmpfs /var/lib/postgresql postgres:18)
trap 'docker stop --timeout 5 "$cid" >/dev/null' EXIT
addr=$(docker port "$cid" 5432/tcp)
for _ in {1..60}; do
    if docker exec "$cid" pg_isready -h 127.0.0.1 -U postgres >/dev/null; then
        export TEST_PG_CONTAINER="$cid" TEST_PG_ADDR="$addr"
        # The API tests exercise real request deadlines and can take over 25 minutes.
        go test -p 1 -timeout 45m -exec "bash \"$PWD/scripts/mise-test.sh\" --package" ./... "$@"
        exit 0
    fi
    sleep 1
done
echo "Temporary PostgreSQL did not become ready" >&2
exit 1
