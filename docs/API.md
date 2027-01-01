# HTTP API

[Back to OctoConv](../README.md) · [Documentation](README.md)

Use `Authorization: ApiKey <raw-key>` for integrations. The optional
[local workspace](#local-workspace-accounts) also accepts browser sessions.
Only the login endpoint can start a session without a credential.
`GET /healthz` is public and checks Postgres, Redis and S3.

| Route | Purpose |
|---|---|
| `POST /v1/jobs` | Create a conversion job from a multipart upload |
| `POST /v1/jobs/sync` | [Wait briefly for a result](#short-waits-for-job-results) |
| `GET /v1/jobs` | List the caller's jobs, paginated |
| `GET /v1/jobs/{id}` | Job status, and a presigned download URL once `done` |
| `GET /v1/jobs/{id}/events` | Server-sent progress and optional [CAD draft events](CAD.md#optional-progressive-preview) for one job |
| `POST /v1/jobs/{id}/cancel` | Cancel a `queued` or `active` job |
| `POST /v1/inspect` | Inspect a file synchronously after any applicable antivirus check |
| `POST /v1/diagnostics/ui` | Optional authenticated workspace error report |
| `GET /v1/formats` | Supported operations and format pairs, from the live registry |
| `GET /v1/capabilities` | Format availability and operator-only worker links |
| `GET /v1/workflows` | Workflow versions granted to the current client |
| `GET /v1/system/workflows/catalog` | Single-file transitions for the administrator's editor |
| `GET /v1/system/workflows`, `POST /v1/system/workflows` | List and publish immutable definitions and grants |
| `GET /v1/jobs/{id}/workflow` | Inspect the admitted steps of a job owned by the caller |
| `/v1/presets` | Named conversion presets: create, list, show, update, deactivate |
| `/v1/system/presets`, `/v1/system/usage` | Operator-only; non-operators get `404`, never `403` |
| `/v1/system/notifications` | Operator inbox, incident assignments and shared alert rules |
| `/v1/system/settings` | Operator settings for job submission, upload size, download links and history |
| `/v1/system/queue` | Operator queue, priorities and dispatch controls |
| `/v1/system/storage` | Operator file lifetimes, automatic cleanup and object counts |
| `GET /v1/system/audit` | Operator log of committed administrative changes |
| `GET /v1/system/worker-packages` | Standalone administrator catalog and latest operation |
| `POST /v1/system/worker-packages` | Request installation or a pinned update of one local worker package |
| `GET /v1/system/workers?include=dispatch` | Operator list of workers, dispatch state and open sessions |
| `POST /v1/system/workers/{worker_id}/disable` | Pause new assignments for every replica |
| `POST /v1/system/workers/{worker_id}/enable` | Resume a paused worker |
| `POST /v1/system/workers/{worker_id}/drain` | Drain sessions that are currently open |

## Short waits for job results

Check for `X-Octoconv-Sync-Jobs: v1` on authenticated `GET /v1/formats`
before offering direct downloads. This indicates that the caller can submit
jobs and Core supports streaming results. Normal admission checks still apply.
If the header is absent, use the asynchronous route from the start. Never
replay an uncertain synchronous submission as an asynchronous upload.

`POST /v1/jobs/sync` accepts the same multipart form as `POST /v1/jobs`.
The usual workers, quotas, callbacks, history and retention rules apply.
The optional `wait` query parameter gives the worker 0 to 30 seconds after
admission (default 5). Upload and download time are separate.

```sh
curl -sS -D headers.txt -o response.bin -w '%{http_code}\n' \
  -H "Authorization: ApiKey $API_KEY" -F file=@photo.jpg -F target=webp \
  "$BASE_URL/v1/jobs/sync?wait=5"
```

Check the status before treating the body as a file. The `Location` header
points to the admitted job. Fetch that path with the same credentials to
get all outputs, including optional previews.

| HTTP | Response |
|---|---|
| 200 | Primary output bytes as an attachment |
| 202 | JSON with `job_id`. Poll `Location` after `Retry-After`. Also used for zero wait or when all 16 waiting or streaming slots are busy |
| 409 | JSON with `job_id` and terminal status `failed` or `canceled` |
| 503 | Admission paused or result unavailable. If `Location` is present the job already exists |

Disconnecting after admission leaves the job running. Repeating the POST
would create another job. Use the asynchronous endpoint for long tasks or
jobs without a primary output.

## Format availability

When authenticated `GET /v1/formats` advertises `X-Octoconv-Capabilities: v1`,
request `GET /v1/capabilities` for the directory shown in **Возможности**.
It includes registered pairs with no assigned worker and matches approved
workers by operation, source and target. A preview and a conversion of the
same file can have different owners and different states.

- `ready` means an eligible worker has a current, non-draining open session
  with a recent heartbeat or opening time. It can still be busy.
- `paused` means dispatch is paused by an operator.
- `unavailable` covers missing assignments, disabled profiles, revoked workers,
  stale or expired sessions and unsupported server settings.

The response contains `accept_jobs` and `formats`. A global intake pause is
independent of worker status. Each entry carries `operation`, `from`, `to`,
`engine` and `status`. Clients with operator permissions can also see the
worker UUID and capability ID for a registered mapping, including inactive
ones. Other clients never receive worker identifiers or session details.
Only use the original `/v1/formats` response to populate conversion choices.
The directory is advisory and does not change admission, quotas or routing.

## Conversion workflows

A workflow runs 2–8 steps on a single uploaded file. The primary output
of each step becomes the next step's input. Only the final result is
downloadable. See the [Standalone example](../deploy/standalone/README.md#conversion-workflows).

Discover support via `X-Octoconv-Workflows` on `GET /v1/formats`. The
values are `manage` for administrators and operator keys, `view` for viewers,
and `run` for other clients. Management rights alone do not grant execution.
A client needs a grant for the exact published version.

1. Administrators use `GET /v1/system/workflows/catalog` for enabled
   transitions. The catalog returns the caller's `client_id` and `steps`.
   Each step includes the exact capability ID and version, formats, engine,
   operation and time budget. Only capabilities with one required `source`,
   one required `primary`, and support for empty parameters are eligible.
   The catalog reflects dispatch policy, not a guarantee of a live replica.
2. Publish with `POST /v1/system/workflows`. Select at least one client.
   Use the catalog's capability IDs and versions, matching adjacent formats,
   `input_role=source`, `output_role=primary` and `parameters={}`. Names cannot
   contain `@`. Reusing a name and version returns 409. Publishing a new
   version leaves earlier versions and grants intact. The body limit is 8 KiB.
3. `GET /v1/workflows` returns only the caller's grants, including the
   ordered format pairs, `available` and `budget_seconds`. An unavailable
   version stays visible with a zero budget. A paused or replaced capability
   must be re-enabled or a new version published. Core checks the chain
   again on submission.
4. Send one multipart `file`, `workflow=name@version` and an RFC 3339
   `deadline` to `POST /v1/jobs`. Allow more than the combined step budgets
   for upload, queueing and processing. Omit target, preset, options and
   conversion previews. A 201 response identifies the queued job.
5. `GET /v1/jobs/{id}` returns `X-Octoconv-Workflow: v1` for a workflow.
   Fetch `GET /v1/jobs/{id}/workflow` for the step list and `current_step`
   while active or queued. The optional `X-Octoconv-Workflow-Ref` contains
   the percent-escaped name and `@version`. For failures or cancellations
   `X-Octoconv-Workflow-Stopped-Step` identifies the last selected step
   when known. Terminal jobs keep `current_step: null`. Step numbers describe
   the order of operations and do not estimate percentage complete.

## File library

A library belongs to the client selected by authentication. Check the
`X-Octoconv-Library` header on `GET /v1/formats`. Client keys and writable
sessions receive `write`. A viewer receives `read`, sees folders and saved
results, and cannot read source copies or direct uploads. All users with
write access share folders, stars, names and deletions. IDs in another
client's library return the same 404 as missing items. No endpoint accepts
a client ID or storage key.

| Request | Effect |
|---|---|
| `GET /v1/library` | List up to 50 files, newest first, all folder names and visible totals. Combine `folder` (UUID), `favorites=true`, `q` (case-insensitive substring) and `offset`. |
| `POST /v1/library/folders` | Create a top-level folder with `name`. Names are unique regardless of case. |
| `POST /v1/library/upload` | Send raw bytes with Content-Length, Content-Type `application/octet-stream` and `X-Octoconv-Filename` containing a percent-encoded UTF-8 basename. Optional `folder` query parameter. |
| `POST /v1/library/files` | Copy one existing job artifact. Send `job_id`, `side` (source or result), zero-based `ordinal` and `folder_id`. The server resolves the key for the owned job. |
| `GET /v1/files/{file_id}/preview` | [Render a private image at the requested width](#dynamic-file-previews) |
| `GET /v1/library/{file_id}/content` | Download the selected file as an opaque, uncached attachment. |
| `PUT /v1/library/{file_id}` | Supply the current `version`, new `name`, `folder_id` and `favorite` boolean. File extensions cannot be changed. A folder has an empty parent and cannot be starred. |
| `DELETE /v1/library/{file_id}?version=…` | Delete the selected copy or an empty folder. Does not delete job files. |
| `POST /v1/library/{file_id}/jobs` | Start a job with the same JSON fields as an input repeat. Core stages a fresh input and applies normal admission, format, option and quota checks. |

For example, submit `{"operation":"archive","target":"zip"}` to the library
job endpoint to pack the saved file with its current name. This requires
the archive worker. The original library file is unchanged.

Use an empty string for `folder_id` outside folders. On 409 refresh the
listing before another edit. Conflicts also include duplicate folder names,
nonempty folders and capacity exhaustion. Do not automatically retry
uncertain writes. Library contents do not expire with the task or its files.
Saving a result makes it visible to the client's read-only sessions as well.

Each client has room for 1,000 files and folders combined, including pending
writes and deletions. Each nonempty file can be up to 100 MiB. Direct uploads
also respect the server's current upload limit and intake slots. Job creation
can reject an otherwise valid library file if the selected conversion or
multipart request exceeds a limit. The library has no effect on the advertised
conversion pairs.

The dedicated object store must support conditional PUT with If-Match
and If-None-Match. Core uses `library/<client>/<file>` for immutable objects
and `library-index/<client>.json` for a bounded per-client index. Back up
and restore both prefixes together. A failed object removal can leave
bytes in storage after the index hides the file. Subsequent saves, uploads
and folder creation retry removal of up to four pending objects. Abandoned
write reservations become eligible after ten minutes.

## Library search

Look for `X-Octoconv-Library-Search: v1` on `GET /v1/formats`.
Search is optional and uses your existing library permissions. The server
takes the client identity from authentication. It checks current file
versions and access again before returning results.

```http
GET /v1/library/{file_id}/similar?mode=duplicates&limit=10
```

| Mode | What ranks first |
|---|---|
| `duplicates` (default) | Other files with the same SHA-256, including renamed copies in any format. |
| `shape` | STEP/STP copies, then parts with similar proportions and hole features regardless of scale. |
| `size` | As for shape, with an additional penalty for differences in physical scale. |

`limit` accepts 1 to 20. Each item in `matches` has a `file` entry,
`match` (`duplicate` or `similar`) and a `score` from 0 to 1. Only
`duplicate` means the digests matched. Even a similarity score of 1
does not prove two parts are identical. For similar parts, `scale` is
the cube root of the volume ratio (candidate over source), and
`holes_delta` is the difference in detected hole counts.

`status` describes the selected file. With `indexing`, retry later.
With `unavailable`, try duplicates instead. `ready` may include partial
results. Compare `indexed` with `total` for the current mode and visible
files, including the selected file. Invalid solids can remain unindexed
for geometry. A hidden or missing file returns 404. On 503 retry later.

Writers can send `POST /v1/library/search/reindex` without a body. It
clears the client's derived index and returns `202 {"status":"indexing"}`.
Rebuilding can submit new CAD jobs subject to normal quotas. Uploads and
downloads continue if Search goes offline.

## Dynamic file previews

Before requesting thumbnails automatically, check both permissions and
[format availability](#format-availability).

1. Look for `X-Octoconv-Library-Previews: v1` on `GET /v1/formats` and a
   `render` pair from the source format to PNG. The header indicates access
   to the endpoint. Viewers and older servers omit it.
2. With `X-Octoconv-Capabilities: v1`, check `GET /v1/capabilities` for
   `accept_jobs: true` and `status: ready` on the matching `render` pair.
   The optional `gallery` object supplies `enabled`, `width`, `format` and
   `cad_mode`. Skip preview requests when `enabled` is false. Older Core
   versions omit this object and use the original gallery defaults.
   The static CAD registry can include STEP to PNG without an approved
   worker. Skip automatic requests for any pair whose availability cannot
   be confirmed. Other ready formats can still generate thumbnails.

`X-Octoconv-Previews` describes the separate option to generate previews
during conversion.

Use a file ID from the authenticated client's library. The endpoint requires
the usual authorization header and write access because it can create a
render job. Keep API keys out of URLs. External source URLs are unsupported.

```sh
curl -sS -i -H "Authorization: ApiKey $API_KEY" \
  "$BASE_URL/v1/files/$FILE_ID/preview?width=300&format=webp&wait=0" -o response.http

curl -sS -D headers.txt -o response.bin -w '%{http_code}\n' \
  -H "Authorization: ApiKey $API_KEY" \
  "$BASE_URL/v1/files/$STEP_ID/preview?view=front&mode=realistic&width=1200"
```

- `width` accepts 64–1280 pixels (default 640). The aspect ratio is preserved.
- `format` accepts `png` (default) or lossless `webp`.
- For STEP, IGES and STL, `mode` accepts `technical` (default) or `realistic`.
  Choose `view=iso` (default), `auto`, `front`, `back`, `left`, `right`, `top` or `bottom`.
- `wait` accepts 0–30 seconds after admission (default 5). Use zero to poll.

A 200 response contains the requested image. After a 202, repeat the same GET
after `Retry-After`. The job at `Location` tracks the worker's original PNG.
A failed or canceled job returns 409. Unsupported formats return 422.
Retry a 429 after the server has capacity.

Each Core process admits up to twelve simultaneous library preview requests.
Four can read files or deliver images at once. Waiting for a worker releases
that capacity. Brief contention can wait up to one second per slot acquisition.
A saturated intake returns 429 with Retry-After. If a job is already admitted
and delivery is busy, expect 202 and retry the same preview GET.

On a cache miss Core submits a normal `render` job with the existing library
repeat limits (at most 100 MiB), quotas and history. A single worker PNG can
supply several sizes and encodings. By default each Core process keeps up to 128 completed
render references and 32 MiB of images for ten minutes, keyed by client,
file version, view and mode. Concurrent requests on one process share a job.
Restarts, eviction and routing to another replica can cause a fresh render.
Use sticky routing when polling across replicas. Responses are private and
uncached by browsers. Deleting the library entry blocks future preview reads
and leaves previously admitted jobs under the normal retention rules.

## Library automation

On `GET /v1/formats`, `X-Octoconv-Automations: v1` indicates rule management
for the current authenticated client. Library writers share rules and the
submission journal. Viewers and clients on older installations cannot manage
rules. The caller never supplies a client ID, file key, callback or credentials
for the background processor.

| Request | Effect |
|---|---|
| `GET /v1/library/rules` | List the client's rules and recent runs, newest runs first |
| `POST /v1/library/rules` | Create a rule and return its generated ID and revision |
| `PUT /v1/library/rules/{rule_id}` | Replace the rule with all fields and its current `version` UUID |
| `DELETE /v1/library/rules/{rule_id}?version=…` | Delete the rule and preserve its recent history |

For example, to convert newly uploaded JPEG files in any folder to WebP,
send this JSON to the create endpoint.

```json
{
  "name": "WebP for web",
  "event": "upload",
  "folder_id": "",
  "source": "jpg",
  "operation": "convert",
  "target": "webp",
  "workflow": "",
  "enabled": true
}
```

Use `upload` for a direct upload, `source` or `result` for a copy saved
from a job, and `move` for a file entering a different, nonempty folder ID.
An empty folder ID on the first three events matches every folder, including
unfiled items. Match the normalized source format. Direct uploads use the file
extension as a routing hint. A matching library write returns
`X-Octoconv-Rule-Matched: v1`. Read the journal to check admission.
Renames, stars, pre-existing files and job completion never trigger rules.
A new job result only enters the library through a separate explicit save.

For a single action, select a supported `convert`, `render` or `sanitize`
pair with default options. To use a workflow, set `operation` to the empty
string, `workflow` to its exact granted `name@version`, and `source` and
`target` to the chain's first input and last output. The server derives
the deadline from the chain budget plus 15 minutes. Client status, grants,
admission policy, file size and quotas are checked when dispatching the job.
Disabling or editing a rule skips events still waiting for that version.
Already claimed submissions and created jobs continue independently.
A folder referenced by a rule must be detached from the rule before deletion.

The library's conditional index write records the file and matching events
together. One dispatcher per Core replica claims work. A startup scan and
a two-minute recovery scan handle missed notifications. Up to 32 rules and
64 waiting or starting submissions are allowed per client. A full queue
records a rejection and leaves the file in the library. The journal also
retains the last 50 settled submission records. A submitted job can later
fail or expire. Use its `job_id` with the ordinary status endpoint.
A claim without an acknowledgment after five minutes becomes `unknown`
on a recovery pass. Inspect the job history before resubmitting manually.

The first rule upgrades only that client's library index to schema 2.
Upgrade all Core replicas before enabling rules. Earlier Core versions reject
a version 2 index to avoid overwriting its rules and runs. Keep the library
objects and index together when backing up the installation.

## Retained source files

When `GET /v1/formats` advertises `X-Octoconv-Source-View: v1`, use
`GET /v1/jobs/{id}/source` to read the primary input (ordinal zero)
of an owned job. Client keys and member, operator and administrator
sessions can read original files for that client. Viewer sessions keep
their existing result access. Other clients and unavailable or expired
inputs return the same 404. A storage outage returns 503.

The response is an untrusted, uncached binary attachment. JPEG, PNG,
WebP, BMP, GIF, AVIF and PDF inputs up to 64 MiB are eligible. The same
limit applies to retained STL originals of `repair` jobs.
When `X-Octoconv-Text-Source: v1` is also present, the same endpoint can
return retained TXT, JSON, SRT, VTT, Markdown, reStructuredText, Org and LaTeX
inputs up to 4 MiB. Treat Markdown and other text as untrusted data.
With `X-Octoconv-EPUB-Source: v1`, the same route also accepts retained
EPUB inputs up to 64 MiB. Core returns the original bytes. It never
expands an EPUB or requests its linked resources.

The `X-Octoconv-Sheet-Source: v1` header permits the same request for
retained XLSX or CSV inputs up to 16 MiB. Only the original primary input
is returned. This adds no conversion pairs. The browser can also open
local CSV files without a conversion job. Results use existing signed
download links. Up to four
requests stream per Core process with a two-minute deadline. Opening an
input does not create a job. Result links and retention settings are unchanged.

### Media playback

When `GET /v1/formats` includes `X-Octoconv-Media-Source: v1`, use
`GET /v1/jobs/{id}/media-source` for MP4, WebM, MOV, AVI, MKV, MP3, WAV,
M4A or OGG. The same ownership and role checks apply as for retained images.
Only the recorded primary upload is eligible. Missing or expired files
return 404. A storage failure returns 503.

The response contains `format`, `size_bytes` and a signed `url` for GET.
Stream from that URL with optional `Range` requests. The 64 MiB buffered
viewer limit does not apply. The signed URL contains the object path and
is a bearer credential until its configured expiry or object deletion.
Keep it out of logs and send no session or API key to storage. Request a
new link if playback needs more data after expiry. Existing result links
continue to use `download_url`.

## Local workspace accounts

Local sign-in is disabled until Core has a `WORKSPACE_ORIGIN`. Set it to the
exact browser origin, including any non-default port, without a trailing slash.
Use HTTPS, or HTTP on a loopback IP or localhost for local development.
Use the same configuration on every Core replica. The browser and API
must share one origin. See [Standalone setup](../deploy/standalone/README.md#local-user-accounts).

Before prompting for credentials, the workspace reads the public
`X-Octoconv-Local-Login` header on `GET /healthz`. Both health listeners
send `enabled` or `disabled` based on server configuration, including on a
degraded response. This reveals no account details. A missing header means
the mode is unknown on older deployments. API keys remain available.

Each login belongs to exactly one client. Users under that client share its jobs,
files, presets, quotas and usage. Create a separate client when results must
stay private between teams. Access to other clients' job downloads is never
granted by a workspace role. API keys retain their existing permissions.

| Personal role | Allowed actions |
|---|---|
| `viewer` | Read the client's jobs and formats, stream progress, download results and selected results as ZIP |
| `member` | Viewer actions plus submit, inspect, repeat, cancel and manage the client's presets |
| `operator` | Member actions plus global queue controls, worker dispatch and draining, monitoring and shared notifications |
| `admin` | Operator actions plus users, client accounts and keys, worker enrollment, audit, server, storage and system management |

Only dedicated operator clients listed in `OPERATOR_CLIENT_IDS` can have
`operator` and `admin` logins. A member or viewer of such a client retains
their personal role. An administrator can manage their own operator client
and unprotected clients. Other protected clients remain separate. Operators
share inbox read markers and claims at the client level. Operator audit entries
use the personal login for browser actions. Account mutations are recorded
in `workspace_user_events` without passwords or session secrets.

### Browser session

1. `POST /v1/auth/login` with `{"login":"name","password":"..."}`, the
   configured `Origin` and `X-Octoconv-Workspace: v1`. Use a JSON body. Core
   limits sign-in to 15 attempts per minute per peer IP or the lower configured
   API rate. The workspace proxy shares this budget. Unknown, disabled and
   incorrect credentials return the same 401.
2. Keep the returned `session_id` for this tab. Send `Authorization: Session <session_id>`
   on API calls. Core also requires the `__Host-OctoConv` Secure, HttpOnly,
   SameSite=Strict cookie. A cookie alone is insufficient. Mutating browser
   requests require the configured Origin. Avoid caching authenticated responses.
3. `GET /v1/auth/session` returns the current account, client, role and expiry.
   Sessions expire after eight hours. Each user can have up to eight sessions.
   Signing in again replaces the previous cookie's session in that browser.
4. `POST /v1/auth/logout` revokes the current session. `POST /v1/auth/password`
   takes `current_password` and `password` and ends all of the user's sessions.
   Role changes, access changes, password resets and client suspension revoke
   sessions. Existing event streams check access on the next poll. Issued
   presigned download links keep their original expiry.

An administrator with `X-Octoconv-Users: v1` on `GET /v1/formats` can manage
accounts. The first administrator signs in with an existing operator API key.
There is no anonymous registration or built-in password.

| Route | Input |
|---|---|
| `GET /v1/system/users` | Returns users, the operator's client ID and the current user ID (zero for an API key) |
| `POST /v1/system/users` | `login`, `password`, `client_id`, `role` |
| `PUT /v1/system/users/{user_id}/access` | `revision`, `role`, `enabled` |
| `POST /v1/system/users/{user_id}/password` | `revision`, `password` |

Logins are case-insensitive and consist of 3–64 ASCII letters, digits, dots,
underscores or hyphens, starting with a letter or digit. Passwords need at
least 15 characters, up to 512 UTF-8 bytes. Core stores Argon2id hashes with
individual salts. Use the latest revision from the directory. A stale edit
returns 409. Administrators change their own passwords via the personal
endpoint and cannot edit their own role or suspend themselves. Disable old
accounts when moving someone between clients. Access outside one's role
returns 404. An expired session returns 401.

## Optional Sentry diagnostics

Core sends nothing by default. Set `SENTRY_DSN` in the API process to a public
project DSN for Sentry Cloud or a self-hosted installation. Use HTTPS with a
trusted certificate. HTTP is accepted only for a literal loopback IP, for
local testing. Private DSNs, redirects, query parameters and fragments are
unsupported. Invalid configuration with a nonempty DSN stops startup.
[Standalone instructions](../deploy/standalone/README.md#optional-sentry-diagnostics)
cover enabling and disabling delivery.

| Variable | Default | Purpose |
|---|---|---|
| `SENTRY_DSN` | empty | Enables reports of Core request panics and HTTP 5xx responses on the API and worker protocol listeners |
| `SENTRY_ENVIRONMENT` | `production` | Deployment label |
| `SENTRY_RELEASE` | unset | Optional deployment version, e.g. `octoconv@2.11` |
| `SENTRY_UI_ENABLED` | `false` | Accept workspace reports when a DSN is set |
| `SENTRY_WORKERS_ENABLED` | `false` | Report operational worker incidents observed by Core when a DSN is set |
| `SENTRY_TRACES_SAMPLE_RATE` | `0` | Fraction of successful HTTP requests timed as transactions, from 0 to 1 |

Use short, public build and environment labels (up to 64 characters, starting
with a letter or digit, then letters, digits, `_@.+-`). Avoid `None` for the
environment. Server events use HTTP method, route template, status and, for
panics, compiled Go code locations. Health probes, 4xx responses, intentional
submission pauses and the diagnostics endpoint are excluded. Request bodies,
raw errors, paths with IDs, signed URLs, credentials, uploaded filenames and
client identities are excluded. The receiver sees Core's network address.
Core uses a bounded in-memory queue. An outage can drop events.
Individual worker processes do not connect to Sentry. Core can report the
[worker events](#worker-diagnostics) below when enabled.

When both options are enabled, authenticated `GET /v1/formats` returns
`X-Octoconv-Diagnostics: v1`. `POST /v1/diagnostics/ui` requires a valid
API key or workspace session. Enabled reports have separate limits of 20 attempts per IP and 10 per
client per minute, capped at the configured API rates. They do not spend the
ordinary IP or client budgets. Disabled hosts retain the shared API limits.
Send all six fields exactly once in a JSON object of at most 8 KiB.

```json
{"kind":"error","name":"TypeError","view":"jobs","bundle":"index","line":12,"column":34}
```

The [schema](openapi.yaml) lists the accepted labels and integer ranges.
A `204` means accepted for asynchronous delivery. Disabled hosts return
`404`. Invalid JSON shape returns `400` and invalid field values return `422`.
UI reports are client supplied. Treat them as untrusted observations.

### Local worker packages

Standalone advertises `X-Octoconv-Worker-Packages: v1` on `GET /v1/formats`
to personal administrators and dedicated operator keys. Other callers
and deployments without this feature receive 404 on these routes.

`GET /v1/system/worker-packages` returns `online`, `revision`, `packages`
and an optional `operation`. When offline, the package list is null.
[Connect the manager](../deploy/standalone/README.md#manage-local-workers-in-the-workspace)
on the host. Each entry contains a Compose profile, current and target
version, number of roles and an action. Only `install` and `update` accept
commands. `current` and `blocked` are read-only states.

Send `POST /v1/system/worker-packages` with only the profile, the displayed
action and the latest catalog revision. For example

```json
{"profile":"image-render","action":"install","revision":"d0af0ad3-c206-41cf-95e8-f6aabc29bc5b"}
```

A 202 receipt includes an operation ID. Poll the same GET route and match
the operation ID. Build, startup and heartbeat checks run asynchronously.
A 409 means the selection is stale or another installation is running.
A 503 means the host manager is unavailable. Never automatically replay
a POST after a lost response. Check the latest operation and the running
versions first. Core logs the client, user and operation IDs without keys.
The manager accepts no image, branch, shell command, URL or file path from
the browser.

### Worker diagnostics

Set `SENTRY_WORKERS_ENABLED=true` alongside `SENTRY_DSN` on Core to enable
reports for local and remote Worker Protocol v2 workers. No worker credentials,
new requests or protocol changes are required. This option is independent of
UI diagnostics and request timing. HTTP 5xx responses and panics on Core's
worker listener remain part of Core reporting.

| Reason | When Core reports it |
|---|---|
| `assignment_rejected` | A worker rejected the assignment or capability. |
| `sandbox_unavailable` | The worker reported failure to establish its sandbox. |
| `transfer_failed` | An upstream error, rejected file origin or native image-PDF transfer failure was reported. |
| `timeout_exhausted` | A worker timeout or an attempt deadline ended the job without another retry. |
| `lease_expired` | Core reclaimed a live attempt after its lease expired **before** its attempt deadline. Recovery can still succeed. |
| `offline` | The [notification center](#operator-notifications) opened an offline incident. Requires configured operators and an enabled offline rule. |

A lost lease can result from a process exit, a network interruption or a
stalled worker. It cannot confirm a crash. Core skips lease reports for
closed or draining sessions and paused, disabled or revoked roles. A worker
reporting `stopped` for cancellation, termination or a lost lease is excluded.

Events use `component=worker`, a fixed engine label and the reason.
The native PNG-to-PDF worker uses `imagepdf` and PDF parsing uses `docparse`. Other offline roles without
a standard engine mapping share the `custom` label and its rate limit.
Each Core process sends at most one event per engine and
reason per minute, after the corresponding database commit. Retries keep
their usual scheduling and accounting. The receiver gets no raw worker
messages, capability IDs, job IDs, credentials, files or client data.

Workers can use `engine_error` for both infrastructure problems and invalid
files. Only exact operational markers are recognized. Unclassified errors,
input validation, output limits and unsupported options stay local. Check
the job history for those failures. There are no process stack traces in
worker reports.

## Operator notifications

`GET /v1/formats` advertises `X-Octoconv-Notifications: v1` for authorized
operators. Configuring operator IDs or the optional [incident webhook](#incident-webhook)
enables a background check every 15 seconds. PostgreSQL serializes scans
across Core replicas. The inbox works with the browser closed and external
delivery disabled. Core and PostgreSQL must be running to detect events.

| Route under `/v1/system/notifications` | Behavior |
|---|---|
| `GET /` | Newest first. Filter by `source` (workers, queue, monitoring, storage) or `state` (active, closed, unread). Use `limit` from 1 to 50 and `next_cursor` as `cursor`. |
| `POST /{id}` | Send `{"version":"42","action":"claim","assignment":"613570f2-1be9-440b-89bf-da5a53656b73"}` with the observed version and assignment UUID. Actions are `read`, `unread`, `claim` and `release`. |
| `POST /read-all` | Send `{"through":"42"}` using `latest` from the last page response. Later openings or closures remain unread. |
| `GET /rules`, `PUT /rules` | Read or replace all six shared thresholds with the current revision UUID. Set a threshold to zero to disable it. |

Counters and `latest` cover the entire inbox, independently of filtering.
Versions are decimal strings. A repeated signal updates the sample in the
existing incident. Opening or closing it publishes a new version.
Read state is private to an operator client, shared across that client's
keys. Only the claiming operator can release a claim. Each change renews
the assignment UUID to protect against stale tabs. If the operator loses
their grant, another operator can claim the incident when `claimable`
is true. Keep `OPERATOR_CLIENT_IDS` consistent across replicas. A claim does not
resolve the incident. Refresh after `409`. Rule edits and ownership changes
are recorded in the audit log. Use `/v1/system/audit?include=notifications`
for the combined log, or `?category=notifications` for these events alone.
The legacy feed excludes new actions, even on binary rollback.
Closed incidents are retained for 30 days. Batches of up to 200 expired
incidents are removed independently of the operator allowlist and scans.

| Rule | Initial behavior |
|---|---|
| `offline_minutes` | 1 minute without any ready replica after the 30-second heartbeat grace. |
| `queue_minutes` | 5 minutes waiting for dispatch. Exclude paused work and pending retry delays. |
| `error_percent` | At least 20% failed out of at least five finished protocol jobs over ten minutes for a capability. Cancellations do not count. |
| `cpu_percent` | At least 90% averaged over the last five complete minute samples for a role. A multicore process can exceed 100%. |
| `certificate_days` | Off. When enabled, check the earliest certificate expiry among connected replicas that joined after this upgrade. |
| `storage_minutes` | 1 minute of failed bucket checks. The check does not read customer files. |

Disabled, revoked or fully draining roles are excluded. Closure reasons
distinguish recovery from a rule change, inactive role or missing data.
Missing metrics do not prove recovery. The snapshot includes `checked_at`
for detecting stale monitoring. Existing queued jobs initially use their
creation time and retry boundary. After migration, resuming or requeuing
starts a new waiting interval.

### Incident webhook

Core can POST openings and closures for all six rules to **one host-configured
HTTPS receiver**. Delivery is off by default and independent of Sentry and
per-job callbacks. Read markers, claims, rule edits and refreshed samples do
not produce deliveries. A rule edit that closes an incident sends the closure.

Set `NOTIFICATION_WEBHOOK_URL` to the receiver's absolute HTTPS URL without
user information, a query or a fragment. Core must trust its TLS certificate.
Private receivers are supported. Redirects are never followed. Set exactly
one of `NOTIFICATION_WEBHOOK_SECRET_FILE` or `NOTIFICATION_WEBHOOK_SECRET`.
Use a dedicated random key of 32–4096 bytes on a single line. The file may
end in a newline. Missing or malformed settings stop startup. Keep the same
configuration on every Core replica. Enabling the webhook also runs the
scanner without operator accounts and grants no API access. See the
[Standalone setup](../deploy/standalone/README.md#incident-webhook).

A delivery uses `Content-Type: application/json`. An example opening follows.

```json
{
  "event_id": "8b951661-9568-4d33-ae02-a972a656be1a",
  "event": "incident.opened",
  "incident_id": "3261c889-8575-47ef-9637-25da747de97b",
  "version": "42",
  "occurred_at": "2026-12-25T03:40:00+00:00",
  "kind": "offline",
  "source": "workers",
  "engine": "archive",
  "threshold": 1,
  "reason": ""
}
```

An `incident.closed` event has the same incident ID, a newer decimal version
and a reason of `recovered`, `inactive`, `rule` or `no_data`. Only `recovered`
confirms recovery. The threshold uses the rule's units. Storage has an empty
engine. Native image-to-PDF uses `imagepdf`, PDF parsing uses `docparse` and unmapped roles use `custom`.
The payload excludes worker IDs, capability names, operator identities, job
and file data, links, raw errors and secrets.

**Receiver checks**

1. Read `X-OctoConv-Timestamp` as Unix seconds. Reject stale requests using
   a short clock tolerance, for example five minutes.
2. Compute HMAC-SHA256 with the dedicated key over the ASCII timestamp, a
   literal period and the exact request bytes. Compare its lowercase hex
   digest to `X-OctoConv-Signature` using a constant-time comparison before
   parsing JSON. Re-serializing JSON changes the signed bytes.
3. Deduplicate on `event_id` and accept a closure even if the opening never
   arrived. Acknowledge accepted events and duplicates with HTTP 2xx within
   ten seconds. Retries and restored snapshots keep the same `event_id`.
   A new transition after restoring an older database can reuse an incident
   ID and version, but receives a fresh `event_id`.

Core saves up to two pending snapshots on each incident in PostgreSQL.
A separate dispatcher moves them to the delivery queue. If the queue write
fails, the incident and its pending snapshots remain available. The dispatcher
retries the transfer until the snapshots expire. Delivery runs asynchronously. Network errors, timeouts and non-2xx responses allow
up to five attempts with delays of 15 seconds, 1 minute, 5 minutes and
15 minutes. Each attempt has a fresh timestamp and signature. A crash
can cause redelivery after the 30-second claim expires. An opening takes
precedence over its closure for the same destination. Failed deliveries
are dropped after the final attempt or 24 hours. The queue is best effort.

Newly enabled receivers get future transitions only. Changing the URL
never forwards the previous destination's queued events. Re-enabling the
same URL within 24 hours can resume its unexpired queue, including after a
restore. Rotating the signing key at a fixed URL signs pending deliveries
with the current key.

## Server settings

Operators see `X-Octoconv-Settings: v1` on `GET /v1/formats`.
`GET /v1/system/settings` returns four sections. `policy` contains the
saved switches and revision. `maximum` limits what can be saved.
`effective` shows current request size, link lifetime and default page
length. `host` shows selected startup values on the responding Core,
including engine ceilings and timeouts. Byte counts are decimal strings.
No environment dump, keys, connection strings or operator IDs are returned.
Other authenticated callers receive `404`.

To save, send the entire `policy` object to `PUT /v1/system/settings`.
Use the revision from the latest read in place of the example UUID below.

```json
{
  "revision": "95d3a49c-a18b-4257-882a-028d2f796fde",
  "accept_jobs": true,
  "upload_mib": 512,
  "link_minutes": 5,
  "page_size": 25
}
```

| Field | Behavior |
|---|---|
| `accept_jobs` | Defaults to true. False rejects new `POST /v1/jobs` requests including workflows and repeats with `503 admission_paused` and `Retry-After: 60`. Previously accepted work continues. |
| `upload_mib` | Whole MiB for the complete multipart request, including attachments and form overhead. Cannot exceed `MAX_UPLOAD_BYTES`. Engine, format, proxy and repeat limits can be stricter. Inspection uses its own limit. |
| `link_minutes` | Whole minutes for newly signed result, preview and thumbnail URLs, up to 15 or the configured lifetime if shorter. CAD drafts also respect their own expiry. Previously signed URLs and worker file access are unchanged. |
| `page_size` | Default for `GET /v1/jobs`, from 1 to the smaller of 100 and `JOBS_LIST_MAX_PAGE_SIZE`. An explicit `limit` still takes precedence and is clamped by the host. |

Set any numeric field to `null` to follow its startup default. Send
`accept_jobs: true` and three nulls to restore all defaults. A successful
save returns `200` with the latest view. Refresh on `409` before editing
again. Malformed requests return `400`, values outside the permitted
range return `422`. Effective changes and their before/after values commit
together in PostgreSQL and appear under `category=settings` in the journal.

A pause leaves inspection, downloads, status, cancellation and operator
access available. Requests that already passed the admission check may
finish. Keep all Core replicas on a compatible version and use matching
startup settings. Each replica reads the committed policy on demand and
clamps overrides to its own ceilings. Older versions ignore the policy.

### Library preview settings

Administrators with `X-Octoconv-Preview-Settings: v1` on `GET /v1/formats`
can manage library previews for the installation. The regular `render` job,
optional conversion previews and CAD geometry cache remain independent.

| Request | Effect |
|---|---|
| `GET /v1/system/settings/previews` | Read the shared `policy` and the responding process's `cache` snapshot |
| `PUT /v1/system/settings/previews` | Replace the full policy using its current revision |
| `POST /v1/system/settings/previews/clear` | Send only the current revision, e.g. `{"revision":"3"}`, to invalidate completed renders, images and counters |

| Policy field | Default | Accepted values |
|---|---|---|
| `revision` | Returned by Core | Current positive decimal string |
| `enabled` | true | Boolean. Disabled library preview requests return 404 |
| `width` | 384 | 128–768 px for gallery tiles |
| `format` | webp | webp or png |
| `cad_mode` | technical | technical or realistic for 3D CAD |
| `cache_minutes` | 10 | 1–1440 minutes since the render request |
| `cache_mib` | 32 | 0–256 MiB for encoded images per Core process |
| `cache_entries` | 128 | 1–1024 completed render references per Core process |

Gallery defaults affect the workspace. Explicit image requests retain their
own defaults. Lower memory limits evict images in order of render use.
Setting memory to zero skips encoded image retention while allowing Core
to reuse a worker job. Expiration and eviction run on access. Each process
also tracks up to 128 pending render references for ten minutes after last use
to avoid resubmitting work on a 202. Active requests may temporarily exceed
these limits until they release their buffers.

`cache.entries` counts completed references and `pending` counts renders
awaiting a result. `variants` counts encoded images. `bytes` measures their
allocated buffers. `hits` and `misses` count image lookups since startup or
the last clear. Statistics exclude keys and filenames.

Settings persist in PostgreSQL. Saving changes or clearing records a
`settings.changed` audit event in the same transaction. A stale revision
returns 409. Each replica observes the new policy and any invalidation on
its next preview or preview settings request. Disabling previews also clears
cached images. In-flight responses can finish. Clearing does not remove
files, delete jobs or cancel pending work. Reopening tiles can create new
jobs and consume quota.

## Operator queue

`GET /v1/formats` advertises `X-Octoconv-Queue: v1` to operators.
All queue routes use `Authorization: ApiKey …`. Other authenticated clients
get `404`. An operator can inspect routing metadata and act on queued
protocol jobs across clients. This does not grant access to client files,
options, callbacks or download links. Existing job-owner routes keep their
access rules.

`GET /v1/system/queue` lists unexpired queued jobs, including paused jobs
and delayed retries. Filter by `engine`, `priority`, `state` or `q` (literal
client name substring or job or client UUID prefix, up to 128 bytes).
Use `limit` from 1 to 100 and pass `next_cursor` as `cursor` with the same
filters. Each page is a live snapshot. Refresh from the first page after
changes, since a priority change can move a row across a page boundary.

- `waiting` means no per-job pause or retry delay. Dispatch still requires
  a matching worker, a free slot, sufficient time and available quota.
- `delayed` means the retry time `not_before` has not arrived.
- `paused` takes precedence over a delay. A pause keeps the public
  `queued` status, quota reservation, original deadline and retry time.
  Expired jobs can fail while paused.

The three counts cover all pages matching the engine, priority and search
filters, before the state filter. Within each capability and version,
eligible jobs run by descending priority, then creation time and UUID.
Priority is a preference for the next assignment. New jobs default to
normal (0). Changing priority does not interrupt active attempts. The
setting follows a job across retries and workflow steps.

Use the row's opaque `revision` exactly as returned, including the quotes
for a JSON string. All writes return `204` on success. Refresh after a
`409` because the job may have changed or already started.

| Route under `/v1/system/queue/{job_id}` | JSON example |
|---|---|
| `PUT /priority` | `{"revision":"1234","priority":1}` |
| `POST /pause` | `{"revision":"1234"}` |
| `POST /resume` | `{"revision":"1234"}` |
| `POST /cancel` | `{"revision":"1234"}` |

Use -1 for low, 0 for normal and 1 for high. Only operators can change
the order. Cancellations use the standard transition and accounting path.
All effective changes are recorded under `category=job` in the audit log.
Upgrade all Core replicas before using the controls. Older schedulers
ignore both pause and priority. Resume paused work before a downgrade.

## Standalone backup management

`GET /v1/formats` advertises `X-Octoconv-Backups: v1` to an administrator
of an operator client or an operator API key on Standalone. For other
authenticated clients the formats request returns 200 without this header.
Hide the controls when the header is absent. Calls to `/v1/system/backups`
without the required role or server support return 404.
See the [host setup and recovery guide](../deploy/standalone/BACKUP.md).

| Request | Behavior |
|---|---|
| `GET /v1/system/backups` | Read the manager connection, current revision, last operation, policy and up to 100 project archives. Timestamps are UTC Unix seconds. Offline data can be stale. |
| `POST /v1/system/backups` | Send `revision`, `confirm: true`, `action` (create or verify) and `archive`. Use an empty string to create, or the exact listed basename to verify. |
| `PUT /v1/system/backups` | Send `revision`, `confirm: true`, `daily`, `at` (HH:MM UTC), `keep` (0 or 2–365) and `max_age_hours` (0–8760). |

A 202 means the command was sent to the host. Compare the operation ID and
phase after reconnecting. Do not replay an uncertain write. The API can be
unreachable while services stop for a consistent backup. Neither archive
contents nor host paths and credentials are available through these routes.
Restore is never accepted. A stale revision or active operation returns
409. A disconnected manager returns 503.

Storage notifications include `backup_failed`, `backup_stale` and
`backup_offline` when the owner has activated the manager. These use
the existing incident lifecycle and delivery settings. The sample's
`oldest` field holds the latest good archive time or last contact time
when available. A stale threshold is in hours, the offline threshold in
minutes.

## Storage and file expiration

`GET /v1/formats` advertises `X-Octoconv-Storage: v1` to operators. All
operators can change file expiration across **all clients**. Ordinary
clients receive `404`. Reserve operator keys for trusted administrators.
Core owns the entire lifecycle configuration of a dedicated S3 bucket.
Do not share the bucket with other applications or add independent rules.

- `GET /v1/system/storage` returns the saved policy and a revision UUID.
  `applied` means the store acknowledged this configuration. It does
  not mean expiration has finished.
- `GET /v1/system/storage/usage` lists current objects in `uploads/`,
  `results/`, `library/` and `attempts/` using ListBucket. Only aggregate counts,
  decimal byte strings and the sample time are returned. Each prefix is
  limited to 10,000 objects. When `partial` is true its totals are lower
  bounds. Failed scans and overlapping scans on the same Core replica
  return `503`. This is a live estimate
  of object sizes, independent of versions, available disk and job history.
- `PUT /v1/system/storage/retention` takes the current revision and both
  lifetimes. For example, to retain inputs for 7 days and results for 30,
  send this body with the revision from the first request.

```json
{"revision":"585ef8b4-6608-4acc-82ce-5b804436ef79","custom":true,"uploads_days":7,"results_days":30,"confirm_shorter":false}
```

Specify whole days (1 to 106751), or zero to disable that rule. To return
to the server default set `custom` to false and supply `default_days` for
both values. By default `STORAGE_TTL` is 168h, rounded down with a one-day
minimum. Keep this variable consistent across all Core replicas.
Custom settings survive restarts. Upgrade all replicas before editing.
After the first operator change Core needs `s3:GetLifecycleConfiguration`
as well as `s3:PutLifecycleConfiguration`. It compares the live rules
with the saved policy before writing, including after a rollback.

Reducing a lifetime or re-enabling cleanup requires `confirm_shorter: true`
because older files may become eligible immediately. `409` means an obsolete
revision or a queued or active job referencing an input under a prefix
being shortened. This includes workflows using an earlier result as input.
Drain those jobs before reducing the lifetime.
Keep lifetimes longer than maximum queue and processing times. The store
expires files asynchronously by object age, even for long-running jobs.
There is no immediate delete action. Attempt cleanup, database job history
and usage accounting are independent.

The policy and audit entry commit together before the bucket update.
A `202` identifies a committed revision whose application was not confirmed.
The bucket may have accepted it before the acknowledgement was lost.
Another operator may also have superseded it. Refresh after a `202` or lost
response. Check the current revision, bucket access, lifecycle rules and
outstanding jobs. Correct any storage issue before retrying through the API
with the current values and confirmation. A retry does not duplicate the
audit event. A restart checks the live rules again and leaves a shortening
pending if the affected prefix is in use. An already active expiration rule
can still delete files. Reconciliation cannot recover expired objects.

## Operator audit log

Operators see `X-Octoconv-Audit: v1` on `GET /v1/formats` and can read
`GET /v1/system/audit`. Other authenticated callers receive `404`.
The API has no edit or delete operation for these records.

Use `?category=limits&period=7d` to review recent quota changes. Filter
by `client`, `key`, `limits`, `worker`, `storage`, `settings`, `notifications`, `preset`, `workflow` or `job`.
Optional `source` is `api` or `cli`. Periods are `today`, `7d` or `30d` in
UTC, including today. Omit the period for all available history. Search
actor and target names or UUIDs with `q` (up to 256 UTF-8 bytes), or use
`actor_id` and `target_id` for exact UUIDs. Key and limit entries target
the owning client. Pages default to 20 entries and accept up to 100.
Pass the returned `next_cursor` with the same filters for older entries.
Refresh from the first page to see newly committed events.

The operator identity is the authenticated client, shared by its keys.
Local management commands record the source `cli` without a verified user
identity. A single save can produce one entry per changed engine plus a
mode change. Caps use decimal strings, with `null` for unlimited.
Key entries carry a slot and public issuance ID where available. A replica
certificate revocation identifies the worker and the public decimal serial
of the certificate supplied to the command. No certificate bytes are stored.

Changes and events commit together. The log covers client creation and
access, issuing and revoking keys, quotas, worker pause/resume, drain and
worker and certificate revocation, system preset versions, workflow publications and CLI job
cancellation. It excludes read requests, rejected requests, unchanged
settings, end-user jobs and presets, configuration file edits and direct
SQL. Names are retained as metadata. Do not put credentials in names.
Key material, options and file contents are excluded.

Apply migration 0040 before using the updated management tools. Recording
starts with updated writers. Earlier operations are not backfilled.
Events remain in PostgreSQL until an administrator removes them outside
the application. Protect backups and restrict database write access.

## Clients and API keys

An operator listed in `OPERATOR_CLIENT_IDS` sees `X-Octoconv-Clients: v1` on
`GET /v1/formats`. Core checks operator access on every management request.
An ordinary client receives `404`. Operator accounts are read-only here.
Use a dedicated client created by the server CLI for operator credentials.
Before starting a replica, Core reserves its configured operator accounts
in PostgreSQL. This blocks edits even on replicas with older allowlists.
Startup rejects promotion of a disabled client or one with an active
API-issued primary or named key. Enable the account and rotate to CLI keys
before promotion, or choose a separate CLI client.

Keep the allowlist aligned on every replica. Only the local allowlist grants
operator rights. Removing an ID from all replicas removes its privileges
but leaves the account protected against web edits. Reserve that account
for CLI use. The directory's `operator` flag indicates this protection.

| Request under `/v1/system/clients` | Result |
|---|---|
| `GET` | Clients with status, IDs, key names and dates. No secrets or digests. |
| `POST` with `{"name":"Workshop"}` | Creates a separate client and returns its primary key once. |
| `POST /{client_id}/keys` with `{"name":"ERP"}` | Returns an additional key once. |
| `DELETE /{client_id}/keys/{key_id}` | Revokes that specific key permanently. Use the ID from the directory. |
| `PUT /{client_id}/access` with `{"enabled":false}` | Blocks all keys for new requests. Send `true` to restore unrevoked keys. |

All keys of a client share one identity, job history, presets and quotas.
Create separate clients for independent tenants. The application enforces
ownership in a shared database and worker pool. Names are display labels.
Use the client UUID for identification. Named keys must have distinct names
while active within the same client. Keep `primary` and `secondary` for the CLI.

For rotation, save the `api_key` from the `201` response in a secret store,
switch the integration, verify access and revoke its old key. If the response
is lost, coordinate with other operators to confirm which request succeeded
and whether anyone uses the key. A matching name alone cannot identify
the request. Only revoke a confirmed unused credential. If unsure, issue
a replacement with a distinct name and verify the integration first.
Disabling a client preserves its data and existing work. Already issued
download links remain valid until expiry. Upgrade all API and HTTP MCP
replicas before using suspension. Older binaries ignore the disabled flag.
Migration 0039 assigns each replacement secondary key a fresh ID in the
database, including replacements written by older CLI binaries. Use the
upgraded CLI for routine management. A stale ID cannot revoke a replacement.

### Client limits

Operators can edit quotas when `GET /v1/formats` includes
`X-Octoconv-Client-Limits: v1`. Use `GET /v1/system/clients/{client_id}/limits`
to load one client. Each engine has a separate budget shared by all of that
client's keys. The mode applies to every engine for that client.

| Field | Meaning |
|---|---|
| `max_concurrent` | Queued plus running jobs, integer from 0 to 2147483647 |
| `max_daily_jobs` | Jobs per UTC day, decimal string |
| `max_daily_bytes` | Input bytes per UTC day, decimal string |

Send daily caps as unsigned decimal strings up to `9223372036854775807` to
preserve precision. Every cap accepts JSON `null` for unlimited. Zero is an
explicit cap. Zero concurrency blocks new jobs on that engine in enforce mode.
Daily checks include work still in flight, plus completed, failed and canceled
jobs recorded today. Running tasks continue after a limit is reduced. In enforce mode the
worker scheduler also checks concurrency before assigning queued tasks.
Lowering concurrency to zero pauses those assignments until the cap is
raised, cleared or disabled. Queued work keeps its original deadlines.

Send `PUT` to the same URL with only `revision`, `enforcement_mode` and the
complete `limits` array from GET. Keep every engine and every field. Clear
a row by setting all three caps to `null`. A single transaction applies all
changes. A stale revision or protected operator account returns `409`.
Reload before making further changes. Unknown legacy rows are preserved.
Upgrade `manage-clients` alongside Core. Both writers take the client lock
before changing quota rows to serialize concurrent edits.

The default `observe` mode counts violations. In `enforce` mode new jobs over
budget get `429 quota_exceeded`. When `quota_enforcement_disabled` is true,
the server counts violations in either mode and accepts the jobs. The
global override is managed on the server.

### Client usage reports

When `GET /v1/formats` advertises `X-Octoconv-Client-Usage: v1`, operators
can fetch `GET /v1/system/clients/{client_id}/usage?period=7d`. The available
windows are `today` (default), `7d` and `30d`. They include the current UTC
day according to the database clock. The report covers every key of the
selected client, including keys that have since been revoked.

- `daily` groups successful, failed and canceled jobs by the day they ended
  and their engine. Missing combinations have zero usage. Input and output
  sizes are exact decimal byte strings. `wall_seconds` adds elapsed processing
  times across jobs, including overlapping work. It does not measure CPU time.
- `live` counts queued and active jobs per engine at `snapshot_at`, regardless
  of when they entered the queue. Input sizes use the admission amount when
  recorded and otherwise the sum of input files. These jobs are excluded
  from the daily totals until they reach a terminal state.

The two lists share one database snapshot. An idle client has two empty
lists. Unknown clients and non-operator callers receive `404`. Reports
contain no job identifiers, filenames, download links or credentials.
Use `GET /v1/system/usage` for the separate quota and remaining-budget view.

### Active jobs by client

When `GET /v1/formats` advertises `X-Octoconv-Client-Jobs: v1`, operators
can use `GET /v1/system/clients/{client_id}/active-jobs`. The list includes
queued and active jobs across that client's keys, including outstanding
work for disabled accounts. Uploads in progress and terminal jobs are excluded.

- Filter with `status=queued` or `status=active` and an optional `engine`.
  Each engine's counts cover the entire client before applying filters.
- Pages default to 20 rows, with `limit` between 1 and 100. Jobs are ordered
  by creation time and ID, oldest first. Pass `next_cursor` as `cursor` with
  the same client and filters. A null cursor means the end of the list.
- Each request sees a new database snapshot. Jobs can disappear between
  pages as work finishes. Restart at the first page to refresh the whole list.
- `bytes_in` is the admitted byte count or the sum of input sizes. Progress
  and stage are optional. Calculate age from `created_at` and `snapshot_at`.
  The first start time can predate the current attempt.

The endpoint is read-only. Responses omit filenames, storage paths, options,
callbacks, credentials and download links. Reading a job ID grants no
additional rights to fetch results or cancel that client's work.
Non-operators and unknown clients receive `404`.

**Worker activity**

Use `GET /v1/system/workers?include=dispatch&window=24h` with an operator key.
Omit `window` for the previous response. The rolling windows `1h`, `24h` and
`7d` return 12 five-minute, 24 hourly and 28 six-hour buckets respectively.
Each bucket starts at the reported UTC time and excludes its upper boundary.

- `slot_limit` is shared across replicas. `busy_slots` includes unreleased
  holds from closed sessions. `free_slots` estimates new assignments from
  ready sessions' HELLO capacity minus active holds, capped by remaining
  role capacity. Paused, revoked and inactive roles have zero available slots.
- `queued` includes queued protocol jobs before their deadline for the
  current capability and version. `deferred` is the subset waiting for
  `not_before`. Jobs awaiting workflow step assignment are excluded.
- Terminal jobs count once against their final capability and version.
  Cancellations are excluded. `average_ms` uses successful jobs with valid
  timestamps, from the first start through any retries. Results reflect
  retained job records. No job IDs or client information are returned.
- Session `runtime` reports connected time and optional process metrics.
  Missing or stale counters are null. A CPU reading of 100% is one logical
  processor. Each resource bucket averages minute observations, each of
  which averages the live sessions reporting that measurement for the role.
  Seven days of aggregate samples are retained independently of job retention.

**Worker controls**

For clients in `OPERATOR_CLIENT_IDS`, `GET /v1/formats` advertises
`X-Octoconv-Workers: dispatch` when the worker catalog is installed. Every
worker route independently checks operator access. Non-operators receive
`404`. Omit `include=dispatch` for the original list response.

The `dispatch` field is `enabled`, `disabled` (operator pause), `inactive`
(profile removed) or `revoked`. An enabled worker can have zero ready
sessions. A paused worker can still report ready sessions and finish work.
Pause and resume are idempotent and return `204` without a response body.
Unknown, inactive and revoked targets return `404`. Draining returns the
worker and its open sessions with `200` and leaves dispatch unchanged.

### Remote worker enrollment

With [Standalone enrollment administration](../deploy/standalone/REMOTE.md#optional-operator-controls-in-the-web-workspace)
enabled, operators receive `X-Octoconv-Enrollment: v1` on `GET /v1/formats`.
All routes below require an operator key, reject other clients with `404`,
and send `Cache-Control: private, no-store`.

| Under `/v1/system/workers/{worker_id}` | Result |
|---|---|
| `GET /enrollment` | Allowed role, Core URL, CA fingerprint, pending invitations and unexpired remote certificates |
| `POST /invitations` with `{"ttl_seconds":600}` | A single private `join-token.json` response, valid for 1 to 3600 seconds |
| `DELETE /invitations/{ref}` | Cancel a pending invitation using its public list ID |
| `DELETE /certificates/{serial}` | Revoke the supplied remote certificate and its renewal chain |

Use the returned serial as a decimal string. Only the issuer can map it
to an archived public certificate. The role must match the request path.
A certificate may be retired by rotation. Use the current certificate to
identify an active replica. Server-side role restrictions always apply.
Invitation creation checks the current dispatch configuration and issuer
allowlist. An operator pause preserves enrollment and renewal.

Core records API invitation actions with their public references and logs
certificate revocations by serial. Invitation files live outside PostgreSQL.
A lost response can leave a pending invitation, and a failure after removal
can leave a cancellation without a committed audit record. Refresh the
inventory before retrying. Never log the JSON file or store it in a URL.

**Automatic previews during conversion**

`GET /v1/formats` advertises support with `X-Octoconv-Previews: v1`.
For an ordinary conversion send a separate multipart field named `preview`.
Omit it or use `{"enabled":false}` to keep the existing behavior.

```sh
curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F file=@movie.mp4 -F target=webm \
  -F 'preview={"enabled":true,"sizes":[128,512,1280],"format":"webp","animated":true}' \
  http://127.0.0.1:8090/v1/jobs
```

- `enabled` is required. With `true` the defaults are three lossless WebP
  stills of 128, 512 and 1280 pixels. Choose `png` or `webp` and one to
  three distinct square sizes from 64 to 1280 pixels.
- `animated` defaults to false. Only AV video conversions can request the
  additional silent WebP clip (320 pixels, up to 2 seconds).
- Image, ImagePDF, AV, Document, DocParse, HTML, OCR, Pandoc, Tectonic and CAD
  conversion workers generate previews of the source within the same
  attempt. A separate `render` profile is not needed. Unsupported requests
  (including transcription, extraction, archives, workflows, sanitize
  and separate render jobs) return 422 before storage.
- The worker may omit a preview if time runs short or rendering fails.
  Older workers ignore the extension. `download_url` still identifies
  the primary conversion. Check `outputs` for `preview` (largest still or
  animated clip) and `thumbnail` (smaller stills). Use `width`, `height`,
  `animated` and `format` to choose among them. Each URL expires.
- Repeat metadata includes the request. Pass `preview` as an object when
  creating a repeat, independently of `opts`. Omission disables previews.

**PNG previews**

Read `operations.render` from `GET /v1/formats` to find available pairs.
Submit a multipart `POST /v1/jobs` with `file`, `operation=render` and
`target=png`. Omit conversion options. The worker produces a square preview.
For example, with Image enabled for rendering, a JPG can produce either a
preview or a full conversion. Omitting `operation` still requests conversion.

Non-CAD render pairs appear only with an enabled, approved renderer and a
compatible attempt timeout. The list describes configured routes. Check
worker sessions for live capacity. Pausing an identity removes its pairs.
The same routes appear in `POST /v1/inspect` for detected file types.
`GET /v1/jobs/{id}` includes `operation: "render"` for these previews.
Use the normal `download_url` on success. CAD options and progressive
previews are unchanged.

**Status semantics**

- Request line and headers together above 64 KiB, or more than 500 header values → `431` with a plain-text body, answered
  before the key or the rate limit is checked; no `code`
- No key, or an invalid/revoked one → `401`
- A refusal sent before the request body is read (`401`, `429` and the other early answers)
  comes with `Connection: close`: the server reads no more of the body, so send the retry on a
  new connection
- Any other answer sent before the request body is read, `2xx` included (for example
  `GET /healthz` with a body), waits at most 500 ms for the rest of a body the route does not
  read: a body that has not arrived by then is dropped and the connection closes after the
  answer; one that arrives in time keeps the connection
- A JSON request body must arrive in full within 1250 ms of the first read.
  This includes `POST /v1/system/workflows`, which accepts at most 8192 bytes.
  Oversized or invalid JSON returns `400` with `invalid_request`. If the deadline
  expires, the API returns the same error and the connection closes.
- A job belonging to another client, or one that doesn't exist → `404`; the API never
  confirms the existence of jobs you don't own
- Over the rate limit → `429` with `Retry-After` and `code: "rate_limited"`
- Over quota → `429` with `Retry-After` and `code: "quota_exceeded"` — a consumption limit,
  never an authorization boundary
- Every create intake slot of the API process taken → `429` with `Retry-After` and
  `code: "intake_busy"` — the service's own capacity, not your budget; retry the request
  unchanged
- Unsupported pair, mismatched content, oversized declared dimensions, embedded macros for
  operations other than `sanitize`, or a zip-bomb shape → `422`, rejected before anything
  touches storage. For supported macro-enabled document formats, `sanitize` accepts the
  upload and removes macros.
- A ZIP-based upload whose central directory is past the bound `POST /v1/inspect` reads →
  `422` with `code: "invalid_request"` and the message "the archive's central directory is
  larger than this service reads; repackage the archive with fewer entries", rejected before
  anything touches storage

**Correlating a job with your own request.** Send your identifier as a
`Correlation-Id` header on `POST /v1/jobs`. It comes back in the job status and in the
webhook, and is written beside the `job_id` in every lifecycle log record, so a conversion
can be followed from your side without a database session. At most 128 bytes of printable
ASCII without spaces; anything else is `422` rather than truncated, because a value silently
cut in half no longer matches what you searched for. Absent is not an error, and nothing is
generated to replace it.

> [!NOTE]
> It is not a trace id and carries no tracing semantics. If OpenTelemetry is added later, it
> links to this rather than replacing it.

The HTTP contract is [`docs/openapi.yaml`](openapi.yaml). Two things in it are held by
tests rather than by care: its operation set is compared both ways against the live router,
and every status a route can produce has a declared response — the handler's read from its
source, the middleware's observed by driving the real router with requests that trip each
rejection. The second is coverage, not equality: the spec may declare a response nothing
produces. Response bodies and examples are maintained by hand,
and the spec says which is which rather than promising an exactness nothing checks. Every
machine-readable error code is frozen in [`docs/ERROR-CODES.md`](ERROR-CODES.md).
Worker Protocol v2 is a different contract ([WORKER-PROTOCOL.md](WORKER-PROTOCOL.md)); it is not mounted on this API, it does not use Authorization: ApiKey, and its error codes are not in ERROR-CODES.md or openapi.yaml.

<details>
<summary>A LaTeX job can be a project, not just a file</summary>

Repeat the `file` part. The first one is the document that gets typeset; the rest are
materialised beside it under their own names, so `\input{preamble}`, `\bibliography{refs}`
and `\includegraphics{fig.png}` resolve:

```bash
curl -H "Authorization: ApiKey <raw-key>" -F target=pdf \
  -F file=@paper.tex -F file=@preamble.tex -F file=@refs.bib -F file=@fig.png \
  http://localhost:8090/v1/jobs
```

Up to 32 parts, and the size limit applies to their **sum**, not to each — a thousand
one-byte attachments would otherwise be a thousand uploads charged as one small job. An
attachment named after a file the worker owns (`in.tex`, `out.pdf`) is refused rather than
silently renamed, and every name is flattened to its base, so `../../etc/passwd` cannot name
anything outside the job.

</details>

## Video storyboards

Enable the `av-storyboard` profile on a compatible Core. It runs the AV
image under a separate identity and shares the AV quota. Check
`operations.storyboard.av.pairs` in `GET /v1/formats` before submission.
Poll `GET /v1/jobs/{id}?include=operation` to receive `operation: "storyboard"`.
The default status response omits that field for storyboard jobs so older
clients that only recognize `render` can keep polling.

```sh
curl --fail-with-body -H "Authorization: ApiKey $API_KEY" \
  -F file=@clip.mp4 -F operation=storyboard -F target=webp \
  -F 'opts={"selection":"scene","columns":4,"rows":4,"width":1600,"timestamps":true}' \
  http://127.0.0.1:8090/v1/jobs
```

Choose `png` or `webp` for a contact sheet and `json` for the matching
timeline. Each job produces one primary artifact.

| Field | Default | Accepted values |
|---|---|---|
| `selection` | `scene` | `scene`, `interval` or `auto` |
| `columns` and `rows` | 4 each | Integers from 1 to 6 |
| `width` | 1600 | 640 to 2560 pixels |
| `timestamps` | true | Boolean |

Scene mode detects changes, prefers clear frames and skips similar samples.
The grid sets an upper bound. A static clip can produce just one tile.
Interval mode selects the middle of each time bin. Auto returns a single
unlabelled representative frame. Timestamps are relative to the playback
start. The worker samples at up to eight frames per second with up to
1,440 analysis frames per clip. Quick cuts can fall between samples.
Coordinates refer to the top left of a tile. Sheet height is capped at
4,096 pixels. The JSON result records `duration_ms`, `selection`, `width`,
`height`, `tile_width`, `tile_height`, `columns`, `rows` and ordered `frames`.
Each frame has `time_ms`, `x` and `y`. These are sample times, not exact cut
boundaries. Existing `convert` timecodes and `render` requests are unchanged.

## PDF tools

Enable the `document-pdf` profile. Check `operations.pdf.document.pairs`
in `GET /v1/formats`. One request creates one job with one primary result.
Repeat the multipart `file` field in the desired order for a merge. The
worker reads the original parts by ordinal, so file names may repeat.

```sh
curl -H "Authorization: ApiKey $API_KEY" "$BASE_URL/v1/jobs" \
  -F operation=pdf -F target=pdf -F 'opts={"action":"merge"}' \
  -F file=@cover.pdf -F file=@report.pdf
```

| Action | Inputs | Target | Example opts |
|---|---|---|---|
| Merge | 2–32 PDFs | pdf | `{"action":"merge"}` |
| Extract into one PDF | 1 PDF | pdf | `{"action":"extract","pages":"1,3-5"}` |
| One file per page | 1 PDF | zip | `{"action":"split"}` |
| Rotate clockwise | 1 PDF | pdf | `{"action":"rotate","angle":90,"pages":"2-3"}` |

Page numbers start at 1. Use ascending, disjoint ranges with no spaces
(up to 1,024 characters). Omit `pages` to split or rotate all pages.
Angles are relative to each page's current orientation and allow 90,
180 or 270 degrees. A ZIP contains up to 200 entries named `page-0001.pdf`
and so on, using the original page numbers. Use smaller ranges for large
documents. The worker accepts up to 5,000 source pages and 100 MiB combined
input, subject to lower server limits. Core verifies input signatures and
options before storage. The worker verifies page counts during processing.

Poll `GET /v1/jobs/{id}?include=operation` to see `operation: "pdf"`.
Keep original documents. Rewriting a PDF invalidates digital signatures,
and page assembly can omit bookmarks and interactive form data.

## Antivirus

Enable the `antivirus` Standalone profile or connect an approved
[antivirus worker](https://github.com/tileforge/octoconv-worker-antivirus).
Each managed client starts with checks disabled. An operator reads
`GET /v1/system/clients/{client_id}/antivirus` and sends the previously
observed mode and new value in one update. A stale change returns 409.

```sh
curl -X PUT -H "Authorization: ApiKey $OPERATOR_KEY" \
  -H "Content-Type: application/json" \
  -d '{"expected_mode":"disabled","mode":"required"}' \
  "$BASE_URL/v1/system/clients/$CLIENT_ID/antivirus"
```

The policy applies to all keys and local users of that client.

| Mode | New uploads | Standalone report |
|---|---|---|
| `disabled` | Existing behavior. Explicit scan requests return 422. | Disabled |
| `optional` | Opt in with `scan=true` on the job or upload. | Available |
| `required` | Check every input, including attachments. A client cannot opt out. | Available |

Read your own policy with `GET /v1/scan` or the `X-Octoconv-Antivirus`
header of `GET /v1/formats`. To check one file without conversion, submit
a multipart `file` to `POST /v1/scan`. Inspect the report's `verdict` even on
HTTP 200. A completed scan can report a detection.

```sh
curl -H "Authorization: ApiKey $API_KEY" -F file=@order.zip "$BASE_URL/v1/scan"
curl -H "Authorization: ApiKey $API_KEY" -F scan=true -F file=@plan.pdf \
  -F operation=pdf -F target=pdf -F 'opts={"action":"rotate","angle":90}' "$BASE_URL/v1/jobs"
```

The same intake check covers synchronous jobs, workflows, archives, the
`inspect` endpoint and stored inputs resubmitted for work. For raw library
uploads and copies use the `?scan=true` query parameter. Every member of
an ordered submission must pass before the first normal upload. This policy
does not retroactively scan old downloads or inspect browser-local previews.

| Verdict | Meaning | Submission when scanning applies |
|---|---|---|
| `no_detection` | Current database and matching input digest, no detection | Continue normal validation |
| `detected` | Scanner reported a threat | 422 `threat_detected` |
| `incomplete` | Encryption, configured limit, stale or changing database | 422 `scan_incomplete` |
| `error` | Worker, transfer or scanner error | 503 `scan_unavailable` |

The maximum checked input is 100 MiB, subject to lower upload limits. The
request deadline covers all parts. On 503, check worker availability and use
bounded retries. Normal file checks and worker isolation still apply.

Core sets `X-Octoconv-Scan-Id` for each available submission report in input
order. `GET /v1/scan/{id}` returns only the authenticated client's report
for seven days. The input is staged under a private key for Worker Protocol
v2. It is removed after the scan, including after a rejection or timeout.
A durable cleanup task retries interrupted deletions. There is no quarantine
or customer link to the staged bytes. Only admitted files proceed to normal
storage. Internal job metadata follows the server's normal retention policy.

## STEP hole recognition

Use `operation=convert` with a STEP or STP file and `target=glb`. The
`cad-convert` worker includes an optional hole inventory in the GLB JSON
chunk at `asset.extras.features`. CAD Diff includes this inventory in its
GLB and in the `features` field of the JSON report. Both paths use the
existing STEP import. No extra job or request parameter is required.

Use the CAD worker pinned by this checkout (`git-212deeab78f3`) or a later
build with feature support. On Standalone, check the [worker packages](#local-worker-packages)
for `cad` (one model) and `cad-diff` (two revisions). Older workers, older
files and outputs near the size limit may omit the inventory.

`features.version` is 1. A `status` of `limit` or `unavailable` means no
inventory was produced. Recognition runs in a separate process and can
stop after two seconds or earlier to leave time for the main export. For `ok`, `holes` lists recognized cylindrical bores
in the single model or the aligned new revision. All positions use the
Z-up CAD frame in millimetres. To overlay these on raw GLB vertex data,
subtract `asset.extras.mesh_origin_mm` from points, then convert to
Y-up metres. The node translation restores the offset in world space.

| Hole field | Meaning |
|---|---|
| `body` | One-based solid occurrence within the corresponding STEP file |
| `type` | `through` or `blind`. A blind hole can end in a flat disk or drill point. |
| `diameter_mm`, `depth_mm` | Diameter and length of the cylindrical wall |
| `start_mm`, `end_mm` | XYZ endpoints of the pilot cylinder. Blind holes start on the entrance side. For through holes the dominant axis component is positive before alignment. |
| `axis` | Unit direction vector from start to end |

When alignment is enabled, the worker rotates the new revision's axis and
transforms both endpoints with the model. A through hole can therefore have
a negative dominant axis component in the comparison. Reversing a through
hole's axis alone does not count as a change.

Comparisons include `features.before` and `features.changes`. Each change
references zero-based indexes `before` and `after` in `before` and `holes`,
respectively. A missing counterpart is `null`. The `fields` array lists
`diameter`, `depth`, `type`, `direction`, `position`, `added` or `removed`.
A new hole removes material. This makes the hole list and the coloured
material layers complementary.

Matching is geometric. Like-sized parallel holes within one diameter
can be paired as a move. Ambiguous matches appear as separate removals
and additions. Two unrelated cuts can look like a move. Review changes
against the highlighted model.

### Countersinks, counterbores and drill points

A compound hole has one entry in `holes`. Its `diameter_mm`, `depth_mm`
and endpoints describe the pilot cylinder as before. The optional `profile`
array lists extra sections, in order from the cylinder outwards on each
`side` (`start` or `end`). `total_depth_mm` is the axial distance including
the extra sections. Use `depth_mm` as the total when no profile is present.
A cylindrical section 10 mm deep with a 2.4 mm drill point therefore has
a total depth of 12.4 mm.

| `kind` | Dimensions |
|---|---|
| `counterbore` | `diameter_mm` of the wider recess and its cylindrical `depth_mm` above a flat annular shoulder |
| `countersink` | `diameter_mm` at the mouth, axial `depth_mm` and full included `angle_deg`. This also describes a hole entrance chamfer. |
| `drill_point` | `diameter_mm` of zero at the apex, axial `depth_mm` and full included `angle_deg` |

The same conical entrance can serve as a countersink or an edge break.
Its shape cannot establish the intended machining operation. A countersink
can sit above or below a counterbore. Up to four additional sections are
recognized on each end. More deeply nested bores may be omitted. The optional `profile_changes` array
contains matched `before` and `after` hole indexes with changed end sections.
A pair can also occur in `changes` if its pilot dimensions changed.
Check both lists to catch an angle change with an unchanged pilot.

### Straight edge chamfers

`chamfers` describes candidate bevels on convex right-angle edges. Each
entry has a one-based `body`, four ordered `corners_mm` and two `edge_mm`
endpoints of the reconstructed sharp edge. `length_mm` runs along that
edge. `setbacks_mm` contains the two leg lengths in increasing order.
`angle_deg` is the smaller angle between the strip and its adjacent planes.
This angle differs from a cone's included angle.

In comparisons, `before_chamfers` and `chamfers` use the same frame as the
hole lists. `chamfer_changes` indexes them with `before` and `after` and
lists `geometry`, `added` or `removed` in `fields`. Matching uses both
endpoints of the untrimmed edge. Shortened or moved edges may appear
separately as removals and additions.

Profiles and edge data are optional additions to version 1. Recognition
requires complete circular rims or rectangular planar strips at least twice
as long as their sloping width. Interrupted surfaces, threads, intersecting
cuts and free-form shapes may be omitted. Each input supports up to 256
holes and 256 chamfers subject to the shared time and size limits. An empty
inventory does not rule out features.

### Pockets, slots and fillets

The same STEP to GLB export and CAD Diff report can include a second
inventory in `features`. Check `machining_status` before interpreting counts.
When it is `ok`, `pockets`, `slots` and `fillets` are arrays. An absent status
means an older report. A `limit` or `unavailable` status means these arrays
are unavailable. The worker keeps the existing hole and chamfer data when
the additional inventory exceeds its own budget.

| Array | Geometry | Dimensions |
|---|---|---|
| `pockets` | Blind, flat-bottom rectangular cuts with straight walls and optional equal corner radii | `length_mm`, `width_mm`, `depth_mm` and `radius_mm` (zero for sharp corners) |
| `slots` | Round-ended `blind` or `through` slots, or straight rectangular channels `open` at both ends | Overall length including the ends, width, axial depth and end radius, with the same field names as a pocket |
| `fillets` | Constant-radius cylindrical strips tangent to two planes, `convex` for an outside round and `concave` for an inside blend | `radius_mm`, axial `length_mm` and arc sweep `angle_deg` in degrees |

All items include the one-based solid occurrence `body`. Pocket and slot
`center_mm` is at half depth, `direction` runs along the length and `axis`
runs into the cut. Either end can be the reference for a through slot.
The sketch centre on the entrance plane is `center_mm - axis * depth_mm / 2`.
Fillet `start_mm` and `end_mm` locate the two arc centres. `radials` gives
two unit directions from the centre to the tangencies. Pocket corner radii
and slot ends are counted with their cut.

CAD Diff supplies `before_pockets`, `before_slots`, `before_fillets` and
`pocket_changes`, `slot_changes`, `fillet_changes`. Changes use the same
zero-based `before` and `after` references and nullable counterparts as hole
changes. `fields` can contain `added`, `removed`, `length`, `width`, `depth`,
`radius`, `angle`, `type`, `direction` and `position`. The worker compares
nearby cuts using the centres of their openings. It compares fillets by
reconstructing the sharp edge between the two tangent planes. Large moves,
ambiguous pairings and changes of feature family may appear as separate
additions and removals.

Up to 128 of these features per input share the optional analysis budget.
Recognition is conservative. Tapered or interrupted cuts, open-ended cuts
of other shapes, nonuniform blends and non-analytic surfaces can be missed.
Measurements describe the model geometry. They do not determine the
machining process, tool or design intent.

## STEP bill of materials

Send a self-contained STEP or STP with `operation=convert` and `target=glb`.
The model can carry a bill of materials in `asset.extras.bom`, independent
of the feature inventory. Use `operation=compare` for two ordered revisions.
The comparison includes the same BOM object in its JSON report at `bom`.
Both operations use the [pinned CAD worker](../deploy/standalone/compose.yaml).
Update the `cad` and `cad-diff` packages on an older installation.

Version 1 uses `status=ok` for a complete inventory of solid parts. `limit`
or `unavailable` means no inventory is available. Older jobs and exports
near the size limit may omit this optional field. The reader is bounded
to 512 solid occurrences, 1,024 assembly and part occurrences together,
32 levels and 256 KiB of metadata. Points, curves and surface-only items
are excluded from the parts list.

### Reading the tree

`current.nodes` is a list in parent-first order. Each node has a nullable
instance `name` and a `parent` index, or `null` for a root. An assembly node
has the `assembly` title and product `number`. A leaf has a `part` index into
`current.parts` and a list of `bodies`. All indexes are zero-based except
for the one-based body numbers, which identify `Body N` nodes in a single
STEP export. One part can own multiple solids. For example, two instances
of an assembly holding two pins each contribute four pins to the parts list.

| Part field | Meaning |
|---|---|
| `number` and `name` | Product identifier as text and part name. Preserve leading zeros. |
| `quantity` | Occurrences across all subassemblies, including repeated placements |
| `material` | Explicit material label from the model, when available |
| `density_kg_m3` | Positive density from STEP material data, in kg/m³ |
| `mass_kg` | Mass of **one** part, in kg, derived from density and a validated closed single solid |
| `geometry_key` | Non-null for approximate matching of anonymous single solids using geometric measurements |

Missing values are `null`. `current.total_mass_kg` sums unit masses times
quantities only when every row has a known mass. Material is never inferred
from colour. A multi-solid part counts once and its mass remains unknown.
Rows normally group references to one XDE definition with the same material
and density. When product identifiers and names are absent or generated by
OCCT, the worker can estimate equivalence from volume, inertia and per-face
measurements. This can group distinct parts, including mirror images. Review
these rows before using them for procurement.

### Comparing parts lists

`before` describes the original and `current` the revision. `changes` entries
use nullable `before` and `after` indexes into the corresponding part lists.
Each `fields` array reports `added`, `removed` or changed `quantity`, `name`,
`material`, `density_kg_m3` and `mass_kg`. Pairing uses the product number,
then a name when there is no number, then a geometric estimate for anonymous
parts. Ambiguous matches may appear as independent removals and additions.

Moving an unchanged component can change the geometric layers while the
parts list stays unchanged. Changing a material can affect only the BOM.
The body numbers in these two inventories belong to their source revisions.
They cannot select individual solids on the fused comparison layers.

## File optimization

Check `GET /v1/formats` for available pairs. Each Standalone profile can
run independently and shares the quota of its engine.

| Profile | Files | Available pairs |
|---|---|---|
| `image-optimize` | Still JPEG, PNG and WebP | `operations.optimize.image.pairs` |
| `document-optimize` | PDF | `operations.optimize.document.pairs` |
| `av-optimize` | MP4, MOV, MKV, WebM, MP3, M4A and OGG | `operations.optimize.av.pairs` |

Use `POST /v1/jobs` with `operation=optimize`, one `file` and a matching
`target`. Use `jpg` for both .jpeg and .jpg. Omit `opts` for lossless
optimization. The operation keeps the format and does not resize images.

```sh
curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F operation=optimize -F target=pdf -F file=@manual.pdf "$OCTOCONV_URL/v1/jobs"

curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F operation=optimize -F target=webp -F file=@photo.webp \
  -F 'opts={"mode":"lossy","quality":80}' "$OCTOCONV_URL/v1/jobs"

curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F operation=optimize -F target=mp4 -F file=@clip.mp4 \
  -F 'opts={"mode":"lossy","level":"light"}' "$OCTOCONV_URL/v1/jobs"
```

| Input and output | Default (`mode=lossless`) | Explicit `mode=lossy` |
|---|---|---|
| JPEG | Optimize entropy coding | Re-encode at the selected quality |
| PNG | Lossless recompression | Unsupported |
| WebP | Lossless encoding | Re-encode at the selected quality |
| PDF | Recompress streams and object structure | Also apply JPEG compression to eligible embedded images |
| MP4, MOV, MKV, WebM | Repackage streams without re-encoding | Re-encode video at the original resolution and copy audio and subtitles |
| MP3, M4A, OGG | Repackage streams without re-encoding | Re-encode audio and copy any supported cover art |

Only lossy JPEG and WebP accept `quality`, an integer from 1 through 100
(default 80). Only lossy audio and video accept `level`. Choose `light`,
`balanced` (default) or `strong`. Stronger compression can reduce quality.
Both options require explicit `mode=lossy`. Core rejects mismatched targets,
invalid options and custom FFmpeg flags before scheduling.

Images and PDFs have a 100 MiB ceiling. Existing page, pixel, time and
output limits apply. Image optimization accepts single pictures, including
progressive JPEGs. The worker rejects animated images, JPEGs with an MPF
index, concatenated JPEG streams, encrypted or signed PDFs and malformed files.

Audio and video have a 2 GiB ceiling per input and output. Media must have
a known positive duration of at most four hours. Video files must contain
exactly one playable video track. Attached covers count separately. The
maximum source height is 4320 pixels. Lossy video accepts up to 1920 × 1080
pixels. Audio files must have at least one audio track and no playable
video. OGG supports Opus and Vorbis. Lower deployment limits apply to all
formats. The Core upload limit (`MAX_UPLOAD_BYTES`, default 2 GiB) includes
multipart overhead.

The AV worker checks duration, dimensions, audio tracks, subtitles, chapters,
cover art and metadata before returning a result. Container-generated tags
may change. Unsupported layouts, such as multiple playable video tracks or
OGG with embedded cover art, fail with
`cannot preserve media tracks, chapters or cover art`. For a video stream
with an alpha channel or an alpha-mode marker, use lossless mode. A lossy
request fails with `cannot preserve video transparency in lossy mode`.
This restriction does not apply to attached cover images.

When a valid candidate is the same size or larger, the primary output
contains the original bytes. Processing failures and cancellations never
trigger this fallback.

Read `GET /v1/jobs/{id}?include=operation` for the primary `download_url`
and the following additional fields on a successful job.

```json
{
  "operation": "optimize",
  "optimization": {
    "input_bytes": 24000,
    "output_bytes": 18000,
    "saved_bytes": 6000,
    "unchanged": false
  }
}
```

`unchanged=true` means zero savings. Use the existing repeat endpoint to
start a new job with different settings. Workflows, additional uploads,
extraction and optional conversion previews are outside this operation.

## Background removal

Enable `image-cutout` in Standalone to run [IS-Net](https://github.com/xuebinqin/DIS)
locally. This optional profile uses the image quota. Check
`operations.cutout.image.pairs` in `GET /v1/formats` for availability.
Submit one still JPEG (`jpg` or `jpeg`), PNG or WebP per job. Select
`target=png` or `target=webp`, including same-format pairs.

```sh
curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F operation=cutout -F target=png -F file=@photo.jpg \
  -F 'opts={"background":"#15918b"}' "$OCTOCONV_URL/v1/jobs"
```

Omit `opts` for transparency. The only option, `background`, accepts
`transparent`, `white` or an RGB color in `#RRGGBB` notation. Read
`GET /v1/jobs/{id}?include=operation` and download the primary result.
Use direct uploads. Extraction, workflows and optional conversion previews
are unavailable for this operation.

Inputs are limited to 16 MiB. The isolated worker rejects animation, more
than 12 million pixels or a side longer than 8192 pixels. It corrects EXIF
orientation, preserves displayed dimensions, removes metadata and limits
alpha by the original opacity. The PNG or lossless WebP result must fit in
64 MiB and any smaller installation limit. Check fine edges and shadows
before using an automated cutout.

## Diagram rendering

Enable the optional [`diagram` profile](https://github.com/tileforge/octoconv-worker-diagram).
It shares the document quota. Check `operations.diagram.document.pairs`
in `GET /v1/formats`. Submit one UTF-8 source file of up to 256 KiB.

| Source | File extension | Canonical format |
|---|---|---|
| Mermaid | `.mmd` or `.mermaid` | `mmd` |
| PlantUML | `.puml` or `.plantuml` | `puml` |
| Graphviz DOT | `.dot` or `.gv` | `dot` |

```sh
printf 'flowchart LR\n A[Order] --> B[Review] --> C[Ship]\n' > order.mmd
curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F operation=diagram -F target=png -F file=@order.mmd \
  -F 'opts={"background":"transparent","scale":2}' "$OCTOCONV_URL/v1/jobs"
```

The output is a single `svg` or `png`. For either format, `opts.background`
accepts `white` (default) or `transparent`. Only PNG supports `opts.scale`,
an integer multiplier of 1 (default), 2 or 3. The output limit is 4096 pixels
per side, 8 MiB for SVG and 16 MiB for PNG. Choose a smaller scale or split
large diagrams. Use `GET /v1/jobs/{id}?include=operation` to see the operation
name and fetch the result from `download_url`.

Use a single diagram with a recognized header, such as `flowchart`,
`sequenceDiagram`, `@startuml`, `graph` or `digraph`. PlantUML also needs
`@enduml`. The native Mermaid parser can differ from Mermaid.js. Keep inputs
self-contained. The profile does not support linked assets, external resources,
interactive scripts, PlantUML preprocessing or multiple pages. Validation of
the diagram syntax happens in the worker. This operation accepts direct
uploads and repeated jobs. It is unavailable for ZIP extraction and workflows.

## Table conversion

Enable the optional `tabular` profile. Check `operations.tabular.document.pairs`
in `GET /v1/formats`. The profile uses the document quota. Send one CSV, XLSX,
JSON or Parquet input and choose any of the other three formats.

```sh
curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F operation=tabular -F target=parquet -F file=@parts.xlsx \
  -F 'opts={"sheet":"Parts"}' "$OCTOCONV_URL/v1/jobs"
```

| Option | Applies to | Meaning |
|---|---|---|
| `sheet` | XLSX input | Exact worksheet name, 1–31 characters. Default is the first worksheet. |
| `delimiter` | CSV input or output | `comma`, `semicolon` or `tab`. Automatically detected on input, comma on output. |

Use a header row with unique, nonempty column names. CSV is UTF-8 with
optional input BOM. Columns of booleans and simple numbers are inferred.
Leading zeroes, identifiers longer than 15 digits and simple Excel masks
like `00000` preserve codes as strings. Empty CSV fields become null.
Formula-like text is escaped on CSV export. XLSX export writes one sheet
of values. Replace Excel formulas and errors with values before import.

JSON must be a nonempty array of flat objects with unique keys. Missing
fields become null. Parquet accepts a single file with scalar columns.
Incompatible types within a column cannot be exported to Parquet.
Dates use ISO strings in text formats. CSV cannot store type metadata.

Limits per input are 16 MiB, 100,000 data rows, 256 columns, one million
data cells and 32,767 characters per text value. Output limit is 32 MiB.
Core checks the file signature and options before upload. The isolated
worker validates the full table, including compressed contents.

## Searchable PDF

Enable `ocr-searchable`. Check `operations.searchable.ocr.pairs`. This
operation shares the OCR quota. Send one PDF, JPEG, PNG, TIFF or WebP and
choose `target=pdf`. Use `opts.language` for `eng`, `rus`, `eng+rus` (default)
or `rus+eng`. The existing text extraction targets remain available through
`convert` with the `ocr` profile.

```sh
curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F operation=searchable -F target=pdf -F file=@scan.pdf \
  -F 'opts={"language":"rus+eng"}' "$OCTOCONV_URL/v1/jobs"
```

The worker keeps PDF page artwork and overlays invisible recognized text
on pages without extractable text. A page with even a short digital label
is skipped. PDFs with text on every page pass through unchanged. Image
inputs are embedded in a PDF. Accuracy depends on the original scan.
Blank pages may have no text. Keep originals of signed documents.

For both operations, follow the job ID with `GET /v1/jobs/{id}?include=operation`
and download the primary result from `download_url`. Supply one file directly.
Archive extraction and automatic conversion previews are unsupported.

## Create a drawing sheet

Enable the optional `cad-drawing` profile. Check `operations.drawing.cad.pairs`
in `GET /v1/formats`. Submit one STEP/STP, IGES/IGS or STL file directly.
Choose `pdf` for a printable vector sheet or `svg` for further editing.

```sh
curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F operation=drawing -F target=pdf -F file=@bracket.step \
  -F 'opts={"sheet":"a3","projection":"first_angle","hidden_lines":true}' \
  "$OCTOCONV_URL/v1/jobs"
```

| Option | Meaning |
|---|---|
| `sheet` | Landscape `a3` (default, 420 × 297 mm) or `a4` (297 × 210 mm). Print at 100%. |
| `projection` | `first_angle` (default) places the right view to the left of the front and the top view below. `third_angle` places the right view on the right and the top view above. |
| `hidden_lines` | Boolean, default `false`. Show hidden edges as dashes in the three orthographic views. |
| `assume_unit` | STL only. Interpret coordinates as `mm` (default), `cm`, `m`, `inch`, `foot` or `micrometre`. |

The `primary` output shows front (XZ), right (YZ), top (XY) and isometric
views at the same scale. Overall dimensions are in millimetres. OCCT
normalizes STEP and IGES coordinates. Declared units are preserved in
the report. Unrecognized declarations use `source_unit=unspecified` and
`unit_source=none`. Assumed and unknown units are marked on the sheet.
The primary output is limited to 16 MiB and the JSON report to 1 MiB.
The `report` output is JSON with `sheet`, `paper_mm`, `scale`, `projection`,
`dimensions_mm` in X, Y, Z order, `source_unit`, `unit_source`, `hidden_lines`
and each view's center in paper millimetres and visible and hidden segment counts.
Request `?include=operation` for the operation name in job details.

The sheet is for reference. Outlines are approximated from mesh edges and
curves may be faceted. No tolerances, feature dimensions or manufacturing
approval are implied. The worker limits inputs to 250,000 triangles or
150,000 wire segments and caps vector paths at 150,000 segments per sheet.
Very dense visibility checks may also return `cad_too_complex`.

## Repair an STL mesh

Enable the optional `cad-repair` profile. Check for `["stl","stl"]` under
`operations.repair.cad.pairs` in `GET /v1/formats`. Send one binary or ASCII STL.

```sh
curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F operation=repair -F target=stl -F file=@part.stl \
  "$OCTOCONV_URL/v1/jobs"
```

The worker removes exact duplicate and zero-area triangles, propagates
consistent winding across paired edges, orients a single closed shell
outward and recalculates normals. Where the winding is ambiguous, the
worker leaves the affected component for review. It preserves the source
file under the usual retention policy. Repeat jobs read the original.

Holes stay open by default. Set `opts={"fill_holes":true}` to cap isolated
three-edge boundary loops. Use it only when a missing triangle is a defect.
This may close a designed opening. Larger loops and branched boundaries
stay open. No caps are added to a mesh with edges shared by more than two faces.

Read `outputs` by role on the completed job. Request `?include=operation`
to include the operation name.

| Role | Contents |
|---|---|
| `primary` | New binary STL with float32 coordinates and recomputed normals. Custom attributes and labels are omitted. |
| `report` | JSON schema version 1. `before` and `after` include `triangles`, `degenerate_faces`, `duplicate_faces`, `open_edges`, `non_manifold_edges`, `inconsistent_edges`, `bbox`, `volume`, `area` and `null_reason`. |

`removed_degenerate`, `removed_duplicates`, `flipped_faces` and `filled_holes`
count edits. `fill_holes` records the request, and `rounded_to_float32`
indicates coordinate rounding. A successful job can have `review_required=true`.
Inspect the remaining defects. Volumes and areas use the source coordinate
system, with no assumed physical unit. No self-intersection or printability
test is performed.

The STL size ceiling applies. Input and output are limited to 1,000,000
triangles each. A mesh without surviving faces fails with `cad_empty_result`.
The worker rejects coordinates that would merge distinct vertices or
collapse a face at binary STL precision.

## Compare drawings

Enable the optional `caddraw-diff` profile. Check `operations.compare.cad.pairs`
in `GET /v1/formats`. Send exactly two `file` parts of the same format, original
first. Their combined size may be up to 50 MiB, subject to deployment limits.

```sh
curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F operation=compare -F target=png \
  -F file=@original.pdf -F file=@revision.pdf \
  -F 'opts={"page":2,"revision_page":3,"align":true}' \
  "$OCTOCONV_URL/v1/jobs"
```

PDF compares one visible sheet from each file at a shared DPI, anchored
at the upper left. `page` defaults to 1. `revision_page` defaults to `page`.
Both accept integers from 1 to 1000. Encrypted files are unsupported.
DXF uses model space and one frame covering both drawings. Supply matching
drawing units and omit the page options.

By default, moving a feature shows both its old and new position. Optional
`align=true` estimates a whole-pixel translation by correlating the ink
along each axis. It only applies a shift if overlap improves and all ink
fits. It tolerates a one-pixel edge difference. Inspect the recorded shift
when a pattern repeats. There is no rotation or scaling during alignment.

Read `outputs` by role from `GET /v1/jobs/{id}`.

| Role | Content |
|---|---|
| `primary` | PNG overlay. Green marks added ink, red marks removed ink and gray marks common ink. |
| `preview` | Gray PNG with two equal halves. The original is on the left and the positioned revision on the right. |
| `report` | JSON with `format`, `width`, `height`, `changed`, `added_pixels`, `removed_pixels`, `common_pixels`, `align` and applied `dx` and `dy` in pixels, positive right and down. PDF includes both page numbers and `dpi`. DXF includes `frame` as min X, min Y, max X, max Y and `unit` when known. |

The longest side is at most 1920 pixels per drawing. The comparison counts
ink below grayscale level 235. Color-only edits, small features and fine
changes in line weight can go undetected. Scans can introduce noise.
Use the overlays for visual review. Pixel counts do not measure physical area.

## Compare STEP revisions

Enable the optional `cad-diff` worker and check `operations.compare.cad.pairs`
in `GET /v1/formats`. Older workers also advertise this pair but accept
only single-solid parts. For assemblies, use the CAD worker pinned by this
checkout or a build with assembly support (introduced in `git-9c2eecd10447`).

On Standalone, an administrator can open the [local worker catalog](#local-worker-packages)
with `GET /v1/system/worker-packages`. For the `cad-diff` profile, check that
`current` matches `target` on the updated checkout. Update the worker if it
still runs the earlier build. For remote workers, verify the deployed image
against the [pinned CAD revision](../deploy/standalone/compose.yaml).

Submit exactly two STEP or STP files, original first.
Filenames can match. Both files together must fit the STEP limit of 63 MiB
and any lower limit configured for this installation.

```sh
curl -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F operation=compare -F target=glb \
  -F file=@original.step -F file=@revision.stp "$OCTOCONV_URL/v1/jobs"
```

Each file can contain a part or a self-contained assembly with up to 512
placed solids and 25,000 faces. Include all geometry in the STEP file.
Open shells and loose surfaces are unsupported. Standalone curves and
points have no volume and are excluded from the comparison.

Original coordinates are preserved by default. For automatic rigid alignment,
add `-F 'opts={"align":true}'`. This applies one transform to the entire
revision and preserves relative positions within the assembly. Check the
reported matrix for symmetric parts and major changes. Several positions
can be plausible.

Poll `GET /v1/jobs/{id}?include=operation`. Select results in `outputs` by role.
All three files belong to the same successful comparison.

| Role | File | Contents |
|---|---|---|
| `primary` | GLB | Common material in grey, additions in green and removals in red. Empty layers are omitted. |
| `preview` | PNG | A 1440 × 1440 projection with the same colours. |
| `report` | JSON | Version 1, original volumes and bounds, alignment, volumes by region and net change. |

`added_mm3` measures the revision outside the original. `removed_mm3` measures
the original outside the revision. `net_mm3` is their difference. A moved
hole can have zero net change while `changed` is true. `common_mm3` is
the intersection. Each region in `added` and `removed` has `volume_mm3` and
`bounds_mm` in minimum and maximum XYZ order. `before` and `after` describe
the input files.

For each revision, `solid_count` counts placed solid occurrences, including
repeated components. `solids` lists their individual `bounds_mm` and
`volume_mm3` in input coordinates. List positions are local to each file.
The revision's `volume_mm3` is the volume of the union. `overlap_mm3` is
the excess of the individual volume sum over that union, with numerical
noise suppressed. `ignored_curves_or_points` indicates auxiliary geometry
excluded from the calculation. These fields are absent from older reports.

The three layers compare occupied space. Splitting a body, changing the
order of components or adding a coincident duplicate can leave `changed`
false even when the solid counts differ. The three geometric layers and
`changed` flag ignore product metadata. Read the optional
[bill of materials](#step-bill-of-materials) for part numbers, names,
assembly trees and the independent `bom.changes` list.

`after_to_before` is a row-major 3 × 4 matrix applied to
the revision in millimetres. `aligned_after_bounds_mm` describes the result.
To preserve fine details far from the world origin, vertices are stored
relative to `mesh_origin_mm`. Each GLB node translates its vertices back into
world space in metres with Y up. Both input bounds and all region bounds
remain in millimetres. An incomplete import or unsupported solid geometry
fails the comparison with `cad_unreadable`.

## Word templates

Enable the `document-template` profile. Check `operations.template.document.pairs`
in `GET /v1/formats` before submitting. A request creates one job and produces
either an editable Word document or a PDF.

```sh
curl -H "Authorization: ApiKey $API_KEY" "$BASE_URL/v1/jobs" \
  -F operation=template -F target=pdf \
  -F file=@quotation.docx -F file=@order.json -F file=@holder.png
```

Send the DOCX first, a UTF-8 JSON object second, then up to 12 PNG or JPEG
images. Image basenames must be unique and match JSON string values exactly.
Maximum 50 MiB total, 2 MiB for JSON and 8 MiB per image. Server limits can be
lower. All inputs pass through the client's antivirus policy. No separate opts,
automatic preview or preset is needed. Use `target=docx` for Word.

```json
{
  "number": "Q-1042",
  "customer": {"name": "Workshop"},
  "date": "2026-12-29",
  "items": [{"name": "Bracket", "quantity": 10, "price": 12.5}],
  "total": 125,
  "delivery": true,
  "photo": "holder.png"
}
```

Write `{{ customer.name }}` for a nested value. Use `{{ date | date }}` for
day.month.year, `{{ price | number:2 }}` for decimals and
`{{ total | currency:EUR }}` for a monetary amount. Append `:en` to a
formatter to use English presentation. Send amounts as JSON numbers and
calculate totals before submission. OctoConv does not calculate taxes or totals.

In a table row, put `{{#each items}}{{name}}` in the first cell,
`{{quantity}}` in the next, and `{{price | number:2}}{{/each}}` in the last.
An empty array removes the data row. Inside a row `{{root.number}}` accesses
the top level. Each loop accepts up to 1,000 objects. Nested loops are unsupported.

Use `{{#if delivery}}`, `{{else}}` and `{{/if}}` in separate paragraphs at
the same level. The condition must be a JSON boolean. The else branch is
optional. Give `{{ image photo 180 }}` or `{{ qr number 96 }}` a separate
paragraph. The optional width is in pixels. QR content must be a string.

Missing fields, invalid expressions and unsupported packages fail the job.
Use standard macro-free WordprocessingML with embedded resources. External
relationships, embedded objects, active fields and remote image URLs are
unsupported. Template data never executes as a program. Use
`GET /v1/jobs/{id}?include=operation` for an explicit operation in status.
