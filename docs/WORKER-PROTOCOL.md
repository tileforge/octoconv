# Worker Protocol

[Back to OctoConv](../README.md) · [Documentation](README.md)

This specification pull request is the Codex review gate before any runtime phase.

Project version v2.0 and Worker Protocol v2 are different numbers. Client `/v1` stays the client API. Workers dial out and pull. They hold no Postgres, Redis, or shared S3 credentials. They import no Go module. This surface is not MCP and not client `/v1`.

The machine-readable contract is [worker-protocol/v1.schema.json](worker-protocol/v1.schema.json) (JSON Schema draft 2020-12). Message examples are under [worker-protocol/examples/](worker-protocol/examples/). The conformance catalog is [worker-protocol/conformance.md](worker-protocol/conformance.md).

The key words MUST, MUST NOT, REQUIRED, SHALL, SHALL NOT, SHOULD, SHOULD NOT, RECOMMENDED, MAY, and OPTIONAL in this document are to be interpreted as described in [RFC 2119](https://www.rfc-editor.org/rfc/rfc2119).

An external author implements this protocol from this document, the schema, and the examples. There is no shared Go module, no generated stub, and no protobuf contract.

## Decisions

These eight choices are closed. Later text adds normative rules and MUST NOT change the choice.

**Decision 1.** The transport is HTTPS JSON, HTTP/1.1 or HTTP/2 over TLS, on the prefix `/worker/v1/`. The worker opens every connection. `control` is present on every core success response. Faktory is a behavior reference, not a dependency. Rejected: gRPC, the Faktory wire (TCP 7419, RESP, server-first HI, and pwdhash), and WebSocket or any worker listen socket.

**Decision 2.** TLS 1.3 with a client certificate opens the connection, a Bearer session token revokes it, and an `Octoconv-Attempt` token fences the attempt. Rejected: bearer only, mTLS only, and Faktory pwdhash.

**Decision 3.** A capability is an identifier plus a positive integer version. The operator installs the manifest out of band. HELLO does not grant execution. Rejected: self-registration that grants execution, and a new compile-time switch per worker.

**Decision 4.** The installation enum is `direct` or `gateway`. `direct` is the honest presign profile. It does not promise clawback of bytes already downloaded. Rejected: a revoke promise on presigned URLs, and handing the worker shared S3 credentials.

**Decision 5.** HELLO advertises bounds. The worker uses that advertisement. Unmeasured numbers block release until Phase 86. Rejected: treating an unmeasured number as cleared for release.

**Decision 6.** A result is an artifact object. Dedup is SHA-256 of the exact raw body. Worker percent stops at 99. Rejected: RFC 8785 canonical JSON.

**Decision 7.** The Go image worker serves `octoconv.convert.image` using libvips. The Python [ImagePDF worker](https://github.com/tileforge/octoconv-worker-imagepdf) serves `octoconv.convert.imagepdf`. Each uses its own approval and session.

**Decision 8.** Each job has one immutable dispatch owner, `legacy` or `protocol`, chosen once at admission. One owner per job. `parent_id` is not `step_id`. Rejected: two owners for one job, and using `parent_id` as the step identifier.

## Transport

The worker protocol uses a dedicated listener. It MUST NOT be mounted on the client API mux, MUST NOT share an origin with the client API, and MUST NOT offer a plaintext switch. Workers open every connection. The core does not connect to the worker. Workers MUST NOT listen for core connections.

HTTP/1.1 over TLS and HTTP/2 over TLS are the allowed HTTP versions. Every request body and every success body carries `protocol_version` with the integer value `2`. There is no minor version. A missing required field is `invalid_message`. Any other integer for `protocol_version` is `incompatible_protocol`. An additive protocol field outside `extensions` and `parameters` is a version bump.

Objects are closed: `additionalProperties` false. The only open protocol object is OPTIONAL `extensions`. Keys inside `extensions` are ignored. Any other unknown field is `unknown_field`. Phase 87 MUST fit in `job_id`, `step_id`, `attempt_id`, the file arrays, and `extensions`. The core assigns an attempt only to a session whose manifest declared that capability id and version.

Every success response carries `control`:

| Field | Type | Meaning |
|---|---|---|
| `cancel_attempt_ids` | array of attempt ids | Attempts the worker stops |
| `drain` | bool | Stop pulling, finish in-flight work, then DELETE the session |
| `terminate` | bool | Stop local work and send `stopped`, not `fail` |

`drain` means stop pulling, finish in-flight work, then `DELETE` the session. `terminate` means stop local work and send `stopped`, not `fail`. `draining` is `control.drain`, not an error code.

A lost pull response is retried as the same `pull_request_id` and the same raw body. While that attempt is still active, the core returns the stored assignment and does not extend the lease. If the attempt is no longer active, the replay is `attempt_not_active` and issues no new attempt. A lost completion is retried as the same completion body and returns the stored success even after the lease has ended. Workers follow no redirects. Responses include `Cache-Control: no-store`.

After HELLO, a session call sends `Authorization: Bearer` and the session token. A call under `/worker/v1/attempts/` also sends `Octoconv-Attempt` for that attempt. The pull and complete examples contain no session token. The HELLO success fixture's `session_token` is a placeholder, not a secret. Direct file requests send no `Authorization` and no attempt token. The `href` itself is the bearer until `expires_at`.

This protocol does not promise exactly-once worker computation. Only an accepted core effect is exactly once. A worker MAY run the conversion again. A repeated pull or completion with the same raw body is the same effect, not a second one. Dedup is SHA-256 of that exact raw body. Different whitespace is a different body. RFC 8785 is not used.

## TLS

TLS 1.3 is the minimum. Early data is disabled. Renegotiation is not used. There is no configuration flag that turns TLS off. Refusing TLS 1.2, including a middlebox that only offers 1.2, fails closed (assumption A1). Mixing the worker origin with the client API origin is forbidden.

The required cipher is `TLS_AES_128_GCM_SHA256`. `TLS_AES_256_GCM_SHA384` and `TLS_CHACHA20_POLY1305_SHA256` MAY be offered. Certificate signatures and groups stay inside the [RFC 8446](https://www.rfc-editor.org/rfc/rfc8446) section 9.1 mandatory set: `rsa_pkcs1_sha256`, `rsa_pss_rsae_sha256`, `ecdsa_secp256r1_sha256`, and key exchange `secp256r1`. `X25519` MAY be offered. Implementations MUST NOT hand-roll a cipher list outside that set.

HTTP/1.1 is required. HTTP/2 over TLS is allowed. `h2c` is forbidden. The leaf certificate DNS SAN MUST match the configured origin using the platform verifier. Trust anchors are an operator private CA bundle, not public WebPKI (assumption A5).

## Authentication

The only profile is a TLS 1.3 client certificate, a revocable session token, and a separate attempt token. Bearer-only authentication is rejected. A session token presented without the client certificate gets no access. mTLS without a session token is rejected, because a certificate checked only at handshake cannot be withdrawn for the rest of that connection. There is no plaintext switch.

The client-certificate SAN is a URI `urn:octoconv:worker:` followed by the worker id, not SPIFFE (assumption A7). The URI MUST match the approved worker identity. A handshake with an unknown identity gets no session.

Later calls send `Authorization: Bearer` and the session token. The token is 32 bytes from a CSPRNG, encoded on the wire as 64 lowercase hex characters, stored only as a hash, and is not logged. The session row is the revoke switch. The fixture `session_token` is 64 `a` characters. That value is a placeholder, not a secret.

Attempt-scoped calls also send header `Octoconv-Attempt`. The assignment object carries that secret as `attempt_token`. It is 32 bytes from a CSPRNG, encoded on the wire as 64 lowercase hex characters, stored only as a hash, and is not logged. The core mints it with the assignment and does not send it in a response header. It authorizes only lease renew, progress, fail, complete, and stopped for that `attempt_id`. Those five are the attempt-scoped methods in the method table. Renew does not mint a new attempt token. Session-only calls reject an attempt token and change nothing. An attempt token for attempt A presented on attempt B is `capability_denied` and changes nothing on B. The fixture value is 64 `c` characters. That value is a placeholder, not a secret.

hrefs exist only on the assignment. Renew does not mint or extend them. A new link requires a new assignment message. This profile has no route, request body, response body, or schema branch that mints or extends an `href`.

The optional [Standalone remote overlay](../deploy/standalone/REMOTE.md)
also enables `POST /standalone/v1/certificates/renew` on the worker mTLS
listener. This is a credential operation outside session and attempt calls.
It accepts only a verified remote client certificate within 30 days of expiry,
a fresh P-256 CSR and proof by the current key. Core rechecks authorization
and revocation on each request. It records one replacement per serial before
returning it. A retry with the same public key returns the same certificate.
The first successful HELLO with the replacement retires the predecessor.
Explicit withdrawal covers the entire replica and leaves sibling replicas
of the same worker ID active. Existing Worker Protocol v2 clients require
no changes.

Identity revoke denylists the certificate serial and closes every session for that identity. The next call returns `session_closed`. Rotation is an overlapping new certificate, then denylist the old serial. Session tokens are not rotated in place. A restarted process creates a new session and does not release old leases or bypass owner limits. Session close is durable. Dedup rows MAY be deleted after close, and a request after close is still `session_closed`.

Credentials are not forwarded to another origin. `direct` file requests carry no `Authorization` and no attempt token. `gateway` uses the attempt token only against the gateway origin named in the assignment. Workers do not follow redirects, because a caller-supplied `Authorization` is not reliably stripped. Any 3xx is a worker-local outcome named `origin_rejected`; the body is not sent to the new URI. `origin_rejected` is not a core error-table row.

### Optional resource heartbeat

A v2 heartbeat may supply `extensions.resources`. For example,

```json
{"protocol_version":2,"extensions":{"resources":{"version":"git-abc123","uptime_seconds":90,"cpu_percent":135.5,"memory_bytes":67108864}}}
```

The fields are optional. Older servers ignore the extension. Core validates
and displays these observations only for operators. They do not affect
leases, slot limits or scheduling. Invalid samples are discarded without
rejecting the heartbeat. A bare heartbeat clears the last sample.

`version` is a build identifier of 1–64 ASCII letters, digits or `._+-`,
starting with an alphanumeric character. Uptime is process age in seconds,
independent of session renewal. CPU is percentage per logical processor
over the sampling interval. Memory is the current cgroup v2 usage in bytes.
Only enable `OCTOCONV_WORKER_METRICS=1` in a dedicated container with a
private cgroup namespace. The marker `OCTOCONV_WORKER_VERSION` is optional.

### HELLO

`POST /worker/v1/sessions` opens one session. The request fields are `protocol_version`, `worker_id` (UUID), `manifest_sha256` (64 lowercase hex digits), and `free_slots` (integer, minimum 0). The published request is [worker-protocol/examples/positive/hello-request.json](worker-protocol/examples/positive/hello-request.json).

HELLO success fields are `session_id`, `session_token`, `protocol_version`, `control`, and every worker-facing advertisement below. Workers use the advertisement. The published success body is [worker-protocol/examples/positive/hello-response.json](worker-protocol/examples/positive/hello-response.json).

| Field | Starting advertisement |
|---|---|
| `pull_wait_seconds` | 20 |
| `heartbeat_interval_seconds` | 10 |
| `lease_seconds` | 30 |
| `session_max_lifetime_seconds` | 86400 |
| `max_message_bytes` | 262144 |
| `file_link_max_ttl_seconds` | 886 |
| `clock_skew_margin_seconds` | 5 |
| `pull_rate_per_second` | 2 |
| `progress_rate_per_second` | 4 |
| `file_access` | `direct` or `gateway` |

`manifest_sha256` is the SHA-256 of the exact installed manifest file bytes. The Manifest section states how the core compares it. HELLO does not grant execution.

A body the schema rejects as an unknown field is answered with the closed error object. [worker-protocol/examples/positive/error-unknown-field.json](worker-protocol/examples/positive/error-unknown-field.json) is a valid error body: `code` `unknown_field`, a short `message`, and `retryable` false. It is not the client shape that uses an `error` field.

## Methods

Every method uses a JSON body, including success. There is no `204`. An empty pull is HTTP 200 with `assignments` empty, and that response is stored for dedup. This document fully specifies HELLO, the pull assignment, and the complete request. The State machine section states the transitions for pull, lease, progress, cancel, fail, complete, stopped, heartbeat, and session delete, and does not rename these paths. `href` values exist on the assignment. This protocol has no method that mints a new `href`.

| Method | Purpose |
|---|---|
| `POST /worker/v1/sessions` | HELLO. Open one session. |
| `POST /worker/v1/sessions/{id}/heartbeat` | Report process liveness. The success body carries `control`. |
| `POST /worker/v1/sessions/{id}/pull` | Ask for at most one assignment. The worker mints `pull_request_id`. |
| `POST /worker/v1/attempts/{id}/lease` | Renew the attempt lease. |
| `POST /worker/v1/attempts/{id}/preview` | Publish an optional technical draft for an opted-in 3D CAD render. |
| `POST /worker/v1/attempts/{id}/progress` | Report worker percent, an integer 0–99, or unknown. |
| `POST /worker/v1/attempts/{id}/fail` | Report an engine failure. The core decides retry. |
| `POST /worker/v1/attempts/{id}/complete` | Report success and list the artifacts that were written. |
| `POST /worker/v1/attempts/{id}/stopped` | Report that local work stopped for cancel, terminate, or a lost lease. Not an engine failure. |
| `DELETE /worker/v1/sessions/{id}` | Close the session after the worker finishes draining. |

### Pull request

`POST /worker/v1/sessions/{id}/pull` requires `protocol_version`, `pull_request_id` (UUID), `free_slots` (integer, minimum 0), and `wait_seconds` (integer). While the stored attempt is still active, the same `pull_request_id` with the same raw body returns that stored assignment and does not extend the lease. If that attempt is no longer active, the same replay is `attempt_not_active` and issues no new attempt. An empty stored pull still returns the empty list. The same id with a different raw body is `pull_conflict` and changes no state.

## Errors

Protocol errors are a third vocabulary. The body is `code`, `message`, and `retryable` (boolean). It is not the client shape that uses an `error` field. These codes MUST NOT be added to `jobs.error_code` and MUST NOT be added to client `/v1`. The six client job statuses are not given new names.

| Code | HTTP | When |
|---|---|---|
| `unauthorized` | 401 | Missing or bad client-certificate binding, or a bad session token |
| `session_closed` | 401 | The session is closed, expired, or the identity is revoked |
| `manifest_mismatch` | 403 | The HELLO digest does not match the operator-installed manifest |
| `capability_denied` | 403 | The session may not run that capability, or an attempt token is presented for a different attempt |
| `incompatible_protocol` | 400 | `protocol_version` is not the integer 2 |
| `invalid_message` | 400 | The message fails the schema, including a missing required field or a bad type |
| `unknown_field` | 400 | A field outside `extensions` is not in the schema |
| `invalid_progress` | 400 | Percent is outside 0–99, including 100. Stored progress is unchanged. The attempt stays active |
| `message_too_large` | 413 | The control body exceeds the advertised cap. File bytes do not count |
| `rate_limited` | 429 | Pull or progress exceeds the advertised rate. No attempt is created. A progress rejection leaves the attempt alive |
| `pull_conflict` | 409 | The same `pull_request_id` was sent with a different raw body |
| `complete_conflict` | 409 | The same attempt completion was sent with a different raw body. No state change |
| `attempt_not_active` | 409 | The attempt is no longer active. This covers lease renew, a result, and a pull replay whose stored attempt is past `attempt_deadline`, canceled, or replaced |
| `artifact_rejected` | 409 | Size or sha256 of the immutable copy does not match the completion list |

Stable engine-failure strings travel inside `fail`. The core maps them onto the existing client allow-list. The migrated image class stays `engine_error`. Those strings are not protocol codes.

Worker percent is an integer from 0 through 99, or JSON null when progress is unknown. A worker MUST NOT send 100. The value 100 is `invalid_progress`. For percentage-based jobs, the core sets client-visible progress to 100 only when the job becomes `done`. CAD workers send `percent: null` and the stage name, index and count. CAD jobs retain the last stage and a null percentage on completion.

## Assignment

A pull success body contains `protocol_version`, `assignments`, and `control`. `assignments` has at most one element. An empty array is the empty pull. A normal job is one step. The core mints `job_id`, `step_id`, and `attempt_id`. File bytes are not in the JSON.

| Field | Constraint |
|---|---|
| `job_id`, `step_id`, `attempt_id` | UUID strings |
| `attempt_token` | 64 lowercase hex characters, delivered in this object. The tracer fixture is a placeholder, not a secret |
| `capability_id` | Capability identifier. The tracer fixture uses `octoconv.convert.image` |
| `capability_version` | Positive integer. The tracer fixture uses `1` |
| `attempt_deadline`, `lease_expires_at` | RFC3339 UTC timestamps |
| `limits.max_output_bytes` | Integer. The tracer fixture uses `104857600` |
| `inputs`, `outputs` | Arrays of file links |
| `parameters` | Optional object. Omitted when the stored options have no keys. The capability `parameter_schema` closes the keys. `extensions` does not carry them |

Each file link has `role`, `ordinal`, `format`, `href`, and `expires_at`. `href` is a URI. The schema does not fix the host. The tracer fixture uses input role `source`, format `jpg`, and output role `primary`, format `png`, with `https://storage.example/presigned-get` and `https://storage.example/presigned-put`. Those hrefs have no query string and no object key. Each link `expires_at` in the fixture is `2026-11-06T12:02:00Z`, equal to `attempt_deadline` and later than `lease_expires_at`. No session token appears in the fixture. The `attempt_token` in that fixture is the placeholder described under Authentication.

On the `direct` profile, the link is a bearer URL until `expires_at`. This slice does not promise to revoke bytes already downloaded and does not promise to abort an in-progress direct GET.

The published assignment is [worker-protocol/examples/positive/pull-assignment.json](worker-protocol/examples/positive/pull-assignment.json). That fixture has no `parameters`. False booleans and empty strings are normalized away before the job is stored, so they are absent from `parameters`. An explicit numeric zero stays.

## Complete

`POST /worker/v1/attempts/{id}/complete` requires `protocol_version` and `artifacts`. The worker does not choose the object key. Each artifact has `role`, `ordinal`, `format`, `byte_size`, `content_type`, and `sha256`. `sha256` is 64 lowercase hex digits, the SHA-256 of the artifact bytes.

The tracer fixture lists one artifact: role `primary`, ordinal `0`, format `png`, `byte_size` `1234`, `content_type` `image/png`, and a `sha256` of 64 `b` characters, plus `protocol_version` `2`. That body is [worker-protocol/examples/positive/complete.json](worker-protocol/examples/positive/complete.json).

For `octoconv.render.cad` version 2 or 3 with a declared `measurements` output, the assignment also includes
a PUT link for ordinal `1`. Completion can include one `measurements` artifact at that ordinal, with
format `json`, content type `application/json` and a maximum size of 4 MiB. Its
[measurements document](MEASUREMENTS.md) must match the input format. Object keys must be unique
and match the exact case of the schema, including nested fields. Only the top-level `volume` and
`area` fields accept `null`. The core checks the copied document
and the output link recorded for this attempt before publishing the pair. Later manifest changes apply
to new assignments. A PNG alone remains a valid completion.

The same completion body retries a lost response. A different raw body for the same attempt is `complete_conflict` and changes no state. Accepting that completion is an exactly-once core effect. It is not exactly-once computation.

## Manifest

A capability id matches `^[a-z][a-z0-9]*(\.[a-z][a-z0-9]*)+$`: one lowercase letter, then lowercase letters or digits, then one or more dot-separated segments of the same shape. It is at most 128 characters. Version is a positive integer, not semver. One deployed worker class advertises one capability, not one capability per format pair.

The operator installs the manifest out of band. HELLO sends `worker_id` and `manifest_sha256`. `manifest_sha256` is the SHA-256 of the exact installed manifest file bytes. The core compares `worker_id` and that digest to the approved row. A mismatch is `manifest_mismatch`. HELLO does not insert a capability and does not grant execution. The catalog row exists at zero replicas and survives a core restart. Self-registration does not grant execution.

Together, HELLO and the manifest describe the worker id, the protocol version, the operations and formats, the capability version, the parameter schema, and the input and output counts and roles. A missing required field, or a required field whose type or constraint does not match the schema, is `invalid_message`. An unknown field outside `extensions` is `unknown_field`. `protocol_version` other than the integer 2 is `incompatible_protocol`.

Selection at admission:

- If the job or step already pins a capability version, use that pin.
- Otherwise the approved map from operation, source format, and target format yields exactly one capability version.
- Zero matches stay the existing client codes `unsupported_conversion` or `unsupported_operation`.
- A second approved claim for the same triple is rejected at approval time, so request time sees zero or one. Do not add a client error code for an ambiguous catalog.
- A heartbeat never selects a capability.

`legacy` is present only when `engine` is one of `image`, `document`, `av`, `cad`, `archive`, `probe`, `html`, `audio`, `ocr`, `pandoc`, or `tectonic`. It is a closed object with `operation` and `engine`.

The first capability is `octoconv.convert.image`, version `1`. `legacy` is operation `convert` and engine `image`. The client operation is `convert`. It has one input role `source` with min 1 and max 1, one output role `primary` with min 1 and max 1, and `parameter_schema` `{}`. Its formats are all 20 ordered pairs among `png`, `jpg`, `webp`, `heic`, and `tiff` where `from` differs from `to`. The list is not abbreviated. The fixture is [worker-protocol/examples/positive/manifest-image.json](worker-protocol/examples/positive/manifest-image.json). Approving this manifest moves a new image job, including a progress webhook, to the external worker when its attempt budget is at most `file_link_max_ttl`. A longer budget, or a job with no approved manifest, is refused with 422 before upload. The in-repo image process, the image queue, and reconciler re-enqueue are gone. A stranded image row stays queued. That queue was not observed empty, and this change does not fail those rows. This change does not approve the manifest.

The second capability is `octoconv.convert.imagepdf`, version `1`. The client operation is `convert`. It has no `legacy` object, one pair `png` to `pdf`, one `source`, one `primary`, and `parameter_schema` `{}`. The fixture is [worker-protocol/examples/positive/manifest-imagepdf.json](worker-protocol/examples/positive/manifest-imagepdf.json).

Cad publishes four capabilities. A manifest holds one capability, and each operation and format pair has one approved owner. `octoconv.convert.cad`, version `1`, has legacy operation `convert` and engine `cad`. Its pairs are step to stl and iges to stl. `octoconv.render.cad`, version `3`, has legacy operation `render` and engine `cad`. Its pairs are step to png, iges to png, and stl to png. That render capability declares output role `measurements` with min 0 and max 1. `octoconv.convert.caddraw`, version `1`, has legacy operation `convert` and engine `cad`. Its pairs are dxf to svg, dxf to pdf, dwg to svg, dwg to pdf, and dwg to png. `octoconv.render.caddraw`, version `1`, has legacy operation `render` and engine `cad`. Its pairs are dxf to png and dwg to png, and it declares the same optional `measurements` output. The 3D render schema accepts optional `render_mode`, `material`, `color`, `finish`, `body_surfaces`, `view`, `size`, `quality`, `background`, `assume_unit`, and `dimensions`. The API checks format-specific applicability as described in [CAD.md](CAD.md). The other three capabilities use `parameter_schema` `{}`. The fixtures are [worker-protocol/examples/positive/manifest-cad-convert.json](worker-protocol/examples/positive/manifest-cad-convert.json), [worker-protocol/examples/positive/manifest-cad-render.json](worker-protocol/examples/positive/manifest-cad-render.json), [worker-protocol/examples/positive/manifest-caddraw-convert.json](worker-protocol/examples/positive/manifest-caddraw-convert.json), and [worker-protocol/examples/positive/manifest-caddraw-render.json](worker-protocol/examples/positive/manifest-caddraw-render.json).

`octoconv.convert.document`, version `1`, has legacy operation `convert` and engine `document`. Its twelve pairs are the LibreOffice pairs, in that order: docx, odt, xlsx, ods, pptx, and odp to pdf, then docx to odt, odt to docx, xlsx to ods, ods to xlsx, pptx to odp, and odp to pptx. It has one `source`, one `primary`, and `parameter_schema` `{}`. The fixture is [worker-protocol/examples/positive/manifest-document-convert.json](worker-protocol/examples/positive/manifest-document-convert.json). Approving this manifest moves a new document job with no options and no progress webhook to the external worker when its attempt budget is at most `file_link_max_ttl`. A document job with options, a progress webhook, a longer budget, or no approved manifest is refused with 422 before upload. A stranded asynq document row is failed. The external worker is the only executor.

`octoconv.convert.html`, version `1`, has legacy operation `convert` and engine `html`. Its pair is html to pdf. It has one `source`, one `primary`, and a `parameter_schema` that closes `page_size` (`a4`, `letter`, `legal`, `a3`, `a5`), `margin_mm` (an integer from 0 through 50), `landscape`, and `print_background`. The fixture is [worker-protocol/examples/positive/manifest-html-convert.json](worker-protocol/examples/positive/manifest-html-convert.json). Approving this manifest moves a new html job, including print parameters and `progress_webhook`, to the external worker when its attempt budget is at most `file_link_max_ttl`. Normalized options travel on the assignment as `parameters`. A longer budget, or a job with no approved manifest, is refused with 422 before upload. An option key outside that schema is rejected before upload. The in-repo chromium process, the html queue, and reconciler re-enqueue are gone. A stranded html row stays queued. That queue was not observed empty, and this change does not fail those rows.

`octoconv.convert.audio`, version `1`, has legacy operation `convert` and engine `audio`. Its thirty-six pairs are the `AudioConverter` pairs, in that order: sources mp3, wav, m4a, ogg, mp4, mov, avi, mkv, and webm, each to txt, srt, vtt, and json. It has one `source`, one `primary`, and a `parameter_schema` that closes `language` (`auto`, `en`, `ru`, `es`, `fr`, `de`) and `translate`. The fixture is [worker-protocol/examples/positive/manifest-audio-convert.json](worker-protocol/examples/positive/manifest-audio-convert.json). Approving this manifest moves a new audio job, including language, translate, and `progress_webhook`, to the external worker when its attempt budget is at most `file_link_max_ttl`. Normalized options travel on the assignment as `parameters`. A longer budget, or a job with no approved manifest, is refused with 422 before upload. An option key outside that schema is rejected before upload. The in-repo audio process, the audio queue, and reconciler re-enqueue are gone. A stranded audio row stays queued. That queue was not observed empty, and this change does not fail those rows. This change does not approve the manifest.

`octoconv.convert.av`, version `1`, has legacy operation `convert` and engine `av`. Its thirty-five pairs are the `AVConverter` pairs, in that order: mov, avi, mkv, and webm to mp4, then mp4 to webm, then sources mp4, mov, avi, mkv, and webm each to mp3, wav, and m4a, then those sources each to jpg, png, and webp. It has one `source`, one `primary`, and a `parameter_schema` that closes `timecode` (a number of at least 0, and explicit 0 stays), `resolution_height` (`480`, `720`, `1080`), and `codec` (`h264`, `hevc`). The fixture is [worker-protocol/examples/positive/manifest-av-convert.json](worker-protocol/examples/positive/manifest-av-convert.json). Approving this manifest moves a new av job, including timecode, resolution_height, codec, and `progress_webhook`, to the external worker when its attempt budget is at most `file_link_max_ttl`. Normalized options travel on the assignment as `parameters`. A nonempty codec on webm is refused before upload. A longer budget, or a job with no approved manifest, is refused with 422 before upload. An option key outside that schema is rejected before upload. The in-repo av process, the av queue, and reconciler re-enqueue are gone. A stranded av row stays queued. That queue was not observed empty, and this change does not fail those rows. This change does not approve the manifest.

`octoconv.convert.ocr`, version `1`, has legacy operation `convert` and engine `ocr`. Its fifteen pairs are the `OCRConverter` pairs, in that order: sources jpg, png, tiff, webp, and pdf, each to txt, hocr, and alto. It has one `source`, one `primary`, and a `parameter_schema` that closes `language` (`eng`, `rus`, or a `+` combination of those). The fixture is [worker-protocol/examples/positive/manifest-ocr-convert.json](worker-protocol/examples/positive/manifest-ocr-convert.json). Approving this manifest moves a new ocr job, including language and `progress_webhook`, to the external worker when its attempt budget is at most `file_link_max_ttl`. Normalized options travel on the assignment as `parameters`. A longer budget, or a job with no approved manifest, is refused with 422 before upload. An option key outside that schema is rejected before upload. The in-repo ocr process, the ocr queue, and reconciler re-enqueue are gone. A stranded ocr row stays queued. That queue was not observed empty, and this change does not fail those rows. This change does not approve the manifest.

`octoconv.convert.pandoc`, version `1`, has legacy operation `convert` and engine `pandoc`. Its thirty-two pairs are the `pandocPairTable` pairs, in the order written in that table: md to html, docx, epub, rst, org, and latex; rst to html, docx, epub, and md; org to html, docx, epub, and md; latex to html, docx, epub, and md; html to md, docx, epub, rst, and latex; docx to md, html, rst, org, latex, and epub; epub to md, html, and docx. It has one `source`, one `primary`, and a `parameter_schema` that closes `standalone`, `toc`, `number_sections`, `section_divs`, and `wrap` (`auto`, `none`, `preserve`). The fixture is [worker-protocol/examples/positive/manifest-pandoc-convert.json](worker-protocol/examples/positive/manifest-pandoc-convert.json). Approving this manifest moves a new pandoc job, including standalone, toc, number_sections, section_divs, wrap, and `progress_webhook`, to the external worker when its attempt budget is at most `file_link_max_ttl`. Normalized options travel on the assignment as `parameters`. A longer budget, or a job with no approved manifest, is refused with 422 before upload. An option key outside that schema is rejected before upload. The in-repo pandoc process, the pandoc queue, and reconciler re-enqueue are gone. A stranded pandoc row stays queued. That queue was not observed empty, and this change does not fail those rows. This change does not approve the manifest.

A CAD job requires an approved capability for its operation and formats and an attempt budget within `file_link_max_ttl`. The API refuses a cad job that opts into progress webhooks before storing its upload. The API pins the job to the approved capability ID and version. For a 3D render, version 2 or 3 carries the requested options in assignment `parameters`. Omitted and empty `opts` both omit `parameters`. The API forwards only the options supplied. The worker honors an explicit `render_mode`. If omitted, it selects `realistic` when `material`, `color`, `finish` or `body_surfaces` is present and `technical` otherwise, before applying surface defaults. Version 1 model renders, CAD converts, and drawing jobs accept empty options only.

#### Switching the CAD model render version

Automatic views, embedded STEP colors and per-solid overrides require model render
capability version 3. Worker Protocol stays at 2.
Install the core migration and updated API before approving a v3 manifest. Use the exact
manifest file supported by the worker. During rollout, the progressive build also recognizes
the exact preceding v3 manifest. On HELLO it sends the matched digest as `extensions.cad_render_manifest_sha256`. For v3 the core requires it
to match the approved file and the configured manifest digest. This checks build compatibility.

When the approved digest changes, existing CAD render sessions drain at the next pull.
Active attempts can still complete. A queued job stays pinned to its capability version.
Core applies [operator queue controls](API.md#operator-queue) when selecting
an eligible assignment. Higher priority sorts first, with FIFO and the job
UUID breaking ties. A paused job is skipped until resumed or expired.
Worker messages and client job statuses are unchanged.
The scheduler also checks stored parameters against the approved schema before claiming
a model render. Incompatible jobs wait without starting another attempt. Restore a compatible
image and manifest before their deadlines. The same procedure applies to changes of the
parameter schema within one capability version.

Use this sequence for both rollout and rollback. A job keeps the capability version selected during
admission. An upload can still be in progress when the queue looks empty.

1. Save the worker ID, approved manifest and each affected active preset before enabling new options.
   Run `manage-presets show --name NAME` for system scope and include `--client-id ID` for client
   overrides. Record the scope, name, operation, target, options and description. Client presets take
   precedence over system presets. Inventory workflows and callers pinned to the outgoing version.
2. Pause new jobs and repeats at every API ingress, including workflow submissions that can reach
   this renderer. Freeze changes to the affected presets and workflows. Keep the worker listener
   available. Wait for in-flight admissions on every replica to finish, including uploads and job inserts.
3. Keep the outgoing workers pulling until all jobs pinned to that version have finished. Include
   delayed retries and unfinished workflows with a pending step pinned to that version. Then drain
   and stop the outgoing sessions. Keep admission paused throughout the change.
4. On rollback, restore compatible presets before downgrading the API. Use the version-aware API
   in the original scope. For client presets, authenticate as the owning client and write to
   `/v1/preset-settings`. For system presets, use operator credentials and `/v1/system/presets`.
   Restore the saved fields explicitly, including `"operation":"render"`, `"target_format":"png"`
   and `"options":{}` for a v1 model render.
   - If the preset is inactive, POST the saved definition including its name to the collection.
   - If it is active, even under another operation, PUT the definition to `/{name}` under the
     collection with the current active `expected_version`. On conflict, recheck the active version.
   - Check the resulting operation and scope. Retire incompatible names without a compatible definition
     and check whether a system preset would become visible.
5. Reapprove the replacement manifest **under the outgoing worker ID**. Approval replaces that
   identity's format claims. Start the matching worker and verify its session and version.
6. On both rollout and rollback, check `GET /v1/system/workflows` for affected definitions. Workflows
   accept exactly one input and one output, so the standard CAD manifest with a second measurements
   port is ineligible. For a compatible single-output deployment, publish a new version through
   `POST /v1/system/workflows` with the replacement capability version and the intended client grants.
   Switch each caller to the new `name@version`. If the replacement cannot serve an existing workflow,
   migrate its callers to a compatible path or restore the outgoing deployment before reopening traffic.
7. Verify direct requests, affected preset names and the migrated workflow references with the
   corresponding client credentials through a controlled admission path. Reopen traffic only after
   these jobs finish successfully. If an old job surfaces, restore its matching manifest and worker
   before its deadline.

Protocol progress copies a CAD stage onto the job when `stage`, `stage_index`, and `stage_count` are present, the stage word is one of the public CAD stages, and the index is greater than the stored index. The assignment `limits.max_output_bytes` for that convert job is the output ceiling of the target: SVG allows `CADMaxDXFSVGBytes`, STL allows `CADMaxSTLBytes`, and PDF stays at 100 MiB. Image assignments stay at 100 MiB. An av assignment for mp4, webm, mp3, wav, m4a, jpg, png, or webp advertises 2 GiB, the class input ceiling. Completion accepts a primary artifact only up to the ceiling advertised for that job.

Wire output roles that later engines may use are `primary`, `report`, `preview`, `thumbnail`, and `measurements`. The image and imagepdf manifests declare only `primary`. Input role `source` is a protocol field. The current `job_inputs` table has no role column. This phase does not add one.

Routing uses the approved capability ID and version. ImagePDF keeps its native manifest with no legacy mapping. Core records PNG to PDF as `jobs.engine=image` for client quotas, usage, timeouts and list filters. The libvips autoscaler excludes ImagePDF. The reconciler uses the same protocol ownership rules as other conversions.

The schema branch is the closed `manifest` definition. `capabilities` is a required array of one closed capability: `id`, `version`, optional `legacy`, `client_operation`, `inputs`, `outputs`, `parameter_schema`, and `formats`. `parameter_schema` is a JSON object with `additionalProperties` true because it is an embedded JSON Schema, not a second protocol extension point. Protocol fields beside it remain closed. Each formats item is a closed object with `from` and `to` strings.

## File access

Installation policy is a required enum: `direct` or `gateway`. Unset file access refuses process start. `gateway` selected in a binary that has no gateway refuses process start. There is no silent fallback to presigns.

hrefs exist only on the assignment. Renew does not mint or extend them. A new link requires a new assignment message. No route, request body, response body, or schema branch issues a link apart from that assignment message.

### direct

`direct` is specified now and implemented in a later phase. Each input is an HTTPS presigned GET. Each attempt-scoped output is an HTTPS presigned PUT. The URL is method-locked and key-locked. The worker checks that the URL origin equals the origin in the assignment, that the scheme is HTTPS, and that it sends no `Authorization`. It follows no redirect.

Effective lifetime is the minimum of `issued_at` plus `file_link_max_ttl`, the fixed `attempt_deadline`, and `job_deadline`. It is not capped by `lease_expires_at`. The lease fences attempt-scoped JSON calls. An issued link stays usable until its own `expires_at`, including after a successful renew and after the lease has lapsed. If that instant is not strictly after `server_now` plus `clock_skew_margin`, the core issues no link. Renewing a lease does not rewrite an already issued link. Cancel, revoke, and complete issue no new links.

The URL is a bearer and can be reused until `expires_at`. A download that started before expiry continues. A late PUT can replace the object at that key. `direct` does not abort an in-progress GET and does not revoke bytes already downloaded.

Object immutability is a core copy onto a key the PUT URL cannot write. The core checks size and SHA-256 on that copy, and only then opens the acceptance transaction. A later PUT to the staging key does not change the copy. Checking the staging object and then copying it is not sufficient. Bucket versioning and Object Lock are not the mechanism.

`file_link_max_ttl` is the default CAD attempt budget, advertised as `file_link_max_ttl_seconds` 886. It MUST be finite, at least 1 second, and at most 604800 seconds. Do not use 15 minutes. The client download default of 15 minutes is a different clock and is not `file_link_max_ttl`. A job whose attempt budget is longer than this cap stays on asynq, so a signed link covers the whole attempt.

### gateway

`gateway` is specified now and is not implemented in this phase. Every byte request presents the attempt token to the gateway. The gateway asks the core, allows no cache past that request, and aborts the stream when the attempt is no longer active. If it cannot reach the core, it fails closed. It still does not promise clawback of bytes the worker has already read.

Rejected: presign-only with a revoke promise, and handing the worker S3 credentials.

## Bounds

The server clock is the only clock that orders leases and links. Timestamps are RFC3339 UTC. A deadline is expired when `server_now` is greater than or equal to `expires_at`. Workers use the HELLO advertisement, not a constant compiled from this table. Starting numbers are advertised policy, not measurements (assumption A3). Rows that need a measurement block release until that Phase 86 method passes. Do not invent an RTT in this spec.

The published inequality is `lease_expires_at` less than or equal to `attempt_deadline`, which is less than or equal to `job_deadline`.

| Name | Starting policy | Gate |
|---|---|---|
| `session_max_lifetime` | 24h, then a new HELLO | Policy. |
| Heartbeat interval | 10s | Policy. Three missed intervals (30s) mark the instance offline for display only. That does not close the session and does not expire the lease. |
| Reconnect | Same session token until close, lifetime, or revoke | A process restart is a new session. Old leases stay until their attempt deadline. |
| `pull_wait` | 20s, then HTTP 200 and an empty `assignments` array | Phase 86 may lower it if a proxy cuts the poll. |
| Pull rate | 2 requests per second per session | Excess is `rate_limited` and creates no attempt. One in-flight pull per free slot. A pull assigns at most one attempt. `free_slots` is a hint, not a batch size. |
| Lease | The minimum of 30s and the time until `attempt_deadline` | Unmeasured. Phase 86 gate: on the intended remote network, p99 renew RTT is less than lease divided by 3 over a stated sample of 100 renewals, with zero false expiry; otherwise raise the lease before release. |
| Renew | `lease_expires_at` is the minimum of `server_now` plus the lease and `attempt_deadline` | If `server_now` is already at or past `attempt_deadline`, respond `attempt_not_active` and leave the row unchanged. If the computed expiry is not strictly later than the current one, reject. Renew does not move `attempt_deadline`, does not mint a new attempt token, and does not extend old links. Running renew twice does not move the attempt deadline or rewrite links. |
| Attempt deadline | Fixed at issue: the minimum of `job_deadline` and `issued_at` plus `attempt_budget` | Heartbeat and renew do not move it. |
| Image `attempt_budget` | `ENGINE_TIMEOUT`, default 120s | Not a new number. Policy. |
| Image attempts | 1 initial plus 4 extra, 5 total, from `IMAGE_MAX_RETRY=4` | Policy. |
| Image backoff | Full jitter in the closed range from 0 to the minimum of 15s and 2s times 2 to the power n, where n is the number of failures already recorded | The `octoconv.convert.image` manifest carries that policy for protocol-owned image jobs. The core classifies retryable versus terminal. |
| ImagePDF `attempt_budget` | Image class timeout, default 120s | Capped by the job deadline. The worker benchmark reports its own measurements. |
| `unavailable_wait` | 15 minutes, operator-set | Not the legacy reconciler staleness threshold. Protocol jobs leave the backlog when the job deadline passes. Phase 86 proves a deadline expiry removes the job from the backlog series. |
| Job deadline, one step | `created_at` plus `unavailable_wait` plus `attempt_budget` times `max_attempts_total` | Do not treat the existing `jobs.expires_at` column as this deadline. |
| Control message | 256 KiB (262144 bytes), else `message_too_large` | File bytes never count. Phase 86 checks the committed fixtures fit, expecting well under 64 KiB. |
| Progress messages | 4 per second per attempt | Excess is `rate_limited` and the attempt stays. |
| `clock_skew_margin` | 5 seconds, advertised as `clock_skew_margin_seconds` | Policy. The core will not issue a link or a lease that would expire inside that margin. |
| `file_link_max_ttl` | 886 seconds, advertised as `file_link_max_ttl_seconds` | Finite, at least 1 second, and at most 604800 seconds. Not 15 minutes. Issued `expires_at` is the minimum of `issued_at` plus this cap, `attempt_deadline`, and `job_deadline`. The lease is not that cap. |

## Progress

Worker percent is an integer 0 through 99, or JSON null. Percent 100 is `invalid_progress`. Stored progress is unchanged and the attempt is not failed, including when that request is repeated. A repeated progress value of 100 still changes nothing. Within one attempt a lower percent is ignored. A new attempt clears client-visible progress to null before any tick. `stage`, `stage_index`, `stage_count`, and `eta_seconds` are optional fields of `progressRequest`. They are not a percent, and omitting them leaves `percent` as the only progress value. `stage` is a string of at least one character. It is not the client CAD stage enum. `stage_index` and `stage_count` are integers of at least 1. `stage_index` counts from 1. When both are present, `stage_index` MUST NOT be greater than `stage_count`; the core answers `invalid_message`. `eta_seconds` is an integer of at least 0, or JSON null when unknown. Null is unknown and is not the same as zero.

Client statuses stay `awaiting_upload`, `queued`, `active`, `done`, `failed`, and `canceled`. Do not add protocol states to that enum.

| Situation | Client status | Progress |
|---|---|---|
| Waiting for a worker | `queued` | unchanged |
| Attempt assigned or running | `active` | null or 0 through 99 |
| Core accepted success of the whole job | `done` | 100 |
| Terminal failure | `failed` | last percent frozen, not forced to 100 |
| Cancel | `canceled` | not redefined by this protocol |

Unknown progress stays null. ImagePDF reports 0 before conversion and 99 before upload. Core marks a completed job as 100. A chain must not invent a percent from the step index.

Today's image class can finish `done` with a null percent. After migration, a protocol image job shows 100 only when status becomes `done`, never while `active`.

## State machine

These invariants keep their names. Process heartbeat is separate from attempt lease. The attempt deadline is fixed. Pull and completion are deduplicated. Fencing. Immutable artifacts. Atomic acceptance plus continuation intent. Finite file access. Draining and wakeup.

Workers dial out. The core never opens a connection to the worker. Wakeup means a scaled worker dials out and pulls. The core does not start that process. No message carries Postgres, Redis, or shared S3 credentials. A normal job is one step. The envelope already carries `job_id`, `step_id`, and `attempt_id`, so a later second step does not need a new major version.

| Call | Transition |
|---|---|
| Heartbeat | Proves the process is connected and returns `control`. No new lease. |
| Pull | Assigns at most one attempt, or stores an empty `assignments` array. |
| Lease | Renews under Bounds, or rejects with the row unchanged. |
| Progress | Applies the percent rules. Percent 100 does not move the attempt. |
| Fail | Reports an engine failure. The core decides retry. |
| Complete | Asks the core to accept artifacts. The same raw body is the same effect. |
| Stopped | Reports cancel, terminate, or a lost lease. Not an engine failure. |
| `DELETE` session | Closes the session after the worker finishes draining. |

### Heartbeat

`POST /worker/v1/sessions/{id}/heartbeat` uses `protocolOnlyRequest`: `protocol_version`, and no other field except optional `extensions`. Success is `heartbeatResponse`: `protocol_version` and `control` only. That success MUST NOT include `assignments`, `session_id`, or a top-level `lease_expires_at`. Heartbeat does not include a new `lease_expires_at`. It does not move `attempt_deadline` or an existing file-link `expires_at`. Three missed heartbeats are display-only offline. They do not close the session and do not expire the lease.

### Pull

`POST /worker/v1/sessions/{id}/pull` assigns at most one attempt or returns an empty `assignments` array, and both results are stored. The request is `pullRequest`. The success is `pullAssignmentResponse`. A lost response is retried as the same `pull_request_id` and the same raw body. While the stored attempt is still active, including after the lease has lapsed, the core returns that assignment, does not extend the lease, and does not create a second attempt. If `server_now` is at or past `attempt_deadline`, or the attempt was canceled or replaced, the replay is `attempt_not_active` and issues no new attempt. An empty stored pull still returns the empty list.

### Lease

`POST /worker/v1/attempts/{id}/lease` renews the attempt lease. The request is `protocolOnlyRequest`. Success is `leaseResponse`: `protocol_version`, top-level `lease_expires_at`, top-level `attempt_deadline`, and `control`. Renew follows the Bounds section. It does not move `attempt_deadline`, does not mint a new attempt token, and does not extend old links.

### Progress

`POST /worker/v1/attempts/{id}/progress` uses `progressRequest`. `percent` is an integer from 0 through 99, or JSON null. The schema rejects 100. The core answers `invalid_progress`. Stored progress is unchanged and the attempt stays active, including when that request is repeated. Optional `stage`, `stage_index`, `stage_count`, and `eta_seconds` are defined on this object in the schema. The rest of the percent rules are in Progress.

### Fail

`POST /worker/v1/attempts/{id}/fail` uses `failRequest`. It requires `engine_code` and `message`. `engine_code` is an engine-failure string. It is not a protocol error code. `fail` is an engine failure and the core decides retry.

With [worker diagnostics](API.md#worker-diagnostics) enabled on Core, a
committed failure can produce a sanitized Sentry event. The existing
`engine_code`, `message`, response and retry semantics are unchanged.
Workers do not need a DSN or direct access to the reporting system.

### Stopped and cancel

`POST /worker/v1/attempts/{id}/stopped` uses `stoppedRequest`. `reason` is `cancel`, `terminate`, or `lease_lost`. `stopped` means the worker obeyed cancel, terminate, or lost the lease, and it is not an engine failure. The core MUST NOT burn the attempt budget for `stopped`.

`control.cancel_attempt_ids` names attempts whose later `complete` is `attempt_not_active`. That `complete` changes no state. The worker reports the cancel with `stopped` and reason `cancel`. `control.terminate` causes `stopped` with reason `terminate`, not `fail`, so a drain does not burn the attempt budget. `control.drain` still means stop pulling, finish in-flight work, then `DELETE` the session. Drain does not turn those attempts into `fail`.

### Session delete

`DELETE /worker/v1/sessions/{id}` is how a worker finishes draining. The request is `protocolOnlyRequest`. Success for progress, fail, stopped, and session delete is `protocol_version` and `control`, the same closed shape as `heartbeatResponse`, with no top-level `lease_expires_at`. After session close, a pull is `session_closed` even when dedup rows were deleted. The session row remains the authority. Dedup rows MAY be deleted after close. Deleting them does not make a closed session accept a new pull.

### Dedup

The dedup digest is the SHA-256 of the exact raw request body after schema validation. The retry MUST be byte-identical. Different whitespace is a conflict. Do not use RFC 8785. A proxy that rewrites JSON is out of profile. The worker TLS session ends at the core origin.

The pull key is the pair `worker_session_id` and `pull_request_id`, plus that digest. Empty pulls are stored. Rows live for the session and MAY be deleted after close. While the stored attempt is still active, the same id and the same raw body return that assignment and do not extend the lease. If that attempt is no longer active, the replay is `attempt_not_active`, issues no new attempt, and does not replace the stored row. An empty stored pull still returns the empty list. Two in-flight pulls with the same id produce one assignment and one stored response. The same id and a different body is `pull_conflict` and changes no state. That is a payload conflict. No second attempt is created.

The completion key is `job_id`, `step_id`, `attempt_id`, and the literal `complete`, plus the digest. The same id and the same raw body return the stored success even after the lease has ended, and accounting is not applied again. The same id and a different body is `complete_conflict` and changes no state. A lost completion response is retried as that same raw body.

A new session does not release the previous session's leases and does not raise the owner cap.

### Fencing

The attempt token for attempt A presented to attempt B is `capability_denied` and B is unchanged. Renew when `server_now` is at or past `attempt_deadline` returns `attempt_not_active` and does not change the row. The inequality is `lease_expires_at` less than or equal to `attempt_deadline` less than or equal to `job_deadline`. Heartbeat and renew do not move `attempt_deadline`.

### Acceptance

Acceptance is specified and not implemented in this phase. The worker PUTs bytes, then `complete` lists the artifacts. The core copies each object onto an immutable result key the PUT URL cannot write. It then checks size and SHA-256 of that copy against the completion list. Only a matching copy is accepted. The core then commits one database transaction that records acceptance, artifacts, accounting, the event, and continuation intent. A mismatch is `artifact_rejected` and does not accept. A PUT that replaces the staging object after the copy does not change the accepted bytes. This is exactly-once accepted effects, not exactly-once computation. A worker MAY run the conversion again.

### Finite file access

Finite file access is the File access section. Every issued link stays inside those clocks. Heartbeat does not move an existing file-link `expires_at`. Renew does not extend old links. Cancel, revoke, and complete issue no new links. Fencing a result does not replace that limit.

### Draining and wakeup

Draining and wakeup are dial-out behaviors. `control.drain` stops new pulls, lets in-flight work finish, and ends with session delete. `control.terminate` stops local work by `stopped`, not by `fail`. Wakeup means infrastructure scales a worker and that worker dials out. The core never opens a connection to the worker. Three missed heartbeats show the instance offline for display only and leave the session and the lease running. A missed heartbeat does not remove a capability from the catalog.

## Prometheus metrics

Core reports terminal transitions after the database commit. A failed
transaction, replayed completion, transient failure, or intermediate workflow
step emits no outcome. If an operator retries a failed job manually, its next
committed terminal transition counts as a new outcome.

| Series | Meaning |
|---|---|
| `octoconv_job_outcomes_total{engine,status}` | Committed done, failed and canceled transitions by the job's engine |
| `octoconv_job_duration_seconds{engine,status}` | Histogram from the first recorded start to the terminal transition, including subsequent waits between attempts or workflow steps |
| `octoconv_client_job_outcomes_total{client_id,engine,status}` | Outcomes with a client, using the existing bounded client label allocator |
| `octoconv_queue_depth{queue,state}` | Pending, active and deferred retry counts by engine, including zeroes for idle engines |

Protocol duration uses PostgreSQL time. Jobs that never started contribute
zero. The histogram retains the original buckets and adds finite bounds
through two hours. Use `histogram_quantile` after all replicas have the
new buckets and the query window has elapsed.
The counters and histogram are local to the Core process handling a
transition and reset on restart. Aggregate rates across replicas. For durable
accounting use the transactional daily usage records. The benchmark's
Prometheus configuration excludes per-client labels.

Each Core queries the same protocol queues, so use `max` across replicas
for depth. A scrape excludes expired work and paused queued jobs. Pending
jobs are eligible by time, retries have a future `not_before`, and active
jobs are already assigned. ImagePDF has a separate `imagepdf` queue.
The webhook queue still comes from Asynq. If a queue has both sources,
the gauge adds the two counts. A source that fails during a scrape is
omitted. A remaining source can therefore show a partial count. On
Standalone, all conversion queues currently use only Worker Protocol v2.
A missing series indicates unavailable data, while an idle queue reports zero.

```promql
sum by (engine, status) (rate(octoconv_job_outcomes_total[5m]))
max by (queue, state) (octoconv_queue_depth{queue!="webhook"})
```

[Standalone k6 tests](STANDALONE-K6.md) provide a disposable local dashboard.

## Migration

The in-repo image command is retired. The repository is `tileforge/octoconv-worker-image`. The capability is `octoconv.convert.image` version `1`.

The in-repo tectonic command is retired. The repository is `tileforge/octoconv-worker-tectonic`. The capability is `octoconv.convert.tectonic` version `1`. A claim presigns every stored input. The assignment output limit is 32 MiB. This change does not approve the manifest.

The in-repo probe command is retired. The repository is `tileforge/octoconv-worker-probe`. The capability is `octoconv.sanitize.probe` version `1`. A claim presigns one source and two outputs: primary ordinal 0 and report ordinal 1 format json. This change does not approve the manifest.

The Python worker accepts only `octoconv.convert.imagepdf` version 1 with one PNG source and one primary PDF output. The API advertises this pair in both image format lists and PNG inspection results when approval is active, [admission is enabled](OPERATIONS.md#imagepdf-rollout) and the image budget fits the signed file lifetime. Without approval, the request returns HTTP 422 before upload. A repeat or a new workflow admission rechecks availability.

The Phase 88 chain that does not need an archiver, a CAD feature, or a DAG is JPEG to PNG on the Go capability, then PNG to PDF on the Python capability. The Go input is `internal/convert/testdata/sanitize/exif_gps.jpg`. The Python single-step input is `internal/e2e/testdata/sample.png`. `png` to `png` is not a pair, so the chain cannot start from `sample.png`. The core binary stays unchanged when the new capability is attached: a catalog row, operator approval, and a separate deployment.

Rejected as the first migrated class, and not specified here:

| Class | Why it is not first |
|---|---|
| document | Office conversion, outside this image seam |
| html | Does not continue from a libvips output |
| pandoc | Not the pdf step of this chain |
| cad | Deferred. This phase adds no CAD feature |
| tectonic | Multi-input, not the single-file chain |
| probe | A report plus a primary, not a single-file chain |
| av | Long-running media, a poor first contract test |
| audio | Long-running media, a poor first contract test |
| ocr | Progress and long timeouts, a poor first contract test |
| webhook deliver | Not a file conversion |

### Dispatch owner

Each job gets an immutable dispatch owner at admission: `legacy` or `protocol`.

`legacy` is owned by the existing queue and reconciler. The protocol scheduler must not claim it. Pull does not assign a legacy-owned job.

`protocol` is owned by the protocol scheduler. The legacy reconciler must not enqueue it. That is one skip for protocol-owned rows, not a new case per capability.

`parent_id` is not `step_id`. A step is not a child job. Client `/v1` status enum, error codes, SSE, webhooks, and MCP stay. The one intentional client-visible change for the migrated image class is progress 100 when status becomes `done`.

### Rollout

This order is written now. Execution is later.

1. This phase is spec only.
2. Phases 82-84: the core understands both owners and still admits image as `legacy`.
3. Phase 85: a protocol-capable image worker is deployed and receives nothing until the manifest is approved.
4. The operator approves the image manifest.
5. New image admissions flip to `protocol` and in-flight queue tasks drain.
6. Scale the legacy image deployment to 0 only after the image queue pending, active, and retry depth is 0.
7. The PromQL string does not change.

Quote this PromQL exactly: `sum(octoconv_queue_depth{queue="image", state=~"pending|active|retry"})`. The series name stays `octoconv_queue_depth`. The labels stay `queue` and `state`. There is no `job_id` label. During mixed mode a job has one owner, so it is counted in one place. `imagepdf` does not join queue `image` and does not get a ScaledObject in this milestone. Phase 86 may later feed protocol image counts into that same series: waiting as `pending`, leased or running as `active`, waiting for retry as `retry`.

### Rollback

Stop issuing new protocol attempts. Do not flip the owner of a job that has an active attempt. Do not enqueue the same job to the legacy queue while a protocol attempt exists. Jobs still queued with no active attempt can move back to `legacy` in one transaction that also enqueues the legacy task. An active protocol attempt finishes or expires under the lease rules. Only the protocol scheduler retries it if budget remains.

This phase adds no migration SQL, no worker process, no Python tree, and no change to the Helm chart.

## Schema and examples

[worker-protocol/v1.schema.json](worker-protocol/v1.schema.json) is one Draft 2020-12 document. `$schema` is `https://json-schema.org/draft/2020-12/schema`. `$id` is `urn:octoconv:worker-protocol:v2`. The root is `oneOf` these definitions: `helloRequest`, `helloResponse`, `manifest`, `pullRequest`, `pullAssignmentResponse`, `completeRequest`, `protocolOnlyRequest`, `heartbeatResponse`, `leaseResponse`, `progressRequest`, `failRequest`, `stoppedRequest`, and `error`. `capability` is the closed item inside `manifest`, not a second root branch. A valid document matches exactly one branch. `protocol_version` is `const` 2 on the request and success definitions. `error` requires `code`, `message`, and `retryable`, and has no `protocol_version`. The manifest document has no `protocol_version`. No branch mints or replaces an `href`. `href` remains a field of the assignment file link.

`protocolOnlyRequest` is only `protocol_version`, plus optional `extensions`. It is the body for heartbeat, lease renew, and `DELETE` session. `heartbeatResponse` is `protocol_version` plus `control`. It does not match a body that has `assignments`, `session_id`, or a top-level `lease_expires_at`. `leaseResponse` adds top-level `lease_expires_at` and `attempt_deadline` plus `control`. `progressRequest` requires `percent`, an integer from 0 through 99 or JSON null, so that 100 fails validation. Optional properties are `stage` (string, at least one character), `stage_index` and `stage_count` (integers of at least 1), and `eta_seconds` (integer of at least 0, or JSON null). `failRequest` requires `engine_code` and `message`. `engine_code` is not a protocol error code. `stoppedRequest` requires `reason`, one of `cancel`, `terminate`, and `lease_lost`. These objects are closed. `additionalProperties` is not true on them. `extensions` is the open object whose keys a worker ignores. Assignment `parameters` is optional. Its protocol schema allows any keys so a capability can name its own, and that capability's `parameter_schema` closes them.

| Example | Role |
|---|---|
| [positive/hello-request.json](worker-protocol/examples/positive/hello-request.json) | HELLO request |
| [positive/hello-response.json](worker-protocol/examples/positive/hello-response.json) | HELLO success, including the placeholder session token |
| [positive/error-unknown-field.json](worker-protocol/examples/positive/error-unknown-field.json) | Valid error body for `unknown_field`, not a client error object |
| [positive/pull-assignment.json](worker-protocol/examples/positive/pull-assignment.json) | One pull assignment response, including the placeholder attempt token |
| [positive/complete.json](worker-protocol/examples/positive/complete.json) | One complete request |
| [positive/manifest-image.json](worker-protocol/examples/positive/manifest-image.json) | `octoconv.convert.image` manifest, 20 format pairs |
| [positive/manifest-imagepdf.json](worker-protocol/examples/positive/manifest-imagepdf.json) | `octoconv.convert.imagepdf` manifest, png to pdf, no legacy engine |
| [positive/manifest-cad-convert.json](worker-protocol/examples/positive/manifest-cad-convert.json) | `octoconv.convert.cad` manifest, step to stl and iges to stl |
| [positive/manifest-cad-render.json](worker-protocol/examples/positive/manifest-cad-render.json) | `octoconv.render.cad` manifest, step, iges, and stl to png |
| [positive/manifest-caddraw-convert.json](worker-protocol/examples/positive/manifest-caddraw-convert.json) | `octoconv.convert.caddraw` manifest, dxf to svg and pdf, and dwg to svg, pdf and png |
| [positive/manifest-caddraw-render.json](worker-protocol/examples/positive/manifest-caddraw-render.json) | `octoconv.render.caddraw` manifest, dxf and dwg to png |
| [positive/manifest-document-convert.json](worker-protocol/examples/positive/manifest-document-convert.json) | `octoconv.convert.document` manifest, the twelve LibreOffice pairs |
| [positive/manifest-html-convert.json](worker-protocol/examples/positive/manifest-html-convert.json) | `octoconv.convert.html` manifest, html to pdf |
| [positive/manifest-audio-convert.json](worker-protocol/examples/positive/manifest-audio-convert.json) | `octoconv.convert.audio` manifest, the thirty-six audio pairs |
| [positive/manifest-av-convert.json](worker-protocol/examples/positive/manifest-av-convert.json) | `octoconv.convert.av` manifest, the thirty-five av pairs |
| [positive/manifest-ocr-convert.json](worker-protocol/examples/positive/manifest-ocr-convert.json) | `octoconv.convert.ocr` manifest, the fifteen ocr pairs |
| [positive/manifest-pandoc-convert.json](worker-protocol/examples/positive/manifest-pandoc-convert.json) | `octoconv.convert.pandoc` manifest, the thirty-two pandoc pairs |
| [negative/pull-unknown-field.json](worker-protocol/examples/negative/pull-unknown-field.json) | A pull request plus top-level `priority` `1` |

The negative file is invalid. The core MUST answer HTTP 400 with `code` `unknown_field`. The same `priority` key inside `extensions` is ignored, not rejected. There is no sibling expected-response file.


### Optional conversion previews

On opted-in conversions only, `assignment.extensions.preview` carries
`enabled`, `sizes` (ascending), `format`, optional `animated` and `links`.
The HTTPS PUT links are scoped to this attempt. Upload each still to the
link with the corresponding zero-based index. When requested, the last link
is for the additional animated WebP. File requests carry no worker tokens.

The original `outputs` and `artifacts` arrays are unchanged. Report successful
uploads in `complete.extensions.previews` as a list of objects with `ordinal`
(link index plus one), `sha256` and `byte_size`. Core validates each optional
file against the stored request, digest and 8 MiB limit before publishing
it alongside the primary output. Static files use PNG or lossless WebP.
Motion files use 2–12 lossless WebP frames of 320 × 320 pixels at 167 ms
per frame. Missing or invalid variants are omitted.

The [shared worker module](../workerpreview) implements this extension.
A worker without support may ignore the whole plan. The conversion remains
a single job. CAD progressive drafts use their own endpoint and lifetime.

### Optional CAD preview upload

An authenticated v3 model worker may POST one `previewRequest` to `/worker/v1/attempts/{id}/preview` after entering render on a job with `progressive: true`. It supplies `protocol_version: 2` and a base64 `png` field. The decoded PNG is square, 256–512 pixels on each side and at most 180 KiB. The ordinary JSON request limit, session authentication and attempt token apply. The server chooses the key and expiration. Success returns the ordinary control response. This message does not count as progress or a completion artifact.

An unavailable draft must not prevent a final draw. A lost lease or closed session still stops the worker. A current draft can be advertised on the authorized job event stream until the attempt ends or the draft expires. The temporary object expires after 60 seconds. Cleanup rotates failed deletions behind other expired drafts and keeps the reservation until the attempt ends. Deploy the new core before approving the new v3 manifest and worker. Omitted or disabled progressive mode never requires this endpoint.
