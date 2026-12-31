#!/usr/bin/env python3
"""Cold backups for the bundled Docker Compose installation."""

import argparse
import contextlib
import datetime
import fcntl
import gzip
import json
import os
from pathlib import Path
import re
import runpy
import secrets
import signal
import subprocess
import sys
import tarfile
import tempfile
import time
from types import SimpleNamespace

ROOT = Path(__file__).resolve().parents[1]
install = SimpleNamespace(**runpy.run_path(str(ROOT / "octoconv")))
DEPLOY = install.DEPLOY
Error = install.InstallError
LABEL = "com.docker.compose."
IMAGE = "postgres:18"
REMOTE = {"tls-enroll", "invitations"}
ENV_KEYS = {"COMPOSE_PROFILES", "API_PORT", "UI_PORT", "FILES_PORT", "STANDALONE_SUBNET_PREFIX",
            "OPERATOR_CLIENT_IDS", "OCTOCONV_UI_IMAGE", "OCTOCONV_WORKER_METRICS",
            "IMAGEPDF_ADMISSION_ENABLED", "WORKER_BIND", "WORKER_PUBLIC_HOST",
            "REMOTE_WORKERS", "WORKER_ENROLLMENT_ADMIN"}
FILES = ["compose.yaml", "remote.yaml", "ui-source.yaml"]
MAX_META = 65536


def output(*args):
    return subprocess.check_output(["docker", *args], text=True, start_new_session=True).strip()


def docker(*args):
    # A terminal interrupt also reaches children in the foreground group.
    # Let each state transition finish before checking for interruption.
    subprocess.run(["docker", *args], check=True, stdout=subprocess.DEVNULL, start_new_session=True)


def project_name(value):
    if not isinstance(value, str) or not re.fullmatch(r"[a-z0-9][a-z0-9_-]*", value):
        raise Error("Invalid Compose project name.")
    return value


def backup_files(files):
    # External delivery and browser access are host decisions. Restore disabled.
    return [name for name in files if name not in {"sentry.yaml", "notifications.yaml", "accounts.yaml"}]


def settings_text(meta, project):
    """Emit only supported Compose settings. Never source archived shell code."""
    files, settings = meta["files"], meta["settings"]
    if files not in ([FILES[0]], FILES[:2], [FILES[0], FILES[2]], FILES):
        raise Error("Expected the built-in Standalone Compose overlays.")
    if not isinstance(settings, dict) or not set(settings) <= ENV_KEYS:
        raise Error("Unsupported deployment settings.")
    lines = ["COMPOSE_PROJECT_NAME=" + project_name(project), "COMPOSE_FILE=" + ":".join(files)]
    for key, value in sorted(settings.items()):
        if not isinstance(value, str) or not re.fullmatch(r"[a-zA-Z0-9_.,:@/+%-]*", value):
            raise Error("Unsupported setting for " + key)
        lines.append(key + "=" + value)
    return "\n".join(lines) + "\n"


def project_containers(project):
    ids = output("ps", "-aq", "--no-trunc", "--filter", f"label={LABEL}project={project}").split()
    return json.loads(output("inspect", *ids)) if ids else []


