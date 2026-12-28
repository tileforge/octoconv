#!/usr/bin/env python3
"""Run bounded k6 scenarios on an isolated local Standalone installation."""
import argparse
from base64 import b64encode
import json
import os
from pathlib import Path
import re
import secrets
import signal
import subprocess
import sys
from urllib.parse import quote

SCRIPTS = Path(__file__).resolve().parent
sys.path.insert(0, str(SCRIPTS))
import standalone_load as load

IMAGE = "grafana/k6:2.4.0@sha256:d41bb79cd8de5a7ad619b53570e3712633e8bff0937010a5c6c57a4747e7a276"
API_CASES = ("image", "document", "cad")
WORKLOADS = {"archive": ("archive",), "mixed": load.CASES[:3], "heavy": load.CASES[3:],
             "async": API_CASES, "sync": API_CASES, "previews": API_CASES, "warm": API_CASES}
PROFILES = ("smoke", "load", "stress", "spike", "soak")
COMMAND = """set -eu
umask 077
cat > /tmp/run.json
exec k6 run --quiet --address '' --no-usage-report --out experimental-prometheus-rw /bench/convert.js"""


def payload(kind, index, token, library=False):
    operation, target, files = load.fixture(kind, index, token)
    if library:
        (name, raw), = files
        return dict(kind=kind, name=name, target="png" if kind == "document" else "webp",
                    body=b64encode(raw).decode(), mime="application/octet-stream")
    body, mime = load.encode(operation, target, files)
    return dict(kind=kind, target=target, body=b64encode(body).decode(), mime=mime)


def query(expression):
    url = "http://127.0.0.1:9090/api/v1/query?query=" + quote(expression, safe="")
    raw = load.compose("exec", "-T", "prometheus", "wget", "-qO-", url)
    rows = json.loads(raw)["data"]["result"]
    return float(rows[0]["value"][1]) if len(rows) == 1 else None


def create(ui):
    if not re.fullmatch("[0-9a-f]{12,64}", ui):
        raise ValueError("Expected one UI container")
    # Use the loopback interface of this specific UI container. No host
    # networking, credentials on argv, writable checkout or Docker socket.
    return subprocess.check_output([
        "docker", "create", "-i", "--network", "container:" + ui, "--read-only",
        "--tmpfs", "/tmp:rw,noexec,nosuid,nodev,size=32m,mode=1777",
        "--cap-drop=ALL", "--security-opt=no-new-privileges",
        "-v", f"{SCRIPTS / 'k6'}:/bench:ro",
        "-e", "K6_PROMETHEUS_RW_SERVER_URL=http://prometheus:9090/api/v1/write",
        "-e", "K6_PROMETHEUS_RW_TREND_STATS=p(95),p(99),avg",
        "-e", "K6_PROMETHEUS_RW_PUSH_INTERVAL=2s",
        "--entrypoint", "/bin/sh", IMAGE, "-ec", COMMAND,
    ], text=True).strip()


def launch_budget(spec):
    # Share the warm phase deadlines with k6. Leave the full gracefulStop
    # after the scenario plus one minute for Docker and the final export.
    duration = spec["minutes"] * 60 if spec["profile"] == "soak" else 480
    phases = {"setupSeconds": 180, "teardownSeconds": 120} if spec.get("workload") == "warm" else {}
    return duration + 180 + 60 + sum(phases.values()), phases


def run(project, spec):
    ids = load.containers()
    _, spec["endpoint"] = load.check_project(project)
    if query('up{job="core"}') != 1:
        raise SystemExit("Check the benchmark overlay and wait for Prometheus to scrape Core.")
    ui = load.compose("ps", "-q", "ui")
    if ui not in ids:
        raise SystemExit("The UI changed.")
    with load.client(project) as key:
        container = create(ui)
        try:
            if ids != load.containers():
                raise SystemExit("The deployment changed.")
            timeout, phases = launch_budget(spec)
            proc = subprocess.run(["docker", "start", "-ai", container], capture_output=True,
                                  input=json.dumps(dict(spec, key=key, **phases)), text=True,
                                  timeout=timeout)
        finally:
            subprocess.run(["docker", "rm", "-f", container], check=True, stdout=subprocess.DEVNULL)
    # k6 stderr may contain signed URLs on a failed download. Only expose aggregates.
    if proc.returncode not in (0, 99):
        raise SystemExit(f"k6 failed (exit {proc.returncode}). Check the image and benchmark services.")
    summary = json.loads(proc.stdout)
    summary["exit_code"] = proc.returncode
    return summary


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--project", required=True)
    parser.add_argument("--profile", choices=PROFILES, default="smoke")
    parser.add_argument("--workload", choices=WORKLOADS, default="archive")
    parser.add_argument("--minutes", type=int, choices=range(1, 61), metavar="1..60")
    parser.add_argument("--vus", type=int, choices=range(1, 9), metavar="1..8",
                        help="load only: concurrent virtual users (default 4)")
    parser.add_argument("--wait", type=int, choices=range(31), metavar="0..30",
                        help="sync only: seconds to wait after admission (default 5)")
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    if args.minutes and args.profile != "soak":
        parser.error("--minutes is for soak only")
    if args.vus is not None and args.profile != "load":
        parser.error("--vus is for load only")
    if args.wait is not None and args.workload != "sync":
        parser.error("--wait is for sync only")
    token = secrets.token_hex(6)
    library = args.workload in ("previews", "warm")
    inputs = [[payload(k, n, token, library) for n in range(5 if k == "cad" and args.workload != "warm" else 1)]
              for k in WORKLOADS[args.workload]]
    spec = dict(run=token, profile=args.profile, workload=args.workload, minutes=args.minutes or 30, inputs=inputs)
    if args.profile == "load":
        spec["users"] = args.vus or 4
    if args.workload == "sync":
        spec["wait"] = 5 if args.wait is None else args.wait
    with args.output.open("x") as output:
        report = run(args.project, spec)
        try:
            report["prometheus_verified"] = query('sum(k6_oc_verified_total{run="' + token + '"})')
        finally:
            print(json.dumps(report), file=output, flush=True)
    print(json.dumps(report, indent=2))
    if report["exit_code"] or not report["verified"] or report["verified"] != report["iterations"]:
        raise SystemExit("Some jobs or thresholds failed.")
    if report["prometheus_verified"] != report["verified"]:
        raise SystemExit("Prometheus did not confirm the verified result count.")


if __name__ == "__main__":
    def interrupted(*_):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, interrupted)
    os.umask(0o077)
    main()
