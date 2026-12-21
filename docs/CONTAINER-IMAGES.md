# Core and worker images

[Standalone setup](../deploy/standalone/README.md) · [Image workflow](../.github/workflows/images.yml)

## Check a build without publishing

Run **Core and worker images** from the Actions tab. Manual runs and pull
requests that change the image workflow or build recipes have read-only
permissions. They build and check both Linux architectures without a registry
login. A push to a branch or tag by itself does not publish an image.

From a clean checkout with Python 3, Git, Docker Compose v2 and Buildx,
check the plan and build one target locally.

```sh
export GITHUB_EVENT_NAME=workflow_dispatch
export GITHUB_SHA="$(git rev-parse HEAD)"
python3 -B scripts/test_release_images.py
python3 -B scripts/release_images.py plan
python3 -B scripts/release_images.py build worker-archive amd64
```

Use `arm64` on an ARM host. The last command builds and tests a local
`octoconv-build/worker-archive:amd64` image. Worker builds fetch the exact
Git commits in [compose.yaml](../deploy/standalone/compose.yaml) and compare
their manifest bytes with the catalog approved by Core. HTML and Tectonic use
the inline build recipes, including the checksum for the TeX bundle.

## Image names

A release uses `ghcr.io/tileforge/octoconv/<image>:<tag>` for each image.
Every published version includes `linux/amd64` and `linux/arm64`.

| Image | Purpose |
|---|---|
| `core` | Standalone API, provisioning, configuration, enrollment and worker administration |
| `api`, `webhook-worker`, `mcp-http` | Separate server processes for operator-managed installations |
| `worker-cad` | 3D conversion and previews |
| `worker-caddraw` | Drawing conversion and previews |
| `worker-archive`, `worker-document`, `worker-imagepdf`, `worker-image` | Archives, office documents and images |
| `worker-audio`, `worker-av`, `worker-html`, `worker-ocr` | Transcription, media, HTML and OCR |
| `worker-pandoc`, `worker-probe`, `worker-tectonic` | Document conversion, sanitization and typesetting |

The UI has its [own release process](https://github.com/tileforge/octoconv-ui).
PostgreSQL, Redis and MinIO retain their upstream images. Existing Standalone
installations keep building from the pinned sources. Publishing a release
does not change running containers, credentials, approvals or package visibility.

## Publish a version

1. Merge the reviewed worker pins and matching manifests into `main`.
   Use the manual build to check the release candidate on both architectures.
2. Publish a stable GitHub release on that commit. Use a numeric `vMAJOR.MINOR`
   or `vMAJOR.MINOR.PATCH` tag. Prereleases and the TeX bundle release are skipped.
   The workflow checks the tag and requires a commit reachable from `main`.
3. Check all jobs before using the version. Each build runs on the target
   architecture and checks the Linux platform, revision, non-root user and
   required programs. Only a stable release exports the tested images to
   short-lived artifacts. Publication starts after every build passes.
4. Use the full version and digest printed in each publication job summary.
   Authenticate to GHCR with read access for private packages. The workflow
   uses its repository token and needs no personal registry token.

`build-…` tags are staging references. No `latest` tag is written.
Registry publication is per image. A failed publication can leave only some
images available. Re-run failed jobs within the two-day artifact retention
window to reuse the tested images. Existing version tags are accepted only
when their platform images have the same configuration digests. If they
differ or the artifacts expire, investigate and prepare a new version.
Never move a release tag to repair a build.
