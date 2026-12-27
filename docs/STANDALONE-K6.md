# Standalone load tests with k6

Use a **fresh, disposable checkout and Docker project**. Every k6 iteration
submits a real conversion. Test files and client records stay in this project
until you discard it. Keep production credentials and data off this host.

## Start a test installation

Use Docker Compose v2, Python and access to the [pinned UI source](../deploy/standalone/README.md#web-workspace).
The runner uses the pinned k6 container. No host k6 installation is needed.
On a fresh checkout with free default ports, create `deploy/standalone/.env`
with these settings. Use a unique name beginning with `octoconv-bench-`.

```dotenv
COMPOSE_PROJECT_NAME=octoconv-bench-local
COMPOSE_FILE=compose.yaml:ui-source.yaml:benchmark.yaml
COMPOSE_PROFILES=ui,image,pandoc,document,cad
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
| `load` | Four virtual users for one minute |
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

## Reading a run

Each virtual user submits one job, polls its ID and downloads the signed
result through the same UI. Submissions are never retried. A throttled
status check waits for Retry-After and continues polling the existing job.
Requests have a 25-second timeout. Allow up to three minutes for active jobs
at the end of a stage. This closed-loop workload measures a bounded number
of simultaneous conversions. It does not impose a fixed arrival rate.

- `elapsed_ms` measures submission through download and format signature
  checks, including queueing and polling. `request_ms` covers individual
  HTTP requests. Compare `per_second` and p95 before and after a longer run.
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
