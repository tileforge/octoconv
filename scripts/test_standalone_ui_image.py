"""Offline tests for the UI source and registry compatibility check."""
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import standalone_ui_image as image


class RegistryPin(unittest.TestCase):
    def setUp(self):
        self.digest = "sha256:" + "a" * 64
        self.ref = image.IMAGE + ":v0.5.0@" + self.digest
        self.labels = {"org.opencontainers.image.version": "v0.5.0",
                       "org.opencontainers.image.revision": "b" * 40,
                       "org.opencontainers.image.source": "https://github.com/tileforge/octoconv-ui",
                       "io.octoconv.core.revision": "c" * 40}
        self.entries = [
            {"platform": {"os": "linux", "architecture": arch}, "digest": "sha256:" + str(i) * 64}
            for i, arch in enumerate(("amd64", "arm64"), 1)
        ]
        self.images = {entry["digest"]: {**entry["platform"], "config": {"Labels": self.labels.copy()}}
                       for entry in self.entries}
        work = tempfile.TemporaryDirectory()
        self.addCleanup(work.cleanup)
        folder = Path(work.name)
        self.overlay = folder / "ui-source.yaml"
        self.overlay.write_text("first pin")
        self.path = folder / "compose.yaml"
        self.old = image.IMAGE + ":v0.4.0@sha256:" + "d" * 64
        self.source = 'image: "${OCTOCONV_UI_IMAGE:-' + self.old + '}"\n'
        self.path.write_text(self.source)
        group = patch.multiple(image, DEPLOY=folder, expected=lambda: self.labels, output=self.inspect)
        group.start()
        self.addCleanup(group.stop)

    def inspect(self, *args):
        self.assertEqual(args[:4], ("docker", "buildx", "imagetools", "inspect"))
        if "--raw" in args:
            self.assertEqual(args[-1], image.IMAGE + "@" + self.digest)
            return json.dumps({"manifests": self.entries})
        if "--format" in args:
            return json.dumps(self.images[args[-1].split("@")[1]])
        self.assertEqual(args[-1], image.IMAGE + ":v0.5.0")
        return "Digest: " + self.digest

    def rejected(self, ref):
        with self.assertRaises(ValueError):
            image.promote(ref)
        self.assertEqual(self.path.read_text(), self.source)

    def test_matching_pair_changes_only_default(self):
        image.promote(self.ref)
        self.assertEqual(self.path.read_text(), self.source.replace(self.old, self.ref))

    def test_overlay_changed_while_checking_registry(self):
        with patch.object(image, "verify", side_effect=lambda *_: self.overlay.write_text("newer pin")):
            self.rejected(self.ref)
        self.assertEqual(self.overlay.read_text(), "newer pin")
        self.assertEqual(len(list(image.DEPLOY.iterdir())), 2)

    def test_write_failure_never_truncates_compose(self):
        with patch.object(image.os, "fsync", side_effect=OSError("disk full")), self.assertRaises(OSError):
            image.promote(self.ref)
        self.assertEqual(self.path.read_text(), self.source)
        self.assertEqual(len(list(image.DEPLOY.iterdir())), 2)

    def test_invalid_ref_or_moving_tag(self):
        for wrong in ("latest", self.old, self.ref + "/extra", self.ref.replace("tileforge", "other"),
                      self.ref.replace(self.digest, "sha256:" + "e" * 64)):
            self.rejected(wrong)

    def test_missing_or_duplicate_platform(self):
        self.entries.pop()
        self.rejected(self.ref)
        self.entries.append(self.entries[0])
        self.rejected(self.ref)

    def test_validate_both_platform_configs(self):
        for config in self.images.values():
            for field in self.labels:
                with self.subTest(field=field, arch=config["architecture"]):
                    with patch.dict(config["config"]["Labels"], {field: "different"}):
                        self.rejected(self.ref)
            with patch.dict(config, architecture="other"):
                self.rejected(self.ref)
