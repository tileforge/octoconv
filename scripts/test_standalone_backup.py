"""Exercise backup validation, restart and empty-target rules without Docker."""

import argparse
import gzip
import io
import json
from pathlib import Path
import shutil
import signal
import subprocess
import tarfile
import tempfile
import unittest
from unittest.mock import patch, call

import standalone_backup as app


def metadata():
    model = (app.ROOT / "deploy/standalone/compose.yaml").read_text().split("\nvolumes:\n")[-1]
    keys = sorted(line.strip()[:-1] for line in model.splitlines() if line.endswith(":") and line.strip()[:-1] not in app.install.REGENERATED)
    return dict(version=1, project="example", volumes=keys, settings={"API_PORT": "8000"},
                files=["compose.yaml"], architecture="amd64", revision="b" * 40)


def fixture(meta, missing=None, *, workers=()):
    target = io.BytesIO()
    with tarfile.open(fileobj=target, mode="w:gz") as archive:
        def add(name, payload=b"test", kind=tarfile.REGTYPE, link=""):
            if name == missing:
                return
            entry = tarfile.TarInfo(name)
            entry.type, entry.linkname = kind, link
            if entry.isreg():
                entry.size = len(payload)
            archive.addfile(entry, io.BytesIO(payload))
        add("manifest.json", json.dumps(meta).encode())
        for key in meta["volumes"]:
            add(key, kind=tarfile.DIRTYPE)
        for path in ("authority/initialized", "authority/authority.pem", "api-secret/salt",
                     "db-secret/password", "object-secret/password", "pgdata/18/docker/PG_VERSION",
                     "objects/.minio.sys/format.json", "tls-core/archive.id", "tls-archive/worker.id", "tls-archive/manifest.json"):
            add(path)
        generation = "4bdf67c5-2443-485e-ab6e-e3fa66d31201"
        for worker in workers:
            add(f"tls-core/{worker}.id")
            add(f"tls-{worker}/worker.id")
            add(f"tls-{worker}/manifest.json")
        for role in ("tls-core", "tls-archive", "tls-storage", *("tls-" + w for w in workers)):
            add(role + "/current", kind=tarfile.SYMTYPE, link=generation)
            add(role + "/ca.crt")
            add(role + "/" + generation + "/private.key")
            add(role + "/" + generation + "/public.crt")
    target.seek(0)
    return target


