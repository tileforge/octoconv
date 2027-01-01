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

## Manage from the workspace

An administrator on an operator client can open **Управление → Резервные
копии** in the updated Standalone UI. Install the matching Core and UI first.
The host owner starts the manager from the dedicated checkout with the
same Docker context and Compose settings as the installation.

```sh
export OCTOCONV_BACKUP_RECIPIENTS="$HOME/.config/octoconv/recipients.txt"
export OCTOCONV_BACKUP_DIR="$HOME/.local/share/octoconv/backups"
mise run backup:manage
```

Keep this process running for scheduled and UI requests. Ctrl+C waits for
the current operation. The manager reconnects to Core after restarts through
a private Unix socket using Compose exec. The web app cannot provide a path,
private key, Docker command, destination or restore target. Run only one
scheduler per installation. Disable the example systemd timer if switching
to the built-in schedule.

- The initial policy has no schedule or automatic deletion. Set a daily
  time in UTC and plan for downtime. If the manager misses that minute, it
  reports an interruption and schedules the following day. It never retries
  a failed create automatically. Stop new work and allow running jobs to
  finish before the maintenance window.
- The administrator confirms manual creation or a policy change. The UI,
  API and workers stop during the backup. Keep the page open to reconnect
  automatically. If the backend is unreachable, inspect the host and
  `docker compose ps` before submitting any further actions.
- The panel lists up to 100 recent encrypted archives of this Compose
  project. The host records file size, modification time and SHA-256 of the
  encrypted archive. A checksum match only detects changes since recording.
  It cannot establish the trustworthiness of an archive or prove recovery.
- Prefer full verification on a separate recovery machine using
  `mise run backup:verify`. An owner who explicitly supplies
  `OCTOCONV_BACKUP_IDENTITY` to the manager also enables full decryption
  and structure checks on that host. Keep recovery identities protected and
  outside the backup directory. No identity is transferred to the browser.
- Keep 0 to retain every archive, or choose 2–365 managed copies. Rotation
  runs only after a new successful backup, within the current Compose
  project and recipients file fingerprint. Manual archives, different
  recipients, links and changed files are excluded. This can leave more
  archives than the configured number. Protect the private host status
  file alongside the archives. Losing it disables automatic removal of
  those older archives until they can be reviewed manually.
- The operator notification center reports failures, no fresh managed or
  verified archive within the selected hours (default 36, 0 disables that
  check), and two minutes of lost contact with a previously connected
  manager when scheduling or freshness monitoring is enabled. A running
  Core is required for the in-app alerts. For a full host outage use
  independent monitoring. Restoring a snapshot does not start a scheduler.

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
The [Search overlay](README.md#library-search), its two credentials and the
derived pgvector index are omitted. A configured `cad-fingerprint` worker
retains its identity. Enable `search.yaml` again after recovery to generate
fresh Search credentials and index the restored library.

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

## Recovery drill

Use a disposable installation and a fresh recovery project with separate
volumes and ports. Record the original state before taking the snapshot.

1. Create an administrator and a read-only user. Change the upload limit,
   signed link lifetime and history page size from the defaults.
2. Upload a known file to a folder, mark it as a favorite and create a
   disabled rule pointing to that folder. Record the file bytes and the
   automation journal. Avoid pending jobs and outstanding rule submissions.
3. Create and verify a backup, then follow the clean-host procedure. Keep
   the original stopped while the restored stack is reachable.
4. Use an operator key on the recovery installation. Check the effective
   settings and folder membership, download the saved file and compare its
   bytes. Verify the same rule, disabled state and journal. Check that
   both users and roles remain, passwords are cleared, no users are enabled
   and old sessions are invalid.
5. Confirm that no host schedule was enabled by the restore. Review alerts,
   remote workers, credentials and expiration before enabling any access.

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
