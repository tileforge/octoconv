#!/bin/sh
# Read credentials inside each container, never into the Compose model.
set -eu
mode=$1
shift
tls=/identity
generation_name() {
    if [ "$mode" = remote ] && [ ! -L "$tls/current" ]; then
        printf '%s' .
    else
        readlink "$tls/current"
    fi
}
generation=$(generation_name)
cert="$tls/$generation"
case "$mode" in
    remote)
        prefix=$1
        shift
        export "${prefix}_PROTOCOL_CLIENT_CERT=$cert/public.crt" \
            "${prefix}_PROTOCOL_CLIENT_KEY=$cert/private.key"
        ;;
    worker)
        prefix=$1
        shift
        export "${prefix}_PROTOCOL_CORE_URL=https://core:8443" \
            "${prefix}_PROTOCOL_CLIENT_CA=$tls/ca.crt" \
            "${prefix}_PROTOCOL_CLIENT_CERT=$cert/public.crt" \
            "${prefix}_PROTOCOL_CLIENT_KEY=$cert/private.key" \
            "${prefix}_PROTOCOL_WORKER_ID=$(cat "$tls/worker.id")" \
            "${prefix}_PROTOCOL_MANIFEST_PATH=$tls/manifest.json"
        ;;
    enroll)
        export ENROLL_TLS_DIR="$cert"
        set -- /usr/local/bin/standalone enroll
        ;;
    storage)
        MINIO_ROOT_PASSWORD=$(cat /run/object/password)
        export MINIO_ROOT_PASSWORD
        set -- /usr/bin/minio server --certs-dir "$cert" --address ":$FILES_PORT" /data
        ;;
    configure|api|clients|revoke|revoke-cert)
        dbpass=$(cat /run/db/password)
        export DATABASE_URL="postgres://octo:$dbpass@postgres:5432/octo_db"
        if [ "$mode" = revoke ] || [ "$mode" = revoke-cert ]; then
            exec /usr/local/bin/standalone "$mode" "$@"
        fi
        if [ "$mode" = clients ]; then
            API_KEY_SALT=$(cat /run/api/salt)
            export API_KEY_SALT
            exec /usr/local/bin/manage-clients "$@"
        fi
        S3_SECRET_KEY=$(cat /run/object/password)
        export S3_SECRET_KEY SSL_CERT_FILE="$tls/ca.crt"
        if [ "$mode" = configure ]; then
            exec /usr/local/bin/standalone configure
        fi
        API_KEY_SALT=$(cat /run/api/salt)
        unset OCTOCONV_WORKSPACE_RECOVERY
        if [ -f /run/api/workspace-recovery ]; then
            OCTOCONV_WORKSPACE_RECOVERY=$(cat /run/api/workspace-recovery)
            test -n "$OCTOCONV_WORKSPACE_RECOVERY"
            export OCTOCONV_WORKSPACE_RECOVERY
        fi
        export API_KEY_SALT OCTOCONV_STANDALONE_INSTALLER=1 WORKER_ADDR=:8443 WORKER_ORIGIN=core \
            WORKER_TLS_CERT="$cert/public.crt" WORKER_TLS_KEY="$cert/private.key" \
            WORKER_CLIENT_CA="$tls/ca.crt" WORKER_MANIFEST_DIR="$tls/manifests" WORKER_FILE_ACCESS=direct
        set -- /usr/local/bin/api
        ;;
    *) exit 2 ;;
esac

# Each process reads its key once. On a new generation, request a graceful
# shutdown and let the container restart policy load the new pair.
"$@" &
child=$!
trap 'kill -TERM "$child" 2>/dev/null || true' TERM INT
(
    while sleep 60; do
        if [ "$(generation_name)" != "$generation" ]; then
            kill -TERM "$child" 2>/dev/null || true
            exit
        fi
    done
) &
watcher=$!
rc=0
wait "$child" || rc=$?
if kill -0 "$child" 2>/dev/null; then
    rc=0
    wait "$child" || rc=$?
fi
kill "$watcher" 2>/dev/null || true
exit "$rc"
