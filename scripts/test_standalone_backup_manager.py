"""Host schedule, archive scope and failure handling with synthetic files only."""
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
import uuid

import standalone_backup_manager as app


class ManagementTest(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.dir = Path(root.name)
        self.key = self.dir / "recipients"
        self.key.write_text("test")
        self.manager = self.reopen()

    def reopen(self):
        return app.Manager("site", self.dir, self.key)

    def record(self, number, owner="key1"):
        p = self.dir / f"octoconv-site-20261201T0100{number:02d}Z-deadbeef.tar.gz.age"
        p.write_bytes(b"ciphertext")
        if owner:
            self.manager.state["records"][p.name] = dict(self.manager.inspect(p.name, created=True), owner=owner)
        return p

    def command(self, action, **kw):
        snapshot = self.manager.snapshot()
        return dict(id=str(uuid.uuid4()), revision=snapshot["revision"], action=action, **kw)

    def test_defaults_and_strict_settings(self):
        m = self.manager
        self.assertFalse(m.state["policy"]["daily"])
        self.assertEqual(m.state["policy"]["keep"], 0)
        for bad in (dict(at="24:00"), dict(at="3:05"), dict(daily=1), dict(keep=True),
                    dict(keep=1), dict(keep=-1), dict(keep=366), dict(max_age_hours=-1)):
            self.assertIsNone(m.accept(self.command("settings", policy={**app.DEFAULT, **bad}), 10))
        self.assertIsNone(m.accept(self.command("restore"), 10))
        self.assertIsNone(m.accept(self.command("create", archive="/any/path"), 10))

    def test_daily_once_in_utc_survives_restart_and_skips_missed_minute(self):
        m = self.manager
        req = self.command("settings", policy=dict(app.DEFAULT, daily=True))
        self.assertEqual(m.accept(req, 1)["phase"], "done")
        self.assertIsNone(m.accept(req, 2))
        m = self.reopen()
        due = 3 * 3600
        self.assertEqual(m.state["next"], due)
        self.assertIsNone(m.accept({"action": "create"}, due - 1, True))
        self.assertTrue(m.accept({"action": "create"}, due + 4, True)["scheduled"])
        self.assertIsNone(m.accept({"action": "create"}, due + 7, True))
        m = self.reopen()
        self.assertEqual(m.state["operation"]["phase"], "interrupted")
        self.assertEqual(m.state["next"], due + 86400)
        self.assertIsNone(m.accept({"action": "create"}, due + 86460, True))
        self.assertEqual(m.state["next"], due + 2 * 86400)
        self.assertTrue(m.snapshot()["failed"])

    def test_rotation_scope(self):
        m = self.manager
        old, second, latest = (self.record(n) for n in (1, 2, 3))
        manual = self.record(4, "")
        another = self.record(0, "key2")
        other_project = self.dir / old.name.replace("-site-", "-another-")
        other_project.write_bytes(b"unrelated")
        changed = self.record(5)
        changed.write_bytes(b"changed")
        link = self.dir / latest.name.replace("deadbeef", "deadcafe")
        link.symlink_to(other_project)
        m.rotate(latest.name, "key1")
        self.assertTrue(old.exists())
        m.state["policy"]["keep"] = 2
        m.rotate(latest.name, "key1")
        self.assertFalse(old.exists())
        for file in (second, latest, manual, another, changed, other_project, link):
            self.assertTrue(file.exists())
        self.assertNotIn(link.name, [a["name"] for a in m.archives()])

    def test_verify_rejects_substitution_and_untrusted_paths(self):
        m = self.manager
        file = self.record(0)
        for name in ("../"+file.name, str(file), self.record(1, "").name):
            self.assertIsNone(m.accept(self.command("verify", archive=name), 1))
        op = m.accept(self.command("verify", archive=file.name), 10)
        m.perform(op)
        self.assertEqual(m.archives()[-1]["check"], "unchanged")
        file.write_bytes(b"tampered!!")
        m.perform(m.accept(self.command("verify", archive=file.name), 20))
        self.assertTrue(m.snapshot()["failed"])
        self.assertEqual(m.snapshot()["latest"], 0)
        self.assertNotIn(str(self.dir), json.dumps(m.snapshot()))

    def test_failure_does_not_rotate_and_does_not_replay(self):
        m = self.manager
        op = m.accept(self.command("create"), 1)
        with patch.object(m, "create", side_effect=app.Error("fake")), patch.object(m, "rotate") as rotate:
            m.perform(op)
            rotate.assert_not_called()
        self.assertTrue(self.reopen().snapshot()["failed"])
        self.assertIsNone(m.accept(op, 2))

    def test_manual_verification_failure_and_interruption_recover_separately(self):
        m = self.manager
        file = self.record(1, "")
        m.identity = self.dir / "recovery.key"
        op = m.accept(self.command("verify", archive=file.name), 1)
        with patch.object(app.backup, "decrypt", side_effect=app.tarfile.ReadError("empty file")):
            m.perform(op)
        self.assertTrue(m.snapshot()["failed"])
        self.assertEqual(m.archives()[0]["check"], "failed")
        with patch.object(app.backup, "decrypt", return_value=({"project": "site"}, 3, 12)):
            m.perform(m.accept(self.command("verify", archive=file.name), 2))
        self.assertFalse(m.snapshot()["failed"])
        m.accept(self.command("verify", archive=file.name), 3)
        self.manager = m = self.reopen()
        self.assertTrue(m.snapshot()["failed"])
        m.perform(m.accept(self.command("verify", archive=file.name), 4))
        self.assertFalse(m.snapshot()["failed"])
        with patch.object(m, "create", side_effect=app.Error("failed create")):
            m.perform(m.accept(self.command("create"), 5))
        m.perform(m.accept(self.command("verify", archive=file.name), 6))
        self.assertTrue(m.snapshot()["failed"], "checking an older file must not hide a failed backup")

    def test_disk_failure_never_publishes_acceptance(self):
        m = self.manager
        for action in ("settings", "create"):
            req = self.command(action, policy=dict(app.DEFAULT, keep=7)) if action == "settings" else self.command(action)
            before = json.dumps(m.state, sort_keys=True)
            with patch.object(app, "save", side_effect=OSError("disk full")):
                with self.assertRaises(OSError):
                    m.accept(req, 42)
            self.assertFalse(m.busy)
            self.assertEqual(before, json.dumps(m.state, sort_keys=True))
        self.assertEqual(m.accept(req, 43)["phase"], "running")
