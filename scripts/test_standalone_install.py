"""Offline checks for the Standalone host command."""

import argparse
from importlib.machinery import SourceFileLoader
from importlib.util import module_from_spec, spec_from_loader
import json
import os
import subprocess
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch, call

command = Path(__file__).resolve().parents[1] / "octoconv"
loader = SourceFileLoader("installer", str(command))
app = module_from_spec(spec_from_loader(loader.name, loader))
loader.exec_module(app)


def model(profiles=""):
    services = {name: {} for name in ("bootstrap", "configure", "renew", "postgres", "storage")}
    services["core"] = {"environment": {"WORKER_PROFILES": profiles}}
    services["archive"] = {"entrypoint": ["/bin/sh", "/launcher", "worker", "ARCHIVE"]}
    return {"name": "local", "services": services,
            "volumes": {v: {"name": f"local_{v}"} for v in app.PERSISTENT}}


class Bootstrap(unittest.TestCase):
    def test_bad_download_never_executes_partial_script(self):
        for doc in ("README.md", "deploy/standalone/README.md"):
            line = next(line for line in (command.parent / doc).read_text().splitlines()
                        if "raw.githubusercontent.com/tileforge/octoconv/main/octoconv" in line)
            with tempfile.TemporaryDirectory() as work:
                curl = Path(work) / "curl"
                for fake in ("exit 22", "echo 'open(\"ran\", \"w\")'; exit 18", "exit 0"):
                    curl.write_text("#!/bin/sh\n" + fake + "\n")
                    curl.chmod(0o700)
                    result = subprocess.run(["sh", "-c", line], cwd=work,
                                            env={**os.environ, "PATH": work + ":" + os.environ["PATH"]})
                    self.assertNotEqual(result.returncode, 0)
                    self.assertFalse((Path(work) / "ran").exists())


class Settings(unittest.TestCase):
    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.path = Path(folder.name)
        self.env = self.path / ".env"
        deploy = patch.object(app, "DEPLOY", self.path)
        deploy.start()
        self.addCleanup(deploy.stop)
        env = patch.dict(os.environ, {}, clear=True)
        env.start()
        self.addCleanup(env.stop)

    def test_create_private_profile_file_and_reuse(self):
        with patch.object(app, "read_compose", side_effect=["ui\ncad", json.dumps(model("ui,cad"))] * 2):
            app.settings("ui,cad")
            self.assertEqual(self.env.read_text(), "COMPOSE_PROFILES=ui,cad\n")
            self.assertEqual(self.env.stat().st_mode & 0o077, 0)
            app.settings("ui,cad")

    def test_never_replace_local_settings(self):
        original = "COMPOSE_PROFILES=cad\nAPI_PORT=23456\n"
        self.env.write_text(original)
        with patch.object(app, "read_compose", side_effect=["ui\ncad", json.dumps(model("cad"))]):
            with self.assertRaises(app.InstallError):
                app.settings("ui")
        self.assertEqual(self.env.read_text(), original)

    def test_invalid_profiles_never_reach_env(self):
        for value in ["nope", "ui\nOTHER=1", "cad,", "ui,$(echo bad)"]:
            with patch.object(app, "read_compose", return_value="cad\nui"):
                with self.assertRaises(app.InstallError):
                    app.settings(value)
        self.assertFalse(self.env.exists())

    def test_reject_partial_or_missing_installation(self):
        for volumes, update in [("local_pgdata", False), ("", True)]:
            with patch.object(app, "output", side_effect=["", volumes]):
                with self.assertRaises(app.InstallError):
                    app.check_project(model(), updating=update)

    def test_missing_existing_remote_grants_stop_update(self):
        remote = model()
        remote["volumes"]["invitations"] = {"name": "local_invitations"}
        volumes = "\n".join("local_" + key for key in app.PERSISTENT)
        with patch.object(app, "output", side_effect=["", volumes]):
            with self.assertRaisesRegex(app.InstallError, "local_invitations"):
                app.check_project(remote, updating=True)

    def test_existing_volume_cannot_be_substituted_even_on_retry(self):
        state = self.path / "octoconv-deploy.json"
        current = model()
        changed = model()
        changed["volumes"]["objects"]["name"] = "other_existing_objects"
        volumes = "\n".join(["other_existing_objects"] + ["local_" + k for k in app.PERSISTENT])
        args = argparse.Namespace(command="update", profiles=None, timeout=1)
        with patch.object(app, "settings", side_effect=[current, changed, changed]), \
                patch.object(app, "check_idle"), patch.object(app, "update_checkout") as update, \
                patch.object(app, "compose") as docker, \
                patch.object(app, "output", side_effect=["", volumes, "", ""]):
            for _ in range(2):
                with self.assertRaisesRegex(app.InstallError, "Volume name changed for objects"):
                    app.deploy(args, state)
            update.assert_called_once()
            self.assertEqual(docker.call_args_list, [call("version")] * 2)
        self.assertEqual(json.loads(state.read_text())["volumes"]["objects"], "local_objects")

    def test_remember_project_and_allow_new_volumes(self):
        previous = {"project": "local", "volumes": {k: "local_" + k for k in app.PERSISTENT}}
        current = model()
        current["volumes"]["invitations"] = {"name": "local_invitations"}
        with patch.object(app, "output", side_effect=["", "\n".join(previous["volumes"].values()), ""]):
            target = app.check_project(current, updating=True, previous=previous)
            self.assertIn("invitations", target["volumes"])
            current["name"] = "other"
            with self.assertRaisesRegex(app.InstallError, "project name changed"):
                app.check_project(current, updating=True, previous=previous)

    def test_do_not_take_over_a_different_checkout(self):
        with patch.object(app, "output", return_value="/other/deploy/standalone"):
            with self.assertRaises(app.InstallError):
                app.check_project(model(), updating=False)


