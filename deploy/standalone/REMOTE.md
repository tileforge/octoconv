# Join a remote worker

[Standalone](README.md) · [Worker Protocol v2](../../docs/WORKER-PROTOCOL.md)

Remote enrollment is optional. With only `compose.yaml` the installation
stays on loopback. The [remote overlay](remote.yaml) keeps the client API
local and publishes three TLS ports on the operator's chosen interface.

| Port | Purpose |
|---|---|
| 8444 | Exchange a one-time invitation for a client certificate |
| 8443 | Core worker listener with mandatory mutual TLS |
| 19100 or `FILES_PORT` | Direct HTTPS transfers using signed object URLs |

Use a private interface on a trusted network or VPN. Limit access to the
intended worker machines and allow download clients to reach storage.
Configure a private DNS record for that address. The hostname must resolve
from remote workers and clients using direct signed links. Changing the
storage hostname also changes the URLs returned to local clients.
With the pinned UI source overlay, browsers access results through the UI.
Nginx uses the public hostname for the signed Host header and connects
to the storage service on the local Docker network.

## 1. Enable roles on the Core host

Use Compose 2.24.4 or newer for the port override. In `deploy/standalone/.env`
set the following values, substituting the host's DNS name and private IPv4
address. Use the same Compose project name and volumes as the installation.

```dotenv
COMPOSE_FILE=compose.yaml:remote.yaml
WORKER_PUBLIC_HOST=workers.example.org
WORKER_BIND=10.20.30.40
REMOTE_WORKERS=cad-render,image
```

From `deploy/standalone` run

```sh
docker compose config --quiet
docker compose up -d --build
docker compose ps -a
```

When adding this overlay to an existing stack, drain active work before
recreating services. Bootstrap updates the server certificates for the
configured DNS name. The signing key stays in the network-isolated services.
The HTTPS relay has its own server certificate and a read-only mount for a
Unix socket. It has no CA key, invitation store or database credentials.

`REMOTE_WORKERS` is a comma-separated allowlist of individual capabilities.
Choose `archive`, `image`, `imagepdf`, `document`, `cad-render`, `cad-convert`, `caddraw-render`,
`caddraw-convert`, `audio`, `av`, `html`, `ocr`, `pandoc`, `probe` or `tectonic`.
For PNG previews, choose `image-render`, `document-render`, `html-render`,
`av-render`, `ocr-render`, `pandoc-render` or `tectonic-render`. Each uses
the same binary and environment prefix as its conversion worker with a
separate identity and manifest. For example, enroll `image-render` and use
`remote IMAGE /usr/local/bin/image-worker`. Follow the dedicated Document
sandbox procedure below for both `document` and `document-render`.
The alias `cad` selects only `cad-render`. A role enabled only here needs no local
worker image. `COMPOSE_PROFILES` independently selects local worker families.
The local archive worker remains enabled.

## Optional operator controls in the web workspace

The default configuration keeps remote access and web enrollment disabled.
First configure the remote overlay and the individual roles above. To let
the operators in `OPERATOR_CLIENT_IDS` issue invitations, cancel unused
ones and revoke certificates, add the following to the Standalone `.env`.

```dotenv
WORKER_ENROLLMENT_ADMIN=true
```

