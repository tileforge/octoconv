#!/usr/bin/env python3
"""Bounded end-to-end conversion measurements for a disposable local Standalone project."""
import argparse
from collections import Counter, deque
from concurrent.futures import ThreadPoolExecutor, wait
import contextlib
import datetime as dt
from http.client import HTTPConnection, HTTPException
from io import BytesIO
import json
import math
import os
from pathlib import Path
import re
import secrets
import struct
import subprocess
import sys
from threading import Event
import time
from urllib.parse import parse_qs, urlsplit
import uuid
import zipfile
import zlib

ROOT = Path(__file__).resolve().parents[1]
DEPLOY = ROOT / "deploy" / "standalone"
CASES = ("archive", "image", "pandoc", "document", "cad")
LIMIT = 16 * 1024 * 1024


def compose(*args):
    return subprocess.check_output(["docker", "compose", *args], cwd=DEPLOY, text=True, timeout=45).strip()


def check_project(expected):
    if not re.fullmatch(r"octoconv-bench-[a-z0-9-]{1,40}", expected):
        raise ValueError("Use a dedicated octoconv-bench-* project.")
    model = json.loads(compose("config", "--format", "json"))
    if model["name"] != expected:
        raise ValueError("Compose project mismatch.")
    ui = model["services"].get("ui", {})
    if ui.get("labels", {}).get("io.octoconv.ui-source") != "true":
        raise ValueError("Use --ui-source for same-origin downloads.")
    binding = compose("port", "ui", "8080")
    if not re.fullmatch(r"127\.0\.0\.1:[0-9]+", binding):
        raise ValueError("The source-built UI must use a loopback port.")
    endpoint = compose("exec", "-T", "core", "printenv", "S3_ENDPOINT")
    if not re.fullmatch(r"files\.localhost:[0-9]+", endpoint):
        raise ValueError("Expected local Standalone storage.")
    return int(binding.split(":")[1]), endpoint


def containers():
    ids = sorted(compose("ps", "-q", "core", "ui").splitlines())
    if len(ids) != 2:
        raise ValueError("Expected one running Core and UI.")
    return ids


@contextlib.contextmanager
def connections(port, expected, count):
    # Bind each slot to a live connection. A replacement on the same port
    # must never receive a key through an implicit HTTP reconnect.
    with contextlib.ExitStack() as stack:
        slots = []
        for _ in range(count):
            conn = stack.enter_context(contextlib.closing(HTTPConnection("127.0.0.1", port, timeout=25)))
            conn.connect()
            conn.auto_open = False
            slots.append(conn)
        if containers() != expected:
            raise ValueError("The benchmark deployment changed.")
        yield slots


@contextlib.contextmanager
def client(project):
    def manage(*args):
        return compose("exec", "-T", "core", "/bin/sh", "/launcher", "clients", *args)

    label = "bench-" + secrets.token_hex(6)
    client_id = None
    revoked = False
    print(f"Temporary client {label} in {project}", file=sys.stderr, flush=True)
    try:
        output = manage("create", label).splitlines()
        client_id = str(uuid.UUID(next(v for v in output if v.startswith("client id:")).split()[-1]))
        yield next(v for v in output if v.startswith("api key ")).split()[-1]
    finally:
        try:
            if client_id:
                manage("revoke", client_id, "primary")
                revoked = True
        finally:
            if not revoked:
                print(f"Key cleanup unconfirmed for {client_id or label}. Discard the disposable project {project}.",
                      file=sys.stderr, flush=True)


def png(number):
    def chunk(tag, data):
        return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", zlib.crc32(tag + data))
    w, h = 1024, 640
    rows = b"".join(b"\0" + bytes((n % 256, number % 256, 120)) * w for n in range(h))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(rows, 1)) + chunk(b"IEND", b""))