class Archive(unittest.TestCase):
    def test_validation_and_streamed_restore(self):
        target = io.BytesIO()
        meta = metadata()
        with tarfile.open(fileobj=target, mode="w|") as writer:
            found, count, total = app.read_snapshot(fixture(meta), writer, meta)
        self.assertEqual((found, count, total), (meta, 19, 76))
        with tarfile.open(fileobj=io.BytesIO(target.getvalue())) as archive:
            self.assertNotIn("manifest.json", archive.getnames())
            self.assertTrue(archive.getmember("tls-core/current").issym())

    def test_antivirus_backups_omit_cache_and_socket_but_keep_identity(self):
        meta = metadata()
        meta["settings"]["COMPOSE_PROFILES"] = "ui,antivirus"
        app.validate_meta(meta)
        for key in ("antivirus-db", "antivirus-socket"):
            with self.assertRaises(app.Error):
                app.validate_meta(dict(meta, volumes=sorted(meta["volumes"] + [key])))
        meta["volumes"].remove("tls-antivirus")
        with self.assertRaises(app.Error):
            app.validate_meta(meta)
        meta["settings"]["COMPOSE_PROFILES"] = "ui,imagepdf"
        app.validate_meta(meta)

    def test_search_index_is_disposable_but_enabled_worker_identity_is_required(self):
        meta = metadata()
        meta["settings"]["COMPOSE_PROFILES"] = "ui,cad-fingerprint"
        workers = ("cad-fingerprint",)
        self.assertEqual(app.read_snapshot(fixture(meta, workers=workers))[0], meta)
        for key in ("search-token", "search-db-secret", "search-pgdata"):
            self.assertIn(key, app.install.REGENERATED)
        with self.assertRaises(app.Error):
            app.read_snapshot(fixture(meta))
        meta["volumes"].remove("tls-cad-fingerprint")
        with self.assertRaises(app.Error):
            app.validate_meta(meta)
        meta["settings"]["COMPOSE_PROFILES"] = "ui,cad"
        app.validate_meta(meta)

    def test_reject_empty_enabled_antivirus_identity(self):
        meta = metadata()
        meta["settings"]["COMPOSE_PROFILES"] = "ui,antivirus"
        with self.assertRaises(app.Error):
            app.read_snapshot(fixture(meta))

    def test_av_optimize_identity_required_only_when_enabled(self):
        meta = metadata()
        meta["settings"]["COMPOSE_PROFILES"] = "ui,av-optimize"
        workers = ("av-optimize",)
        self.assertEqual(app.read_snapshot(fixture(meta, workers=workers))[0], meta)
        with self.assertRaises(app.Error):
            app.read_snapshot(fixture(meta, "tls-av-optimize/manifest.json", workers=workers))
        with self.assertRaises(app.Error):
            app.read_snapshot(fixture(meta))
        meta["volumes"].remove("tls-av-optimize")
        with self.assertRaises(app.Error):
            app.validate_meta(meta)
        meta["settings"]["COMPOSE_PROFILES"] = "ui"
        meta["volumes"].remove("tls-image-optimize")
        meta["volumes"].remove("tls-document-optimize")
        self.assertEqual(app.read_snapshot(fixture(meta))[0], meta)

    def test_volume_list_is_sorted_unique_and_complete(self):
        meta = metadata()
        keys = meta["volumes"]
        for volumes in (keys[::-1], sorted(keys + ["tls-av-optimize"]), sorted(keys + ["other"]),
                        sorted(keys + ["tls-enroll"]), sorted(keys + ["invitations"]), keys + [[]]):
            with self.subTest(volumes=volumes), self.assertRaises(app.Error):
                app.validate_meta(dict(meta, volumes=volumes))

    def test_before_ui_trust_volume(self):
        meta = metadata()
        meta["volumes"].remove("ui-ca")
        app.validate_meta(meta)

    def test_missing_identity_or_truncated_trailer(self):
        meta = metadata()
        for missing in ("authority/authority.pem", "tls-core/current", "tls-archive/worker.id"):
            with self.assertRaises(app.Error):
                app.read_snapshot(fixture(meta, missing))
        with self.assertRaises((EOFError, gzip.BadGzipFile)):
            app.read_snapshot(io.BytesIO(fixture(meta).getvalue()[:-6]))

    def test_reject_paths_devices_and_unsafe_links(self):
        for name, kind, link in (
            ("/pgdata", tarfile.DIRTYPE, ""), ("pgdata/../x", tarfile.REGTYPE, ""),
            ("objects/pipe", tarfile.FIFOTYPE, ""), ("pgdata/ln", tarfile.LNKTYPE, "other"),
            ("tls-core/current", tarfile.SYMTYPE, "../../etc"), ("objects/current", tarfile.SYMTYPE, "a" * 36),
        ):
            entry = tarfile.TarInfo(name)
            entry.type, entry.linkname = kind, link
            with self.subTest(name=name), self.assertRaises(app.Error):
                app.check_member(entry, metadata()["volumes"])

    def test_reject_arbitrary_config_and_partial_volume_sets(self):
        for changes in (dict(files=["other.yml"]), dict(settings={"COMPOSE_PATH_SEPARATOR": ";"}),
                        dict(settings={"API_PORT": "9000\nEXTRA=yes"}), dict(project="../"),
                        dict(volumes=metadata()["volumes"][1:]), dict(files=app.FILES)):
            with self.assertRaises(app.Error):
                app.validate_meta({**metadata(), **changes})

    def test_diagnostics_remain_host_local(self):
        for files in (["compose.yaml"], app.FILES):
            self.assertEqual(app.backup_files([*files, "sentry.yaml"]), files)
            self.assertEqual(app.backup_files([*files, "notifications.yaml", "sentry.yaml"]), files)
            self.assertEqual(app.backup_files([*files, "accounts.yaml"]), files)
            self.assertEqual(app.backup_files([*files, "search.yaml"]), files)
        self.assertNotIn("WORKSPACE_ORIGIN", app.ENV_KEYS)
        self.assertNotIn("SENTRY_DSN", app.ENV_KEYS)
        self.assertFalse(any(k.startswith("NOTIFICATION_WEBHOOK_") for k in app.ENV_KEYS))
        with self.assertRaises(app.Error):
            app.settings_text(dict(files=app.backup_files(["compose.yaml", "custom.yaml"]),
                                   settings={}), "test")

    def test_remote_config_and_dormant_identities(self):
        meta = metadata()
        meta["volumes"] = sorted(meta["volumes"] + list(app.REMOTE))
        app.validate_meta(meta)
        meta["files"] = app.FILES
        app.validate_meta(meta)
        self.assertIn("COMPOSE_FILE=compose.yaml:remote.yaml:ui-source.yaml", app.settings_text(meta, "new"))

    @unittest.skipUnless(shutil.which("age") and shutil.which("age-keygen"), "age tools not installed")
    def test_age_wrong_identity_and_corrupt_payload(self):
        with tempfile.TemporaryDirectory() as tmp:
            identity, other = [Path(tmp) / name for name in ("identity", "other")]
            for key in (identity, other):
                subprocess.run(["age-keygen", "-o", key], check=True, stderr=subprocess.DEVNULL)
            recipients = Path(tmp) / "recipients"
            recipients.write_bytes(subprocess.check_output(["age-keygen", "-y", identity]))
            encrypted = subprocess.check_output(["age", "-e", "-R", recipients], input=fixture(metadata()).read())
            with tempfile.TemporaryFile() as file:
                file.write(encrypted)
                file.flush()
                self.assertEqual(app.decrypt(file, identity)[1], 19)
                with self.assertRaises((app.Error, tarfile.TarError, EOFError)):
                    app.decrypt(file, other)
                file.truncate(len(encrypted) - 1)
                with self.assertRaises((app.Error, tarfile.TarError, EOFError)):
                    app.decrypt(file, identity)


