# OctoConv Error Codes

**Status: FROZEN as of milestone v1.13 Phase 56 (SEED-020 / ERRC-01).**

This document is the single canonical, versioned list of every machine-readable error code
OctoConv can emit — both halves. It exists so the frontend and both MCP servers have a fixed
migration target instead of a moving one (see PITFALLS.md Pitfall 11).

**The freeze takes effect at the commit that lands this document, on top of plans 56-03
(sync sweep) and 56-04 (async consolidation), in phase
`56-jobrunner-consolidation-structured-error-codes`.** Later phases (57 onward, including
`inspect`/`sanitize` in Phases 58/60) may ADD new codes to either table below. **No phase may
rename or repurpose an existing code** while consumers are migrating onto this list (D-04, D-05).

Go constants are the source of truth (D-06). This document is generated/maintained from them,
and `internal/errcode/doc_sync_test.go` mechanically proves the two never drift apart — see
"Keeping this document honest" at the bottom.

## Envelope shape

**Synchronous errors** (any `4xx`/`429` HTTP response from `/v1/*`) use one flat, non-nested
shape:

```json
{"error": "<human-readable message>", "code": "<machine-readable code>"}
```

Never nested (never `{"error": {"code": ..., "message": ...}}`) — `frontend/src/api.ts:54`
reads `body.error` as a plain string today, and this phase does not get to break that (D-01).
Future extensibility (`retry_after`, `details`, etc.) is added as additional TOP-LEVEL fields
on the same flat envelope, never by changing this shape. `429` responses already carry
`retry_after` this way; that precedent is what any future addition should follow.

One status never carries this envelope: `431`. The HTTP server writes it before routing, before
the API key and before any rate limit, when the request line and headers together are longer
than 64 KiB or the request exceeds 500 header values. Repeated header lines count separately;
comma-separated values on a single line count once, except Trailer declarations. The body is the plain text `431 Request Header Fields Too Large` with no envelope
and no `code`, and the connection is closed. Treat it like any other non-JSON error response.
It has no row in the tables below because it has no `code` on the wire.

**Asynchronous job failures** do not use an HTTP error envelope at all — the job itself
completes its HTTP request successfully at creation time, and the failure surfaces later as two
plain string fields:

- `GET /v1/jobs/{id}` response body: `error_code` and `error_message`, present only when
  `status` is `failed` (`internal/api/handlers.go`, `handleGetJob`).
- The terminal webhook delivery body, once, when a job's guarded transition ends in `failed`
  (`internal/worker` `HandleWebhookDeliver`).

Both surfaces carry the identical code string a client would see from the async table below —
there is no separate "webhook version" of the vocabulary.

## Consumer contract (Pitfall 12 — read this before writing an error-handling switch)

**Consumers MUST treat an unrecognized code as a generic fallback. Consumers MUST NOT throw,
crash, or fail closed on an unrecognized code.** This is a requirement, not a suggestion — a
future phase (`inspect` in 58, `sanitize` in 60) WILL add new codes to the tables below, and
those additions are contractually non-breaking only if every consumer already tolerates an
unknown value.

Recommended consumer shape: an open string type with a curated set of known values plus an
explicit `unknown` fallback branch — for example a TypeScript `type ErrorCode = "invalid_request"
| "unsupported_conversion" | ... | (string & {})`, or a Go `string`-typed value checked with a
`switch` that has a `default:` case treating anything unrecognized the same as `"unknown"`.

**Do NOT generate a closed TypeScript union or a closed Go enum from the current list.** A
closed type looks more "correct" at code-review time, but it turns every future additive code
into a compile-time or runtime breaking change for that consumer the moment this list grows —
exactly the trap Pitfall 12 documents.

## One code space (D-03)

TWO codes are deliberately shared between the two tables below: `invalid_options` and
`unsupported_package`.

`invalid_options` is not a coincidence of naming — it is the SAME code, deliberately, in both
tables below. A client sees the identical string `invalid_options` whether:

- it caught the failure synchronously as a `422` when creating the job (bad/malformed `opts` in
  the request body), or