class Upgrades(unittest.TestCase):
    def test_reject_dirty_detached_or_tracked_settings(self):
        for replies in [[""], ["feature"], ["main", " M README.md"], ["main", "", "sha", ".env"]]:
            with patch.object(app, "output", side_effect=replies), patch.object(app.subprocess, "run") as git:
                with self.assertRaises(app.InstallError):
                    app.update_checkout()
                self.assertFalse(any("merge" in c.args[0] for c in git.call_args_list))

    def test_reject_divergent_branch(self):
        with patch.object(app, "output", side_effect=["main", "", "sha", ""]), \
                patch.object(app.subprocess, "run") as git:
            git.return_value.returncode = 1
            with self.assertRaises(app.InstallError):
                app.update_checkout()
            self.assertFalse(any("merge" in c.args[0] for c in git.call_args_list))

    def test_active_attempts_block_update(self):
        with patch.object(app, "read_compose", return_value="core"), \
                patch.object(app, "workers", return_value=[{"active_attempts": 1}]):
            with self.assertRaises(app.InstallError):
                app.check_idle()

    def test_inherited_entrypoint_and_required_archive(self):
        services = model()["services"]
        services["storage"]["entrypoint"] = None
        with patch.object(app, "workers", return_value=[]):
            with self.assertRaisesRegex(app.InstallError, "No ready session for archive"):
                app.wait_workers(services, 0)
            services["archive"]["entrypoint"] = None
            with self.assertRaisesRegex(app.InstallError, "Cannot identify"):
                app.wait_workers(services, 0)

    def test_worker_readiness_preserves_pause(self):
        def snapshot(beat):
            return [{"role": "archive", "dispatch": "disabled",
                     "sessions": [{"session_id": "id", "state": "ready", "last_heartbeat_at": beat}]},
                    {"role": "remote", "sessions": [], "dispatch": "enabled"}]

        with patch.object(app, "workers", side_effect=[snapshot("old"), snapshot("fresh")]):
            app.wait_workers(model()["services"], 1)
        with patch.object(app, "workers", return_value=snapshot("old")):
            with self.assertRaisesRegex(app.InstallError, "archive"):
                app.wait_workers(model()["services"], 0)
        with patch.object(app, "workers", return_value=[]):
            with self.assertRaisesRegex(app.InstallError, "archive"):
                app.wait_workers(model()["services"], 0)

    def test_failed_build_does_not_replace_containers(self):
        with tempfile.TemporaryDirectory() as work, \
                patch.object(app, "settings", return_value=model()), patch.object(app, "check_project", return_value={}), \
                patch.object(app, "update_checkout"), patch.object(app, "check_idle"), \
                patch.object(app, "compose", side_effect=[None, None, OSError("build failed")]) as docker:
            with self.assertRaises(OSError):
                app.deploy(argparse.Namespace(command="update", profiles=None, timeout=1), Path(work) / "state.json")
            self.assertEqual(docker.call_args_list, [
                call("version"), call("pull", "--policy", "missing", "--ignore-buildable"), call("build")
            ])


if __name__ == "__main__":
    unittest.main()
