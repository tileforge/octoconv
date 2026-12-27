#!/usr/bin/env python3
"""Local owner process for encrypted Standalone backups. No network listener."""

import contextlib
import datetime as dt
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import runpy
import select
import signal
import stat
import subprocess
import sys
import tarfile
import zlib
import tempfile
import threading
import time
import uuid
from types import SimpleNamespace

ROOT = Path(__file__).resolve().parents[1]
TOOL = ROOT / "scripts" / "standalone_backup.py"
backup = SimpleNamespace(**runpy.run_path(str(TOOL)))
install = backup.install
Error = backup.Error
DEFAULT = {"daily": False, "at": "03:00", "keep": 0, "max_age_hours": 36}


def policy(value):
    return (isinstance(value, dict) and set(value) == set(DEFAULT)
            and type(value["daily"]) is bool and isinstance(value["at"], str)
            and re.fullmatch(r"(?:[01][0-9]|2[0-3]):[0-5][0-9]", value["at"])
            and type(value["keep"]) is int and (value["keep"] == 0 or 2 <= value["keep"] <= 365)
            and type(value["max_age_hours"]) is int and 0 <= value["max_age_hours"] <= 8760)


def next_due(now, at):
    hour, minute = map(int, at.split(":"))
    today = dt.datetime.fromtimestamp(now, dt.timezone.utc).replace(
        hour=hour, minute=minute, second=0, microsecond=0)
    return int((today + dt.timedelta(days=int(today.timestamp() <= now))).timestamp())


def fingerprint(file):
    digest = hashlib.sha256()
    for chunk in iter(lambda: file.read(1024 * 1024), b""):
        digest.update(chunk)
    return digest.hexdigest()


def save(path, state):
    with tempfile.NamedTemporaryFile(mode="w", dir=path.parent, delete=False) as out:
        try:
            json.dump(state, out, sort_keys=True)
            out.flush()
            os.fsync(out.fileno())
            os.replace(out.name, path)
        finally:
            Path(out.name).unlink(missing_ok=True)


