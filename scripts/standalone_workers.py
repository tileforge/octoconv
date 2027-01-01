"""Host-only worker installer for the bundled local Compose project."""
import fcntl
import json
import os
from pathlib import Path
import re
import select
import signal
import subprocess
import sys
import tempfile
import threading
import time

# Map UI selections to bundled services, never to caller-supplied commands.
SINGLE = """archive image image-render image-optimize image-cutout imagepdf antivirus docparse document document-render document-optimize document-pdf document-template cad-diff cad-drawing cad-fingerprint cad-repair caddraw-diff audio av av-render av-storyboard av-optimize
html html-render ocr ocr-render ocr-searchable diagram tabular pandoc pandoc-render probe tectonic tectonic-render""".split()
ROLES = {name: [name] for name in SINGLE}
ROLES["cad"] = ["cad-convert", "cad-render", "caddraw-convert", "caddraw-render"]
PROFILE_LINE = re.compile(rb"(?m)^(COMPOSE_PROFILES=)([a-z0-9,-]+)([ \t]*(?:#[^\r\n]*)?\r?)$")
VERSION = re.compile(r"git-[0-9a-f]{12}")


def profile_settings(raw):
    matches = list(PROFILE_LINE.finditer(raw))
    if len(matches) != 1 or len(re.findall(rb"(?m)^\s*(?:export\s+)?COMPOSE_PROFILES\s*=", raw)) != 1:
        raise ValueError("Expected one COMPOSE_PROFILES=... line in deploy/standalone/.env")
    values = matches[0][2].decode().split(",")
    if "ui" not in values or set(values) - set(ROLES) - {"ui"}:
        raise ValueError("Expected a local Standalone UI and known profiles")
    return values


def replace_settings(path, before, after):
    if path.is_symlink() or path.read_bytes() != before:
        raise ValueError("Standalone settings changed")
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as temp:
        try:
            temp.write(after)
            temp.flush()
            os.fsync(temp.fileno())
            if path.read_bytes() != before:
                raise ValueError("Standalone settings changed")
            os.replace(temp.name, path)
        finally:
            Path(temp.name).unlink(missing_ok=True)


AV_SERVICES = {"antivirus-updates": "/usr/bin/freshclam", "antivirus-daemon": "/usr/sbin/clamd"}


def package_services(profile):
    roles = ROLES[profile]
    return [*AV_SERVICES, *roles] if profile == "antivirus" else roles


def target_version(services, profile):
    versions = set()
    for role in package_services(profile):
        service = services[role]
        build = service["build"]
        entry = service["entrypoint"]
        expected = [] if profile == "archive" else [profile]
        command = ([AV_SERVICES[role]] if role in AV_SERVICES else ["/bin/sh", "/launcher", "worker"])
        if (entry[:len(command)] != command or service.get("profiles", []) != expected
                or service.get("image")):
            raise ValueError("Unrecognized Standalone service")
        family = {"document-optimize":"document", "image-optimize":"image", "image-cutout":"image", "ocr-searchable":"ocr", "cad-diff":"cad", "cad-fingerprint":"cad", "cad-repair":"cad", "cad-drawing":"cad", "caddraw-diff":"cad", "av-storyboard":"av", "av-optimize":"av", "document-pdf":"document", "document-template":"document"}.get(profile, profile.removesuffix("-render"))
        prefix = "https://github.com/tileforge/octoconv-worker-" + family + ".git#"
        context = build["context"]
        if not context.startswith(prefix) or not re.fullmatch("[0-9a-f]{40}", context[len(prefix):]):
            raise ValueError("Expected a pinned OctoConv worker build")
        version = "git-" + context[len(prefix):][:12]
        if service["environment"].get("OCTOCONV_WORKER_VERSION") != version:
            raise ValueError("Worker version does not match build context")
        versions.add(version)
    if len(versions) != 1:
        raise ValueError("Worker roles must use the same revision")
    return versions.pop()


def containers(app):
    ids = app.read_compose("--profile", "*", "ps", "--all", "--quiet", *[r for profile in ROLES for r in package_services(profile)]).split()
    if not ids:
        return {}
    fields = ('{{index .Config.Labels "com.docker.compose.service"}} {{.State.Running}} {{.Image}} '
              '{{range .Config.Env}}{{if eq (index (split . "=") 0) "OCTOCONV_WORKER_VERSION"}}{{.}}{{end}}{{end}}')
    records = {}
    for line in app.output("docker", "inspect", "--format", fields, *ids).splitlines():
        role, running, image, *extra = line.split()
        version = extra[0].removeprefix("OCTOCONV_WORKER_VERSION=") if extra else ""
        if role in records or not re.fullmatch("sha256:[a-f0-9]{64}", image):
            raise ValueError("Expected one container per local worker role")
        records[role] = (running == "true", image, version if VERSION.fullmatch(version) else "unknown")
    return records


