# 🐙 OctoConv

Self-hosted file conversion for your services. Upload through one HTTP API,
follow the job, and download the result — or receive a signed webhook.

<p align="center">
  <picture>
    <source media="(max-width: 600px)" srcset="assets/readme/hero-mobile.svg">
    <img src="assets/readme/hero.svg" width="100%"
         alt="OctoConv converts PNG to WebP, DOCX to PDF, and MOV to MP4 through one asynchronous API.">
  </picture>
</p>

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go)](go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

[Quick start](#quick-start) · [Formats](docs/FORMATS.md) ·
[API reference](docs/openapi.yaml) · [Documentation](docs/README.md)

## What it does

| Files | Operations |
|---|---|
| Images | Convert PNG, JPEG, WebP, HEIC and TIFF |
| Documents & markup | Office → PDF, HTML → PDF, LaTeX → PDF, curated Pandoc conversions |
| Audio & video | Transcribe speech, transcode video, extract audio and thumbnails |
| Scans | OCR from images and PDFs into text, hOCR or ALTO |
| CAD | STEP/IGES → STL, DXF → SVG/PDF, PNG previews with measurements |
| Content inspection | Inspect supported files or rebuild them with the `sanitize` operation |

3D CAD previews show dimensions by default. See [CAD options](docs/CAD.md) for
views, transparency, size limits and `dimensions: false`.
The live `GET /v1/formats` endpoint lists the supported format pairs and operations.

## Why OctoConv

- **One integration.** API keys, job status, progress events, presets and callbacks
  work across the conversion engines. [MCP clients](docs/MCP.md) use the same API.
- **Bounded processing.** Upload validation, per-client quotas, engine timeouts and
  filesystem confinement limit what a submitted file can do.
- **Recoverable jobs.** PostgreSQL records job state; a reconciler recovers stranded
  work. Separate worker queues let each engine pool scale independently.

Built for service-to-service use inside an organization. Public multi-tenancy and
billing are outside its scope. [Operations](docs/OPERATIONS.md) explains the
security boundaries, recovery and deployment requirements.

## Setup

Use a Linux host or VM with Git, Python 3, Docker and the Compose plugin.
Optional engines require Landlock. In a fresh checkout, run `mise run setup`
or `./octoconv setup` to [set up OctoConv in a browser](deploy/standalone/README.md#guided-setup).
Choose workers and create a local administrator. The wizard builds the pinned
workspace and requires read access to the private UI repository.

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

The first run builds pinned workers and provisions local TLS certificates,
worker identities and approved manifests. The API is available on
`http://127.0.0.1:8090`. [Standalone](deploy/standalone/README.md) covers
optional engines, certificate renewal, ports and persistent volumes.
Run `mise run up:ui` in a fresh checkout to build the
[web workspace](deploy/standalone/README.md#web-workspace) at the pinned
source revision. This requires read access to the private UI repository.
On a fresh install, `mise run up -- --profiles ui` selects the same pin.
Existing configuration, explicit UI images and direct Compose installations
keep their selected source or registry mode.

See [Container images](docs/CONTAINER-IMAGES.md) for the release process and image names.

## Quick start

From the repository root, run the archive check. It creates a temporary client
key, uploads two files, verifies the downloaded ZIP and revokes the key.

```bash
cd deploy/standalone
bash smoke.sh
```

To convert an image, add the image profile and create your own API client.
Save the printed key securely. It is shown once.

```bash
export COMPOSE_PROFILES=image
docker compose up -d
docker compose exec -T core /bin/sh /launcher clients create demo
ca_file="$(mktemp)"
docker compose exec -T core cat /identity/ca.crt > "$ca_file"
```

Submit the checked-in sample and poll the returned job ID until `status` is
`done`. Download the signed result using the installation's public CA.

```bash
read -rs -p 'API key: ' OCTOCONV_API_KEY
curl -fsS http://127.0.0.1:8090/v1/jobs \
  -H "Authorization: ApiKey $OCTOCONV_API_KEY" \
  -F file=@../../internal/e2e/testdata/sample.png -F target=jpg
curl -fsS "http://127.0.0.1:8090/v1/jobs/<job_id>" \
  -H "Authorization: ApiKey $OCTOCONV_API_KEY"
curl --cacert "$ca_file" --noproxy '*' --resolve files.localhost:19100:127.0.0.1 \
  '<download_url>' -o result.jpg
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
| [Worker Protocol](docs/WORKER-PROTOCOL.md) | External workers dial out; not the client API |
| [All documentation](docs/README.md) | Inspection, sanitization, typesetting and error codes |

The optional [web workspace](https://github.com/tileforge/octoconv-ui) is a
separate private repository. The API and workers run independently of it.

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
even if configured in your shell. Allow up to 25 minutes per Go package.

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