def fixture(case, index, token):
    name = f"bench-{token}-{index}"
    if case == "archive":
        return "archive", "zip", [(name + ".txt", name.encode()), ("data.txt", b"octoconv\n" * 8192)]
    if case == "image":
        return "convert", "jpg", [(name + ".png", png(index))]
    if case == "pandoc":
        return "convert", "docx", [(name + ".md", ("# " + name + "\n\nSample text.\n" * 128).encode())]
    if case == "document":
        return "convert", "pdf", [(name + ".docx", (ROOT / "internal/e2e/testdata/sample.docx").read_bytes())]
    if case != "cad":
        raise ValueError("unknown case")
    models = ("public/LM8UU.step", "public/SC8UU.step", "synthetic/asymmetric_l_bracket.step",
              "public/2020_corner_bracket-Corner.step", "public/V-Slot-20x20-100mm.step")
    path = ROOT / "internal/convert/testdata/cad" / models[index % len(models)]
    return "render", "png", [(name + ".step", path.read_bytes())]


def encode(operation, target, files):
    boundary = "oc" + secrets.token_hex(20)
    body = bytearray()
    for field, value in (("operation", operation), ("target", target)):
        body.extend(f'--{boundary}\r\nContent-Disposition: form-data; name="{field}"\r\n\r\n{value}\r\n'.encode())
    for name, data in files:
        body.extend(f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="{name}"\r\n'.encode())
        body.extend(b"Content-Type: application/octet-stream\r\n\r\n" + data + b"\r\n")
    body.extend(f"--{boundary}--\r\n".encode())
    return bytes(body), "multipart/form-data; boundary=" + boundary


def verify(case, files, data):
    if case in ("archive", "pandoc"):
        with zipfile.ZipFile(BytesIO(data)) as archive:
            if sum(member.file_size for member in archive.infolist()) > LIMIT:
                return False
            if archive.testzip() is not None:
                return False
            if case == "archive":
                return len(archive.namelist()) == len(files) and all(archive.read(n) == b for n, b in files)
            return Path(files[0][0]).stem.encode() in archive.read("word/document.xml")
    if case == "document":
        return data.startswith(b"%PDF-") and data.rstrip().endswith(b"%%EOF")
    if case == "image":
        return data.startswith(b"\xff\xd8\xff") and data.endswith(b"\xff\xd9") and len(data) > 1024
    return (case == "cad" and data.startswith(b"\x89PNG\r\n\x1a\n") and len(data) > 1024
            and data.endswith(b"IEND\xaeB`\x82") and min(struct.unpack(">II", data[16:24])) > 0)


def fetch(conn, path, key=None, body=None, mime=None):
    # No redirects. Credentials only go to Core routes on the local UI proxy.
    if not (path.startswith("/v1/") if key else path.startswith("/octoconv/results/")):
        raise ValueError("unexpected endpoint")
    headers = {"Authorization": "ApiKey " + key} if key else {}
    if mime:
        headers["Content-Type"] = mime
    conn.request("POST" if body else "GET", path, body=body, headers=headers)
    response = conn.getresponse()
    raw = response.read(LIMIT + 1)
    if len(raw) > LIMIT:
        conn.close()
        raise ValueError("large response")
    return response.status, raw


def download_path(url, endpoint, job):
    link = urlsplit(url)
    if (link.scheme != "https" or link.netloc != endpoint or link.fragment
            or not link.path.startswith(f"/octoconv/results/{job}/")
            or "X-Amz-Signature" not in parse_qs(link.query)):
        raise ValueError("invalid result link")
    return link.path + "?" + link.query


def execute(conn, endpoint, key, case, prepared):
    files, body, mime = prepared
    start = time.monotonic()
    result = {"case": case, "bytes_in": sum(len(b) for _, b in files)}
    phase = "create"
    try:
        status, raw = fetch(conn, "/v1/jobs", key, body, mime)
        result["admit_ms"] = round((time.monotonic() - start) * 1000, 2)
        if status != 202:
            return dict(result, outcome=f"create_{status}")
        job = str(uuid.UUID(json.loads(raw)["job_id"]))
        result["job"] = job
        phase = "poll"
        delay = 0.10
        while time.monotonic() - start < 120:
            time.sleep(delay)
            status, raw = fetch(conn, "/v1/jobs/" + job, key)
            if status != 200:
                return dict(result, outcome=f"poll_{status}")
            detail = json.loads(raw)
            if detail.get("job_id") != job:
                return dict(result, outcome="job_mismatch")
            if detail["status"] in ("failed", "canceled"):
                return dict(result, outcome=detail["status"], code=detail.get("error_code"))
            if detail["status"] == "done":
                break
            delay = min(0.5, delay * 1.5)
        else:
            return dict(result, outcome="timeout")
        phase = "download"
        path = download_path(detail["download_url"], endpoint, job)
        status, data = fetch(conn, path)
        if status != 200:
            return dict(result, outcome=f"download_{status}")
        phase = "verify"
        try:
            valid = verify(case, files, data)
        except (RuntimeError, EOFError) as exc:
            # Encrypted or unsupported ZIP members can fail during testzip().
            return dict(result, outcome="verify_" + type(exc).__name__)
        return dict(result, outcome="ok" if valid else "invalid_artifact", bytes_out=len(data),
                    elapsed_ms=round((time.monotonic() - start) * 1000, 2))
    except (HTTPException, OSError, ValueError, KeyError, TypeError, AttributeError, zipfile.BadZipFile, zlib.error) as exc:
        return dict(result, outcome=phase + "_" + type(exc).__name__)


def percentile(values, p):
    return sorted(values)[math.ceil(len(values) * p / 100) - 1] if values else None


def measure(port, endpoint, expected, key, cases, count, workers):
    token = secrets.token_hex(4)
    samples = deque()
    for index in range(count):
        case = cases[index % len(cases)]
        operation, target, files = fixture(case, index // len(cases), token + str(index))
        body, mime = encode(operation, target, files)
        samples.append((index, case, (files, body, mime)))

    interrupted = Event()
    rows = [None] * count

    def run_slot(conn):
        while not interrupted.is_set():
            try:
                index, case, prepared = samples.popleft()
            except IndexError:
                return
            rows[index] = execute(conn, endpoint, key, case, prepared)

    with connections(port, expected, min(count, workers)) as slots:
        start = time.monotonic()
        with ThreadPoolExecutor(max_workers=workers) as pool:
            try:
                futures = [pool.submit(run_slot, conn) for conn in slots]
                wait(futures)
            except KeyboardInterrupt:
                # Let active requests finish before revocation. No further
                # queued samples should be admitted after an interrupt.
                interrupted.set()
                pool.shutdown(cancel_futures=True)
            else:
                for future in futures:
                    future.result()
    seconds = time.monotonic() - start
    rows = [row for row in rows if row is not None]
    ok = [r for r in rows if r["outcome"] == "ok"]
    elapsed = [r["elapsed_ms"] for r in ok]
    return dict(concurrency=workers, seconds=round(seconds, 3), jobs=len(rows), interrupted=interrupted.is_set(),
                outcomes=dict(Counter(r["outcome"] for r in rows)), goodput=round(len(ok) / seconds, 3),
                p50_ms=percentile(elapsed, 50), p95_ms=percentile(elapsed, 95),
                p99_ms=percentile(elapsed, 99), rows=rows)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--project", required=True)
    parser.add_argument("--cases", nargs="+", choices=CASES, default=["archive"])
    parser.add_argument("--count", type=int, default=5, choices=range(1, 201), metavar="1..200")
    parser.add_argument("--levels", nargs="+", type=int, choices=(1, 2, 4, 8), default=[1])
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    if (len(set(args.levels)) != len(args.levels) or len(args.cases) != len(set(args.cases))
            or args.count < len(args.cases)):
        parser.error("choose distinct levels and cases and include at least one job per case")
    expected = containers()
    port, endpoint = check_project(args.project)
    with args.output.open("x") as output, client(args.project) as key:
        for level in args.levels:
            record = measure(port, endpoint, expected, key, args.cases, args.count, level)
            record["finished_utc"] = dt.datetime.now(dt.timezone.utc).isoformat()
            print(json.dumps({k: v for k, v in record.items() if k != "rows"}), flush=True)
            print(json.dumps(record), file=output, flush=True)
            if record["interrupted"]:
                sys.exit(130)
            if record["outcomes"] != {"ok": args.count}:
                sys.exit("scenario failed, inspect the report before another stage")


if __name__ == "__main__":
    os.umask(0o077)
    main()