class Manager:
    def __init__(self, project, directory, recipients, identity=None):
        self.project = backup.project_name(project)
        self.directory = directory.resolve()
        if self.directory == ROOT or ROOT in self.directory.parents:
            raise Error("Choose a directory outside the checkout.")
        self.directory.mkdir(mode=0o700, parents=True, exist_ok=True)
        info = self.directory.stat()
        if info.st_uid != os.getuid() or info.st_mode & 0o022:
            raise Error("Use a dedicated directory owned by this account without group or public write access.")
        self.recipients = recipients
        self.identity = identity
        self.pattern = re.compile(r"octoconv-" + re.escape(project) + r"-([0-9]{8}T[0-9]{6}Z)-[0-9a-f]{8}\.tar\.gz\.age")
        self.path = self.directory / (".octoconv-" + project + "-status.json")
        self.lock = threading.Lock()
        self.state = {"policy": dict(DEFAULT), "next": 0, "records": {}, "operation": None,
                      "last_failure": False, "revision": str(uuid.uuid4())}
        if self.path.is_symlink():
            raise Error("Unexpected backup metadata link.")
        if self.path.exists():
            self.state = json.loads(self.path.read_text())
            if not policy(self.state["policy"]) or not isinstance(self.state["records"], dict):
                raise Error("Invalid backup monitor metadata.")
        self.busy = False
        self.inventory = []
        op = self.state.get("operation")
        if op and op["phase"] == "running":
            op["phase"] = "interrupted"
            self.failed_operation(op)
            self.commit()

    def failed_operation(self, op):
        if op["action"] == "verify":
            # A later successful check replaces this record. Preserve any
            # trusted digest and never mask a separate creation failure.
            self.state["records"].setdefault(op["archive"], {})["check"] = "failed"
        else:
            self.state["last_failure"] = True

    def commit(self, proposed=None):
        updated = dict(self.state if proposed is None else proposed, revision=str(uuid.uuid4()))
        save(self.path, updated)
        self.state = updated

    def archives(self):
        rows = []
        for file in self.directory.iterdir():
            match = self.pattern.fullmatch(file.name)
            if not match:
                continue
            try:
                info = file.lstat()
                created = dt.datetime.strptime(match[1], "%Y%m%dT%H%M%SZ").replace(tzinfo=dt.timezone.utc)
            except (FileNotFoundError, ValueError):
                continue
            if not stat.S_ISREG(info.st_mode):
                continue
            rec = self.state["records"].get(file.name, {})
            check = rec.get("check", "unknown")
            if rec.get("digest") and (info.st_size != rec["bytes"] or info.st_mtime_ns != rec["mtime"]):
                check = "failed"
            rows.append({"name": file.name, "created": int(created.timestamp()), "bytes": info.st_size,
                         "managed": bool(rec.get("owner")), "check": check})
        return sorted(rows, key=lambda row: (row["created"], row["name"]), reverse=True)

    def snapshot(self):
        with self.lock:
            rows = self.archives()
            if rows != self.inventory:
                self.inventory = rows
                self.state["revision"] = str(uuid.uuid4())
            return {"revision": self.state["revision"], "policy": self.state["policy"],
                    "next": self.state["next"], "operation": self.state["operation"],
                    "can_verify": self.identity is not None, "items": rows[:100], "count": len(rows),
                    "failed": self.state["last_failure"] or any(x["check"] == "failed" for x in rows),
                    "latest": max((x["created"] for x in rows if x["check"] in ("saved", "verified", "unchanged")), default=0)}

    def inspect(self, name, *, created=False):
        if not self.pattern.fullmatch(name):
            raise Error("Unknown archive.")
        path = self.directory / name
        record = self.state["records"].get(name, {})
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK), "rb") as file:
            before = os.fstat(file.fileno())
            if not stat.S_ISREG(before.st_mode) or before.st_size == 0:
                raise Error("Expected a non-empty regular archive.")
            digest = fingerprint(file)
            if record.get("digest") and digest != record["digest"]:
                raise Error("Archive checksum mismatch.")
            level = "saved" if created else "unchanged"
            if not created and self.identity:
                meta, _, _ = backup.decrypt(file, self.identity)
                if meta["project"] != self.project:
                    raise Error("Archive belongs to another project.")
                level = "verified"
            elif not created and not record.get("digest"):
                raise Error("No trusted checksum. Verify with a recovery identity.")
            after = path.lstat()
            if not os.path.samestat(before, after) or before.st_mtime_ns != after.st_mtime_ns:
                raise Error("Archive changed during verification.")
            return {**record, "digest": digest, "bytes": before.st_size, "mtime": before.st_mtime_ns,
                    "check": level}

    def rotate(self, newest, owner):
        keep = self.state["policy"]["keep"]
        if keep == 0:
            return
        # Only exact files recorded by this manager for the current recipients.
        # Never delete a CLI backup, changed archive or the new recovery point.
        records = self.state["records"]
        eligible = [x for x in self.archives() if records.get(x["name"], {}).get("owner") == owner
                    and x["check"] != "failed" and x["name"] != newest]
        for row in eligible[keep-1:]:
            name = row["name"]
            self.inspect(name, created=True)
            with self.lock:
                (self.directory / name).unlink()
                del records[name]

    def create(self):
        with self.recipients.open("rb") as key:
            owner = fingerprint(key)
        if install.settings(None)["name"] != self.project:
            raise Error("The installation changed. Restart the backup manager.")
        run = subprocess.run([sys.executable, "-I", str(TOOL), "create", "--directory",
                              str(self.directory), "--recipients", str(self.recipients)],
                             check=True, capture_output=True, text=True, start_new_session=True)
        file = Path(run.stdout.strip())
        if file.parent != self.directory or not self.pattern.fullmatch(file.name):
            raise Error("Unexpected archive.")
        with self.recipients.open("rb") as key:
            if fingerprint(key) != owner:
                raise Error("Recipients changed during the backup.")
        record = dict(self.inspect(file.name, created=True), owner=owner)
        with self.lock:
            self.state["records"][file.name] = record
            self.state["operation"]["archive"] = file.name
            self.commit()
        # Hashing older backups may take minutes. Keep heartbeats responsive.
        self.rotate(file.name, owner)

    def perform(self, op):
        success = False
        try:
            if op["action"] == "create":
                self.create()
            else:
                name = op["archive"]
                result = self.inspect(name)
                with self.lock:
                    self.state["records"][name] = result
            success = True
        except (OSError, ValueError, Error, EOFError, tarfile.TarError, zlib.error, subprocess.SubprocessError) as exc:
            print("Backup operation failed:", type(exc).__name__, file=sys.stderr, flush=True)
        finally:
            with self.lock:
                self.state["operation"] = dict(op, phase="done" if success else "failed")
                if not success:
                    self.failed_operation(op)
                elif op["action"] == "create":
                    self.state["last_failure"] = False
                self.busy = False
                self.commit()

    def accept(self, request, now, scheduled=False):
        with self.lock:
            if self.busy:
                return None
            if not scheduled and request.get("revision") != self.state["revision"]:
                return None
            # Publish neither the new revision nor the busy flag until
            # the operation and schedule are durably recorded.
            proposed = self.state.copy()
            action = request.get("action")
            name = request.get("archive", "")
            if action == "settings":
                settings = request.get("policy")
                if not policy(settings):
                    return None
                proposed["policy"] = settings
                proposed["next"] = next_due(now, settings["at"]) if settings["daily"] else 0
            elif action == "verify":
                if not isinstance(name, str) or not any(row["name"] == name for row in self.archives()[:100]):
                    return None
                if not self.identity and not proposed["records"].get(name, {}).get("digest"):
                    return None
            elif action != "create" or name:
                return None
            if scheduled:
                if not proposed["policy"]["daily"] or not 0 < proposed["next"] <= now:
                    return None
                missed = now - proposed["next"] >= 60
                proposed["next"] = next_due(now, proposed["policy"]["at"])
                if missed:
                    # Never interrupt work outside the chosen UTC minute.
                    proposed["last_failure"] = True
                    proposed["operation"] = {"id": str(uuid.uuid4()), "action": "create",
                                               "phase": "interrupted", "archive": "", "at": int(now),
                                               "scheduled": True}
                    self.commit(proposed)
                    return None
            op = {"id": str(uuid.uuid4()) if scheduled else str(uuid.UUID(request["id"])),
                  "action": action, "phase": "done" if action == "settings" else "running",
                  "archive": name, "at": int(now), "scheduled": scheduled}
            proposed["operation"] = op
            self.commit(proposed)
            self.busy = action != "settings"
            return op