def source(model, previous):
    project = project_name(model["name"])
    target = install.check_project(model, updating=True, previous=previous)
    volumes = target["volumes"]
    existing = set(output("volume", "ls", "-q").split())
    # Include a disabled remote overlay's identities and invitation store.
    for key in REMOTE:
        if project + "_" + key in existing:
            volumes[key] = project + "_" + key
    if not set(volumes.values()) <= existing or any(
            name != project + "_" + key for key, name in volumes.items()):
        raise Error("Missing or renamed installation volumes.")
    for info in json.loads(output("volume", "inspect", *volumes.values())):
        labels = info.get("Labels") or {}
        key = labels.get(LABEL + "volume")
        if (labels.get(LABEL + "project") != project or volumes.get(key) != info["Name"]
                or info["Driver"] != "local" or info.get("Options")):
            raise Error("Expected dedicated local Compose volumes.")
    services = {}
    for item in project_containers(project):
        if not item["State"]["Running"]:
            continue
        labels = item["Config"]["Labels"]
        service = labels[LABEL + "service"]
        if (service in services or service not in model["services"] or item["State"]["Paused"]
                or labels.get(LABEL + "oneoff") != "False" or item["State"]["Restarting"]):
            raise Error("Unexpected, scaled or busy service. Check docker compose ps.")
        services[service] = item["Id"]
        if service == "core":
            paths = [Path(name).resolve() for name in labels[LABEL + "project.config_files"].split(",")]
            if any(p.parent != DEPLOY for p in paths):
                raise Error("Unsupported Compose overlay location.")
            files = backup_files([p.name for p in paths])
        for mount in item["Mounts"]:
            key = mount.get("Name")
            if (mount["Type"] == "volume" and service != "redis" and key not in volumes.values()
                    and key not in {project + "_" + name for name in install.REGENERATED}):
                raise Error("Unexpected mounted volume. Check the deployment configuration.")
    expected = set(model["services"]) - {"bootstrap", "configure"}
    if set(services) != expected:
        raise Error("Start the complete installation with its original profiles before backing up.")
    env = {}
    for line in install.read_compose("config", "--environment").splitlines():
        key, _, value = line.partition("=")
        if key in ENV_KEYS:
            env[key] = value
    env["COMPOSE_PROFILES"] = model["services"]["core"]["environment"]["WORKER_PROFILES"]
    meta = dict(version=1, project=project, files=files, settings=env, volumes=sorted(volumes),
                revision=install.output("git", "rev-parse", "HEAD"),
                architecture=output("image", "inspect", IMAGE, "--format", "{{.Architecture}}"))
    validate_meta(meta)
    return services, volumes, meta


def wait_ready(ids, timeout=120):
    deadline = time.monotonic() + timeout
    while True:
        states = json.loads(output("inspect", *ids))
        if all(i["State"]["Status"] == "running" and
               i["State"].get("Health", {}).get("Status", "healthy") == "healthy" for i in states):
            return
        if time.monotonic() > deadline:
            raise Error("Some services did not recover. Check docker compose ps and logs.")
        time.sleep(2)


def progress(text):
    # Progress is optional. A closed log pipe must never prevent a restart.
    with contextlib.suppress(OSError, ValueError):
        print(text, file=sys.stderr, flush=True)


@contextlib.contextmanager
def defer_interrupts():
    """Only interrupt at a safe point, never inside the restart sequence."""
    pending = False

    def defer(*_):
        nonlocal pending
        pending = True

    def check():
        if pending:
            raise KeyboardInterrupt

    previous = {sig: signal.signal(sig, defer) for sig in (signal.SIGINT, signal.SIGTERM)}
    try:
        yield check
    finally:
        for sig, handler in previous.items():
            signal.signal(sig, handler)
    check()


@contextlib.contextmanager
def stopped(services, volumes):
    """Stop writers before PostgreSQL. Restart only the originally running IDs."""
    data = {"postgres", "storage", "redis"}
    writers = [cid for name, cid in services.items() if name not in data]
    databases = [services[key] for key in data]
    install.check_idle()
    with defer_interrupts() as check:
        try:
            progress("Stopping Standalone for a consistent volume snapshot…")
            docker("stop", "-t", "60", *writers)
            check()
            if output("exec", services["postgres"], "psql", "-XAt", "-U", "octo", "-d", "octo_db",
                      "-c", "SELECT EXISTS (SELECT 1 FROM jobs WHERE status='active')") != "f":
                raise Error("Active jobs remain. Drain workers before retrying.")
            docker("stop", "-t", "60", *databases)
            if output("inspect", "--format", "{{.State.ExitCode}}", services["postgres"]) != "0":
                raise Error("PostgreSQL did not shut down cleanly.")
            filters = [arg for v in volumes.values() for arg in ("--filter", "volume=" + v)]
            if output("ps", "-q", *filters):
                raise Error("Another running container still mounts installation volumes.")
            check()
            yield check
        finally:
            progress("Restarting Standalone…")
            try:
                docker("start", *databases)
                wait_ready(databases)
            finally:
                docker("start", *writers)
            wait_ready(list(services.values()))