- it caught the failure asynchronously in `error_code` after the job ran and the persisted
  `opts` failed re-validation inside the worker.

This is by design: from the client's point of view, "your options were rejected" is one failure
class regardless of when the service discovered it. Do not "disambiguate" this by renaming
either side — that would split one code space into two for no client-visible benefit.

`unsupported_package` (Phase 64, TEX-03) is shared for a sharper reason: the same document will
routinely reach one side or the other. `POST /v1/jobs` scans a BOUNDED window of a `.tex`
preamble and refuses a package the deployment's bundle cannot resolve before writing anything to
storage — but when the preamble runs past that window the API ABSTAINS and admits the file, and
`tectonic-worker` refuses it instead, reading the engine's own "File \`x.sty\' not found". Which
of the two sees it depends only on where `\begin{document}` falls in the client's own file.
Reporting that as two different codes would tell the client something about our scan window
instead of about their document. Both name the offending package in `message`.

## Synchronous error codes (HTTP 4xx / 429)

Twenty-two codes, one per class of rejection (D-02). Granularity is by failure CLASS, not by
`writeError` call site — the specific detail of what went wrong always lives in `message`,
never encoded as a finer-grained code. Source: `internal/errcode/errcode.go`.

| Code | Typical HTTP status | Failure class | What a client should do |
|------|---------------------|----------------|--------------------------|
| `invalid_request` | 400, 422 | Generic request/form validation failure: missing target format, preset+target conflict, unrecognized source format, invalid `callback_url`, malformed job id, invalid `status`/`engine` filter, invalid `client_id`, invalid period filter, invalid JSON body, invalid preset name. Content refusals of `POST /v1/jobs` answer 422 with this code, among them a ZIP-based upload whose central directory is past the bound `POST /v1/inspect` reads (`the archive's central directory is larger than this service reads; repackage the archive with fewer entries`), refused before anything is stored | Fix the request; the `message` names the specific field/reason |
| `unsupported_conversion` | 422 | The requested `(source, target)` format pair is not served by any registered engine | Do not retry unmodified; check `GET /v1/formats` for a supported pair |
| `unsupported_operation` | 422 | The requested `operation` is not registered by any engine at all — no `(source, target)` triple exists under it (client typo, or the engine is not compiled into this build) | Check the `operation` value against `GET /v1/formats`; do not retry unmodified |
| `invalid_options` | 422 | `opts` present but malformed/invalid for the chosen conversion (shared code space with the async `invalid_options` below — D-03) | Fix `opts` against the conversion's documented schema; do not retry unmodified |
| `opts_not_applicable` | 422 | `opts` are well-formed JSON but not meaningful for this specific conversion | Omit `opts` or use only fields the target conversion documents |
| `missing_file` | 400 | No file part present in the multipart request body | Attach the file; do not retry unmodified |
| `unknown_preset` | 404 | The named preset does not exist, is not active for this client, or (deliberately, to avoid leaking auth-vs-existence to a non-operator) an operator-only lookup target does not exist | Verify the preset name via `GET /v1/presets`; do not treat this as evidence a client-visible preset was deleted |
| `payload_too_large` | 413 (multipart body: the whole body above its upload ceiling, or every field value and every part's headers together above 65536 bytes — message `form fields too large`) or 422 (an oversized single field: `opts` above 4096 bytes, `callback_url` above 2048 bytes, the document's file name above 255 bytes; the message names the field) | The request body or a specific field exceeds its configured size cap, or a CAD file exceeds the per-format ceiling of the `cad` engine (63 MiB STEP, 120 MiB IGES, 182 MiB STL, 118 MiB DXF; the message names the format) | Reduce payload size; status code varies by which cap fired, code does not |
| `not_found` | 404 | The requested job or preset does not exist for this authenticated client | Verify the id/name; a 404 here never distinguishes "exists but not yours" from "does not exist" |
| `invalid_cursor` | 400 | An opaque pagination cursor on `GET /v1/jobs` failed to decode | Drop the cursor and restart pagination from the first page |
| `already_exists` | 409 | A preset name collision on create | Choose a different name, or update the existing preset instead |
| `unauthorized` | 401 | Missing/malformed `Authorization` header, or the supplied API key is invalid | Supply a valid `Authorization: ApiKey <key>` header |
| `quota_exceeded` | 429 | v1.12 admission-gate quota rejection — this exact string is already on the wire and frozen (ERRC-V2-01 predates this phase) | Respect the accompanying `Retry-After` header; this is distinct from `rate_limited` and never a client bug |
| `rate_limited` | 429 | `internal/ratelimit` per-client or pre-auth IP rate limit — this exact string is already on the wire and frozen | Respect the accompanying `Retry-After` header; back off and retry later |
| `unsupported_package` | 422 | The `.tex` preamble loads a `\usepackage` this deployment's TeX bundle cannot resolve; refused before the upload is stored. Same code string as the async `unsupported_package` below — one code space (D-03). NOT `invalid_request`: the request is well-formed and the document is valid LaTeX; it is this deployment's bundle that cannot serve it | `message` names the package: remove that `\usepackage`, or ask for the bundle to be extended. Do not retry unmodified. Note the API's scan is bounded, so a package hidden past the window (or behind `\input`/a macro) is refused later, in the job's `error_code`, with this same code |
| `truncated_cad_file` | 422 | A STEP, IGES, DXF or STL upload starts like its format but its structure ends early: no `END-ISO-10303-21;` or no `HEADER;` for STEP, IGES section counts that do not match the records, no DXF `0`/`EOF` pair, or an STL whose size does not equal 84 + 50 x triangle count and that is not a complete ASCII STL. One code for every format (D-02); the format is named in `message` | Upload the complete file; do not retry unmodified |
| `ambiguous_stl` | 422 | An STL that is valid both as binary (size equals 84 + 50 x triangle count) and as ASCII (`solid` ... `endsolid`), so no reader can be chosen safely | Re-export as plain binary STL |
| `binary_dxf_unsupported` | 422 | A DXF in the binary encoding (AutoCAD Binary DXF sentinel) | Re-export as ASCII DXF |
| `dwg_unsupported` | 422 | Retained in the vocabulary. A current DWG upload (`AC10xx`) is admitted as format `dwg` and is not refused with this code | Keep the code; do not send it for an admitted DWG |
| `inspect_busy` | 429 | The service has exhausted its bounded concurrency budget for synchronous `inspect` parsing right now and refuses to accept another one immediately — the request is neither queued nor parsed (58-CONTEXT.md D-06, mechanism 2); distinct from `rate_limited` (own request rate) and `quota_exceeded` (own daily/concurrent job budget) — this is the service's own capacity, not the client's | Respect the accompanying `Retry-After` header; retry later unchanged — do not reduce file size or alter the request, this is not a property of the request |
| `admission_paused` | 503 | An operator has paused new submissions. No job was created. | Wait at least the Retry-After interval before trying again. |
| `threat_detected` | 422 | Antivirus reported a threat in an input | Do not resubmit the same file. |
| `scan_incomplete` | 422 | The scanner could not complete the requested check | Check the scan report, archive encryption, limits and signature age. |
| `scan_unavailable` | 503 | The server could not verify the policy or obtain a valid report | Retry later after restoring the scanner. |
| `scan_disabled` | 422 | This client has scanning disabled | Ask the operator to enable a scan policy. |
| `intake_busy` | 429 | Every create intake slot of this API process is taken right now (`POST /v1/jobs`): the request is refused before its body is read, neither parsed nor stored; distinct from `rate_limited` (own request rate), `quota_exceeded` (own daily/concurrent job budget) and `inspect_busy` (the inspect path) — this is the service's own capacity, not the client's | Respect the accompanying `Retry-After` header; retry later unchanged — this is not a property of the request |
| `internal_error` | 5xx | Anything the client cannot act on (unexpected server-side failure) | Retry later or escalate; do not attempt to parse `message` for a remediation |