class Safeguards(unittest.TestCase):
    services = {s: s for s in ("postgres", "storage", "redis", "core", "archive")}

    def test_failed_snapshot_starts_original_containers(self):
        with patch.object(app.install, "check_idle"), patch.object(app, "docker") as docker, \
                patch.object(app, "output", side_effect=["f", "0", ""]), patch.object(app, "wait_ready"):
            with self.assertRaisesRegex(app.Error, "disk full"):
                with app.stopped(self.services, {"objects": "test_objects"}):
                    raise app.Error("disk full")
        started = [name for args, _ in docker.call_args_list if args[0] == "start" for name in args[1:]]
        self.assertCountEqual(started, self.services)

    def test_closed_progress_pipe_does_not_skip_restart(self):
        with patch.object(app.install, "check_idle"), patch.object(app, "docker") as docker, \
                patch.object(app, "output", side_effect=["f", "0", ""]), patch.object(app, "wait_ready"), \
                patch("builtins.print", side_effect=BrokenPipeError):
            with app.stopped(self.services, {}):
                pass
        self.assertEqual([args[0] for args, _ in docker.call_args_list], ["stop", "stop", "start", "start"])

    def test_repeated_termination_is_deferred_through_restart(self):
        def restart(*args):
            if args[0] == "start":
                signal.raise_signal(signal.SIGTERM)
                signal.raise_signal(signal.SIGTERM)
                signal.raise_signal(signal.SIGINT)

        previous = signal.getsignal(signal.SIGTERM)
        with patch.object(app.install, "check_idle"), patch.object(app, "docker", side_effect=restart) as docker, \
                patch.object(app, "output", side_effect=["f", "0", ""]), patch.object(app, "wait_ready") as ready:
            with self.assertRaises(KeyboardInterrupt), app.stopped(self.services, {}):
                pass
        self.assertEqual([args[0] for args, _ in docker.call_args_list], ["stop", "stop", "start", "start"])
        self.assertEqual(ready.call_count, 2)
        self.assertEqual(signal.getsignal(signal.SIGTERM), previous)

    def test_stream_checks_same_bytes_that_are_encrypted(self):
        source = fixture(metadata())
        encrypted_input = io.BytesIO()
        stream = app.SnapshotStream(source, encrypted_input, lambda: None)
        app.read_snapshot(stream, expected=metadata())
        self.assertEqual(source.getvalue(), encrypted_input.getvalue())
        invalid = fixture(metadata(), "tls-core/current")
        with self.assertRaises(app.Error):
            app.read_snapshot(app.SnapshotStream(invalid, io.BytesIO(), lambda: None), expected=metadata())

    def test_active_work_refuses_before_stop(self):
        with patch.object(app.install, "check_idle", side_effect=app.Error("busy")), patch.object(app, "docker") as docker:
            with self.assertRaises(app.Error), app.stopped(self.services, {}):
                self.fail("started backup")
            docker.assert_not_called()

    def test_existing_target_is_untouched(self):
        args = argparse.Namespace(project="recovery")
        with tempfile.TemporaryDirectory() as tmp, patch.object(app, "DEPLOY", Path(tmp)), \
                patch.dict(app.os.environ, {}, clear=True), patch.object(app, "project_containers", return_value=[]), \
                patch.object(app, "output", side_effect=["", "recovery_pgdata"]), patch.object(app, "docker") as docker:
            with self.assertRaisesRegex(app.Error, "existing volumes"):
                app.restore(args, Path(tmp) / "state.json", None, None, metadata())
            docker.assert_not_called()

    def test_failed_extract_removes_only_owned_new_volumes(self):
        args = argparse.Namespace(project="recovery")
        labels = json.dumps({"io.octoconv.restore": "ours"})
        with tempfile.TemporaryDirectory() as tmp, patch.object(app, "DEPLOY", Path(tmp)), \
                patch.dict(app.os.environ, {}, clear=True), patch.object(app, "project_containers", return_value=[]), \
                patch.object(app.secrets, "token_hex", return_value="ours"), patch.object(app, "docker") as docker, \
                patch.object(app, "output", side_effect=["", "", "amd64", labels, labels, labels, "{}"]), \
                patch.object(app, "extract", side_effect=app.Error("bad data")):
            meta = dict(metadata(), volumes=["pgdata", "objects"])
            with self.assertRaisesRegex(app.Error, "bad data"):
                app.restore(args, Path(tmp) / "state.json", None, None, meta)
            self.assertIn(call("volume", "rm", "recovery_pgdata"), docker.call_args_list)
            self.assertNotIn(call("volume", "rm", "recovery_objects"), docker.call_args_list)
            self.assertFalse((Path(tmp) / ".env").exists())


if __name__ == "__main__":
    unittest.main()