def helper(volumes, *, restore=False):
    cmd = ["docker", "run", "--rm", "-i", "--pull", "never", "--network", "none",
           "--user", "0:0", "--read-only", "--security-opt", "no-new-privileges:true",
           "--cap-drop", "ALL", "--cap-add", "DAC_OVERRIDE"]
    if restore:
        cmd += ["--cap-add", "CHOWN", "--cap-add", "FOWNER"]
    for key, name in sorted(volumes.items()):
        mount = f"type=volume,src={name},dst=/snapshot/{key},volume-nocopy"
        cmd += ["--mount", mount if restore else mount + ",readonly"]
    if restore:
        return cmd + ["--entrypoint", "tar", IMAGE, "--numeric-owner", "--same-owner",
                      "--delay-directory-restore", "-xpf", "-", "-C", "/snapshot"]
    return cmd + ["--tmpfs", "/meta:rw,noexec,nosuid,size=1m", "--entrypoint", "/bin/sh", IMAGE, "-ec",
                  'cd /snapshot; test -s pgdata/18/docker/PG_VERSION; test ! -e pgdata/18/docker/postmaster.pid; '
                  'test -s objects/.minio.sys/format.json; test -s authority/authority.pem; '
                  'test -s api-secret/salt; test -s db-secret/password; test -s object-secret/password; '
                  'cat > /meta/manifest.json && exec tar --format=posix --numeric-owner -czf - '
                  # Renewal may leave an unpublished current-UUID link on interruption.
                  '--anchored --no-wildcards-match-slash '
                  '--exclude="tls-*/current-????????-????-????-????-????????????" '
                  '-C /meta manifest.json -C /snapshot "$@"', "backup", *sorted(volumes)]


class SnapshotStream:
    """Mirror exactly the compressed bytes being checked into age."""

    def __init__(self, source, dest, check):
        self.source = source
        self.dest = dest
        self.check = check

    def read(self, size):
        self.check()
        chunk = self.source.read(size)
        self.dest.write(chunk)
        return chunk


def encrypt(volumes, meta, recipients, dest, check):
    with subprocess.Popen(["age", "-e", "-R", recipients], stdin=subprocess.PIPE, stdout=dest) as age:
        try:
            with subprocess.Popen(helper(volumes), stdin=subprocess.PIPE, stdout=subprocess.PIPE) as tar:
                with tar.stdin:
                    tar.stdin.write(json.dumps(meta).encode())
                with tar.stdout:
                    read_snapshot(SnapshotStream(tar.stdout, age.stdin, check), expected=meta)
                if tar.wait():
                    raise Error("Volume snapshot failed.")
        finally:
            age.stdin.close()
        if age.wait():
            raise Error("Backup encryption failed.")


def create(args, state_path):
    directory = args.directory.resolve()
    if directory == ROOT or ROOT in directory.parents:
        raise Error("Choose a backup directory outside the checkout.")
    directory.mkdir(parents=True, exist_ok=True, mode=0o700)
    recipients = required(args.recipients, "OCTOCONV_BACKUP_RECIPIENTS")
    # Reject missing keys, tools and images before interrupting service.
    subprocess.run(["age", "-e", "-R", recipients], input=b"", stdout=subprocess.DEVNULL, check=True)
    previous = json.loads(state_path.read_text()) if state_path.exists() else None
    services, volumes, meta = source(install.settings(None), previous)
    stamp = datetime.datetime.now(datetime.timezone.utc).strftime("%Y%m%dT%H%M%SZ")
    name = f"octoconv-{meta['project']}-{stamp}-{secrets.token_hex(4)}.tar.gz.age"
    final = directory / name
    with tempfile.NamedTemporaryFile(dir=directory, prefix=".partial-") as dest:
        with stopped(services, volumes) as check:
            encrypt(volumes, meta, recipients, dest, check)
            dest.flush()
            os.fsync(dest.fileno())
            check()
            os.link(dest.name, final)
    print(final, flush=True)


