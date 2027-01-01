"""Temporary loopback UI for a fresh Standalone installation. No Docker socket in the web stack."""
import http.client
import json
import os
import re
import secrets
import subprocess
import sys
import threading
import uuid
import webbrowser
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

# Only profiles in the bundled Compose file may reach the installer.
PROFILES = frozenset("""
image image-render image-optimize image-cutout imagepdf antivirus docparse document document-render document-optimize document-pdf document-template cad cad-diff cad-drawing cad-fingerprint cad-repair caddraw-diff audio av av-render av-storyboard av-optimize html html-render
ocr ocr-render ocr-searchable diagram tabular pandoc pandoc-render probe tectonic tectonic-render
""".split())
ASSETS = {"/": ("index.html", "text/html"), "/setup.js": ("setup.js", "text/javascript"),
          "/setup.css": ("setup.css", "text/css")}


def selection(values):
    if not isinstance(values, list) or len(values) > len(PROFILES) or any(
            not isinstance(p, str) or p not in PROFILES for p in values):
        raise ValueError("Invalid worker selection")
    return sorted(set(values))


def submission(data):
    if not isinstance(data, dict) or set(data) != {"login", "password", "profiles"}:
        raise ValueError("Invalid setup request")
    login, password = data["login"], data["password"]
    if not isinstance(login, str) or not re.fullmatch("[a-z0-9][a-z0-9._-]{2,63}", login):
        raise ValueError("Invalid login")
    if not isinstance(password, str) or not password.strip() or len(password) < 15 or len(password.encode()) > 512:
        raise ValueError("Invalid password")
    return selection(data["profiles"]), {"login": login, "password": password}


def config(app, pending):
    profiles = ",".join(["ui", *selection(pending["profiles"])])
    operator = uuid.UUID(pending["operator"])
    search = ":search.yaml" if "cad-fingerprint" in pending["profiles"] else ""
    return (f"COMPOSE_PROFILES={profiles}\nCOMPOSE_FILE={app.UI_COMPOSE}:accounts.yaml{search}\n"
            f"OPERATOR_CLIENT_IDS={operator}\n")


def preflight(app, state):
    for name in ("COMPOSE_FILE", "COMPOSE_ENV_FILES", "COMPOSE_PROFILES", "OPERATOR_CLIENT_IDS",
                 "OCTOCONV_UI_IMAGE", "WORKSPACE_ORIGIN"):
        if name in os.environ:
            raise app.InstallError(f"Unset {name} before using setup.")
    env = app.DEPLOY / ".env"
    marker = state.with_suffix(".setup")
    if state.with_suffix(".restore").exists():
        raise app.InstallError("Incomplete restore. Finish recovery before setup.")
    if marker.exists():
        pending = json.loads(marker.read_text())
        if env.exists() and env.read_text() != config(app, pending):
            raise app.InstallError("The setup configuration changed. Refusing to overwrite it.")
        if json.loads(app.read_compose("config", "--format", "json"))["name"] != pending["project"]:
            raise app.InstallError("Setup belongs to another Compose project.")
        return pending
    if state.exists() or os.path.lexists(env):
        raise app.InstallError("Setup requires a fresh checkout. Existing settings were preserved.")
    model = json.loads(app.read_compose("config", "--format", "json"))
    project = model["name"]
    label = f"label=com.docker.compose.project={project}"
    volumes = {v["name"] for v in model["volumes"].values()}
    if (app.output("docker", "ps", "-aq", "--filter", label)
            or app.output("docker", "volume", "ls", "-q", "--filter", label)
            or volumes.intersection(app.output("docker", "volume", "ls", "-q").splitlines())):
        raise app.InstallError("An installation already exists. Use its original checkout and ./octoconv status.")
    return {"project": project, "operator": str(uuid.uuid4())}


def check_workspace(address):
    if not re.fullmatch(r"127\.0\.0\.1:[0-9]{1,5}", address):
        raise ValueError("Unexpected workspace binding")
    connection = http.client.HTTPConnection(address, timeout=10)
    try:
        connection.request("GET", "/healthz")
        response = connection.getresponse()
        if response.status != 200:
            raise ValueError("Workspace unavailable")
        health = json.loads(response.read(4096))
        if not isinstance(health, dict) or any(health.get(k) != "ok" for k in ("status", "postgres", "redis", "s3")):
            raise ValueError("Unhealthy services")
    finally:
        connection.close()


def install(app, state, args, pending, profiles, credentials, report):
    marker = state.with_suffix(".setup")
    env = app.DEPLOY / ".env"
    if marker.exists() and state.exists():
        credentials["resume_id"] = pending["operator"]
    if "profiles" not in pending:
        # The user may have left the form open while another checkout started.
        if preflight(app, state)["project"] != pending["project"]:
            raise app.InstallError("The Compose project changed during setup.")
        app.save_target(marker, {**pending, "profiles": profiles})
        pending["profiles"] = profiles
    expected = config(app, pending)
    if not env.exists():
        with open(env, "x", opener=lambda path, flags: os.open(path, flags, 0o600)) as file:
            file.write(expected)
    if env.read_text() != expected or profiles != pending["profiles"]:
        raise app.InstallError("Unexpected setup configuration.")
    args.ui_source = True
    args.profiles = ",".join(["ui", *profiles])
    address = app.deploy(args, state, report)
    report("health")
    check_workspace(address)
    report("admin")
    # Neither command arguments nor Compose environment contain the password.
    result = subprocess.run(
        ["docker", "compose", "exec", "-T", "core", "/bin/sh", "/launcher", "clients", "init-admin"],
        input=json.dumps(credentials, ensure_ascii=False).encode(), cwd=app.DEPLOY,
        timeout=45, check=True, stdout=subprocess.PIPE)
    # A committed account cannot be created twice, even if the host
    # fails to remove the resume marker.
    try:
        marker.unlink()
    except OSError:
        print("Setup succeeded. Could not remove the pending setup marker.", file=sys.stderr)
    return "http://" + address, result.stdout.strip() == b"already-created"


