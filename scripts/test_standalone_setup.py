"""Local wizard tests. No Docker daemon or repository credentials required."""
import argparse
import http.client
import json
import os
from pathlib import Path
import runpy
import tempfile
import threading
from types import SimpleNamespace
import unittest
from unittest.mock import Mock, patch
import uuid

ROOT = Path(__file__).resolve().parents[1]
setup = SimpleNamespace(**runpy.run_path(str(ROOT / "scripts/standalone_setup.py")))
installer = SimpleNamespace(**runpy.run_path(str(ROOT / "octoconv")))

VALID = {"login": "work.admin", "password": "a long test-only phrase", "profiles": ["image", "image-render"]}


class HandlerTests(unittest.TestCase):
    def setUp(self):
        self.wizard = setup.Wizard({})
        handler = setup.handler(self.wizard, installer.DEPLOY / "setup")
        self.server = setup.ThreadingHTTPServer(("127.0.0.1", 0), handler)
        self.addCleanup(self.server.server_close)
        threading.Thread(target=self.server.serve_forever, args=(0.01,), daemon=True).start()
        self.addCleanup(self.server.shutdown)
        self.address = "127.0.0.1:" + str(self.server.server_port)

    def request(self, path="/install", method="POST", data=None, **headers):
        conn = http.client.HTTPConnection(self.address, timeout=3)
        try:
            defaults = {"Origin": "http://" + self.address, "Content-Type": "application/json",
                        "Authorization": "Bearer " + self.wizard.token}
            conn.request(method, path, json.dumps(data if data is not None else VALID), {**defaults, **headers})
            response = conn.getresponse()
            return response.status, response.headers, response.read()
        finally:
            conn.close()

    def test_static_assets_do_not_disclose_setup_credentials(self):
        for path in setup.ASSETS:
            code, headers, data = self.request(path, "GET", Authorization="")
            self.assertEqual(code, 200)
            self.assertEqual(headers["Cache-Control"], "no-store")
            self.assertIn("frame-ancestors 'none'", headers["Content-Security-Policy"])
            self.assertNotIn(self.wizard.token.encode(), data)
        self.assertEqual(self.request("/../.env", "GET")[0], 404)
        self.assertEqual(self.request("/status", "GET")[0], 404)

    def test_reject_foreign_pages_invalid_or_missing_session(self):
        for header in [{"Host": "foreign.example"}, {"Origin": "http://localhost:8080"}, {"Origin": "null"},
                       {"Sec-Fetch-Site": "cross-site"}, {"Authorization": ""}, {"Authorization": "Bearer bad"}]:
            with self.subTest(header=header):
                self.assertEqual(self.request(**header)[0], 403)
                self.assertEqual(self.request("/status", **header)[0], 403)
        self.assertIsNone(self.wizard.request)

    def test_only_known_inputs_are_accepted(self):
        for invalid in [dict(login="ab"), dict(password="too short"), dict(password=" " * 30),
                        dict(password="я" * 257), dict(login="../user"), dict(profiles=["--build"]),
                        dict(profiles=["ui"]), dict(profiles=[{}]), dict(profiles="image"),
                        dict(origin="http://example.org"), dict(password="x" * 9000)]:
            with self.subTest(fields=list(invalid)):
                self.assertEqual(self.request(data={**VALID, **invalid})[0], 400)
        self.assertEqual(self.request(**{"Content-Type": "text/plain"})[0], 400)
        self.assertIsNone(self.wizard.request)

    def test_expiry_closes_admission_before_server_shutdown(self):
        self.assertIsNone(self.wizard.wait(0))
        self.assertEqual(self.request()[0], 410)
        self.assertEqual(self.request("/status")[0], 410)
        self.assertIsNone(self.wizard.request)

    def test_one_install_retry_and_completion(self):
        self.assertEqual(self.request()[0], 202)
        self.assertEqual(self.request()[0], 409)
        self.assertEqual(self.wizard.wait(0)[1]["login"], VALID["login"])
        self.wizard.report("error", failed="images")
        self.assertEqual(self.request(data=dict(VALID, profiles=["cad"]))[0], 409)
        self.assertEqual(self.request()[0], 202)
        self.wizard.report("done", address="http://127.0.0.1:8080")
        self.assertEqual(self.request()[0], 409)
        code, _, body = self.request("/status")
        self.assertEqual(code, 200)
        self.assertEqual(set(json.loads(body)), {"phase", "profiles", "address"})
        self.assertTrue(self.wizard.finished.wait(1))


class InstallationTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.app = SimpleNamespace(DEPLOY=self.root, InstallError=installer.InstallError, UI_COMPOSE=installer.UI_COMPOSE,
                                   read_compose=Mock(return_value=json.dumps({"name":"lab", "volumes":{"pgdata":{"name":"lab_pgdata"}}})),
                                   output=Mock(return_value=""), save_target=installer.save_target,
                                   deploy=Mock(return_value="127.0.0.1:8080"))
        self.state = self.root / "install.json"
        self.args = argparse.Namespace(command="setup", timeout=240)
        self.env = self.root / ".env"
        env = patch.dict(os.environ, {}, clear=True)
        env.start()
        self.addCleanup(env.stop)

    def start(self):
        return setup.preflight(self.app, self.state)

    def launch(self, pending):
        return setup.install(self.app, self.state, self.args, pending, VALID["profiles"],
                             {k: VALID[k] for k in ("login", "password")}, Mock())

    def test_keep_existing_deployment_intact(self):
        for path in (self.state, self.env, self.state.with_suffix(".restore")):
            path.write_text("preserve")
            with self.assertRaises(installer.InstallError):
                self.start()
            self.assertEqual(path.read_text(), "preserve")
            path.unlink()
        for result in (["running"], ["", "known-volume"], ["", "", "lab_pgdata"]):
            self.app.output.side_effect = result
            with self.assertRaises(installer.InstallError):
                self.start()
        self.assertFalse(self.env.exists())

    def test_reject_shell_overrides(self):
        for name in ["COMPOSE_FILE", "COMPOSE_PROFILES", "OPERATOR_CLIENT_IDS", "WORKSPACE_ORIGIN", "OCTOCONV_UI_IMAGE"]:
            with patch.dict(os.environ, {name:"wrong"}), self.assertRaises(installer.InstallError):
                self.start()

    def test_retry_preserves_operator_and_only_sends_password_on_stdin(self):
        pending = self.start()
        self.app.deploy.side_effect = installer.InstallError("build failed")
        with self.assertRaises(installer.InstallError):
            self.launch(pending)
        saved = self.env.read_text()
        self.assertEqual(self.env.stat().st_mode & 0o777, 0o600)
        self.assertNotIn(VALID["password"], saved + self.state.with_suffix(".setup").read_text())
        self.assertIn("COMPOSE_PROFILES=ui,image,image-render", saved)
        self.assertIn("COMPOSE_FILE=compose.yaml:ui-source.yaml:accounts.yaml", saved)
        self.assertIn(str(uuid.UUID(pending["operator"])), saved)
        self.app.deploy.side_effect = None
        with patch.object(setup.http.client, "HTTPConnection") as health, patch.object(setup.subprocess, "run") as run:
            response = health.return_value.getresponse.return_value
            response.status = 200
            response.read.return_value = b'{"status":"ok","postgres":"ok","redis":"ok","s3":"ok"}'
            run.return_value.stdout = b""
            self.assertEqual(self.launch(self.start()), ("http://127.0.0.1:8080", False))
            self.assertEqual(run.call_args.args[0][-1], "init-admin")
            self.assertNotIn(VALID["password"], str(run.call_args.args))
            self.assertEqual(json.loads(run.call_args.kwargs["input"])["password"], VALID["password"])
        self.assertEqual(self.env.read_text(), saved)
        self.assertFalse(self.state.with_suffix(".setup").exists())

    def test_resume_after_database_commit_does_not_reset_the_password(self):
        pending = self.start()
        with patch.object(setup.http.client, "HTTPConnection") as health, patch.object(setup.subprocess, "run") as run:
            health.return_value.getresponse.return_value.status = 200
            health.return_value.getresponse.return_value.read.return_value = b'{"status":"ok","postgres":"ok","redis":"ok","s3":"ok"}'
            run.side_effect = OSError("connection lost")
            with self.assertRaises(OSError):
                self.launch(pending)
            self.state.write_text("{}")
            run.side_effect = None
            run.return_value.stdout = b"already-created\n"
            self.assertEqual(self.launch(self.start()), ("http://127.0.0.1:8080", True))
            self.assertEqual(json.loads(run.call_args.kwargs["input"])["resume_id"], pending["operator"])
            self.assertFalse(self.state.with_suffix(".setup").exists())

    def test_failed_health_check_blocks_account_creation(self):
        with patch.object(setup.http.client, "HTTPConnection") as health, patch.object(setup.subprocess, "run") as run:
            health.return_value.getresponse.return_value.status = 503
            with self.assertRaises(ValueError):
                self.launch(self.start())
            run.assert_not_called()
        self.env.write_text("changed")
        with self.assertRaises(installer.InstallError):
            self.start()

    def test_only_fingerprint_selection_adds_the_search_stack(self):
        pending = dict(operator=str(uuid.uuid4()), profiles=["cad"])
        self.assertNotIn("search.yaml", setup.config(installer, pending))
        pending["profiles"] = ["cad-fingerprint"]
        text = setup.config(installer, pending)
        self.assertIn("COMPOSE_PROFILES=ui,cad-fingerprint\n", text)
        self.assertIn("COMPOSE_FILE=compose.yaml:ui-source.yaml:accounts.yaml:search.yaml\n", text)

    def test_selection_covers_the_shipped_profiles(self):
        import re
        profiles = set(re.findall(r"profiles: \[([a-z-]+)\]", (installer.DEPLOY / "compose.yaml").read_text()))
        self.assertEqual(profiles - {"ui"}, setup.PROFILES)
        for profile in setup.PROFILES:
            self.assertIn("'" + profile + "'", (installer.DEPLOY / "setup/setup.js").read_text())


if __name__ == "__main__":
    unittest.main()