def catalog(app):
    settings = (app.DEPLOY / ".env").read_bytes()
    enabled = set(profile_settings(settings)) | {"archive"}
    model = json.loads(app.read_compose("--profile", "*", "config", "--format", "json"))
    core = model["services"]["core"]["environment"]
    if core.get("WORKER_PUBLIC_HOST") or (set(core["WORKER_PROFILES"].split(",")) | {"archive"}) != enabled:
        raise ValueError("Only local Standalone worker profiles are supported")
    installed = containers(app)
    unavailable = {row["role"] for row in app.workers() if row["dispatch"] == "revoked"}
    entries = []
    for name, roles in sorted(ROLES.items()):
        version = target_version(model["services"], name)
        services = package_services(name)
        found = [installed[r] for r in services if r in installed]
        versions = {v for _, _, v in found}
        current = next(iter(versions)) if len(versions) == 1 else "unknown"
        if name not in enabled:
            action = "blocked" if found else "install"
            current = ""
        elif len(found) != len(services):
            action = "blocked"
        elif current != version or not all(running for running, _, _ in found):
            action = "update"
        else:
            action = "current"
        if unavailable.intersection(roles):
            action = "blocked"
        entries.append(dict(profile=name, target=version, current=current, action=action, roles=len(roles)))
    return entries, installed, settings


def gate(app, profile, action):
    result = app.read_compose("exec", "-T", "core", "octoconv", "installer-gate", profile, action)
    if result == "busy":
        return False
    if result != "ok":
        raise ValueError("Invalid dispatch response")
    return True


def sessions(app, roles):
    return {row["role"]: row for row in app.workers() if row["role"] in roles}


def wait_ready(app, roles, previous, timeout, *, rollback=False):
    deadline = time.monotonic() + timeout
    old = {s["session_id"] for row in previous.values() for s in row["sessions"]}
    while True:
        rows = sessions(app, roles)
        # Revocation is permanent and takes precedence over an image rollback.
        exempt = {name for name, row in rows.items() if rollback and row["dispatch"] == "revoked"}
        ready = {name for name, row in rows.items()
                 if row["dispatch"] in ("enabled", "disabled") and
                 any(s["state"] == "ready" and s["last_heartbeat_at"] and s["session_id"] not in old
                     for s in row["sessions"])}
        if set(roles) == ready | exempt:
            return
        if time.monotonic() >= deadline:
            raise ValueError("No fresh heartbeat from " + ", ".join(sorted(set(roles) - ready)))
        time.sleep(2)


def configure(app):
    app.compose("run", "--rm", "--no-deps", "-T", "configure")
    app.compose("up", "-d", "--no-deps", "--no-build", "--pull", "never", "renew")


def restore_images(app, old, roles):
    # Use the exact image IDs from before the update and their old version
    # labels. Do not resolve a movable image tag or build a second time.
    services = {role: {"image": old[role][1], "environment": {"OCTOCONV_WORKER_VERSION": old[role][2]}}
                for role in roles}
    subprocess.run(["docker", "compose", "-f", "compose.yaml", "-f", "-", "up", "-d", "--force-recreate",
                    "--no-deps", "--no-build", "--pull", "never", *roles], cwd=app.DEPLOY,
                   input=json.dumps({"services": services}).encode(), check=True)


def apply(app, lock_path, selection, timeout, report):
    with lock_path.open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            return "busy"
        state = lock_path.with_suffix(".json")
        if any(lock_path.with_suffix(s).exists() for s in (".restore", ".setup")):
            return "busy"
        model = app.settings(None)
        app.check_project(model, updating=True, previous=json.loads(state.read_text()) if state.exists() else None)
        packages, old, raw = catalog(app)
        if selection not in packages or selection["action"] not in ("install", "update"):
            return "changed"
        profile = selection["profile"]
        roles = ROLES[profile]
        adding = selection["action"] == "install"
        if any(row["active_attempts"] or row["dispatch"] == "revoked" for row in sessions(app, roles).values()):
            return "busy"
        report("building")
        services = package_services(profile)
        app.compose("--profile", "*", "build", *services)
        # The checkout or .env may have changed during a long build.
        if catalog(app) != (packages, old, raw):
            return "changed"
        path = app.DEPLOY / ".env"
        updated = PROFILE_LINE.sub(lambda m: m[1] + m[2] + b"," + profile.encode() + m[3], raw)
        before = sessions(app, roles)
        if adding:
            report("preparing")
            replace_settings(path, raw, updated)
        held = False
        try:
            if adding:
                # No containers for these roles exist yet. A failed configure
                # may have approved only a subset of the package identities.
                app.compose("run", "--rm", "--no-deps", "-T", "bootstrap")
                configure(app)
            report("draining")
            held = gate(app, profile, "close")
            if not held:
                if adding:
                    raise ValueError("Unexpected active slots on a new profile")
                return "busy"
            report("starting")
            if profile == "antivirus":
                for service in services[:-1]:
                    app.compose("up", "-d", "--wait", "--wait-timeout", str(timeout), "--no-deps",
                                "--force-recreate", "--no-build", "--pull", "never", service)
            app.compose("up", "-d", "--no-deps", "--force-recreate", "--no-build", "--pull", "never", *roles)
            report("checking")
            wait_ready(app, roles, before, timeout)
            running = containers(app)
            if not all(running[r][0] and running[r][2] == selection["target"] for r in services):
                raise ValueError("Started worker version differs from the confirmed revision")
        except Exception as error:
            print(f"Worker startup failed: {error}", file=sys.stderr)
            if not adding and not held:
                return "recovery"
            report("restoring")
            try:
                if adding:
                    if held:
                        app.compose("stop", *services)
                        app.compose("rm", "-f", *services)
                    replace_settings(path, updated, raw)
                    configure(app)
                else:
                    previous = sessions(app, roles)
                    restore_images(app, old, services)
                    wait_ready(app, roles, previous, timeout, rollback=True)
                    restored = containers(app)
                    if any(restored[r][1] != old[r][1] for r in services):
                        raise ValueError("Previous worker image was not restored")
                if held:
                    gate(app, profile, "open")
                return "restored"
            except Exception as exc:
                print(f"Manual recovery required: {exc}", file=sys.stderr)
                return "recovery"
        # A lost response from open must never trigger another replacement:
        # assignments may have already resumed by the time we see the error.
        try:
            gate(app, profile, "open")
        except Exception as exc:
            print(f"Cannot confirm release of installation hold: {exc}", file=sys.stderr)
            return "recovery"
        return "done"


