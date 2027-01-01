"""Installer tests with no Docker or private registry dependencies."""
import fcntl
import json
from pathlib import Path
import runpy
import tempfile
import unittest
from types import SimpleNamespace
from unittest.mock import Mock, patch

root = Path(__file__).resolve().parents[1]
host = SimpleNamespace(**runpy.run_path(str(root / "scripts/standalone_workers.py")))
pin = "aa1e95fbf71811f51f03c56a2c8c0bb48443b71c"
item = dict(profile="image", target="git-"+pin[:12], current="", action="install", roles=1)
raw = b"# Keep this\r\nCOMPOSE_PROFILES=ui,document # test\r\nUI_PORT=8123\r\n"


class WorkerManagement(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.folder = Path(tmp.name)
        self.lock = self.folder / "install.lock"
        self.settings = self.folder / ".env"
        self.settings.write_bytes(raw)
        self.app = Mock(DEPLOY=self.folder)
        self.app.workers.return_value = []
        self.app.read_compose.return_value = "ok"
        self.old = {}
        self.packages = [item]
        self.catalog = Mock(return_value=(self.packages, self.old, raw))
        self.wait = Mock()
        self.images = Mock(return_value={"image": (True, "sha256:" + "c"*64, item["target"])})
        self.mocks = patch.dict(host.apply.__globals__, catalog=self.catalog, wait_ready=self.wait,
                                containers=self.images)
        self.mocks.start()
        self.addCleanup(self.mocks.stop)

    def run_install(self):
        return host.apply(self.app, self.lock, self.packages[0], 1, Mock())

    def test_only_allow_confirmed_pins(self):
        command = dict(item, id="1"*36)
        self.assertEqual(host.choose(command, [item]), item)
        for change in [dict(profile="../image"), dict(profile="--help"), dict(action="remove"), dict(target="latest")]:
            self.assertIsNone(host.choose({**command, **change}, [item]))
        service = {"profiles": ["image"], "entrypoint": ["/bin/sh", "/launcher", "worker"],
                   "environment": {"OCTOCONV_WORKER_VERSION": item["target"]},
                   "build": {"context": "https://github.com/tileforge/octoconv-worker-image.git#"+pin}}
        self.assertEqual(host.target_version({"image": service}, "image"), item["target"])
        for context in ["example.org/worker#"+pin, "https://github.com/tileforge/octoconv-worker-image.git#main"]:
            service["build"]["context"] = context
            with self.assertRaises(ValueError):
                host.target_version({"image":service}, "image")

    def test_disabled_profiles_use_their_family_build_in_catalog(self):
        services = {"core": {"environment": {"WORKER_PROFILES": "ui,document"}}}
        for name, roles in host.ROLES.items():
            family = "cad" if name == "caddraw-diff" else name.split("-")[0]
            for role in roles:
                services[role] = {
                    "profiles": [] if name == "archive" else [name],
                    "entrypoint": ["/bin/sh", "/launcher", "worker"],
                    "environment": {"OCTOCONV_WORKER_VERSION": item["target"]},
                    "build": {"context": f"https://github.com/tileforge/octoconv-worker-{family}.git#{pin}"},
                }
        for name, binary in host.AV_SERVICES.items():
            services[name] = {**services["antivirus"], "entrypoint": [binary]}
        self.assertEqual(host.target_version(services, "antivirus"), item["target"])
        services["antivirus-daemon"]["entrypoint"] = ["/bin/sh"]
        with self.assertRaises(ValueError):
            host.target_version(services, "antivirus")
        services["antivirus-daemon"]["entrypoint"] = [host.AV_SERVICES["antivirus-daemon"]]
        self.app.read_compose.return_value = json.dumps({"services": services})
        entries, _, _ = host.catalog(self.app)
        self.assertEqual(len(entries), len(host.ROLES))
        for profile in ("av-storyboard", "av-optimize", "cad-fingerprint"):
            with self.subTest(profile=profile):
                entry = next(e for e in entries if e["profile"] == profile)
                self.assertEqual(entry, dict(item, profile=profile))
                build = services[profile]["build"]
                with patch.dict(build, context=f"https://github.com/tileforge/octoconv-worker-{profile}.git#{pin}"):
                    self.app.read_compose.return_value = json.dumps({"services": services})
                    with self.assertRaises(ValueError):
                        host.catalog(self.app)

    def test_install_preserves_all_other_settings(self):
        self.assertEqual(self.run_install(), "done")
        self.assertEqual(self.settings.read_bytes(), raw.replace(b"ui,document", b"ui,document,image"))
        self.assertEqual(self.settings.stat().st_mode & 0o777, 0o600)
        self.wait.assert_called_once()
        self.assertEqual(host.profile_settings(self.settings.read_bytes()), ["ui","document","image"])
        self.assertEqual(len(host.ROLES["cad"]), 4)

    def test_ambiguous_or_changed_configuration(self):
        for value in [raw+raw, b"COMPOSE_PROFILES=ui,untrusted", b'COMPOSE_PROFILES="ui"']:
            with self.assertRaises(ValueError):
                host.profile_settings(value)
        self.catalog.side_effect = [(self.packages, {}, raw), (self.packages, {}, b"changed")]
        self.assertEqual(self.run_install(), "changed")
        self.assertEqual(self.settings.read_bytes(), raw)
        self.assertEqual(self.app.compose.call_count, 1)

    def test_lock_and_busy_worker_prevent_changes(self):
        with self.lock.open("w") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            self.assertEqual(self.run_install(), "busy")
        self.app.workers.return_value = [dict(role="image", active_attempts=1, dispatch="enabled")]
        self.assertEqual(self.run_install(), "busy")
        self.app.compose.assert_not_called()

    def test_hold_is_released_only_after_fresh_sessions_and_image_check(self):
        events = []
        def access(*args):
            events.append(args[-1])
            return "ok"
        self.app.read_compose.side_effect = access
        self.wait.side_effect = lambda *args: events.append("ready")
        def running(app):
            events.append("verified")
            return {"image": (True, "sha256:" + "c"*64, item["target"])}
        self.images.side_effect = running
        self.assertEqual(self.run_install(), "done")
        self.assertEqual(events, ["close", "ready", "verified", "open"])

    def test_incomplete_cad_approval_reverts_the_selection_without_requiring_all_identities(self):
        self.packages[0] = dict(item, profile="cad", roles=4)
        def configure(app):
            if b",cad" in self.settings.read_bytes():
                raise ValueError("only one of four roles approved")
        with patch.dict(host.apply.__globals__, configure=configure):
            self.assertEqual(self.run_install(), "restored")
        self.assertEqual(self.settings.read_bytes(), raw)
        self.app.read_compose.assert_not_called()
        self.wait.assert_not_called()

    def test_lost_release_acknowledgment_does_not_replace_a_live_worker(self):
        self.app.read_compose.side_effect = ["ok", ValueError("lost response")]
        self.assertEqual(self.run_install(), "recovery")
        self.assertIn(b",image", self.settings.read_bytes())
        self.assertNotIn("stop", [call.args[0] for call in self.app.compose.call_args_list])

    def test_failed_install_restores_settings(self):
        self.wait.side_effect = ValueError("no new session")
        self.assertEqual(self.run_install(), "restored")
        self.assertEqual(self.settings.read_bytes(), raw)
        self.app.compose.assert_any_call("stop", "image")

    def test_busy_after_build_prevents_replacement(self):
        self.packages[0] = dict(item,action="update",current="git-230e92699523")
        self.app.read_compose.return_value = "busy"
        self.assertEqual(self.run_install(), "busy")
        self.assertEqual(self.app.compose.call_count, 1)

    def test_failed_update_checks_the_previous_image(self):
        self.packages[0] = dict(item,action="update",current="git-230e92699523")
        self.old["image"] = (True, "sha256:"+"f"*64, "git-230e92699523")
        self.wait.side_effect = [ValueError("not ready"), None]
        self.images.return_value = self.old
        restore = Mock()
        with patch.dict(host.apply.__globals__, restore_images=restore):
            self.assertEqual(self.run_install(), "restored")
        restore.assert_called_once_with(self.app, self.old, ["image"])
        self.assertEqual(self.wait.call_count, 2)
        self.assertEqual(self.settings.read_bytes(), raw)

    def test_preexisting_heartbeat_is_not_a_success(self):
        response = dict(role="image", dispatch="disabled", sessions=[
            dict(state="ready", last_heartbeat_at="just now", session_id="before")])
        self.app.workers.return_value = [response]
        original = runpy.run_path(str(root / "scripts/standalone_workers.py"))["wait_ready"]
        with self.assertRaises(ValueError):
            original(self.app, ["image"], {"image":response}, 0)
        original(self.app, ["image"], {}, 0)
        self.app.workers.return_value.append(dict(role="image-render", dispatch="revoked", sessions=[]))
        original(self.app, ["image", "image-render"], {}, 0, rollback=True)
        with self.assertRaises(ValueError):
            original(self.app, ["image", "image-render"], {}, 0)


if __name__ == "__main__":
    unittest.main()
