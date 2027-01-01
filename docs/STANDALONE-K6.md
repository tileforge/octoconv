# Standalone load tests with k6

Use a **fresh, disposable checkout and Docker project**. These scenarios
create real jobs and library files. Jobs and client records stay in this project
until you discard it. Keep production credentials and data off this host.

## Start a test installation

Use Docker Compose v2, Python and access to the [pinned UI source](../deploy/standalone/README.md#web-workspace).
The runner uses the pinned k6 container. No host k6 installation is needed.
On a fresh checkout with free default ports, create `deploy/standalone/.env`
with these settings. Use a unique name beginning with `octoconv-bench-`.

```dotenv
COMPOSE_PROJECT_NAME=octoconv-bench-local
COMPOSE_FILE=compose.yaml:ui-source.yaml:benchmark.yaml
COMPOSE_PROFILES=ui,image,image-render,pandoc,document,document-render,cad
```

```sh
mise run up:ui -- --timeout 900
mise run status
mise run test:k6 -- --project octoconv-bench-local --profile smoke --workload mixed --output smoke.json
```

Wait for Core and the first Prometheus scrape before starting. Open
[Grafana on localhost](http://127.0.0.1:33000/d/octoconv-bench/standalone)
and select the run ID from the JSON report. Set `BENCH_GRAFANA_PORT` in
the test settings to change that port. Local viewers can query all data
in this disposable Prometheus. There is no host port for Prometheus or Core
metrics. The overlay reserves three additional /28 subnets starting at
.96, .112 and .128 of the Standalone prefix.

## Run scenarios

| Profile | Traffic |
|---|---|
| `smoke` | One iteration per selected operation, one virtual user |
| `load` | Four virtual users for one minute by default, `--vus 1..8` |
| `stress` | Ramp through 2, 4 and 8 users and back to 1 over 90 seconds |
| `spike` | Baseline at 1, jump to 8, return to 1 over 60 seconds |
| `soak` | Four users for 30 minutes by default, `--minutes 1..60` |

The default workload is `archive` (two text files to ZIP). `mixed` rotates
ZIP, PNG to JPEG and Markdown to DOCX. `heavy` alternates DOCX to PDF and
STEP to PNG using five STEP fixtures. For the full content checks use
[the Python runner](STANDALONE-READINESS.md) before and after the series.

For longer runs, separate request limits from conversion capacity. The
overlay keeps the normal limits of 60 RPM per IP and 120 per client by
default. Only on this disposable project, add `BENCH_IP_RPM=12000` and
`BENCH_CLIENT_RPM=12000` to its .env to measure worker capacity. Apply the
change with the following commands. Check worker readiness after restarting.

```sh
(cd deploy/standalone && docker compose up -d --no-deps --no-build --wait core ui)
mise run status
project=octoconv-bench-local
mise run test:k6 -- --project "$project" --profile load --workload mixed --output before.json
mise run test:k6 -- --project "$project" --profile stress --workload mixed --output stress.json
mise run test:k6 -- --project "$project" --profile spike --workload heavy --output spike.json
mise run test:k6 -- --project "$project" --profile soak --workload mixed --minutes 5 --output soak.json
mise run test:k6 -- --project "$project" --profile load --workload mixed --output after.json
```

## Compare job delivery and library previews

These workloads use the same three source families. The rotation covers
PNG, DOCX and STEP in that order. For job delivery and fresh previews,
the CAD input rotates through five files. Check that the image and document
render roles are active as well as their conversion roles and the CAD renderer.

| Workload | One verified iteration |
|---|---|
| `async` | Submit PNG to JPEG, DOCX to PDF or STEP to PNG through `POST /v1/jobs`, poll and download |
| `sync` | Send the same job to `POST /v1/jobs/sync`. Check an inline attachment or follow the original job after a 202 |
| `previews` | Upload a new library file, validate two requests for the same thumbnail and remove the uploaded version |
| `warm` | Fetch one of three shared thumbnails prepared once at setup. Check the test client's history and remove those files at teardown |

```sh
project=octoconv-bench-local
mise run test:k6 -- --project "$project" --workload sync --wait 0 --output deferred.json
mise run test:k6 -- --project "$project" --profile load --workload async --output async.json
mise run test:k6 -- --project "$project" --profile load --workload sync --output sync.json
mise run test:k6 -- --project "$project" --profile load --workload previews --output pairs.json
mise run test:k6 -- --project "$project" --profile load --workload warm --vus 2 --output gallery.json
mise run test:k6 -- --project "$project" --profile spike --workload warm --output burst.json
```

For `sync`, `--wait` accepts 0–30 seconds (default 5). Zero exercises
the 202 path deterministically. A 202 must identify the same job in
the response and Location. Each user follows only the validated ID.
The runner never resubmits an uncertain upload. Signed downloads keep
the original query and receive no API key.

Preview workloads use private, authenticated GETs for square 384 px images.
They check the returned content type, signature and dimensions for lossless
WebP (image and technical CAD) or PNG (document). After a 202 they repeat
the same GET, leaving the worker's master PNG on the job. After a 429 they
follow the gallery's two-retry budget and one-second fallback for a missing
Retry-After. Any 429 still fails the run.

A fresh library ID bypasses the Core preview cache. Worker caches may
already be warm. For `warm`, use one Core replica with caching enabled,
capacity for all three renders, and a lifetime longer than the run. Extra
jobs at teardown fail the check. The job count can detect re-rendering,
but a retained job can still be re-encoded. To verify actual image hits,
compare the local [preview cache counters](API.md#library-preview-settings)
before and after an isolated run. Three initial misses are expected at setup.

Use two users for the gallery's request concurrency. Four users exercise
the default preview slot count. Eight can trigger backpressure. The warm
test has no browser think time and can exceed even 12,000 requests per
minute. Record both RPM limits and any overrides with the results.

## Reading a run

The original workloads and `async` submit one job per user at a time,
poll its ID and download the signed result through the UI. A throttled
status check respects Retry-After. Each HTTP request has a 25-second
timeout, extended by the selected wait for a synchronous POST. Allow up
to three minutes for in-flight jobs when a stage ends. The launcher also
reserves three minutes for warm setup and two minutes for cleanup.
This closed-loop
workload bounds concurrency and does not impose a fixed arrival rate.

- `elapsed_ms` measures the full iteration through format checks.
  For `previews` it includes upload, both reads and removal. Compare
  `cold_ms` and `repeat_ms` to isolate the first and repeat reads.
  `warm_ms` excludes setup and teardown, while whole-run throughput
  includes their time. `request_ms` covers individual HTTP requests.
- `verified` counts iterations. Each `previews` iteration verifies two
  thumbnails. `admitted` counts explicit job submissions. For `sync`,
  `direct` records checked 200 attachments and `deferred` records
  accepted 202 handoffs. `intake_busy` is the subset of 429s that Core
  marked as capacity refusals.
- Grafana shows per-operation preview p95, direct and deferred counts,
  and HTTP 429 counts by step and reason. Use the aggregate JSON for
  whole-run percentiles.
- A failed iteration, any HTTP 429, zero verified files or a mismatch with
  the Prometheus verified count fails the command. Use a new output path
  each time. Completed summaries are retained on threshold failures.
- The Grafana run selector filters k6 data. Core panels cover the full
  installation across runs. They show CPU, resident memory, terminal job
  rate, duration p95 and [protocol queue depth](WORKER-PROTOCOL.md#prometheus-metrics).
  Core duration excludes initial queueing, polling and download. Prometheus
  retains up to one day or 512 MB.
  Metrics exclude raw URLs, job IDs and client credentials.

The temporary client key is passed over stdin to a container using the UI
network namespace and a memory-backed file. The launcher removes that
container and revokes the key on exit. If interrupted during cleanup,
discard the installation. To reuse the test stack, remove the two RPM
overrides and reapply the Core/UI command. To retire it, verify the
disposable project name with `docker compose config` in `deploy/standalone`
before using `docker compose down --volumes` there. This deletes its data.
