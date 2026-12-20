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
from remote workers and browsers opening signed results. Changing the
storage hostname also changes the URLs returned to local clients.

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
Choose `archive`, `image`, `cad-render`, `cad-convert`, `caddraw-render`,
`caddraw-convert`, `audio`, `av`, `html`, `ocr`, `pandoc`, `probe` or `tectonic`.
The alias `cad` selects only `cad-render`. A role enabled only here needs no local
worker image. `COMPOSE_PROFILES` independently selects local worker families.
The local archive worker remains enabled.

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
  'https://github.com/tileforge/octoconv-worker-cad.git#859da605bb162f1ca69227b128f23c4272085da1'
docker run --rm --user "$(id -u):$(id -g)" \
  --env-file "$HOME/cad-identity/worker.env" \
  -v "$HOME/cad-identity:/identity:ro" octoconv-cad-remote
```

The environment file contains paths, the worker UUID, the Core URL and,
for CAD, the correct stack. The private key is a separate file. Keep the
directory private and mount it read-only. Remove both copies of the spent
invitation. A normal restart uses these credentials without a new token.

## Replace or revoke access

Each instance gets a distinct key and serial number. Instances of one
capability share the catalog UUID and slot limit. Record the serial printed
by `join`. Remote certificates last 90 days. Before expiry, issue a new
invitation, join into a fresh directory, switch the worker to that directory
and revoke the old certificate. Local automatic renewal covers only local
service credentials.

To withdraw one certificate, use its decimal serial on the Core host.
The issuer keeps the public certificate for this purpose.

```sh
serial='<decimal serial from join>'
docker compose exec -T renew cat "/join/private/$serial.crt" |
  docker compose exec -T core /bin/sh /launcher revoke-cert
```

This closes that certificate's sessions. Other replicas remain authorized.
For a compromised role, [revoke the entire UUID](README.md#withdraw-trust).
That also rejects replacement certificates. Removing a role from
`REMOTE_WORKERS` prevents new enrollments after recreating the services.
It does not revoke existing client certificates.

Keep the invitation volume private. Restoring stale invitation records
from backups during their validity period can re-enable spent invitations.
Exclude pending invitations from restores and retain public certificates
for revocation.