def bridge(proc):
    if proc is not None:
        with contextlib.suppress(OSError):
            proc.stdin.close()
        proc.stdout.close()
        try:
            proc.wait(timeout=3)
        except subprocess.TimeoutExpired:
            proc.terminate()
            proc.wait(timeout=5)


def serve(manager, stop):
    proc = None
    running = None
    retry = 0
    refresh = 0
    try:
        while not stop.is_set():
            now = time.time()
            command = manager.accept({"action": "create"}, now, scheduled=True)
            if command is not None:
                running = threading.Thread(target=manager.perform, args=(command,))
                running.start()
            if proc is None and time.monotonic() >= retry:
                if install.settings(None)["name"] != manager.project:
                    raise Error("The installation changed. Restart the backup manager.")
                proc = subprocess.Popen(["docker", "compose", "exec", "-T", "core", "octoconv", "backup-bridge"],
                                        cwd=backup.DEPLOY, stdin=subprocess.PIPE, stdout=subprocess.PIPE, bufsize=0)
                refresh = 0
            if proc is None:
                stop.wait(1)
                continue
            try:
                if proc.poll() is not None:
                    raise EOFError
                if time.monotonic() >= refresh:
                    data = memoryview(json.dumps(manager.snapshot(), ensure_ascii=False).encode() + b"\n")
                    while data:
                        written = proc.stdin.write(data)
                        if not written:
                            raise EOFError
                        data = data[written:]
                    refresh = time.monotonic()+5
                if select.select([proc.stdout], [], [], 1)[0]:
                    line = proc.stdout.readline(2048)
                    if not line:
                        raise EOFError
                    command = manager.accept(json.loads(line), time.time())
                    refresh = 0
                    if command and command["phase"] == "running":
                        running = threading.Thread(target=manager.perform, args=(command,))
                        running.start()
            except (OSError, EOFError, ValueError):
                bridge(proc)
                proc = None
                retry = time.monotonic()+5
    finally:
        bridge(proc)
        if running:
            running.join()


def main():
    os.umask(0o077)
    if any(k in os.environ for k in ("COMPOSE_PROFILES", "COMPOSE_FILE", "COMPOSE_ENV_FILES")):
        raise Error("Use the installation's .env for Compose settings.")
    project = install.settings(None)["name"]
    directory = Path(os.getenv("OCTOCONV_BACKUP_DIR", Path.home()/".local/share/octoconv/backups"))
    recipients = backup.required(Path(os.environ["OCTOCONV_BACKUP_RECIPIENTS"]), "OCTOCONV_BACKUP_RECIPIENTS")
    identity = os.getenv("OCTOCONV_BACKUP_IDENTITY")
    if identity:
        identity = backup.required(Path(identity), "OCTOCONV_BACKUP_IDENTITY")
    lock = ROOT / install.output("git", "rev-parse", "--git-path", "octoconv-deploy.backups")
    with lock.open("a") as handle:
        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        manager = Manager(project, directory, recipients, identity)
        stop = threading.Event()
        for sig in (signal.SIGINT, signal.SIGTERM):
            signal.signal(sig, lambda *_: stop.set())
        print("Backup manager running. Press Ctrl+C to stop after the active operation.", flush=True)
        serve(manager, stop)


if __name__ == "__main__":
    try:
        main()
    except (Error, KeyError, ValueError, OSError, subprocess.SubprocessError) as e:
        sys.exit(f"Cannot start or continue the backup manager: {e}")
