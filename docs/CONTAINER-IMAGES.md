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

## Verify the Standalone pair

UI and Core have separate version numbers. A candidate is identified by
the **two Git commits** that were tested together. The private
[UI repository](https://github.com/tileforge/octoconv-ui) tests its production
image against a locked public Core revision on both Linux architectures.
Core pins the reviewed UI commit, UI package version and the Core revision
used by that UI test in [ui-source.yaml](../deploy/standalone/ui-source.yaml).
This pairing can be tested before either repository publishes a release.

1. In UI, update the package and lockfile versions together. Pin the public
   Core commit in `e2e/standalone.lock.json`. Run `mise run release:check`.
   Wait for the merged UI commit to pass main CI.
2. In Core, update the three values in the source overlay to match that UI.
   The installer checks the version and compatibility metadata in the
   actual Git archive and stamps the local image with the same labels.
3. From a committed Core checkout on a disposable Docker host, run

   ```sh
   mise run release:check
   ```

   This checks **HEAD** including the installer, installs the UI profile
   twice under a unique project, verifies settings and image reuse, and
   compares a ZIP downloaded through the UI with the direct storage copy.
   The JSON line records the Core commit, UI commit, UI version, previously
   tested Core revision and local UI image ID. Keep this record with the
   candidate. Each run checks the native host platform. The script reports
   success only after removing the test project and its volumes. If teardown
   fails it retains the checkout and prints the command to retry cleanup.

   This check requires read access to UI. An existing Git checkout containing
   the pinned commit can be supplied through `OCTOCONV_UI_REPO`. Use
   `OCTOCONV_VERIFY_FILES_PORT` and `OCTOCONV_VERIFY_SUBNET` to override
   port 28621 and subnet prefix 10.196.220. The API and UI bind to random
   loopback ports. Public Core CI checks the overlay and installer without
   private source credentials.

### Promote an existing UI release

Once the UI release has been published separately, authenticate to GHCR
with read access. Set `UI_REFERENCE` to the complete
`ghcr.io/tileforge/octoconv-ui:vX.Y.Z@sha256:…` from the UI release summary.

```sh
mise run release:pin-ui -- "$UI_REFERENCE"
git diff -- deploy/standalone/compose.yaml
```

This checks the tag digest, both Linux platforms and the source, version,
UI commit and tested Core labels of each image. It changes only the local
registry default. Review the change in a PR and verify that image on a fresh
registry installation with `mise run smoke:ui`. The proxy download is
required for official images newer than v0.4.0. Keep the previous digest
until the new version exists. Neither command publishes a tag or image.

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
| `worker-docparse` | Offline PDF to Markdown or DoclingDocument JSON |
| `worker-pandoc`, `worker-probe`, `worker-tectonic` | Document conversion, sanitization and typesetting |

The UI has its [own release process](https://github.com/tileforge/octoconv-ui).
PostgreSQL, Redis and MinIO retain their upstream images. Existing Standalone
installations keep building from the pinned sources. Publishing a release
does not change running containers, credentials, approvals or package visibility.

## Publisher access

The [publisher](../.github/workflows/publish-images.yml) runs from the
default branch. A read-only job verifies the originating release workflow,
repository, revision, tag and published release before any job can download
archives or write packages. Both images come from that exact workflow run.

Restrict [package write access](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility)
to this publisher. Check inherited permissions, other repositories, tokens
and users with write access. Protect `main`, workflow changes and release
tags with repository rules. These settings are managed outside this workflow.

Publication jobs serialize writes for each image and version and recheck
the remote tag immediately before pushing. The registry check and push are
separate operations. An independent writer can still race the final push.
Use the digest in the job summary for installations.

## Publish a version

1. Merge the reviewed worker pins and matching manifests into `main`.
   Use the manual build to check the release candidate on both architectures.
2. Publish a stable GitHub release on that commit. Use a numeric `vMAJOR.MINOR`
   or `vMAJOR.MINOR.PATCH` tag. Prereleases and the TeX bundle release are skipped.
   The workflow checks the tag and requires a commit reachable from `main`.
3. Check all jobs before using the version. Each build runs on the target
   architecture and checks the Linux platform, revision, non-root user and
   required programs. Only a stable release exports the tested images to
   short-lived artifacts. The default-branch workflow starts publication
   only after the release build succeeds.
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