Use the [local source build](README.md#build-the-operator-ui-locally)
with `ui` in `COMPOSE_PROFILES` and
`COMPOSE_FILE=compose.yaml:remote.yaml:ui-source.yaml`. Run `mise run up`
from the Core checkout during a maintenance window to update Core, the
issuer and the workspace together. Keep the workspace on loopback or
access it over a trusted encrypted connection. Anyone holding an operator
key can enroll workers that receive files for the permitted roles.

In **Возможности → Воркеры**, select a role and open **Удалённые подключения**. Choose a
lifetime and download the one-time JSON file to a private directory. Use
the instructions in step 3 on the worker host. Confirm the CA fingerprint
through an independent trusted channel. For example, on the Core host
in `deploy/standalone` use

```sh
docker compose exec -T core cat /identity/ca.crt | openssl x509 -outform DER | openssl dgst -sha256
```

A fresh list shows pending invitations and unexpired remote certificates
for the selected identity. The connection indicator uses an open session
with a heartbeat or initial connection within the last 30 seconds. Local
certificates are excluded. Canceling a pending invitation races with
joining under the same issuer lock. If the worker joined first, refresh
the list and revoke its certificate. Revocation applies to that replica's
renewal chain. Sibling replicas stay authorized. Whole-role revocation
remains a separate server command.

The extra Unix socket is available only in the private renewal volume
shared by Core and the network-isolated issuer. The public relay cannot
issue invitations. Neither the UI nor Core mounts the signing key or
invitation directory. Set `WORKER_ENROLLMENT_ADMIN=false` and recreate
Core and the issuer to disable web enrollment. Previously issued
invitations remain usable until cancellation or expiration, and issued
certificates keep their normal lifecycle.

## 2. Issue an invitation on the Core host

Use a private directory outside your source checkout. Keep stdout and
stderr separate. The command prints the public CA fingerprint on stderr.

```sh
umask 077
ticket="$(mktemp)"
docker compose exec -T renew octoconv worker token create \
  --type cad --ttl 10m > "$ticket"
printf 'Invitation saved in %s\n' "$ticket"
```

Transfer the file privately to the remote account as `$HOME/join-token.json`
with mode `0600`. Communicate the displayed SHA-256 fingerprint of the CA's
DER certificate through a separate trusted channel. Anyone with the unused
invitation can enroll that role until it expires. Keep it out of logs, chat,
version control and image builds. Use a new invitation for each instance.
Lifetime defaults to ten minutes and ranges from one second to one hour.

## 3. Join on the remote host

Build the CLI from the same OctoConv revision as the server. From the
repository root, run as the unprivileged account that will own the worker.

```sh
go build -o "$HOME/octoconv" ./cmd/standalone
"$HOME/octoconv" worker join \
  --core https://workers.example.org:8443 \
  --token-file "$HOME/join-token.json" \
  --ca-fingerprint '<64 hex digits supplied by the operator>' \
  --out "$HOME/cad-identity"
```

The CLI pins the CA and verifies the server name before exchanging the
invitation. It connects to the same host on port 8444 with TLS server name
`join.workers.example.org`. This name is generated for TLS verification and
requires no additional DNS entry. The CLI creates the worker key locally,
signs the certificate request and proves possession of the invitation for
that exact request. Both private keys stay out of the request.

The issuer checks the allowed role, UUID, manifest digest, proof and expiry.
It consumes the public invitation record before signing. Concurrent or
replayed requests cannot obtain another certificate. An interrupted exchange
can therefore require a fresh invitation. The CLI verifies the returned
credentials, opens a zero-slot session with Core on port 8443 and closes it
before publishing `worker.env`. The output directory must be new.

## 4. Start the worker

Build the chosen worker image using the source revision and Dockerfile in
[compose.yaml](compose.yaml). For example, for a CAD model renderer use

```sh
docker build -t octoconv-cad-remote \
  'https://github.com/tileforge/octoconv-worker-cad.git#df7a64fa929b0887717d0eb5a078490ab7f5dcae'
docker run -d --name cad-render --restart unless-stopped --init \
  --user "$(id -u):$(id -g)" --cap-drop ALL --security-opt no-new-privileges:true \
  --env-file "$HOME/cad-identity/worker.env" \
  -v "$HOME/cad-identity:/identity:ro" \
  -v "$PWD/deploy/standalone/launch.sh:/launcher:ro" \
  --entrypoint /bin/sh octoconv-cad-remote \
  /launcher remote CAD /usr/local/bin/cad-worker
```

The environment file contains paths, the worker UUID, the Core URL and,
for CAD, the correct stack. The private key is a separate file. Keep the
directory private and mount it read-only. Remove both copies of the spent
invitation. A normal restart uses these credentials without a new token.

Remote workers omit resource metrics by default. To opt in on a dedicated
container with cgroup v2, add `--cgroupns=private -e OCTOCONV_WORKER_METRICS=1`
to `docker run`. Set `-e OCTOCONV_WORKER_VERSION=git-<short-sha>` to identify
the image build. See [worker metrics](README.md#worker-metrics) for details.

For Document, follow the dedicated procedure below. For other workers,
use the prefix and executable from the entrypoint
in [compose.yaml](compose.yaml). For example, use `remote ARCHIVE
/usr/local/bin/archive-worker` for the archive worker.

### Remote Document worker

Use `--type document` or `--type document-render` in step 2 and `--out "$HOME/document-identity"`
in step 3. Joining verifies the identity and a zero-slot session. Run the
sandbox check separately on the Linux host before serving jobs. Use a
kernel with Landlock ABI 3 or newer.

Run these commands in Bash from the Core repository root as the same
unprivileged user that joined. Both invocations use a read-only root and
private temporary filesystems. LibreOffice can unlink files in `/tmp`
to clean up IPC sockets. Never bind-mount the host's temporary directories.

```bash
set -euo pipefail
uid=$(id -u)
gid=$(id -g)
test "$uid" -ne 0
docker build -t octoconv-document-remote \
  'https://github.com/tileforge/octoconv-worker-document.git#022f07a8c4339c4613a3e3994c177dbd2a3707b1'
isolation=(
  --user "$uid:$gid" --read-only --cap-drop ALL
  --security-opt no-new-privileges:true
  --tmpfs "/tmp:rw,noexec,nosuid,nodev,mode=0700,uid=$uid,gid=$gid"
  --tmpfs "/var/tmp:rw,noexec,nosuid,nodev,mode=0700,uid=$uid,gid=$gid"
)
docker run --rm --network none "${isolation[@]}" \
  octoconv-document-remote --check-sandbox
docker run -d --name document --restart unless-stopped --init \
  "${isolation[@]}" --env-file "$HOME/document-identity/worker.env" \
  -v "$HOME/document-identity:/identity:ro" \
  -v "$PWD/deploy/standalone/launch.sh:/launcher:ro" \
  --entrypoint /bin/sh octoconv-document-remote \
  /launcher remote DOCUMENT /usr/local/bin/document-worker
```

The worker repeats its check at every start. If the check fails, keep the
worker offline and fix the reported engine or kernel prerequisite.
Use `$HOME/document-identity` for renewal in step 5.

## 5. Enable automatic renewal on the remote host

Run this command as the account that owns the identity directory. Keep it
running under a process supervisor that starts it again after a reboot.

```sh
"$HOME/octoconv" worker renew --identity "$HOME/cad-identity" --watch
```

Alternatively, omit `--watch` and schedule the command daily. It exits
successfully without a network request when renewal is not due. Certificates
last 90 days. The watcher checks daily, starts renewing with 30 days left
and retries errors hourly. Monitor its logs for failures. Upgrade Core and
the isolated issuer together before starting the watcher.

The CLI uses the existing mTLS listener on port 8443 and the installation
CA. It generates a fresh key on the worker host. No invitation, Docker
socket or extra port is needed. A retry after a lost reply reuses the
pending key. Keep the directory intact, including pending files. The first
renewal upgrades the flat `join` directory in place and keeps `worker.env`
valid. The launcher notices the new pair within a minute, requests a
graceful shutdown and lets Docker restart the worker. Allow for a short
interruption. Core retires the old serial at the first successful session
with its replacement.

Existing workers started without the launcher need a restart to load new
credentials. Recreate the container once using step 4 to automate this.
For an expired certificate or a lost pending key, withdraw the old replica
and join with a new invitation into a fresh directory.

## Monitor and pause a role

On the Core host, run `docker compose exec -T core octoconv worker status cad-render`
to see sessions of local and remote replicas. [Worker management](README.md#manage-workers)
covers JSON output, pausing assignments and draining sessions. Pausing
applies to the whole role and allows certificate renewal to continue.

## Revoke access

Each instance gets a distinct key and serial number. Instances of one
capability share the catalog UUID and slot limit. Record the serial printed
by `join`. To withdraw one replica, use that original decimal serial or
one of its replacement serials on the Core host.
The issuer keeps the public certificate for this purpose.

```sh
serial='<decimal serial from join>'
docker compose exec -T renew cat "/join/private/$serial.crt" |
  docker compose exec -T core /bin/sh /launcher revoke-cert
```

This closes the replica's sessions and blocks every certificate in its
renewal history, including any pending replacement. Other replicas remain
authorized.
For a compromised role, [revoke the entire UUID](README.md#withdraw-trust).
That also rejects replacement certificates. Removing a role from
`REMOTE_WORKERS` prevents new enrollments and renewals after recreating the services.
It does not revoke existing client certificates.

Keep the invitation volume private. Restoring stale invitation records
from backups during their validity period can re-enable spent invitations.
Exclude pending invitations from restores and retain public certificates
for revocation.
