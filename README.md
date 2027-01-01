# 🐙 OctoConv

Convert files on your own server. Upload through the web workspace or HTTP API,
follow each job and download the result. Services can receive signed webhooks.

<p align="center">
  <picture>
    <source media="(max-width: 600px)" srcset="assets/readme/hero-mobile.svg">
    <img src="assets/readme/hero.svg" width="100%"
         alt="OctoConv converts PNG to WebP, DOCX to PDF, and MOV to MP4 through one asynchronous API.">
  </picture>
</p>

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

[Quick start](#quick-start) · [Web workspace](deploy/standalone/README.md#web-workspace) ·
[Workers](#workers) · [HTTP API](docs/API.md) · [OpenAPI](docs/openapi.yaml) ·
[Operations](docs/OPERATIONS.md)

## Quick start

On a Linux host or VM, use Git, Python 3.9+ and Docker with Compose v2.
Optional engines require Landlock. Start with a fresh, dedicated checkout.

```sh
git clone https://github.com/tileforge/octoconv.git
cd octoconv
```

| Choose one path | Run from the checkout root | First result |
|---|---|---|
| [HTTP API](deploy/standalone/README.md#start) | `./octoconv install` | Pack two files into a ZIP with the [archive check](#check-the-installation). |
| [Image conversion](#convert-a-png-to-jpeg) | `./octoconv install --profiles image` | Convert the bundled sample through the API. |
| [Web workspace](deploy/standalone/README.md#guided-setup) | `./octoconv setup` | Create an administrator and convert a PNG in your browser. Requires read access to the private UI repository. |

The first run builds pinned workers and provisions local TLS certificates,
worker identities and approved manifests. The API is available on
`http://127.0.0.1:8090`. Every installation includes the Archive worker.

## What it does

Use `GET /v1/formats` to choose supported [operations and format pairs](docs/FORMATS.md).
[Check availability](docs/API.md#format-availability) through `GET /v1/capabilities`
or **Capabilities → Formats** in the workspace. For synchronous inspection,
use [`POST /v1/inspect`](docs/API.md). For a rebuilt file, use [`sanitize`](docs/SANITIZE.md).

### Workers

Each worker guide shows examples and limits. Add the
[Standalone profiles](deploy/standalone/README.md#choose-more-workers) for the operations
you need. Profiles in the same row can be enabled separately.

| Worker | Example result | Standalone profiles |
|---|---|---|
| [Archive](https://github.com/tileforge/octoconv-worker-archive) | Pack files into a ZIP | Included |
| [Image](https://github.com/tileforge/octoconv-worker-image) | Convert PNG to WebP, compress photos or remove backgrounds | `image`, `image-render`, `image-optimize`, `image-cutout` |
| [ImagePDF](https://github.com/tileforge/octoconv-worker-imagepdf) | Turn one PNG into a one-page PDF | `imagepdf` |
| [Document](https://github.com/tileforge/octoconv-worker-document) | Export DOCX to PDF, fill templates or split PDF pages | `document`, `document-render`, `document-template`, `document-pdf`, `document-optimize` |
| [OCR](https://github.com/tileforge/octoconv-worker-ocr) | Read scans as text, hOCR or ALTO and create searchable PDFs | `ocr`, `ocr-render`, `ocr-searchable` |
| [DocParse](https://github.com/tileforge/octoconv-worker-docparse) | Extract Markdown and structured JSON from a PDF | `docparse` |
| [Tabular](https://github.com/tileforge/octoconv-worker-tabular) | Convert CSV to XLSX | `tabular` |
| [Diagram](https://github.com/tileforge/octoconv-worker-diagram) | Render Mermaid, PlantUML or Graphviz as SVG or PNG | `diagram` |
| [HTML](https://github.com/tileforge/octoconv-worker-html) | Print HTML to PDF | `html`, `html-render` |
| [Pandoc](https://github.com/tileforge/octoconv-worker-pandoc) | Export Markdown to DOCX | `pandoc`, `pandoc-render` |
| [Tectonic](https://github.com/tileforge/octoconv-worker-tectonic) | Compile LaTeX to PDF | `tectonic`, `tectonic-render` |
| [AV](https://github.com/tileforge/octoconv-worker-av) | Transcode video, extract audio or make a storyboard | `av`, `av-render`, `av-storyboard`, `av-optimize` |
| [Audio](https://github.com/tileforge/octoconv-worker-audio) | Transcribe speech into subtitles | `audio` |
| [CAD](https://github.com/tileforge/octoconv-worker-cad) | Convert STEP to STL, render models, compare drawings or [find similar parts](deploy/standalone/README.md#library-search) | `cad`, `cad-diff`, `cad-repair`, `cad-drawing`, `cad-fingerprint`, `caddraw-diff` |
| [Probe](https://github.com/tileforge/octoconv-worker-probe) | Rebuild a document and review the sanitization report | `probe` |
| [Antivirus](https://github.com/tileforge/octoconv-worker-antivirus) | Scan uploads with ClamAV under a [client policy](docs/API.md#antivirus) | `antivirus` |

3D CAD previews show dimensions by default. See [CAD options](docs/CAD.md) for
views, transparency, size limits and `dimensions: false`.

## Why OctoConv

- **One integration.** API keys, job status, progress events, presets and callbacks
  work across the conversion engines. [MCP clients](docs/MCP.md) use the same API.
- **Bounded processing.** Upload validation, per-client quotas, engine timeouts and
  filesystem confinement limit what a submitted file can do.
- **Recoverable jobs.** PostgreSQL records job state. A reconciler recovers stranded
  work. Separate worker queues let each engine pool scale independently.

Built for service-to-service use inside an organization. Public multi-tenancy and
billing are outside its scope. [Operations](docs/OPERATIONS.md) explains the
security boundaries, recovery and deployment requirements.

## Setup

For a fresh checkout with access to the private UI repository, run `mise run setup`
or `./octoconv setup` to [set up OctoConv in a browser](deploy/standalone/README.md#guided-setup).
Keep the link private and open it on the host within 15 minutes. The wizard
preselects image conversion and previews. Sign in at [the local workspace](http://127.0.0.1:8080).
With English selected, open **Jobs**, add a PNG, select **Conversion** and **JPG**, then choose
**Create job**. Open the completed job to download the JPEG.

For an API-only installation from an empty parent directory, use
the following command if you trust the installer on [main](octoconv).

```bash
installer=$(curl -fsSL https://raw.githubusercontent.com/tileforge/octoconv/main/octoconv) && test -n "$installer" && printf '%s\n' "$installer" | python3 -I - install
```

This creates a dedicated `octoconv` checkout. To review the source first,
clone the repository yourself and run `./octoconv install` from its root.
Use `./octoconv status` to check workers and `./octoconv update` to
fast-forward that checkout and apply updates. See the
[update procedure](deploy/standalone/README.md#update) before upgrading.

[Standalone](deploy/standalone/README.md) covers
optional engines, certificate renewal, ports and persistent volumes.
Run `mise run up:ui` in a fresh checkout to build the
[web workspace](deploy/standalone/README.md#web-workspace) at the pinned
source revision. This requires read access to the private UI repository.
On a fresh install, `mise run up -- --profiles ui` selects the same pin.
Existing configuration, explicit UI images and direct Compose installations
keep their selected source or registry mode.

See [Container images](docs/CONTAINER-IMAGES.md) for the release process and image names.

### Check the installation

From the repository root, run the archive check. It creates a temporary client
key, uploads two files, verifies the downloaded ZIP and revokes the key.
Use a disposable installation with Bash, curl and Python 3. The client and job stay in history.

```bash
(cd deploy/standalone && bash smoke.sh)
```

### Convert a PNG to JPEG

Use the `image` profile above or [add it to your installation](deploy/standalone/README.md#choose-more-workers)
without removing existing profiles. From the checkout root, create an API
client and export the installation's public CA.
Save the printed key securely. It is shown once.

```bash
cd deploy/standalone
docker compose exec -T core /bin/sh /launcher clients create demo
ca_file="$(mktemp)"
docker compose exec -T core cat /identity/ca.crt > "$ca_file"
```

Submit the [sample PNG](internal/e2e/testdata/sample.png) from the same Bash session.

```bash
# Use curl 7.76 or later for --fail-with-body.
# Use a trusted host. Before entering a key, check that Core owns the
# loopback port with docker compose ps core in deploy/standalone.
# Set API_PORT to the published port if it differs from 8090.
API="http://127.0.0.1:${API_PORT:-8090}"
read -rs -p 'OctoConv API key ' OCTOCONV_API_KEY
printf 'Authorization: ApiKey %s\n' "$OCTOCONV_API_KEY" |
  curl -q --noproxy 127.0.0.1 -sS --fail-with-body "$API/v1/jobs" -H @- \
    -F file=@../../internal/e2e/testdata/sample.png -F target=jpg
```

Replace `<job_id>` with the ID from the response. Repeat the GET until
`status` is `done`, `failed` or `canceled`.

```bash
printf 'Authorization: ApiKey %s\n' "$OCTOCONV_API_KEY" |
  curl -q --noproxy 127.0.0.1 -sS --fail-with-body "$API/v1/jobs/<job_id>" -H @-
```

On success, replace `<download_url>` with the signed URL. Keep its host, port and query intact.

```bash
curl -q --cacert "$ca_file" --noproxy '*' --resolve files.localhost:19100:127.0.0.1 \
  -fsS '<download_url>' -o result.jpg
```

Follow live progress on `GET /v1/jobs/{id}/events`. See the
[HTTP API](docs/API.md) for the client contract and
[local development](docs/GETTING-STARTED.md) for the separate development stack.

## Documentation

| Start here | Details |
|---|---|
| [Local setup](docs/GETTING-STARTED.md) | Startup, API keys, ports and full-stack prerequisites |
| [Formats & operations](docs/FORMATS.md) | Conversion engines and supported routes |
| [HTTP API](docs/API.md) · [OpenAPI](docs/openapi.yaml) | Requests, status semantics and integration contract |
| [Operating OctoConv](docs/OPERATIONS.md) | Architecture, quotas, recovery, sandboxing and configuration |
| [CAD](docs/CAD.md) · [Measurements](docs/MEASUREMENTS.md) | Preview options and geometry output |
| [MCP integration](docs/MCP.md) | Local stdio and in-cluster HTTP servers |
| [Worker Protocol](docs/WORKER-PROTOCOL.md) | Worker connections, manifests and job leases |
| [All documentation](docs/README.md) | Inspection, sanitization, typesetting and error codes |

## Development

From the repository root with [mise](https://mise.jdx.dev/), run

```sh
mise install
mise run build
mise run lint
mise run test
```

`build` writes the Go commands to `bin/`. `lint` runs `go vet`. `test`
runs the installer and image checks, then tests Go packages serially with
a temporary PostgreSQL 18 container and a fresh database per package.
This requires Docker and the Compose plugin. The task ignores application
database settings and disables live Redis, S3, MCP and end-to-end tests
even if configured in your shell. Each Go package has a 45-minute timeout.
The API suite exercises real request deadlines and can take over 25 minutes.

The [Standalone commands](deploy/standalone/README.md) also work through
mise from a dedicated checkout. They use the same Docker volumes and
`deploy/standalone/.env`. The installer remains independent of mise.

| Command | Action |
|---|---|
| `mise run up` | Start Standalone. On a first install, use `mise run up -- --profiles ui,image` to select profiles. |
| `mise run setup` | Open the local first-run wizard in a fresh checkout. |
| `mise run up:ui` | Build and start the pinned UI locally. Add engines with `mise run up:ui -- --profiles image,av,cad` on first install. |
| `mise run smoke:ui` | Check the UI and a ZIP conversion on a disposable installation |
| [`mise run test:load`](docs/STANDALONE-READINESS.md) | Measure conversions and verify results on a disposable local installation |
| [`mise run test:k6`](docs/STANDALONE-K6.md) | Run local k6 scenarios and inspect results in Grafana |
| [`mise run release:check`](docs/CONTAINER-IMAGES.md#verify-the-standalone-pair) | Check the committed Core and pinned UI together on a disposable stack |
| [`mise run workers:manage`](deploy/standalone/README.md#manage-local-workers-in-the-workspace) | Connect the host installer to the workspace for local worker installs and updates |
| `mise run status` | List containers and worker sessions |
| `mise run backup` | [Stop the stack, encrypt a snapshot and restart](deploy/standalone/BACKUP.md) |
| `mise run backup:list` | List encrypted snapshots |
| `mise run backup:verify -- FILE` | Check a snapshot offline |
| `mise run restore -- FILE` | Restore to a fresh checkout and empty volumes, leaving services stopped |
| `mise run update` | Fast-forward the dedicated `main` checkout and update the installation |

For direct Go checks use Go 1.27.3 or later. Some tests reset protocol
tables. Use the same isolated PostgreSQL runner for the full suite.

```bash
go build ./...
go vet ./...
bash scripts/mise-test.sh
```

Live end-to-end tests are opt-in. See [scripts/ci-local.sh](scripts/ci-local.sh)
for the broader checks and [AGENTS.md](AGENTS.md) for review rules. Keep API changes
backward-compatible and include the relevant validation in your pull request.

## License

[MIT](LICENSE).