CAD content checks run only for uploads whose extension is `step`, `stp`, `iges`, `igs`, `stl`, `dxf` or `dwg`. Compressed or binary-flag IGES, pre-R2.5 DWG signatures with a dot (`AC1.40`, `AC2.10`), a binary STL uploaded under another CAD extension, and CAD content under a non-CAD extension are not recognized and get `invalid_request` (unrecognized content). The `cad` engine converts STEP and IGES to STL (binary STL, millimetres), DXF to SVG or PDF, and DWG to SVG, PDF or PNG, and with operation `render` draws STEP, IGES, STL, DXF and DWG as a PNG preview with a second output of role `measurements` (docs/MEASUREMENTS.md). Any other pair for a CAD file, an STL `convert` included, is answered `unsupported_conversion`. A file above its format's ceiling (63 MiB STEP, 120 MiB IGES, 182 MiB STL, 118 MiB DXF) is refused before the upload is stored with 413 `payload_too_large`, and the message names the format and its ceiling (for example `step file exceeds the 63 MiB limit for this conversion`); `POST /v1/inspect` reports the same ceiling as `max_bytes` on every `cad` offer that has one (123731968 bytes for a DXF). A DWG has no format ceiling. The worker applies the DXF ceiling to the ASCII DXF it writes. Every shipped deployment (the Helm chart, `docker-compose.yml`, `.env.example`) sets the global `MAX_UPLOAD_BYTES` and `INSPECT_MAX_UPLOAD_BYTES` above the largest of these ceilings plus the request's multipart framing, so a CAD file at or below its ceiling gets the per-format answer, never the generic transport 413.

