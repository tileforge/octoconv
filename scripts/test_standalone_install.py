"""Offline checks for the Standalone host command."""

import argparse
from importlib.machinery import SourceFileLoader
from importlib.util import module_from_spec, spec_from_loader
import json
import os
import subprocess
from pathlib import Path
import tarfile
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


def source_model(revision="1" * 40, profiles="ui"):
    data = model(profiles)
    data["services"]["ui"] = {
        "labels": {"io.octoconv.ui-source": "true"},
        "image": "localhost/octoconv-ui:git-" + revision,
        "pull_policy": "never",
    }
    return data


class SourceBuild(unittest.TestCase):
    def test_pair_matches_the_package_lock_and_tested_core(self):
        services = source_model()["services"]
        labels = services["ui"]["labels"]
        labels["io.octoconv.ui-version"] = "v0.5.0"
        with self.assertRaises(app.InstallError):
            app.ui_pair(services)
        labels["io.octoconv.tested-core"] = "a" * 40
        pair = app.ui_pair(services)
        package = {"version": "0.5.0"}
        lock = {**package, "packages": {"": package.copy()}}
        tested = {"revision": "a" * 40}
        app.check_ui_pair(pair, package, lock, tested)
        for data, field in [(package, "version"), (lock, "version"),
                            (lock["packages"][""], "version"), (tested, "revision")]:
            with patch.dict(data, {field: "wrong"}), self.assertRaises(app.InstallError):
                app.check_ui_pair(pair, package, lock, tested)
        old = {"image": services["ui"]["image"], "id": "old"}
        with patch.object(app, "compile_ui") as compile_ui, patch.object(app, "local_ui_matches", return_value=True):
            app.build_ui(services, old)
            compile_ui.assert_called_once_with(old["image"], "1" * 40, pair)

    def test_existing_images_and_no_ui_do_not_build(self):
        for ui in [{}, {"image": "ghcr.io/tileforge/octoconv-ui:v0.4.0"}, {"image": "my-local-ui"}]:
            with patch.object(app.subprocess, "run") as run:
                app.build_ui({"ui": ui})
                run.assert_not_called()

    def test_reject_conflicting_image_unpinned_ref_and_wrong_policy(self):
        for changes in [{"image": "localhost/octoconv-ui:git-main"}, {"image": "example.invalid/custom"},
                        {"pull_policy": "always"}, {"build": {"context": "unexpected"}}]:
            services = source_model()["services"]
            services["ui"].update(changes)
            with self.assertRaises(app.InstallError):
                app.source_revision(services)
        services = source_model()["services"]
        services["ui"]["labels"]["io.octoconv.ui-image-override"] = "set"
        with self.assertRaises(app.InstallError):
            app.source_revision(services)

    def test_build_uses_only_tracked_content_at_the_pin(self):
        real_run = subprocess.run
        contexts = []

        def capture(cmd, **kwargs):
            if cmd[:2] != ["docker", "build"]:
                if cmd[0] == "git":
                    env = kwargs.get("env", os.environ)
                    self.assertNotIn("GIT_DIR", env)
                    self.assertNotIn("GIT_WORK_TREE", env)
                    self.assertNotIn("GIT_OBJECT_DIRECTORY", env)
                    self.assertEqual(env["GIT_ASKPASS"], "preserved-helper")
                return real_run(cmd, **kwargs)
            Path(cmd[cmd.index("--iidfile") + 1]).write_text("sha256:" + "2" * 64)
            self.assertIn("localhost/octoconv-ui:git-" + revision, cmd)
            self.assertIn("org.opencontainers.image.revision=" + revision, cmd)
            self.assertEqual(cmd[-1], "-")
            with tarfile.open(fileobj=kwargs["stdin"]) as archive:
                self.assertEqual(archive.getnames(), ["Dockerfile"])
                contexts.append(archive.extractfile("Dockerfile").read())

        with tempfile.TemporaryDirectory() as work:
            repo = Path(work)
            git = ["git", "-C", work, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"]
            app.output(*git, "init", "-q")
            (repo / "Dockerfile").write_text("FROM scratch")
            app.output(*git, "add", "Dockerfile")
            app.output(*git, "commit", "-q", "--no-gpg-sign", "-m", "test(ui): pin fixture")
            revision = app.output(*git, "rev-parse", "HEAD")
            (repo / "Dockerfile").write_text("changed")
            (repo / ".env").write_text("local-only")
            with patch.object(app, "UI_ORIGIN", repo.as_uri()), patch.object(app.subprocess, "run", side_effect=capture):
                for value in (work, ""):
                    conflict = {"GIT_DIR": str(repo / "wrong"), "GIT_WORK_TREE": str(repo / "wrong-work"),
                                "GIT_OBJECT_DIRECTORY": str(repo / "wrong-objects"), "GIT_ASKPASS": "preserved-helper"}
                    with patch.dict(os.environ, {"OCTOCONV_UI_REPO": value, **conflict}):
                        result = app.build_ui(source_model(revision)["services"])
                        self.assertEqual(result["id"], "sha256:" + "2" * 64)
            self.assertEqual(contexts, [b"FROM scratch"] * 2)


    def test_only_reuse_previous_build_with_matching_image_id_and_pin(self):
        services = source_model()["services"]
        cached = {"image": services["ui"]["image"], "id": "sha256:" + "1" * 64}
        with patch.object(app, "local_ui_matches", return_value=True), patch.object(app, "compile_ui") as build:
            self.assertEqual(app.build_ui(services, cached), cached)
            build.assert_not_called()
            app.build_ui(source_model("2" * 40)["services"], cached)
            build.assert_called_once()
        with patch.object(app, "local_ui_matches", return_value=False), patch.object(app, "compile_ui") as build:
            app.build_ui(services, cached)
            build.assert_called_once()

    def test_retagged_image_stops_rollout(self):
        with tempfile.TemporaryDirectory() as work, patch.object(app, "settings", return_value=source_model()), \
                patch.object(app, "check_project", return_value={}), patch.object(app, "check_idle"), \
                patch.object(app, "build_ui", return_value={"image": "test", "id": "expected"}), \
                patch.object(app, "local_ui_matches", return_value=False), patch.object(app, "compose") as docker:
            args = argparse.Namespace(command="install", profiles=None, timeout=1, ui_source=True)
            with self.assertRaises(app.InstallError):
                app.deploy(args, Path(work) / "state.json")
            self.assertFalse(any(c.args[0] == "up" for c in docker.call_args_list))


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
        self.path = Path(folder.name).resolve()
        self.env = self.path / ".env"
        deploy = patch.object(app, "DEPLOY", self.path)
        deploy.start()
        self.addCleanup(deploy.stop)
        env = patch.dict(os.environ, {}, clear=True)
        env.start()
        self.addCleanup(env.stop)

    @patch.object(app, "read_compose", return_value=json.dumps(model("ui")))
    @patch.object(app, "output", return_value="")
    def test_new_ui_selection_preserves_explicit_overrides_and_previous_deployments(self, *_):
        state = self.path / "state.json"
        args = argparse.Namespace(command="install", profiles="ui,image")
        self.assertTrue(app.prefer_ui_source(args, state))
        for flag in ("COMPOSE_FILE", "COMPOSE_ENV_FILES", "COMPOSE_PATH_SEPARATOR", "OCTOCONV_UI_IMAGE"):
            with patch.dict(os.environ, {flag: "custom"}):
                self.assertFalse(app.prefer_ui_source(args, state))
        args.profiles = None
        self.assertFalse(app.prefer_ui_source(args, state))
        with patch.dict(os.environ, {"COMPOSE_PROFILES": "archive,ui"}):
            self.assertTrue(app.prefer_ui_source(args, state))
        args.profiles = "ui"
        args.command = "update"
        self.assertFalse(app.prefer_ui_source(args, state))
        args.command = "install"
        self.env.write_text("COMPOSE_PROFILES=ui\n")
        self.assertFalse(app.prefer_ui_source(args, state))
        self.env.unlink()
        state.touch()
        self.assertFalse(app.prefer_ui_source(args, state))

    def test_direct_compose_preserves_image_without_settings_file(self):
        args = argparse.Namespace(command="install", profiles=None)
        config = model("ui")
        with patch.dict(os.environ, {"COMPOSE_PROFILES": "ui"}), \
                patch.object(app, "read_compose", return_value=json.dumps(config)):
            for owners, volumes in [(str(self.path), ""), ("", "local_pgdata")]:
                with patch.object(app, "output", side_effect=[owners, volumes]):
                    self.assertFalse(app.prefer_ui_source(args, self.path / "state.json"))
                    self.assertFalse(self.env.exists())

    def test_source_rejects_custom_path_separator_before_writing_settings(self):
        with patch.dict(os.environ, {"COMPOSE_PATH_SEPARATOR": ";"}), \
                patch.object(app, "read_compose", return_value="ui"):
            with self.assertRaisesRegex(app.InstallError, "COMPOSE_PATH_SEPARATOR"):
                app.settings("ui", ui_source=True)
        self.assertFalse(self.env.exists())

    def test_create_private_profile_file_and_reuse(self):
        with patch.object(app, "read_compose", side_effect=["ui\ncad", json.dumps(model("ui,cad"))] * 2):
            app.settings("ui,cad")
            self.assertEqual(self.env.read_text(), "COMPOSE_PROFILES=ui,cad\n")
            self.assertEqual(self.env.stat().st_mode & 0o077, 0)
            app.settings("ui,cad")

    def test_source_install_adds_ui_and_remembers_overlay(self):
        config = json.dumps(source_model(profiles="ui,cad"))
        with patch.object(app, "read_compose", side_effect=["ui\ncad", config] * 2):
            app.settings("cad", ui_source=True)
            self.assertEqual(self.env.read_text(), "COMPOSE_PROFILES=ui,cad\nCOMPOSE_FILE=compose.yaml:ui-source.yaml\n")
            self.assertEqual(self.env.stat().st_mode & 0o077, 0)
            self.assertIsNotNone(app.source_revision(app.settings(None)["services"]))

    def test_source_install_keeps_inherited_profiles_in_sync(self):
        os.environ["COMPOSE_PROFILES"] = "image"
        config = json.dumps(source_model(profiles="ui,image"))
        with patch.object(app, "read_compose", side_effect=["ui\nimage", config]):
            app.settings(None, ui_source=True)
        self.assertEqual(os.environ["COMPOSE_PROFILES"], "ui,image")
        self.assertIn("COMPOSE_PROFILES=ui,image\n", self.env.read_text())

    def test_source_install_preserves_existing_configuration(self):
        original = "COMPOSE_PROFILES=ui\nOCTOCONV_UI_IMAGE=my-local-ui\n"
        self.env.write_text(original)
        with patch.object(app, "read_compose", side_effect=["ui", json.dumps(model("ui"))]):
            with self.assertRaises(app.InstallError):
                app.settings(None, ui_source=True)
        self.assertEqual(self.env.read_text(), original)

    def test_source_install_rejects_conflicting_shell_settings(self):
        for name in ("COMPOSE_FILE", "OCTOCONV_UI_IMAGE"):
            with patch.dict(os.environ, {name: "custom"}), patch.object(app, "read_compose", return_value="ui"):
                with self.assertRaises(app.InstallError):
                    app.settings(None, ui_source=True)
                self.assertFalse(self.env.exists())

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

    def test_search_database_and_password_must_coexist(self):
        current = model()
        current["volumes"].update({
            "search-api": {"name": "local_search-api"},
            "search-token": {"name": "local_search-token"},
            "search-db-secret": {"name": "custom_password"},
            "search-pgdata": {"name": "custom_database"},
        })
        core = ["local_" + key for key in app.PERSISTENT]
        for present, missing in [("custom_password", "custom_database"), ("custom_database", "custom_password")]:
            with patch.object(app, "output", side_effect=["", "\n".join(core + [present])]):
                with self.assertRaisesRegex(app.InstallError, missing):
                    app.check_project(current, updating=True)
        for pair in [[], ["custom_password", "custom_database"]]:
            with patch.object(app, "output", side_effect=["", "\n".join(core + pair)]):
                target = app.check_project(current, updating=True)
                self.assertEqual(set(target["volumes"]), set(app.PERSISTENT))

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
        args = argparse.Namespace(command="update", profiles=None, timeout=1, ui_source=False)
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
                app.deploy(argparse.Namespace(command="update", profiles=None, timeout=1, ui_source=False), Path(work) / "state.json")
            self.assertEqual(docker.call_args_list, [
                call("version"), call("pull", "--policy", "missing", "--ignore-buildable"), call("build")
            ])


if __name__ == "__main__":
    unittest.main()
