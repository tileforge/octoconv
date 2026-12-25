# Back up and restore Standalone

[Standalone](README.md) · [Host command](../../scripts/standalone_backup.py)

Use a maintenance window. **A backup stops this installation for the entire
snapshot**, including PostgreSQL and file storage. Duration depends on
the amount of data and the destination. Stop new submissions and wait for
active jobs, including remote attempts, to finish. Pause assignments if
needed. Keep other administrators and Docker commands off these volumes.
The backup shares the installer lock with install, update and restore.

## Prepare once

Use the host account and Docker context that installed Standalone. Install
the `age` and `age-keygen` tools and make them available on PATH. Generate
an identity on a **separate recovery machine** and keep a protected copy.

```sh
(
  umask 077
  age-keygen -o recovery.key
  age-keygen -y recovery.key > recipients.txt
)
```

Copy only `recipients.txt` to the server. Check the recipients and protect
the file against unauthorized changes. Losing all matching identities
makes recovery impossible. The backup host only needs the public file.
Keep the archive and private key in separate locations.

## Create and list

Run from the dedicated checkout. Use the same Compose configuration as
the running stack. Store deployment settings in `deploy/standalone/.env`
so the scheduler sees them too. The default backup directory is shown here.

```sh
export OCTOCONV_BACKUP_RECIPIENTS="$HOME/.config/octoconv/recipients.txt"
export OCTOCONV_BACKUP_DIR="$HOME/.local/share/octoconv/backups"
mise run backup
mise run backup:list
```

The command checks the running project and the local volume names, stops
the writers, checks for active jobs and stops the data services. It uses
GNU tar from the installed `postgres:18` image with read-only volume
mounts and no network. The writer checks the archive structure while
streaming compressed data into `age`. Only the active certificate link is
used. Unpublished temporary rotation links are excluded. Only the
encrypted file is staged, on the destination filesystem. The destination
must support hard links. A successful write publishes a private
`octoconv-…tar.gz.age` file with a UTC timestamp. Check the exit status
and the list. The command attempts to restart the original containers even
if a backup fails. After a host failure or forced kill, inspect
`docker compose ps -a` in the deployment directory and restart the
installation as needed.

The backup contains a physical PostgreSQL 18 data directory, the MinIO
store, CA and TLS material, application secrets, worker IDs and manifests.
It includes remote certificate and invitation volumes when present. The
manifest records the checkout revision, PostgreSQL image architecture,
built-in overlays, profiles, ports, worker options and operator IDs.
The restored `.env` uses the supported effective settings. Comments,
unrelated environment variables, custom overlays, external volume drivers,
Redis cache, IPC sockets and remote machines' own files are outside this
snapshot. Keep separate copies of integrations and remote worker settings.
Browser accounts and session digests are in PostgreSQL. The accounts overlay
and `WORKSPACE_ORIGIN` are omitted from the restored settings. The restore
command writes a new recovery marker to the recovered API volume. On the
first `mise run up`, Core invalidates all restored browser sessions, clears
local password hashes and disables personal accounts before serving requests.
Normal restarts keep credentials set after that recovery. Keep the restored
installation isolated until you have reviewed client keys and operator grants.
The Sentry and incident webhook overlays are omitted from the restored
settings. Keep the webhook signing key separately. PostgreSQL includes
pending deliveries. Re-enabling the same receiver can resume unexpired
events, so the receiver should deduplicate on the stored `event_id`.
No backup is automatically deleted or uploaded.

## Verify without Docker

Copy the encrypted file to a trusted recovery machine with the same
OctoConv checkout. Select a specific file from the list.

```sh
export OCTOCONV_BACKUP_IDENTITY=/secure/recovery.key
archive=/secure/octoconv-example.tar.gz.age
mise run backup:verify -- "$archive"
```

Verification decrypts the whole stream, checks the manifest, volume roots,
paths, TLS generations and essential files and reads through the final
authenticated chunk. It does not start the database. Test full recovery
regularly. Anyone holding the public recipients can encrypt a new file.
Use archives from a trusted source with independent access controls.

## Restore on a clean host

Use a fresh checkout at the recorded revision, the same CPU architecture,
the bundled PostgreSQL major version and a dedicated Docker project.
The container user must be able to read the public launcher at
`deploy/standalone/launch.sh`. Use the normal checkout permissions (0644
for this script). Keep private keys and `.env` restricted to their owner.
A restore of the original project name requires an empty Docker context for
that project. Use `--project` for a separate recovery project. Do not
reuse a working installation's checkout or point restore at existing data.

```sh
docker pull postgres:18
mise run restore -- "$archive" --project octoconv-recovery
```

The command verifies the complete archive before creating any volumes.
It refuses an existing installation, project or destination volume.
It writes `deploy/standalone/.env` and leaves services stopped. If a forced
interruption leaves `octoconv-deploy.restore` in Git metadata, keep the
partial installation offline. Inspect the project and retry with a fresh
checkout and a different project name.

Review the restored settings, including ports and `COMPOSE_FILE`, and
unset conflicting shell overrides. **Keep the original installation and
the recovered copy isolated.** Both contain the same signing authority
and worker identities. Keep remote access closed until you check
revocations, invitation grants, client keys, operator permissions and
expiration settings against changes since the snapshot. Restoring older
state can re-enable revoked access or resume queued work. Old objects may
already qualify for automatic expiration.

```sh
mise run up
mise run status
```

After `mise run up` finishes, verify the recovered installation from
`deploy/standalone` using `docker compose ps`. Keep application access private
while you review the operator allowlist and re-enable the accounts overlay.
Use a trusted operator key to reset each retained user's password, review
the role and re-enable access. Old passwords cannot be used again merely
by re-enabling the overlay. This reset applies to personal passwords and
sessions only. Review restored API keys separately.

Check a known client and download a result created before the backup.
Confirm worker identities and run a test conversion before reopening traffic.

Without mise, use `python3 -I scripts/standalone_backup.py` with `create`,
`list`, `verify FILE` or `restore FILE`. The installer remains independent
of the backup dependencies.

## Optional Linux schedule

The example [user service](systemd/octoconv-backup.service) and
[timer](systemd/octoconv-backup.timer) run daily at 03:00 local time.
Runs missed while the host is powered off are skipped. A timer that falls
during suspend can run on resume. Keep the host awake through the window
or leave this timer disabled on hosts that suspend. The user service runs
the same Python command directly so it can finish restarting the stack
before exiting on a stop request. Adjust
`WorkingDirectory`, PATH, key and destination paths, and `OnCalendar`
before enabling them. Use the same Docker account as the installation.
For unattended operation the user service manager must remain active.

```sh
mkdir -p "$HOME/.config/systemd/user"
cp deploy/standalone/systemd/octoconv-backup.* "$HOME/.config/systemd/user/"
systemctl --user daemon-reload
systemctl --user enable --now octoconv-backup.timer
systemctl --user list-timers octoconv-backup.timer
journalctl --user -u octoconv-backup.service
```

Monitor failures and available storage. Use
`systemctl --user disable --now octoconv-backup.timer` to stop scheduling.