A DXF job fails with `cad_too_complex` when the drawing expands to more than 170031 INSERT/MINSERT instances or 850155 entities, nests blocks deeper than 16 levels, references blocks in a cycle, draws an SVG above 134 MiB, makes a PDF above 19 MiB or a PDF whose inflated content passes the inflate limit (64 times the PDF limit), or does not finish drawing (`CAD_DXF_TIMEOUT`, 186 s by default) or rendering its ink check or converting to PDF or PNG (`CAD_RSVG_TIMEOUT`, 217 s by default, for each of the two `rsvg-convert` runs of every DXF job); with `cad_unreadable` when the strict DXF reader refuses it; with `cad_empty_result` when the drawing shows nothing on a white page: model space has nothing drawable, or the 2048 x 2048 ink check finds no pixel darker than the page, so a drawing whose every line, fill and text is fully transparent, white, too faint or of zero area is refused as SVG, PDF and PNG alike (docs/MEASUREMENTS.md, Empty), or when the PDF or PNG made from the drawing shows nothing; and with `engine_error` ("the drawing could not be converted into a safe vector file") when the drawing's SVG fails the safety check. A DXF `convert` takes no `opts`; a DXF `render` takes `size`, `background` and `assume_unit`, and `view`, `quality` or `dimensions` on it is `opts_not_applicable`.

A DWG job fails with `cad_too_complex` when `cad-dwg` does not finish (`CAD_DWG_TIMEOUT`, 186 s by default). That deadline is the same number as `CAD_DXF_TIMEOUT` and is not a separate measurement. The ASCII DXF it writes then fails as a DXF job. A DWG `convert` takes no `opts`; a DWG `render` takes `size`, `background` and `assume_unit`, and `view`, `quality` or `dimensions` on it is `opts_not_applicable`.

## Asynchronous job-failure codes (`error_code`)