def validate_meta(meta):
    if not isinstance(meta, dict) or meta.get("version") != 1:
        raise Error("Unsupported backup format.")
    if len(json.dumps(meta).encode()) > MAX_META:
        raise Error("Oversized backup manifest.")
    settings_text(meta, meta["project"])
    if not re.fullmatch("[0-9a-f]{40,64}", meta["revision"]) or not re.fullmatch("[a-z0-9_]+", meta["architecture"]):
        raise Error("Invalid source version.")
    # Never treat archive-controlled names as arbitrary host paths or mounts.
    base = (DEPLOY / "compose.yaml").read_text().split("\nvolumes:\n")[-1]
    keys = set(re.findall(r"^  ([a-z0-9-]+):", base, re.M))
    keys -= install.REGENERATED
    if not set(install.PERSISTENT) <= keys:
        raise Error("Cannot identify the expected Standalone volumes.")
    choices = [sorted(keys | REMOTE)]
    if "remote.yaml" not in meta["files"]:
        choices.append(sorted(keys))
    # Bootstrap can regenerate the public certificate from a pre-proxy backup.
    choices += [[key for key in names if key != "ui-ca"] for names in choices]
    # Older installations had no antivirus identity. Never allow an active
    # antivirus installation to restore without its provisioned credentials.
    if "antivirus" not in meta["settings"].get("COMPOSE_PROFILES", "").split(","):
        choices += [[key for key in names if key != "tls-antivirus"] for names in choices]
    if "caddraw-diff" not in meta["settings"].get("COMPOSE_PROFILES", "").split(","):
        choices += [[key for key in names if key != "tls-caddraw-diff"] for names in choices]
    if "cad-drawing" not in meta["settings"].get("COMPOSE_PROFILES", "").split(","):
        choices += [[key for key in names if key != "tls-cad-drawing"] for names in choices]
    if "cad-repair" not in meta["settings"].get("COMPOSE_PROFILES", "").split(","):
        choices += [[key for key in names if key != "tls-cad-repair"] for names in choices]
    for role in ("image-optimize", "document-optimize", "image-cutout", "diagram", "tabular", "ocr-searchable"):
        if role not in meta["settings"].get("COMPOSE_PROFILES", "").split(","):
            choices += [[key for key in names if key != "tls-" + role] for names in choices]
    if "cad-diff" not in meta["settings"].get("COMPOSE_PROFILES", "").split(","):
        choices += [[key for key in names if key != "tls-cad-diff"] for names in choices]
    if meta["volumes"] not in choices:
        raise Error("Backup volume set is incomplete or incompatible with this checkout.")


def check_member(member, keys):
    parts = member.name.split("/")
    if (parts[0] not in keys or any(s in ("", ".", "..") for s in parts)
            or (len(parts) == 1 and not member.isdir()) or member.mode & 0o6000):
        raise Error("Unsafe backup entry.")
    if member.issym():
        if not (parts[0].startswith("tls-") and parts[1:] == ["current"]
                and re.fullmatch(r"[a-f0-9-]{36}", member.linkname)):
            raise Error("Unexpected symbolic link.")
    elif not (member.isdir() or member.isreg()):
        raise Error("Unexpected archive member type.")