class Wizard:
    def __init__(self, pending):
        self.token = secrets.token_urlsafe(32)
        self.lock = threading.Condition()
        self.request = None
        self.finished = threading.Event()
        self.status = {"phase": "form", "profiles": pending.get("profiles")}

    def report(self, phase, **values):
        with self.lock:
            self.status.update(phase=phase, **values)

    def wait(self, timeout):
        # Change the phase and close admission under the same lock as submit.
        with self.lock:
            if not self.lock.wait_for(lambda: self.request is not None, timeout):
                self.status = {"phase": "expired"}
                return None
            request, self.request = self.request, None
            return request

    def submit(self, profiles, credentials):
        with self.lock:
            if self.status["phase"] == "expired":
                return 410
            if self.status["phase"] not in ("form", "error"):
                return 409
            if self.status["profiles"] is not None and self.status["profiles"] != profiles:
                return 409
            self.status = {"phase": "prepare", "profiles": profiles}
            self.request = (profiles, credentials)
            self.lock.notify()
            return 202


def handler(wizard, assets):
    class Handler(BaseHTTPRequestHandler):
        def setup(self):
            super().setup()
            self.connection.settimeout(5)

        def log_message(self, *args):
            pass

        def send(self, status, body=b"", mime="application/json"):
            self.send_response(status)
            self.send_header("Content-Type", mime + "; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Cache-Control", "no-store")
            self.send_header("X-Content-Type-Options", "nosniff")
            self.send_header("Referrer-Policy", "no-referrer")
            self.send_header("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
            self.end_headers()
            self.wfile.write(body)

        def local(self):
            return self.headers.get_all("Host") == [f"127.0.0.1:{self.server.server_port}"]

        def do_GET(self):
            if not self.local() or self.path not in ASSETS:
                return self.send(404)
            name, mime = ASSETS[self.path]
            self.send(200, (assets / name).read_bytes(), mime)

        def do_POST(self):
            auth = self.headers.get("Authorization", "")
            if (not self.local() or self.headers.get_all("Origin") != ["http://" + self.headers["Host"]]
                    or self.headers.get("Sec-Fetch-Site", "same-origin") != "same-origin"
                    or not auth.isascii() or not secrets.compare_digest(auth, "Bearer " + wizard.token)):
                return self.send(403)
            if self.path == "/status":
                with wizard.lock:
                    status = wizard.status.copy()
                if status["phase"] == "expired":
                    return self.send(410)
                self.send(200, json.dumps(status).encode())
                if status["phase"] == "done":
                    wizard.finished.set()
                return
            if self.path != "/install":
                return self.send(404)
            sizes = self.headers.get_all("Content-Length", [])
            if ("Transfer-Encoding" in self.headers or self.headers.get_content_type() != "application/json"
                    or len(sizes) != 1 or not re.fullmatch("[0-9]{1,4}", sizes[0]) or int(sizes[0]) > 8192):
                return self.send(400)
            try:
                request = submission(json.loads(self.rfile.read(int(sizes[0])).decode()))
            except (ValueError, RecursionError):
                return self.send(400)
            self.send(wizard.submit(*request))
    return Handler


def run(app, state, args):
    pending = preflight(app, state)
    wizard = Wizard(pending)
    assets = app.DEPLOY / "setup"
    with ThreadingHTTPServer(("127.0.0.1", 0), handler(wizard, assets)) as server:
        url = f"http://127.0.0.1:{server.server_port}/#{wizard.token}"
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            print("Open this private setup link on this computer within 15 minutes:", url, flush=True)
            if not args.no_browser:
                try:
                    webbrowser.open(url)
                except (OSError, webbrowser.Error):
                    print("Open the private link above in a browser.", file=sys.stderr)
            while True:
                request = wizard.wait(timeout=900)
                if request is None:
                    raise app.InstallError("Setup link expired. Run ./octoconv setup again.")
                profiles, credentials = request
                try:
                    address, recovered = install(app, state, args, pending, profiles, credentials, wizard.report)
                except (app.InstallError, subprocess.SubprocessError, OSError, ValueError, KeyError,
                        http.client.HTTPException) as error:
                    print(f"Setup failed: {error}", file=sys.stderr, flush=True)
                    wizard.report("error", failed=wizard.status["phase"])
                    continue
                finally:
                    credentials.clear()
                print("UI  " + address, flush=True)
                wizard.report("done", address=address, recovered=recovered)
                wizard.finished.wait(30)
                return
        finally:
            server.shutdown()
