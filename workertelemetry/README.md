# Optional worker heartbeats

Go workers call `workertelemetry.New()` once per session and send
`sampler.Heartbeat()` on the existing ten-second timer. The module uses only
the Go standard library. Run `go test -race ./...` from this directory.

Set `OCTOCONV_WORKER_METRICS=1` only in a dedicated container with a private
cgroup v2 namespace. CPU usage is the change in `usage_usec` divided by
elapsed time, with 100% representing one CPU. Memory is `memory.current`
in bytes, including conversion subprocesses. Missing counters are omitted.
Process uptime is in seconds. `OCTOCONV_WORKER_VERSION` can specify a release
or revision when no Go build identifier is available.

The optional `extensions.resources` object is informational. Leave sampling
disabled to retain the original heartbeat. It carries no hostnames, file
paths, credentials or job identifiers.