def read_snapshot(stream, writer=None, expected=None):
    """Accept files, directories and relative TLS generation links only."""
    with gzip.GzipFile(fileobj=stream) as plain, tarfile.open(mode="r|", fileobj=plain) as archive:
        first = archive.next()
        if not first or first.name != "manifest.json" or not first.isreg() or first.size > MAX_META:
            raise Error("Missing backup manifest.")
        meta = json.load(archive.extractfile(first))
        validate_meta(meta)
        if expected is not None and meta != expected:
            raise Error("Archive changed during restore.")
        keys = set(meta["volumes"])
        roots, files, links = set(), set(), {}
        count = total = 0
        while True:
            archive.members.clear()
            member = archive.next()
            if member is None:
                break
            check_member(member, keys)
            key = member.name.split("/")[0]
            if member.name == key:
                roots.add(key)
            elif key not in roots:
                raise Error("Missing volume directory.")
            if member.issym():
                if key in links:
                    raise Error("Duplicate TLS generation.")
                links[key] = member.linkname
            if member.isreg():
                count += 1
                total += member.size
                if member.name == "pgdata/18/docker/postmaster.pid":
                    raise Error("Archive contains a live PostgreSQL lock file.")
                if member.size and (key not in ("objects", "pgdata") or member.name.endswith(("/PG_VERSION", "/format.json"))):
                    files.add(member.name)
            if writer:
                # Re-encode validated paths and ownership. Never pass untrusted
                # extended tar headers to the extraction helper.
                member.pax_headers = {}
                writer.addfile(member, archive.extractfile(member) if member.isreg() else None)
        # Consume gzip's trailer and age's authenticated final chunk even if
        # tar stopped at an earlier end marker.
        while plain.read(1024 * 1024):
            pass
        required = {"authority/initialized", "authority/authority.pem", "db-secret/password",
                    "object-secret/password", "api-secret/salt", "pgdata/18/docker/PG_VERSION",
                    "objects/.minio.sys/format.json", "tls-core/archive.id", "tls-archive/worker.id"}
        # Only configured local roles have client credentials. Disabled
        # profiles may have empty provisioned directories.
        profiles = set(meta["settings"].get("COMPOSE_PROFILES", "").split(",")) - {"", "ui"}
        roles = (profiles - {"cad"}) | {"archive"}
        if "cad" in profiles:
            roles.update({"cad-convert", "cad-render", "caddraw-convert", "caddraw-render"})
        identities = {"tls-core", "tls-storage"} | ({"tls-enroll"} & keys) | set(links)
        for role in roles:
            identities.add("tls-" + role)
            required.update({"tls-core/" + role + ".id", "tls-" + role + "/worker.id",
                             "tls-" + role + "/manifest.json"})
        for key in identities:
            if key not in links:
                raise Error("Missing TLS generation.")
            required.update({key + "/ca.crt", key + "/" + links[key] + "/private.key",
                             key + "/" + links[key] + "/public.crt"})
        if roots != keys or not required <= files:
            raise Error("Missing volume roots, database, storage or identity files.")
    return meta, count, total


def decrypt(file, identity, writer=None, expected=None):
    file.seek(0)
    with subprocess.Popen(["age", "-d", "-i", identity], stdin=file, stdout=subprocess.PIPE) as age:
        try:
            result = read_snapshot(age.stdout, writer, expected)
        finally:
            age.stdout.close()
        if age.wait():
            raise Error("Could not authenticate complete backup.")
    return result


def extract(file, identity, meta, volumes):
    cmd = helper(volumes, restore=True)
    with subprocess.Popen(cmd, stdin=subprocess.PIPE) as proc:
        try:
            with tarfile.open(fileobj=proc.stdin, mode="w|") as writer:
                decrypt(file, identity, writer, meta)
        finally:
            proc.stdin.close()
        if proc.wait():
            raise Error("Could not populate the new volumes.")


