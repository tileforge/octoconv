# Standalone release checks

Use a disposable local Docker host with a fresh checkout and no real clients.
These checks create clients, jobs, files and volumes. Keep the candidate
commit, UI pin, worker pins, CPU architecture, Docker limits, active profiles
and any local overrides with the results. Keep credentials and signed URLs
out of reports.

## Before measuring

1. Run `mise run lint`, `mise run build` and `mise run test`. The last command
   runs the Standalone Python suites and isolates Go packages in temporary
   PostgreSQL databases.
2. Follow the [image checks](CONTAINER-IMAGES.md) for each target platform.
   Check that the worker manifests match their pinned revisions. Check
   source-built and registry UI versions separately.
3. Check the **Standalone installation** workflow on both Linux runners.
   It exercises a fresh install, update and encrypted recovery with a
   retained job and a new ZIP. Run its shell script only on disposable hosts.
4. Run [the Standalone pair check](CONTAINER-IMAGES.md#verify-the-standalone-pair)
   with `mise run release:check` on each target platform. Save each JSON
   summary. Check that `core` matches the candidate commit and `ui` matches
   the SHA after `git-` in [ui-source.yaml](../deploy/standalone/ui-source.yaml).
   Compare `version` and `tested_core` with the overlay's
   `io.octoconv.ui-version` and `io.octoconv.tested-core` labels.
5. For a source UI, run the UI repository's unit, proxy and browser tests
   against the pinned source. See [UI setup](../deploy/standalone/README.md#web-workspace)
   for access requirements.

For sustained traffic, spikes and a live Grafana dashboard, see [Standalone k6 tests](STANDALONE-K6.md).

## Local load test

Choose a unique Compose project with the `octoconv-bench-` prefix. On a fresh
checkout with free default ports, in the same shell, run

```sh
export COMPOSE_PROJECT_NAME=octoconv-bench-local
mise run up:ui -- --profiles image,pandoc,document,cad --timeout 900
mise run smoke:ui
mise run test:load -- --project "$COMPOSE_PROJECT_NAME" \
  --cases archive image pandoc --levels 1 --count 6 --output baseline.jsonl
```

The CLI checks the project name, the source UI's loopback binding and
local storage. It creates one client per invocation and revokes its primary
key on exit. It leaves jobs, clients and files in the disposable project.
Ctrl-C stops new submissions, waits for active jobs and writes the partial
level with `interrupted: true`. If the process is killed or key cleanup
is unconfirmed, discard that installation. The CLI prints the project and
temporary client label to stderr before requesting a key. Each run needs a new
output path. Do not commit raw reports containing job IDs.

| Case | Input and conversion | Verification |
|---|---|---|
| archive | Two text files → ZIP | CRC, names and exact contents |
| image | Generated 1024 × 640 PNG → JPEG | JPEG markers and minimum size |
| pandoc | Generated Markdown → DOCX | ZIP integrity and per-job marker in document XML |
| document | Sample DOCX → PDF | PDF header and end marker |
| cad | Five rotating STEP fixtures → PNG | PNG markers, dimensions and minimum size |

### Separate traffic limits from worker capacity

Run a small baseline with the shipped limits first. Job submission and
status checks both consume requests. A `create_429` means the request was
refused. A `poll_429` means a job was accepted and may still finish. Check
its ID in the job history before drawing conclusions. The runner never
resubmits a job. It finishes the current level, writes its results and exits
with an error before the next level if any outcome differs from `ok`.

To isolate processing capacity on this disposable host, add a temporary
`deploy/standalone/load.yaml` overlay with the following contents.

```yaml
services:
  core:
    environment:
      RATE_LIMIT_IP_RPM: "12000"
      RATE_LIMIT_CLIENT_RPM: "12000"
```

On the fresh source UI installation above, keep the same project and run

```sh
(
  cd deploy/standalone
  docker compose -f compose.yaml -f ui-source.yaml -f load.yaml \
    up -d --no-deps --no-build --wait core ui
)
mise run status
mise run test:load -- --project "$COMPOSE_PROJECT_NAME" \
  --cases archive image pandoc document cad --count 10 --output warmup.jsonl
mise run test:load -- --project "$COMPOSE_PROJECT_NAME" \
  --cases archive image pandoc --levels 1 4 8 --count 60 --output mixed.jsonl
mise run test:load -- --project "$COMPOSE_PROJECT_NAME" \
  --cases document cad --levels 1 4 8 --count 20 --output heavy.jsonl
```

Restore the original services with `(cd deploy/standalone && docker compose
up -d --no-deps --no-build --wait core ui)`. Check `mise run status` and
`mise run smoke:ui` again. Keep the overlay local. These rates apply only to
the capacity test.

## Interpreting results

Each JSON line covers one level with 1–200 jobs total. Cases rotate in the
specified order. A free slot starts the next job immediately. Concurrency
is capped at eight in-flight jobs. Fixture preparation is outside the timed
region. Each slot keeps one HTTP connection per level. A closed connection
does not reconnect automatically. Each job uses a POST, polling at 100–500 ms intervals, then a
same-origin download through the UI proxy. The runner never forwards an API
key on the download. A 120-second polling budget and a 25-second socket
timeout bound slow requests.

- `goodput` counts verified results per wall-clock second.
- `p50_ms`, `p95_ms` and `p99_ms` use nearest rank over verified jobs from
  submission through artifact checks. They include queueing, polling delay
  and download. Inspect `rows` for individual admission times and failures.
- Compare repeated runs on an idle host. Report counts with high percentiles
  and separate warm-up, throttled and background-build runs. A short run
  cannot establish a sustained capacity target or visual fidelity.

Investigate lost jobs, invalid files, unexpected failures or failed recovery
before publishing. For a release, check the intended installation path
with the exact images that users will receive.