Nineteen codes (fourteen were frozen unchanged during Phase 56's consolidation, D-04; `unsupported_package` was added by Phase 64 for the tex engine; `cad_too_complex`, `cad_unreadable`, `cad_empty_result` and `cad_mesh_timeout` were added by Phase 73 for the cad engine). Source:
`internal/worker/descriptors.go` (`AllFailureCodes()`), with per-engine mapping logic in
`internal/worker/worker.go` (`avFailureCode`, `ocrFailureCode`, `pandocFailureCode`)
and the sole non-`internal/worker` emitter in
`internal/reconciler/reconciler.go`.

| Code | Emitted by | Meaning |
|------|-----------|---------|
| `engine_error` | All engine classes except where a finer code below names the outcome | Deliberate catch-all: unsupported or corrupted input format, or any terminal engine failure with no more specific mapping. Frozen against renaming (D-05). The cad engine uses it only for four fixed sentences: "the measurements of this model could not be produced" and "the drawing could not be converted into a safe vector file" (both terminal; the second means the SVG a DXF drawing produced failed the safety check, or disagreed with its own text list or with the render-only SVG on a text's content, opacity or font, or on how many elements are visible), and "the preview could not be rendered" and "the drawing could not be produced" (both retried, so they reach a client only when the attempts run out); it does not use it for an unreadable file, an empty result or a timeout: those have their own `cad_*` codes because the client's action differs, and a client must never have to parse `message` to tell them apart |
| `invalid_options` | Every engine class that re-parses persisted `opts` in the worker (document, HTML, audio, AV, OCR, pandoc, probe, tectonic, cad — not image, which has no opts re-parse guard; cad re-parses `view`, `size`, `quality`, `background`, `assume_unit`, `material`, `color`, `finish` and the boolean `dimensions` against their accepted values, while which of them apply to an operation and source format is decided at the API with `opts_not_applicable`) | Persisted `opts` failed re-validation inside the worker. Same code string as the sync `invalid_options` above — one code space (D-03) |
| `duration_exceeded` | AV | Declared video duration exceeds the configured maximum (`avFailureCode`) |
| `timecode_out_of_range` | AV | An explicit thumbnail timecode requested via `opts` exceeds the source's actual duration — a client fault, deliberately not clamped |
| `resolution_exceeded` | AV | Declared video resolution exceeds the configured maximum |
| `no_video_stream` | AV | No video stream found in an input misrouted to the AV engine (e.g. an audio-only ISOBMFF container) |
| `too_many_pages` | OCR, probe | PDF page count exceeds the configured maximum (`OCR_MAX_PAGES` for OCR, `PROBE_MAX_PAGES` for sanitize — two engines, two bounds, one code, because the client-facing condition is the same one) |
| `page_too_large` | OCR | A PDF page would rasterize beyond the configured pixel bound |
| `image_too_large` | OCR | Image dimensions exceed the configured maximum |
| `unsupported_language` | OCR | The requested OCR language is not in the supported set |
| `unsupported_target` | OCR, pandoc | The requested target format/conversion is not supported by that engine |
| `input_too_large` | pandoc, cad | pandoc: input exceeds the configured `PANDOC_MAX_INPUT_BYTES` cap, rejected before the subprocess runs. cad: the file exceeds the per-format size ceiling (63 MiB for STEP, 120 MiB for IGES, 182 MiB for STL, 118 MiB for DXF), re-checked in the worker before any engine runs. TERMINAL — the same bytes exceed the same ceiling on every attempt |
| `unsupported_package` | tectonic | The document loads a `\usepackage` the shipped TeX bundle cannot resolve. Extracted from the engine's own `! LaTeX Error: File \`x.sty\' not found.` line, so the failure names the package rather than the file. TERMINAL — a missing package is missing on every attempt. Same code string as the sync `unsupported_package` above — one code space (D-03), and the API's bounded preamble scan is exactly why both sides emit it |
| `output_too_large` | tectonic | The document typeset successfully and the resulting PDF exceeds `TECTONIC_MAX_OUTPUT_BYTES` (32 MiB by default). The input ceiling does not bound this: TeX ships pages out as it goes, so 198 bytes of source measured 6 040 163 bytes of PDF in 16 seconds, while the largest legitimate document measured — 2 MiB of source, 745 pages — produces 1 914 057. TERMINAL: the same source ships the same pages on every attempt |
| `cad_too_complex` | cad | The model is beyond what this deployment converts: too many entities or assembly instances for the pre-read guard; for DXF, too many expanded INSERT/MINSERT instances or entities, cyclic block references or blocks nested too deep; the reader ran out of memory; the engine was killed before it finished; the render stage did not finish within its time limit (`CAD_RENDER_TIMEOUT`, 521 s by default; the cost of a 3D render is not bounded by the input bytes, so a heavy assembly of any 3D format, STEP, IGES or STL, may be refused here well below its size ceiling); or a DXF drawing did not finish drawing, rendering its ink check, or converting to PDF or PNG, within its time limit; or a file the pipeline drew from a DXF drawing is above its size or volume limit: an SVG or `texts.json` above the SVG limit, or a DXF drawing's PDF above the PDF size limit or the inflate limit, or with more objects, values, decoded text or string bytes than the PDF check reads. TERMINAL — the same model costs the same on every attempt. Simplify the model or split it into smaller parts |
| `cad_unreadable` | cad | The file is not readable as the CAD data its extension claims: a structure the reader refuses (for DXF, structure the strict DXF reader refuses), values the reader cannot parse (for DXF, non-numeric or out-of-range coordinates), or a reader that died on a signal. TERMINAL. Re-export the file from the source application |
| `cad_empty_result` | cad | The file was read but yielded no geometry that can be meshed (no solid or surface, or a mesh with no triangles); a DXF drawing shows nothing on a white page (model space empty, hidden or holding only 3D solids, or everything in it fully transparent, white, too faint or too small to see, by the 2048 px ink check of docs/MEASUREMENTS.md); or the PDF or the rendered preview shows no recognisable content (a PDF above its size or inflate limit is `cad_too_complex`, not this code), judged on a white page whatever its `background`, so an opaque and a transparent PNG of one model get the same verdict (a transparent PNG whose outer edge is not fully transparent is refused too; docs/MEASUREMENTS.md, PNG check). TERMINAL. Check that the export contains solids or surfaces and not only wireframe or annotation data |
| `cad_mesh_timeout` | cad | Tessellation did not finish within the mesh stage's time limit. Distinct from `cad_too_complex` so a model that is slow to mesh is visible as such in aggregates. TERMINAL. Simplify the model or export it with fewer details |
| `reconciler_exhausted` | `internal/reconciler` (NOT an engine worker) | The reconciler's stale-job recovery exhausted its retry budget for this job; the job is marked `failed` by the reconciler itself rather than by any engine's `process()` |

## Historical job-failure codes (no longer produced)

Codes this build **cannot emit** but which you may still receive.

`jobs.error_code` is a persisted column, and `GET /v1/jobs/{id}` serves whatever was written when
the job failed. Retiring a code therefore removes it from the list of *possible outcomes* without
removing it from the set of values the API *returns* — a job that failed last month still carries
it. Deleting such a code from this document would fix one inaccuracy by creating another.

A consumer that INTERPRETS a code must handle these alongside the active table above. A consumer
that ENUMERATES what a job might fail with should use the active table only.

| Code | Engine | Retired in | Meaning |
|---|---|---|---|
| `born_digital` | OCR | Phase 59 | The source PDF already had an extractable text layer, so the OCR job was refused. Phase 59 replaced that refusal with a route: a `txt` target now returns the extracted text layer, and `hocr`/`alto` proceed to a real OCR render because `pdftotext` produces no word or line bounding boxes. Nothing can produce this code any more; jobs created before Phase 59 still carry it. |

This section is held equal to `worker.HistoricalFailureCodes()` by the same mechanical test that
guards the two active tables, and a second test asserts the active and historical vocabularies are
disjoint — a code cannot be both producible and retired.

## Not in scope for this phase

- **Publishing this list into `docs/openapi.yaml` as an enum with client codegen is
  ERRC-V2-02**, deliberately deferred to a future phase (D-07). This document is the
  human-readable contract until that lands.
- **Migrating the two existing `429` bodies (`quota_exceeded`, `rate_limited`) to a different
  envelope shape is ERRC-V2-01** and is not needed — both already match the flat `{"error",
  "code"}` shape D-01 mandates for every other sync error.

## Keeping this document honest

`internal/errcode/doc_sync_test.go` (`TestErrorCodesDocMatchesGoConstants`) parses the code
column of both tables above and asserts set equality, in both directions, against the union of
`errcode.All()` and `worker.AllFailureCodes()`. If you add, remove, or (never) rename a Go
constant, that test fails naming the exact code that drifted — update this document, not the
test. The correct response to a failure of that test is always to fix whichever side (Go or
this document) is wrong, never to relax the assertion.