def choose(request, items):
    # Only a matching entry from our own trusted catalog can reach apply().
    if not isinstance(request, dict) or not re.fullmatch(r"[a-f0-9-]{36}", str(request.get("id", ""))):
        raise ValueError("Invalid operation ID")
    for item in items:
        if (item["action"] in ("install", "update")
                and all(item[field] == request.get(field) for field in ("profile", "action", "target"))):
            return item
    return None


def serve(app, lock_path, timeout, stop):
    proc = subprocess.Popen(["docker", "compose", "exec", "-T", "core", "octoconv", "installer-bridge"],
                            cwd=app.DEPLOY, stdin=subprocess.PIPE, stdout=subprocess.PIPE)
    write_lock = threading.Lock()
    lost = threading.Event()

    def send(data):
        with write_lock:
            if lost.is_set():
                return
            try:
                proc.stdin.write(json.dumps(data).encode() + b"\n")
                proc.stdin.flush()
            except OSError:
                # Never interrupt an in-progress replacement for a lost UI.
                lost.set()

    def heartbeat():
        while not lost.wait(15):
            send({"heartbeat": True})

    try:
        items = catalog(app)[0]
        send({"packages": items})
        thread = threading.Thread(target=heartbeat, daemon=True)
        thread.start()
        refresh = time.monotonic() + 30
        while not stop.is_set() and not lost.is_set():
            if not select.select([proc.stdout], [], [], 1)[0]:
                if time.monotonic() >= refresh:
                    items = catalog(app)[0]
                    send({"packages": items})
                    refresh = time.monotonic() + 30
                continue
            line = proc.stdout.readline(2048)
            if not line:
                return
            request = json.loads(line)
            item = choose(request, items)
            phase = "changed"
            if item:
                print(f"Worker {item['action']} {item['profile']} → {item['target']}", flush=True)
                try:
                    phase = apply(app, lock_path, item, timeout,
                                  lambda step: send({"id": request["id"], "phase": step}))
                except (ValueError, KeyError, OSError, app.InstallError, subprocess.SubprocessError) as exc:
                    print(f"Worker deployment failed: {exc}", file=sys.stderr)
                    phase = "failed"
            items = catalog(app)[0]
            send({"packages": items, "id": request["id"], "phase": phase})
            print("Result:", phase, flush=True)
    finally:
        lost.set()
        with write_lock:
            try:
                proc.stdin.close()
            except OSError:
                pass
        proc.stdout.close()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.terminate()
            proc.wait(timeout=5)


def run(app, lock_path, timeout):
    if "COMPOSE_PROFILES" in os.environ or "COMPOSE_FILE" in os.environ or "COMPOSE_ENV_FILES" in os.environ:
        raise app.InstallError("Use the installation's .env and unset Compose profile/file overrides.")
    with lock_path.with_suffix(".manager").open("a") as owner:
        try:
            fcntl.flock(owner, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise app.InstallError("Worker manager already running.") from None
        stop = threading.Event()
        for sig in (signal.SIGINT, signal.SIGTERM):
            signal.signal(sig, lambda *_: stop.set())
        print("Managing local workers. Press Ctrl+C to stop after the current operation.", flush=True)
        while not stop.is_set():
            try:
                serve(app, lock_path, timeout, stop)
            except (ValueError, KeyError, OSError, app.InstallError, subprocess.SubprocessError) as exc:
                print(f"Cannot connect worker manager: {exc}", file=sys.stderr)
            stop.wait(5)