def restore(args, state_path, file, identity, meta):
    project = project_name(args.project or meta["project"])
    env = DEPLOY / ".env"
    if os.path.lexists(env) or os.path.lexists(state_path):
        raise Error("Restore requires a fresh dedicated checkout without installation state or .env.")
    if os.getenv("COMPOSE_PROJECT_NAME", project) != project or os.getenv("COMPOSE_FILE"):
        raise Error("Unset Compose overrides for the recovery checkout.")
    volumes = {key: f"{project}_{key}" for key in meta["volumes"]}
    if project_containers(project) or output("volume", "ls", "-q", "--filter", f"label={LABEL}project={project}"):
        raise Error("Target Compose project already exists.")
    if set(output("volume", "ls", "-q").split()) & set(volumes.values()):
        raise Error("Refusing to populate existing volumes.")
    if output("image", "inspect", IMAGE, "--format", "{{.Architecture}}") != meta["architecture"]:
        raise Error("Use the same PostgreSQL image architecture as the original installation.")
    marker = "io.octoconv.restore"
    token = secrets.token_hex(16)
    created = []
    incomplete = state_path.with_suffix(".restore")
    incomplete.touch(mode=0o600, exist_ok=False)
    wrote_env = False
    try:
        for key, name in volumes.items():
            docker("volume", "create", "--label", f"{LABEL}project={project}",
                   "--label", f"{LABEL}volume={key}", "--label", f"{marker}={token}", name)
            labels = json.loads(output("volume", "inspect", name, "--format", "{{json .Labels}}"))
            if not labels or labels.get(marker) != token:
                raise Error("Target volume is already owned by a different installation.")
            created.append(name)
        extract(file, identity, meta, volumes)
        # Install a fresh generation only in the new recovery volume. The API
        # invalidates snapshot sessions and passwords before serving requests.
        docker("run", "--rm", "--network", "none", "--entrypoint", "/bin/sh",
               "-v", volumes["api-secret"] + ":/restore", IMAGE, "-ec",
               'umask 022; tmp=$(mktemp /restore/recovery.XXXXXX); '
               'printf "%s" "$1" > "$tmp"; chmod 0444 "$tmp"; '
               'mv -Tf "$tmp" /restore/workspace-recovery', "recovery", secrets.token_hex(16))
        with env.open("x") as config:
            wrote_env = True
            config.write(settings_text(meta, project))
        install.save_target(state_path, {"project": project, "volumes": volumes})
    except BaseException:
        if wrote_env:
            env.unlink()
        # Never remove an existing or replaced volume on a partial failure.
        for name in created:
            labels = json.loads(output("volume", "inspect", name, "--format", "{{json .Labels}}"))
            if labels and labels.get(marker) == token:
                docker("volume", "rm", name)
        incomplete.unlink()
        raise
    incomplete.unlink()
    print(f"Restored {len(created)} volumes into {project}. Services are stopped.")
    print("Review deploy/standalone/.env and isolate the original installation before running mise run up.")


def required(path, name):
    if not path or not path.is_file():
        raise Error(f"Set {name} to an existing file.")
    return path.resolve()


def run(args, state_path):
    if args.command == "create":
        create(args, state_path)
    elif args.command == "list":
        for item in sorted(args.directory.glob("octoconv-*.tar.gz.age"), reverse=True):
            if not item.is_symlink() and item.is_file():
                print(f"{item.stat().st_size:>14} bytes  {item}")
    else:
        identity = required(args.identity, "OCTOCONV_BACKUP_IDENTITY")
        with args.archive.open("rb") as file:
            meta, count, total = decrypt(file, identity)
            print(f"Verified {meta['project']}, {len(meta['volumes'])} volumes, {count} files, {total} bytes.")
            print(f"Source revision {meta['revision']} ({meta['architecture']})")
            if args.command == "restore":
                restore(args, state_path, file, identity, meta)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=("create", "list", "verify", "restore"))
    parser.add_argument("archive", type=Path, nargs="?")
    parser.add_argument("--directory", type=Path, default=os.environ.get(
        "OCTOCONV_BACKUP_DIR", Path.home() / ".local/share/octoconv/backups"))
    parser.add_argument("--recipients", type=Path, default=os.environ.get("OCTOCONV_BACKUP_RECIPIENTS"))
    parser.add_argument("--identity", type=Path, default=os.environ.get("OCTOCONV_BACKUP_IDENTITY"))
    parser.add_argument("--project", help="new Compose project name for restore")
    args = parser.parse_args()
    if bool(args.archive) != (args.command in ("verify", "restore")):
        parser.error("Only verify and restore take a required archive path.")
    if args.project is not None and args.command != "restore":
        parser.error("--project is only valid with restore")
    os.umask(0o077)
    if args.command in ("verify", "list"):
        return run(args, None)
    lock = ROOT / install.output("git", "rev-parse", "--git-path", "octoconv-deploy.lock")
    with lock.open("a") as handle:
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError as exc:
            raise Error("Another deployment or backup is already running.") from exc
        if lock.with_suffix(".restore").exists():
            raise Error("Incomplete restore in this checkout.")
        run(args, lock.with_suffix(".json"))


if __name__ == "__main__":
    def interrupted(*_):
        raise KeyboardInterrupt
    signal.signal(signal.SIGTERM, interrupted)
    try:
        main()
    except KeyboardInterrupt:
        sys.exit("Backup operation interrupted.")
    except (Error, OSError, EOFError, subprocess.CalledProcessError, tarfile.TarError,
            KeyError, TypeError, ValueError) as exc:
        sys.exit(f"OctoConv backup: {exc}")
