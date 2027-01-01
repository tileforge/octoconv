# Standalone OctoConv

[Project README](../../README.md) · [Worker Protocol v2](../../docs/WORKER-PROTOCOL.md)

For workers on other machines, see [Join a remote worker](REMOTE.md).
Remote access is disabled by default.

Start a dedicated local installation with Docker Compose v2 and a Linux host
or VM. Optional conversion engines require Landlock. The first build fetches
the public worker repositories at the commits pinned in [compose.yaml](compose.yaml).
No Go toolchain or certificate files are needed on the host.

## Guided setup

In a fresh checkout, start the browser wizard on the Docker host.

```sh
mise run setup
```

The equivalent host command is `./octoconv setup`. It uses Python 3.9+,
Git, Docker Compose v2 and read access to the [pinned UI source](#build-the-operator-ui-locally).
To open the page yourself, run `./octoconv setup --no-browser`.
Keep the printed link private. It grants control of this installation.
Open it on the same computer and start within 15 minutes.

1. Choose the administrator login and a password of at least 15 characters.
2. Select workers. Archive is included. Image conversion and image previews
   are preselected and can be turned off independently.
3. Keep the terminal open while the installer builds the images, starts
   services and checks fresh worker heartbeats and the UI health endpoint.
4. Select **Открыть OctoConv**, sign in with your new login and password and submit
   a first job. With the defaults you can convert a PNG to JPEG.

The temporary server listens on a random loopback port. It exits after
setup. The running workspace has no installer endpoint or Docker socket.
The wizard saves worker profiles, the UI and accounts overlays and a new
operator client UUID in `deploy/standalone/.env`. The password is passed
through standard input to Core. The first admin belongs to a dedicated
protected client with no API key. Create separate clients for integrations.

If a build fails, fix the issue reported in the terminal and retry. After
an interruption, run the same command in the same checkout and Docker context.
The selected workers and operator UUID are retained. Enter credentials again.
If the original account creation already committed, the wizard recognizes
that operator and keeps the original login and password.
Setup refuses existing installations and cannot reset passwords. For access
recovery, a host operator can issue a secondary key with
`docker compose exec -T core /bin/sh /launcher clients add-key <operator-client-uuid>`
from `deploy/standalone`, then follow [local user accounts](#local-user-accounts).
Keep this key private and revoke it after recovery. For maintenance use
[Update](#update). The original CLI installation modes remain available.

## Start

The host command uses Python 3.9 or newer, Git and Docker Compose with
`up --wait` and `pull --policy missing`. Use an account with Docker access
and a dedicated checkout. To install from an empty parent directory, review
the [installer](../../octoconv) and run it from a trusted source.

```sh
installer=$(curl -fsSL https://raw.githubusercontent.com/tileforge/octoconv/main/octoconv) && test -n "$installer" && printf '%s\n' "$installer" | python3 -I - install
```

This downloads and runs code from `main`, cloning into `./octoconv`. To
review a specific revision before executing it, clone it yourself. In a
checkout, run one of these commands from the repository root.

```sh
./octoconv install
./octoconv install --profiles image,document
```

Choose the profiles on the first install. The second example writes
`COMPOSE_PROFILES=image,document` to a new `deploy/standalone/.env`.
The same flag works with the download command. Existing settings are
preserved. To change the selection later, edit that file following
[Choose more workers](#choose-more-workers). The optional `ui` profile
uses the [pinned UI source](#build-the-operator-ui-locally) on a fresh
installer-managed deployment. This requires Git read access to the private
UI repository. For registry-only access or a custom image,
[configure the image first](#use-a-released-or-prebuilt-image).

The command waits for Core and a fresh heartbeat from a ready session for
each selected worker role, then reports the local addresses. Use `--timeout 600` for a longer
readiness window in seconds. `./octoconv status` shows the containers and
worker sessions. No client or operator key is created automatically.

### Direct Compose commands

If you manage the stack manually, the original Compose commands still work.
From the repository root, run

```sh
cd deploy/standalone
docker compose up -d
```

The default installation runs the archive worker, API, PostgreSQL, Redis and
MinIO. It uses separate volumes and networks from the development stack.
The API listens on `127.0.0.1:8090`. The worker listener on `core:8443` is
private. Only the API and HTTPS object storage have loopback port bindings.

Check `docker compose ps -a`. The `bootstrap` and `configure` jobs should exit
with status 0. Check `docker compose logs bootstrap configure` if either fails.

## Update

New installations approve the ZIP manifest for both packing and internal
extraction. Upgrading keeps the exact manifest and identity already approved
for the archive worker. Leave the installed manifest files intact. The
public operation stays `archive` with the `files` to `zip` pair.

In **Управление → Резервные копии**, administrators can request an
encrypted backup, inspect history, verify archives and configure a daily
UTC schedule with optional rotation. Enable the host process with
[`mise run backup:manage`](BACKUP.md#manage-from-the-workspace). Backups
stop the entire installation temporarily. Restoration remains a clean-host
operation.

Use [encrypted backups and recovery](BACKUP.md) to save the
[installation volumes](#trust-and-lifecycle) together. Use a
maintenance window, stop submitting new work and let running jobs finish.
From the dedicated checkout, run

```sh
./octoconv update
```

This fetches `origin/main` and only fast-forwards a clean `main` branch.
Review that remote as a trusted source. Use the same Docker context, project
name and profile settings as the original installation. Keep custom ports,
profiles, operator IDs and any remote overlay in `deploy/standalone/.env`.
Shell environment variables take precedence, as with Compose.

The installer checks for active attempts before fetching and again before
replacing containers. These checks are snapshots. A queued retry can
start between the check and the restart. To prevent new assignments
during maintenance, [pause the affected roles](#pause-for-maintenance)
and wait for their active counts to reach zero. Resume only the roles
you paused after the update.

The command records the Compose project and volume names in the checkout's
Git metadata. It refuses to switch storage, even if a previous attempt
already advanced Git. Keep this dedicated checkout with the installation.
A missing remote invitation store also stops the update. Restore the
matching volumes and configuration before retrying.

Downloads and builds finish before container replacement. A failed build
leaves running containers in place. The checkout may already have advanced.
Once a rollout begins, services may restart and database migrations may
run. There is no automatic database rollback.
Check `./octoconv status` and the Compose logs, correct the failure and
rerun the command. Restore the complete backup if needed. No update
command deletes data volumes or clears an operator pause.

## Client access

Worker authentication and client keys are independent. To provision a client,
run the following command once and save the printed API key securely.

```sh
docker compose exec -T core /bin/sh /launcher clients create demo
```

Use that key with the [HTTP API](../../docs/API.md). Choose `POST /v1/jobs`
with `operation=archive` and `target=zip` to pack files. The separate
`POST /v1/jobs/archive` route streams completed results.

Direct API downloads use signed URLs on `https://files.localhost:19100`. Export the
installation's **public** CA certificate for your local client. Keep the host
and port of signed URLs intact. Use the CA for this installation only.

```sh
ca_file="$(mktemp)"
docker compose exec -T core cat /identity/ca.crt > "$ca_file"
curl --cacert "$ca_file" --noproxy '*' \
  --resolve files.localhost:19100:127.0.0.1 "$DOWNLOAD_URL" -o result.zip
```

On a disposable installation, `bash smoke.sh` creates a client, packs two text
files, downloads the result over verified TLS, checks both members and revokes
the test key. It requires Bash, curl and Python 3. The client and job stay in
the local history.

## Web workspace

The workspace is optional and listens on [http://127.0.0.1:8080](http://127.0.0.1:8080).
The default installation runs without the UI.

### Build the operator UI locally

For monitoring charts, client administration, limits, usage reports,
active jobs, queue controls, notifications, the audit log, storage and
server settings, optional remote enrollment and conversion previews, use the
[pinned UI source](ui-source.yaml).
In a new dedicated Core checkout run

```sh
mise run up:ui
```

This starts the UI and the default ZIP worker. On a first install,
`./octoconv install --profiles ui` and a shell setting of
`COMPOSE_PROFILES=ui` select the same source overlay. The installer saves
the selection in `.env`. This default applies when there are no existing
project containers or persistent volumes, no installer state or `.env`
and no explicit `COMPOSE_FILE`, `COMPOSE_ENV_FILES`,
`COMPOSE_PATH_SEPARATOR` or `OCTOCONV_UI_IMAGE`. Existing installs and updates keep their settings.
The pinned UI version and tested Core commit are checked against the
UI package, lockfile and Standalone fixture before a new image is built.

To include additional roles,
choose them on the first install, for example
`mise run up:ui -- --profiles image,image-render,av,av-render,cad --timeout 600`.
The equivalent command without mise is
`./octoconv install --ui-source --profiles image,image-render,av,av-render,cad --timeout 600`.
Run `mise run status` to check sessions. On a disposable installation,
`mise run smoke:ui` checks the UI and proxy, creates and revokes a temporary
key, and verifies both files in a downloaded ZIP. It also compares the
ZIP served through the UI with the file fetched directly over TLS.

Git on the host needs read access to the private
[UI repository](https://github.com/tileforge/octoconv-ui). Docker receives
a Git archive of the pinned commit. Credentials, uncommitted changes and
untracked files stay out of the build context. The build creates a local
image tagged with the commit ID and never pushes it. No UI registry login
or local Node.js installation is needed.

To use a trusted Git checkout that already contains the pinned commit,
export `OCTOCONV_UI_REPO=/path/to/octoconv-ui` in the shell before running
the installer. This is a host setting. Export it again for subsequent builds
if the host cannot fetch the private repository.

The first run records the profile and overlay in `deploy/standalone/.env`.
Future `mise run up` and `mise run update` calls reuse the local image while
the pinned revision and the image ID recorded by this installation match.
A changed pin, missing image or changed image ID requires a fresh build.
If source access is unavailable in that case, the installer stops before
replacing any services. Restore Git access or switch to a prebuilt UI
before retrying. Shell settings override the saved profile list, so unset
`COMPOSE_PROFILES` after first install to use the saved selection.
Follow the [update precautions](#update) before changing an existing system.
The installer preserves existing settings. To opt in on an existing checkout,
add `ui` to your profile list, remove `OCTOCONV_UI_IMAGE` and append
`ui-source.yaml` to the Compose files. A local ZIP-only example is

```dotenv
COMPOSE_PROFILES=ui
COMPOSE_FILE=compose.yaml:ui-source.yaml
```

For an existing remote overlay keep `compose.yaml:remote.yaml:ui-source.yaml`.
Run `mise run up:ui` from the repository root. Direct Compose commands can
use the resulting image once built. To switch back to the registry image,
remove just the source overlay and run `mise run up`.

### Use a released or prebuilt image

Direct Compose and installations configured without `ui-source.yaml` use
the registry image pinned in [compose.yaml](compose.yaml) unless you set
`OCTOCONV_UI_IMAGE`. To select this mode on a new install, create
`deploy/standalone/.env` before running `mise run up`. The currently
published [UI v0.4.0](https://github.com/tileforge/octoconv-ui/releases/tag/v0.4.0)
has fewer workspace features than the source candidate.

Use `docker login ghcr.io` with an account that can read the UI package
or select a local image as described below.
In `deploy/standalone/.env`, add `ui` to the existing `COMPOSE_PROFILES`
list. For the workspace and the default ZIP worker use

```dotenv
COMPOSE_PROFILES=ui
```

Enable a worker for each conversion you plan to run. For example, use
`COMPOSE_PROFILES=ui,image` for PNG to JPEG conversion.
To start image, CAD and audio workers together use
`COMPOSE_PROFILES=ui,image,cad,audio`. From `deploy/standalone` run

```sh
docker compose up -d
docker compose ps ui
```

In the released v0.4.0 image, open **Настройки** and enter the
[client API key](#client-access). The pinned source build starts on a
sign-in page. Choose **По API-ключу** if both methods are offered, enter
the key and select **Войти**. Use **Профиль → Настройки подключения** to
switch keys later. Keep the key out of Compose and `.env`.
The browser calls `/v1` on the UI origin. Its proxy forwards requests
to `http://core:8090` even when the host API port changes. The UI has
no worker credentials, database access or signing volumes.

For the **Воркеры** tab in v0.4.0, follow [Web access for operators](#web-access-for-operators).
Use a dedicated operator client. Ordinary keys retain the task and format views.

This profile is for a local workspace. Core counts regular `/v1` requests from one
UI proxy together before authentication (60 requests per minute by default).
A busy tab can cause HTTP 429 in other tabs or clients using that proxy.
Wait for the interval in `Retry-After` before retrying. Core ignores
forwarded IP headers and keeps separate per-client quotas after authentication.

With `mise run up:ui`, previews and downloads use the workspace address.
No browser certificate setup is required. Nginx verifies storage over
HTTPS using the installation's public CA. Bootstrap copies only the public
certificate to the read-only UI mount. The original signature and expiry
still apply. API keys and browser cookies stay out of storage requests.

If you add another reverse proxy, forward `/octoconv/results/` and
`/octoconv/uploads/` to the UI. Preserve the signed path, query string and
`Range` header. Exclude signed URLs from request logs. For uploads the UI
only proxies signed GET requests for a primary media file with a signed
response type. Storage verifies the signature on every request.

Select an image, PDF, video or audio file in the queue to open it locally. For existing
jobs, choose **Открыть просмотр** in **Детали задачи**. The workspace can
compare two images or show PDF pages using the locally bundled PDF.js.
Original files are available to the owning client's API keys and non-viewer
users while retained. A viewer can open results. Images and PDFs have a
64 MiB viewing limit. The normal download link works for larger results.

With the updated `cad` profile and source-built UI, select **Конвертация → GLB**
for STEP, IGES or STL. On a retained CAD job select **Создать 3D-модель** to
submit a separate conversion. Open the finished model with **Открыть 3D-модель**.
A local STL can also be inspected before upload. WebGL 2 is required. GLB files
use the existing signed result proxy. Existing PNG previews stay available.
Fresh CAD installations use the v2 conversion manifest. Existing v1 approvals
stay pinned to STL export, including during restarts, renewals and remote joins.
They can display STL results directly. Enabling GLB requires the v2 manifest
and worker. Updating the container alone keeps the existing approval.

With the document worker available for the corresponding PDF conversion,
open a DOCX, ODT, PPTX or ODP in the queue or in job details. Confirm
**Подготовить PDF** to prepare a regular job in history. The UI uses
the retained input on the server when possible. Viewing a saved Office
result requires downloading it and uploading it as a new input. The tab
reuses the same job while the preview is cached in the current session.
Existing PDF results open immediately. PDF.js displays static pages and
slides using the layout and fonts available to LibreOffice. The browser
limit is 64 MiB per buffered file. Standard quotas and retention apply.

Under **Библиотека → Автоматизация**, create a rule for uploads, saved job
inputs or results, or moves into a folder. Choose an operation or an exact
workflow version granted to the client. Enable the rule explicitly. Existing
files stay untouched. Follow **Журнал запусков** to the created job.

Core runs the dispatcher automatically, even with the browser closed.
There is no new container or service credential. All Core replicas must be
upgraded before creating a rule. This upgrades the client's library index to
schema 2, which earlier Core versions cannot read. See [library automation](../../docs/API.md#library-automation)
for limits and recovery.

Open **Библиотека** to upload files or use **Сохранить в библиотеку**
in job details. The client shares one library, including favorites.
Read-only sessions see folders and saved results. Downloads and jobs
require the same authenticated API connection. The worker receives a
new task input and never accesses the library directly.

Files remain until deleted. The built-in MinIO supports the conditional
object writes used by the library. Preserve both `library/` and
`library-index/` in object-store backups and leave them outside job file
expiration rules. The per-client limit is 1,000 items and 100 MiB per file.
See the [API reference](../../docs/API.md#file-library) for storage details.

Choose **Читать книгу** for a reflowable EPUB or **Открыть Markdown**
for formatted text with an **Оригинал** view. Both open local files and
ZIP members in the browser. Search with Ctrl/Cmd+F or use **Оглавление**
to navigate chapters. A retained primary EPUB can be opened by its owner
when Core advertises `X-Octoconv-EPUB-Source: v1`. The EPUB limit is
64 MiB. Markdown uses the existing 4 MiB text limit. The reader does not
load external images, fonts or scripts.

Choose **Открыть таблицу** to inspect CSV or XLSX. The viewer reads the
selected sheet, including saved formula results, with a 16 MiB file limit.
Use **Исходник** to switch back to an accessible XLSX input from a PDF
result. Queue and ZIP viewing work locally, including for CSV files with
no conversion pair. The viewer never recalculates formulas or executes macros.

Choose **Открыть ZIP** on a local upload or saved ZIP result to browse
folders, search by path or text, preview a supported member and download
individual files. In job history, **Посмотреть ZIP** prepares an archive
of results from up to 20 selected jobs using the existing archive endpoint.
**Скачать ZIP** still downloads directly. The browser reads signed ZIP
results by range when possible. The UI supports classic single-volume ZIP
with Store or Deflate up to 260 MiB, 256 MiB expanded and 4,096 entries.
No archive worker or upload is required to inspect a local ZIP.

Select **Открыть просмотр** to read TXT, JSON or subtitles. The workspace
can display and search text up to 4 MiB. Choose SRT, VTT or JSON for timed
transcription with the `audio` profile. When the recording is available to
the user, clicking a phrase seeks to it. Viewer accounts can read the
transcript without access to the source recording.

Audio and video stream over temporary links with the configured download
lifetime. Use **Исходник** or **Результат** to switch sides and **Обновить ссылку**
if a link expires. The browser decides which codecs it can play. Click the
waveform to seek through an audio recording. For clips above 12 MiB or five
minutes, supported browsers show amplitude as the recording plays.

Direct API clients and the older v0.4.0 image still access storage over
HTTPS. They need a route to the storage host and must trust the
[installation's public CA](#client-access). Keep the private authority key
on the Core host.

| Optional setting in `.env` | Purpose |
|---|---|
| `UI_PORT=18080` | Change the loopback port from 8080 to 18080 |
| `OCTOCONV_UI_IMAGE=octoconv-ui:local` | Use a prebuilt local image instead of the pinned GHCR release |

To use a local checkout of the private UI, build it first with
`docker build -t octoconv-ui:local /path/to/octoconv-ui` and set the
image override above. Only use a trusted image as it handles API keys.
The remote worker overlay keeps the UI on loopback.

On a disposable installation run `bash smoke.sh --ui` to check the page,
the proxy's health endpoint, rejection of requests without a client key
and a ZIP job through the proxy. This uses the same temporary client and
cleanup as the [API check](#client-access).

To disable the UI, run `docker compose stop ui` before removing `ui`
from the profile list. The API and workers can keep running.

## Library search

The default stack keeps Core on `postgres:18`. The optional
[Search overlay](search.yaml) builds [OctoConv Search](https://github.com/tileforge/octoconv-search)
from a pinned public revision and runs a separate PostgreSQL 18 database
with pgvector. The offline bootstrap generates independent credentials
in two Docker volumes. Core shares a token with Search, which alone shares
the database password with `search-db`. Only Search and its database join
the internal `search-store` network. Keep the database port unpublished.

Core connects to Search through `unix:///run/search-api/search.sock`.
Bootstrap sets the socket directory to mode `0700` and owner `65534:65534`.
Search listens only on this socket, and Core mounts the volume read-only.
For a custom deployment, set `SEARCH_URL` to an HTTPS origin for a remote
service. Core accepts plain HTTP only on loopback and ignores proxy
settings and redirects.

**For a fresh workspace**, choose **Поиск по форме** in [guided setup](#guided-setup)
to install Search and the `cad-fingerprint` worker. For the API alone,
create `deploy/standalone/.env` with the first line below. Add the second
line to include STEP and STP geometry.

```dotenv
COMPOSE_FILE=compose.yaml:search.yaml
COMPOSE_PROFILES=cad-fingerprint
```

**For an existing installation**, use a maintenance window. Wait for active
work to finish and keep all current settings. Append `:search.yaml` to
`COMPOSE_FILE` or add the first line above if it is missing. For geometry,
append `cad-fingerprint` to the comma-separated `COMPOSE_PROFILES` list.
The `cad` profile is independent. Installing a worker alone through
worker management leaves the Search service disabled.

The workspace needs the [pinned local UI](#build-the-operator-ui-locally).
For example, a workspace with local accounts and geometry can use
`COMPOSE_FILE=compose.yaml:ui-source.yaml:accounts.yaml:search.yaml`
and `COMPOSE_PROFILES=ui,cad-fingerprint`. Keep its operator settings.
From the checkout root, apply the configuration and check health.

```sh
(unset COMPOSE_FILE COMPOSE_PROFILES && ./octoconv install --timeout 600)
./octoconv status
```

Check that both Search services report healthy. The Search health probe
checks its database. If enabled, `cad-fingerprint` gets its own certificate
and [approved manifest](../../cmd/standalone/manifests/manifest-cad-fingerprint.json).
Verify its ready session with
`docker compose exec -T core octoconv worker status cad-fingerprint` from
`deploy/standalone`. Normal worker quotas and admission checks apply.

Open a file's search action in the library. Core hashes each file for
byte copies, including renamed uploads. Only the CAD worker needs STEP
bytes for geometry. Search receives IDs, versions, digests and numeric
measurements. The size mode considers absolute scale. The shape mode
ignores uniform scaling. Scores rank candidates and cannot establish
part equivalence. See [the API](../../docs/API.md#library-search).

Indexing runs in the background. Uploads and downloads keep working during
an outage. After recovery Core retries pending work. A writer can rebuild
the current client's index in the workspace or with
`POST /v1/library/search/reindex`. This also retries failed geometry.
Backups omit Search storage and credentials. After recovery, enable the
overlay again to rebuild the index from the restored library. The installer
requires both `search-pgdata` and `search-db-secret` to exist or both to be
absent. If only one remains, restore its matching volume before restarting
or use a fresh pair of Search volumes to rebuild the index.

To roll back, let outstanding jobs finish, then run `docker compose down`
from `deploy/standalone` with the original settings. Keep all volumes.
Remove `search.yaml` from `COMPOSE_FILE` and `cad-fingerprint` from
`COMPOSE_PROFILES` before rerunning the installer. For byte copies alone,
keep the overlay and remove only the worker.

For a disposable API check, run `bash scripts/standalone-search-smoke.sh`
from the checkout root with Bash, Python 3, OpenSSL and Docker Compose.
It builds the pinned workers, generates STEP solids, checks visibility and
ranking, rebuilds the index and restarts Search. It uses its own project,
loopback ports and volumes, with automatic cleanup.

## Optional Sentry diagnostics

The built-in notification center works without Sentry. To opt in, append
`:sentry.yaml` to the existing `COMPOSE_FILE` in `deploy/standalone/.env`.
For a base installation without other overlays the settings are as follows.

```dotenv
COMPOSE_FILE=compose.yaml:sentry.yaml
SENTRY_DSN=https://publickey@sentry.example.org/42
SENTRY_ENVIRONMENT=production
SENTRY_UI_ENABLED=false
SENTRY_WORKERS_ENABLED=false
SENTRY_TRACES_SAMPLE_RATE=0
```

Use your own public project DSN. Keep the file private and out of version
control. Anyone with access to the resolved Compose model can see the DSN.
For a local UI build keep `compose.yaml:ui-source.yaml:sentry.yaml`.
Set `SENTRY_UI_ENABLED=true` to also accept sanitized workspace errors.
Set `SENTRY_WORKERS_ENABLED=true` for known operational failures from
Worker Protocol v2. Core handles delivery for local and remote workers.
Only Core needs the DSN and outbound access to Sentry. If the notification
center runs, a newly opened offline incident also sends a report. See
[worker events and exclusions](../../docs/API.md#worker-diagnostics).
Set `SENTRY_TRACES_SAMPLE_RATE=0.1` to time about one in ten successful
requests. See [reported data and limits](../../docs/API.md#optional-sentry-diagnostics).

To disable reporting, remove `:sentry.yaml` and the Sentry variables.
Use the same procedure for either change after installing the updated Core.

1. Schedule a maintenance window. Stop new submissions,
   [pause the affected roles](#pause-for-maintenance) and check that
   `ACTIVE` is zero for each role before replacing Core.
2. From `deploy/standalone` run `docker compose up -d --no-deps --wait core`.
3. If the workspace is running, run `docker compose restart ui` so its proxy
   resolves Core again. Reload the workspace and verify that `GET /v1/formats`
   through the workspace origin succeeds. The `X-Octoconv-Diagnostics: v1`
   header appears only when browser reports are enabled.
4. Check worker sessions and resume only the roles you paused.

Enabled UI reporting has separate per-IP and per-client request limits.
Backups omit the overlay and its settings. Enable them explicitly again
after a restore.

## Manage local workers in the workspace

Use a local Standalone installation with the pinned UI, such as a completed
[`mise run setup`](#guided-setup). The host owner starts the manager from
the installation checkout using the Docker context that owns the project.

```sh
mise run workers:manage
```

The equivalent command is `./octoconv manage-workers`. Leave it running.
It reconnects after Core restarts. Ctrl+C stops the manager after the
current operation. Workers keep running. The manager needs Docker access
and permission to update `deploy/standalone/.env`. Keep the checkout,
Compose files and Docker context under the control of trusted host users.

1. Sign in as an administrator or with the dedicated operator API key.
2. Open **Возможности → Воркеры → Установка и обновление**. Choose a
   package or filter by **Есть обновление**. The catalog refreshes as the
   manager connects. It lists one package per Compose profile. CAD includes
   four worker roles. The archive worker is always installed.
3. Check the current and target Git revisions, then confirm the action.
   The target is the revision in the current local `compose.yaml`. Updating
   a worker does not fetch a new Core checkout, choose an upstream branch
   or run a full deployment. The owner controls when to advance the checkout.
4. Wait for a fresh heartbeat. Return to **Воркеры** to inspect sessions.
   A paused worker stays paused. Retry a busy worker after its jobs finish.

Only local single-replica packages from the bundled Compose definitions
are supported. Use the built-in unquoted `COMPOSE_PROFILES=ui,...` line
in `.env`. Unset shell overrides for the Compose file and profile list.
For a distributed deployment, update workers on their own machines.
Existing manual [profile selection](#choose-more-workers) remains available.

The manager uses the install/update lock and an in-container Unix socket
via `docker compose exec`. It opens no network port. Neither Core nor the
workspace receives the Docker socket. The host checks the profile and
version before building and again before changing the installation.
It provisions new identities through bootstrap and configuration. Before
replacing containers, Core stops new assignments to the selected roles
only when they have no active slot holds. An independent installation
hold keeps the package out of dispatch until every role has a fresh
heartbeat and its container reports the approved version. Running
configuration again cannot release the hold or remove an operator pause.

On a failed start the manager attempts to restore the previous images or
undo a new profile. Check the host log and `mise run status` if the manager
loses contact with Core, or reports that recovery is required. The last
operation is held in Core memory. Closing a browser does not cancel the
action. After a host interruption, verify `.env` and reconcile the approved
deployment with `./octoconv install` in a maintenance window. If the
process was killed during replacement, verify the image versions and
fresh sessions for every role before clearing an outstanding installation
hold from `deploy/standalone` with
`docker compose exec -T core octoconv installer-gate <profile> open`.
An operator pause or permanent revocation still applies.

### Optional user service

For a persistent Linux user service, review
[`octoconv-workers.service`](systemd/octoconv-workers.service). Adjust
`WorkingDirectory` and `PATH` for your checkout and Docker command.
For an installation in `~/octoconv` use these commands from the repository root.

```sh
mkdir -p ~/.config/systemd/user
cp deploy/standalone/systemd/octoconv-workers.service ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now octoconv-workers.service
```

Use `journalctl --user -u octoconv-workers.service` for progress and
`systemctl --user disable --now octoconv-workers.service` to turn it off.

## Choose more workers

Set `COMPOSE_PROFILES` in `deploy/standalone/.env` to persist the selection.
Keep `ui` in that list if the workspace is enabled. Compose and the offline
issuer consume the same list. A CLI-only `--profile` flag does not configure
the issuer.

```dotenv
COMPOSE_PROFILES=image,cad
```

Changing profiles can restart Core. Schedule a maintenance window, stop new
submissions, [pause active roles](#pause-for-maintenance) and wait for running
jobs to finish. From `deploy/standalone`, apply the saved list in a subshell
so any exported `COMPOSE_PROFILES` does not override it.

```sh
(unset COMPOSE_PROFILES && docker compose up -d --build)
```

Check worker sessions and resume only the roles you paused. The archive
worker is always included. The optional profiles use these capabilities.

| Profile | Operations |
|---|---|
| `image` | Image conversion |
| `imagepdf` | A single PNG image to a one-page PDF |
| `image-render` | PNG preview of JPG, PNG, WebP, HEIC and TIFF images |
| `av-render` | Frame from an MP4, MOV, AVI, MKV or WebM video |
| `av-storyboard` | [Video contact sheets, automatic posters and timestamp maps](../../docs/API.md#video-storyboards) |
| `document-template` | [Fill Word templates from JSON and optional images](../../docs/API.md#word-templates) |
| `document-pdf` | [Merge PDFs, extract, split or rotate pages](../../docs/API.md#pdf-tools) |
| `document-render` | Preview of DOCX, ODT, XLSX, ODS, PPTX and ODP |
| `html-render` | HTML page preview |
| `ocr-render` | PDF page preview without text recognition |
| `pandoc-render` | Preview of Markdown, reStructuredText, Org and EPUB |
| `tectonic-render` | LaTeX preview, including supporting files |
| `document` | LibreOffice conversions between Office and OpenDocument formats and PDF export |
| `caddraw-diff` | [Compare two PDF sheets or DXF drawings](../../docs/API.md#compare-drawings) |
| `cad-fingerprint` | [Compare STEP and STP geometry in library search](#library-search) |
| `cad-drawing` | [Generate dimensioned PDF or SVG sheets from STEP, IGES or STL](../../docs/API.md#create-a-drawing-sheet) |
| `cad-repair` | [Repair STL meshes and report remaining defects](../../docs/API.md#repair-an-stl-mesh) |
| `cad-diff` | [Compare two STEP revisions and inspect changed volumes](../../docs/API.md#compare-step-revisions) |
| `cad` | Four independent workers for 3D conversion, 3D previews, drawing conversion and drawing previews |
| `audio` | Local transcription with the worker's packaged model |
| `av` | Audio and video conversion |
| `av-optimize` | [Optimize MP4, MOV, MKV, WebM, MP3, M4A and OGG](../../docs/API.md#file-optimization) in their original format. The default copies streams without re-encoding. |
| `ocr` | Text recognition |
| `ocr-searchable` | [Make scanned PDFs and images searchable](../../docs/API.md#searchable-pdf) |
| `image-optimize` | [Optimize JPEG, PNG and WebP](../../docs/API.md#file-optimization) in their original format |
| `document-optimize` | [Optimize PDFs](../../docs/API.md#file-optimization) locally with qpdf |
| `image-cutout` | [Remove an image background locally](../../docs/API.md#background-removal) with the optional IS-Net image. A separate container uses up to 3 GiB. |
| `diagram` | [Render Mermaid, PlantUML and Graphviz as SVG or PNG](../../docs/API.md#diagram-rendering) |
| `tabular` | [Convert CSV, XLSX, JSON and Parquet tables](../../docs/API.md#table-conversion) |
| `antivirus` | [Local ClamAV scanning, optional or required per client](../../docs/API.md#antivirus) |
| `docparse` | PDF to Markdown and structured JSON with Russian and English OCR |
| `html` | HTML to PDF |
| `pandoc` | Document format conversion |
| `probe` | Content sanitization |
| `tectonic` | LaTeX to PDF |

Enable `docparse` for [Docling PDF conversion](https://github.com/tileforge/octoconv-worker-docparse).
It has a separate worker identity and shares the document quota and timeout.
It works without the LibreOffice or OCR profiles. A fresh installation can use
`./octoconv install --profiles ui,docparse --timeout 900`. For an existing
installation append `docparse` to its profile list and keep all existing settings.
The image build fetches CPU packages and checksum-verified models. Allow
space for the image and a 6 GiB container memory limit. The parser requires
Linux Landlock ABI 3 or newer and seccomp. The first-page preview is optional.
See [supported document outputs](../../docs/FORMATS.md#pdf-document-structure).

Document and ImagePDF are independent of the `image` profile. For both
workers set `COMPOSE_PROFILES=document,imagepdf` and rebuild. The Document
worker requires Linux Landlock ABI 3 or newer. Keep the two temporary
filesystems private to each Document container. The startup check must
successfully render a sample and verify denied access outside the job.
Webhook delivery remains a separate service.

DocParse appears in conversion discovery and workflows after a live session
matches the current manifest. Starting a new installation without a ready
parser leaves the two pairs unavailable.

Before downgrading to a Core without DocParse support, stop new submissions
and workflow triggers, then drain all pending DocParse jobs and workflow
steps while the current Core is still running. Run
`docker compose exec -T core octoconv worker disable docparse`. Verify disabled
dispatch with `octoconv worker status docparse` inside Core and confirm both
pairs are absent from `GET /v1/formats`. Stop every DocParse replica and
remove the profile with the current installer before changing Core versions.
An older Core cannot enforce the document quota for this capability or
disable a persisted approval by removing an unknown profile.

ImagePDF requires the approved `octoconv.convert.imagepdf` manifest.
Standalone runs admission and scheduling in the same Core container, so
`IMAGEPDF_ADMISSION_ENABLED` defaults to `true` here. Set it to `false`
before a rollback to stop new work while keeping the worker profile
enabled for existing jobs. See [ImagePDF rollout](../../docs/OPERATIONS.md#imagepdf-rollout).

Core lists PNG to PDF under `operations.convert.image` while the role is enabled.
Submit one PNG with `operation=convert` and `target=pdf`. The client quota
and attempt timeout use the image class. Assignments are exclusive to
ImagePDF. Disabling the role removes this pair from discovery and new jobs.

On a disposable installation with both profiles, run
`bash smoke-pdf.sh` from `deploy/standalone`. The script needs Bash,
curl, Python 3 and Poppler's `pdfinfo`. It submits the sample PNG and ODT,
downloads both signed results with the installation CA, verifies a single
page in each PDF and revokes the temporary client key. The jobs remain
in history.

Drain outstanding work before removing a profile. Run `docker compose down`
with the original profile list, edit `.env` and start again. On startup, configuration stops dispatch to removed profiles, including new
workflow admissions. It preserves the identity and approval for reactivation.

### Automatic conversion previews

With compatible Core and workers, send a JSON string as a separate
multipart field on a normal conversion. For example, with the `av`
profile and an API key in `OCTOCONV_API_KEY`, run

```sh
curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F file=@movie.mp4 -F target=webm \
  -F 'preview={"enabled":true,"sizes":[128,512,1280],"format":"webp","animated":true}' \
  http://127.0.0.1:8090/v1/jobs
```

This feature starts disabled. The conversion worker generates previews
from the original file. Each preview is optional and appears in `outputs`
when available. The primary download remains in `download_url`. It does
not require the corresponding standalone render profile. For the checkbox
in the workspace use [the local UI build](#build-the-operator-ui-locally).
The v0.4.0 UI predates this option.

Automatic document previews scan at most eight pages. Pandoc previews
require Landlock ABI 4 or later to deny TCP connections. ImagePDF limits
the optional PNG decode to 32 million pixels. See [the HTTP API](../../docs/API.md)
for supported conversions and preview settings.

### Enable PNG previews

Each new `-render` profile starts a dedicated container with its own
worker identity, manifest and slots. Conversion profiles keep their current
behavior. The `cad` profile still includes both rendering roles. To add
image and document previews to an installation with the UI and image
conversion, set the following in `deploy/standalone/.env`.

```dotenv
COMPOSE_PROFILES=ui,image,image-render,document-render
```

Run `docker compose up -d --build` from that directory. Check
`docker compose exec -T core octoconv worker status image-render` and
`operations.render` in `GET /v1/formats`. Submit `operation=render` and
`target=png` with a source file. Each new renderer produces a 1280 × 1280
PNG. The optional profiles accept no conversion settings. Image size
checks still apply. For TIFF, the width and height must be readable in
the first 64 KiB of the file. See
[PNG previews](../../docs/API.md#http-api) for job status and downloads.

## Manage workers

Run these commands from `deploy/standalone` on the Core host. Core reads
its mounted database credential. No additional key or port is needed.

```sh
docker compose exec -T core octoconv worker list
docker compose exec -T core octoconv worker status archive
docker compose exec -T core octoconv worker list --json
```

Use the exact role shown by `list` (for example `cad-render`) or its UUID.
One row covers all local and remote replicas of the same role. A dash in
the role column means the local catalog could not verify the name. Use
the UUID after checking the identity. `status ROLE --json` returns one
object with session IDs, last heartbeats and active attempts. `list --json`
returns an array.

| Dispatch | Meaning |
|---|---|
| `enabled` | Core can assign work when a session has capacity. |
| `disabled` | An operator paused this role. |
| `inactive` | The deployment has removed the profile. Restore it before using `enable`. |
| `revoked` | The identity has permanently lost access. |

`READY/OPEN` counts responsive, non-draining sessions among open sessions.
A paused worker can stay connected and ready. `ACTIVE` counts attempts
still holding slots.

### Web access for operators

Use a dedicated client for the [web workspace](https://github.com/tileforge/octoconv-ui).
Create it with the command under [Client access](#client-access) and put the
printed **client UUID** in `deploy/standalone/.env`. Keep the API key private.

```dotenv
OPERATOR_CLIENT_IDS=<client-uuid>
```

Run `docker compose up -d --no-deps core` after changing the list. If the
workspace is running, run `docker compose restart ui` so the proxy resolves
the new Core address. Enter the operator client's API key using the
navigation provided by the installed UI.

| UI | Connection | Worker controls |
|---|---|---|
| Released v0.4.0 or older source builds with separate tabs | **Настройки** | **Воркеры** |
| Pinned source build | **По API-ключу** on the sign-in page | **Возможности → Воркеры** |

Use the [local source build](#build-the-operator-ui-locally) for the full
[workspace navigation](#workspace-navigation), including **Мониторинг**,
[client management](../../docs/API.md#clients-and-api-keys) and the audit log.

Operator identities are read-only in the workspace. An empty list grants no operator access.
Multiple UUIDs are comma-separated. This grants access to all operator
routes, including system presets, usage and workflows. Remove the UUID and
recreate Core to withdraw these privileges.

### Workspace navigation

The grouped menus below require [UI #46](https://github.com/tileforge/octoconv-ui/pull/46)
or a newer source revision. If the current pin predates that change, keep
using the separate tabs. In a compatible [local UI build](#build-the-operator-ui-locally),
open **Возможности → Форматы** to check the status of each operation and
format pair. Select a worker to see its sessions, or use its format count
to return to the filtered table. Worker details are operator-only.
See [availability](../../docs/API.md#format-availability) for status meanings.

Open **Управление** for queue, storage, client access, users, settings and
audit. On narrow screens use the side menu. Use **Профиль** for connection
settings, password changes and sign-out. Older released images may still
show separate navigation items.

### Conversion workflows

Use the [pinned workspace](#build-the-operator-ui-locally) to publish and
run single-file workflows. The built-in ZIP worker alone has no compatible
chain. To try JPEG → PNG → PDF, enable the `image` and `imagepdf` profiles.
For a **new** installation run the following command from the checkout.

```sh
mise run up:ui -- --profiles image,imagepdf --timeout 600
```

For an existing installation, preserve the current profiles and overlays,
add `image,imagepdf` to `COMPOSE_PROFILES` and follow the [update](#update)
procedure. Check both workers with `mise run status`.

1. Sign in as an administrator or use a dedicated operator key.
2. Open **Цепочки → Новая цепочка**. Choose **JPEG**, then **PNG** and **PDF**.
3. Enter a name and check the clients that can run this version. Include
   your own client if you plan to test it. Click **Опубликовать версию 1**.
4. As an authorized client open **Цепочки → Запустить**. Select a JPEG,
   check the deadline in minutes and click **Запустить цепочку**.
5. Open **Детали задачи** to see the steps and download the final PDF.

Published versions and grants are immutable. **Новая версия** starts
from a previous definition. Check access before publishing because it
does not revoke earlier grants. See the [API contract](../../docs/API.md#conversion-workflows).

### Local user accounts

The [pinned workspace](#build-the-operator-ui-locally) supports personal
logins without an external identity provider. Existing API keys still work.
Each user belongs to one client. Everyone in a client shares its files,
jobs and presets. Use different clients for separate teams.

1. Use a [dedicated operator client](#web-access-for-operators) created with
   the CLI. Keep its original key available for administrator recovery.
2. In `deploy/standalone/.env`, keep the existing profiles, operator IDs
   and overlays. Append `:accounts.yaml` to `COMPOSE_FILE`. A local source
   build on the default UI port uses the following settings.

   ```dotenv
   COMPOSE_PROFILES=ui
   COMPOSE_FILE=compose.yaml:ui-source.yaml:accounts.yaml
   WORKSPACE_ORIGIN=http://127.0.0.1:8080
   ```

   The overlay defaults to `http://127.0.0.1` with the configured UI port.
   For remote access set the exact public HTTPS origin. Forward the UI, `/healthz` and
   `/v1/` under that origin, including Origin, Authorization, Cookie and
   Set-Cookie headers. Serve the workspace from a dedicated trusted host.
3. During maintenance stop new submissions, [pause the affected roles](#pause-for-maintenance)
   and wait for `ACTIVE` to reach zero. From `deploy/standalone` run
   `docker compose up -d --no-deps --wait core` and `docker compose restart ui`.
   Verify the workspace connection and resume only the roles you paused.
4. Select **По API-ключу**, sign in with the operator key and open **Управление →
   Пользователи → Добавить пользователя**. Select the dedicated operator
   client to create the first **Администратор**. Share the initial password
   privately. The user can change it under **Профиль**.
5. For ordinary clients choose **Участник** or **Наблюдатель**. Use
   **По логину** on the sign-in page. See the
   [role matrix and session rules](../../docs/API.md#local-workspace-accounts).

Remove the accounts overlay and repeat the maintenance procedure to disable
browser sessions. The database retains accounts. Backups omit the overlay
and origin. [Standalone recovery](BACKUP.md#restore-on-a-clean-host) automatically disables
restored local accounts, clears their passwords and invalidates their sessions.
Review each role, set a new password and then enable access with the operator key.

### Notification center

Select the bell in the [pinned workspace](#build-the-operator-ui-locally).
**Все уведомления** shows open incidents and recovery history. **Правила**
configures shared thresholds. Operators can mark notifications read or
take ownership of an incident. The workspace polls while visible, and
Core continues to check services when the browser is closed.
The released UI v0.4.0 does not include the notification center.

Clients in `OPERATOR_CLIENT_IDS` have access to the [built-in inbox](../../docs/API.md#operator-notifications).
Core checks worker availability, queue delays, failures, CPU, the object
store and optional certificate expiry. Alerts and shared thresholds are
stored in PostgreSQL. No external notification account is needed.
Use an independent health check to detect a complete Core or database outage.

### Incident webhook

To send opening and closing events to a trusted HTTPS service, configure
Core on the host. No extra worker, operator login or browser tab is needed.
The feature is off by default. Use a dedicated signing key, separate from
client webhooks and API keys. Make it readable by Core's unprivileged user.
Keep it outside the checkout in a private host directory. For example,
create a new key once on the Docker host.

```sh
(
  set -eC
  umask 077
  dir="$HOME/.config/octoconv/incident-hook"
  mkdir -p "$dir"
  chmod 700 "$dir"
  openssl rand -hex 32 > "$dir/signing-key"
  chmod 444 "$dir/signing-key"
)
```

The directory restricts access on the host. Compose mounts only the file
read-only in Core. Share the line of text securely with your receiver.
Append `:notifications.yaml` to the existing `COMPOSE_FILE` in
`deploy/standalone/.env`. Keep all existing overlays. A base installation
would use the following settings with its own endpoint and absolute key path.

```dotenv
COMPOSE_FILE=compose.yaml:notifications.yaml
NOTIFICATION_WEBHOOK_URL=https://alerts.example.org/octoconv
NOTIFICATION_WEBHOOK_SECRET_FILE=/absolute/path/to/incident-hook/signing-key
```

Deduplicate deliveries using `event_id`. The
[delivery contract](../../docs/API.md#incident-webhook) describes signature
verification, event fields, ordering and retries. The host controls
the destination. Choose an HTTPS URL with a trusted certificate and no
credentials, query or fragment.

After upgrading Core, use a maintenance window for enabling, disabling or
changing the webhook. Stop new submissions, [pause affected roles](#pause-for-maintenance)
and wait for `ACTIVE` to reach zero. From `deploy/standalone` run
`docker compose up -d --no-deps --force-recreate --wait core`. If the workspace
is running, run `docker compose restart ui` and check `GET /v1/formats` on the
workspace origin. Verify worker sessions and resume only the roles you paused.
To disable, remove `:notifications.yaml` and both variables before this procedure.
Restores omit external delivery settings. Keep the key and receiver configuration
separately. Unexpired deliveries can resume if the same URL is re-enabled.

### Operator audit log

Open **Управление → Журнал аудита** to review committed changes to client access, keys, quotas,
worker dispatch, system presets and workflows. Select the history icon
on a client's card to filter by that client's ID. Expand a row to compare
old and new limits or see the public serial used to revoke a replica.

The [audit API](../../docs/API.md#operator-audit-log) identifies the operator
client for HTTP calls. Local management commands are labeled CLI. Events
remain in PostgreSQL across restarts. Migration 0040 creates the log with
no earlier history. Upgrade the management commands along with Core.
The default released UI v0.4.0 does not have the audit tab.

### Server settings

Open **Управление → Настройки сервера** in the [pinned UI](#build-the-operator-ui-locally) to change
admission, upload size, result link lifetime and the default history page
size. Review the changes and confirm before they take effect. Clear a
numeric field to inherit its host value. **История изменений** opens the
settings audit log. The released UI v0.4.0 does not include this section.

All clients in `OPERATOR_CLIENT_IDS` can [manage server settings](../../docs/API.md#server-settings).
The initial policy accepts jobs and inherits the host limits. A pause blocks
new submissions and repeats across clients. Existing jobs continue and the
pause survives restarts, updates and backup recovery. Check the policy
after restoring a backup. Keep operator access available to resume admission.

### Queue controls

Open **Управление → Очередь** with an operator key in the [pinned UI](#build-the-operator-ui-locally).
Search by client or job ID and filter by engine, priority and state.
Use the history icon to check changes for a particular job. The released
UI v0.4.0 does not include this section.

The [operator queue](../../docs/API.md#operator-queue) controls waiting
Worker Protocol jobs across clients. Operators can change priority, pause,
resume or cancel a queued job. A pause keeps the job's deadline and counts
toward client limits. Upgrade all Core instances before pausing work.
Older Core versions ignore the pause flag and may assign the job.

### File storage and cleanup

Use the [pinned UI](#build-the-operator-ui-locally) and an operator key.
Open **Управление → Хранилище** to inspect object usage and change automatic cleanup.
You can disable expiration separately for inputs and results. The released
UI v0.4.0 does not include this section.

Core manages expiration in the dedicated object store. Standalone keeps
the seven-day default for both inputs and results. All operator keys in
`OPERATOR_CLIENT_IDS` can [change file lifetimes](../../docs/API.md#storage-and-file-expiration)
for the whole installation. The setting survives restarts. Shorter lifetimes
also apply to existing objects. Back up any files you need to keep first.
When rolling back to Core without storage administration, the old service
will restore its original expiration rules on startup.

### Remote worker access

The [optional enrollment controls](REMOTE.md#optional-operator-controls-in-the-web-workspace)
require the remote overlay, a role allowlist and explicit
`WORKER_ENROLLMENT_ADMIN=true` on the host. Adding the UI alone does
not open a remote listener or give operators invitation privileges.
Operators can use **Возможности → Воркеры → Удалённые подключения** to create or cancel
a one-time invitation and revoke an individual remote replica. The
worker's private key is generated on its own host with `worker join`.

### Worker metrics

Operators can request slots, queue depth, outcomes and mean duration with
`GET /v1/system/workers?include=dispatch&window=24h`. Choose `1h`, `24h`
or `7d`. Free slots reflect the capacity of ready sessions within the role's
limit. For example, a role with a limit of four and one single-slot session
can accept one job when idle. Paused roles have no free slots.

Resource history starts when Core receives measurements. The
released UI v0.4.0 supports dispatch controls. To view charts, use
[the local UI build](#build-the-operator-ui-locally).

Local workers include process uptime and the configured source revision
(`git-` and the first 12 commit digits) in their heartbeats. Rebuild the
workers when updating the checkout to keep the image and revision in sync.
With private cgroup v2 namespaces they also report container memory usage
and CPU usage, including child processes. 100% CPU means one logical CPU.
Unavailable counters are omitted.

To disable resource reporting for all local workers, set
`OCTOCONV_WORKER_METRICS=0` in `deploy/standalone/.env` and recreate the
workers with `docker compose up -d` after draining active jobs. This also
omits version and uptime. Core still tracks slots, queues and job outcomes.
[Remote workers](REMOTE.md) opt in separately.

### Pause for maintenance

```sh
docker compose exec -T core octoconv worker disable archive
docker compose exec -T core octoconv worker status archive
# Wait for ACTIVE to reach zero before stopping any replicas.
# After maintenance, resume dispatch.
docker compose exec -T core octoconv worker enable archive
```

`disable` blocks new protocol assignments and removes the role from
catalog lookup and workflow admission. Running attempts can finish.
Queued work keeps its original deadlines and may expire during the pause.
Replicas can still connect and renew certificates. The pause survives
restarts and profile changes. Upgrade all Core processes before using
this feature. Older schedulers ignore the pause stored by migration `0036`.

To retire only the sessions currently connected, run
`docker compose exec -T core octoconv worker drain archive`. New sessions
can immediately take work, including those started by Docker's restart
policy. Use `disable` first if the role must stay idle.

### Withdraw trust

To withdraw a compromised role, run this command on the Core host, replacing
`image` with the exact worker service name, for example `cad-render`.

```sh
docker compose exec -T core octoconv worker revoke image --confirm
docker compose stop image
```

The existing `/bin/sh /launcher revoke image` command remains available
for scripts. Both commands permanently disable **all replicas** of that worker UUID in the database,
close active sessions and fence their assignments. Already issued object URLs
can remain valid until expiry. Neither certificate renewal nor a restart restores
trust. Only use this for compromise. Replacing a revoked identity requires
a separate operator-managed migration of the capability to a new UUID.

**Rollback after revocation.** Keep the worker listener closed on versions
that predate the revocation marker. Core also records serial denials for
certificates seen in sessions, but older binaries cannot block unseen
certificates for the UUID. Before reopening an older listener, replace the
trusted client CA and reissue certificates only to trusted roles. Never
roll back to the previous trust bundle after a compromise.

If host ports or LAN routes overlap, choose different values in `.env` before
starting. Defaults are `API_PORT=8090`, `FILES_PORT=19100` and
`STANDALONE_SUBNET_PREFIX=10.232.254`. The prefix reserves three /27 networks
starting at .0, .32 and .64. Use the chosen file port in client commands.

## Trust and lifecycle

1. The network-isolated `bootstrap` job generates a private CA, application
   secrets and a stable UUID per enabled capability. It issues distinct client
   and server certificates. Client URI SANs use `urn:octoconv:worker:<uuid>`.
2. The `configure` job migrates the dedicated database, ensures the storage
   bucket exists and registers the exact bytes of each
   [bundled manifest](../../cmd/standalone/manifests). Conflicting approvals
   stop setup. Workers cannot submit manifests for approval.
3. The [launcher](launch.sh) reads each service's own read-only files. It
   supplies the existing six worker variables internally. Workers have no
   database or Redis credentials. Core verifies TLS 1.3, the client identity,
   revocation status and the approved manifest digest.
4. The network-isolated `renew` service checks certificates daily. It reads
   the CA volume read-only and has no application secret volumes. Leaf
   certificates last 90 days. With 30 days remaining, the issuer publishes
   a new key pair and certificate by switching a directory link. The launcher
   checks for that change every minute and requests a graceful shutdown.
   Docker restarts the process with its new files. Core retires the previous
   worker serial when the replacement establishes its first session. A failure
   in one worker directory is reported and retried without blocking others. Allow for a short service
   interruption. The 10-year root requires planned manual replacement.

Treat access to the Docker daemon or the signing volumes as administrative
access. Protect backups of all volumes together, including the CA, service
identities, API salt, storage credentials and database. Keep the CA private key
off the host filesystem outside protected Docker storage and backups.

`docker compose down` preserves the installation. Removing volumes destroys
its data and trust state. If a credential or manifest check fails, stop and
restore the matching volumes or review the upgrade before continuing.
Never copy credentials from another installation.

## Maintaining the catalog

For a worker update, review the pinned source commit and the corresponding
manifest together. For each affected role, set `OCTOCONV_WORKER_VERSION`
to `git-` followed by the first 12 digits of the source commit. Copy the
exact worker manifest bytes, including whitespace.
Changing an approved manifest requires a coordinated catalog migration and
worker rollout. Keep the existing operator-managed deployment for custom PKI
and externally managed manifests.

From the repository root, run `go test -tags=integration ./cmd/standalone`
to check the expanded Compose configuration. With `DATABASE_URL` pointing
to a disposable PostgreSQL database, `go test -tags=integration
./internal/workerproto -run '^TestStandaloneCatalog$'` tests all approvals and
conflicts. The protocol test suite resets worker tables in that database.

## Antivirus profile

Add `antivirus` to `COMPOSE_PROFILES` in the installation's `.env` and
run the normal update. The installer also offers this profile on first
setup. Allow time and outbound HTTPS and DNS for FreshClam's first database
download. FreshClam uses a dedicated network and writable database volume.
The scanner has networking disabled and reads that volume through a read-only
mount. Only the protocol worker has mTLS credentials. The scanner socket
is shared privately between the worker and clamd.

Check `docker compose ps antivirus antivirus-updates antivirus-daemon` and
the FreshClam logs before changing policies. Allow up to 4 GiB for clamd
during reloads. A database older than 72 hours blocks mandatory intake.
Confirm a report on a normal file using optional mode before enabling
required mode. If a worker is stopped, clients in required mode cannot
upload files until the worker returns or an operator changes the policy.

A negative report has limits. ClamAV inspects supported formats within
configured limits. It may not recognize every threat or unsupported nested
format. Keep normal file validation, decompression limits and isolation
enabled. See [client policy and scan reports](../../docs/API.md#antivirus).
