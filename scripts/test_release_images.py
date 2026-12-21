"""Run with python3 -B scripts/test_release_images.py. Requires Docker Compose."""

from copy import deepcopy
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import publish_images as publish
import release_images as images


class CatalogTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        config = images.output("docker", "compose", "--env-file", "/dev/null", "--profile", "*",
                               "-f", str(images.COMPOSE), "config", "--no-interpolate", "--format", "json")
        cls.services = json.loads(config)["services"]

    def test_all_recipes(self):
        plan = images.recipes(self.services)
        self.assertEqual(len(plan), 17)
        self.assertEqual(plan["worker-cad"]["dockerfile"], "Dockerfile")
        self.assertEqual(plan["worker-caddraw"]["dockerfile"], "Dockerfile.drawing")
        self.assertIn("chromium-headless-shell", plan["worker-html"]["dockerfile_inline"])
        self.assertIn("ADD --checksum=", plan["worker-tectonic"]["dockerfile_inline"])
        self.assertNotIn("ui", plan)
        for name, path in images.CORE.items():
            self.assertTrue((images.ROOT / path).is_file(), name)

    def test_incomplete_or_unpinned_catalog(self):
        for role in ["archive", "cad-render", "caddraw-convert"]:
            services = deepcopy(self.services)
            del services[role]
            with self.assertRaises(ValueError):
                images.recipes(services)
        for context in ["https://github.com/tileforge/octoconv-worker-image.git#main",
                        "https://github.com/elsewhere/octoconv-worker-image.git#" + "a" * 40,
                        "https://github.com/tileforge/octoconv-worker-av.git#" + "b" * 40]:
            services = deepcopy(self.services)
            services["image"]["build"]["context"] = context
            with self.assertRaises(ValueError):
                images.recipes(services)
        services = deepcopy(self.services)
        services["cad-render"]["build"]["context"] = services["cad-render"]["build"]["context"].split("#")[0] + "#" + "1" * 40
        with self.assertRaises(ValueError):
            images.recipes(services)

    def test_manifest_bytes_and_separate_cad_stacks(self):
        with tempfile.TemporaryDirectory() as work:
            folder = Path(work)
            (folder / "schema").mkdir()
            for src in images.MANIFESTS.glob("manifest-cad-*.json"):
                (folder / "schema" / src.name).write_bytes(src.read_bytes())
            images.check_manifests("worker-cad", folder)
            with self.assertRaises(FileNotFoundError):
                images.check_manifests("worker-caddraw", folder)
            with (folder / "schema/manifest-cad-render.json").open("ab") as dst:
                dst.write(b" ")
            with self.assertRaises(ValueError):
                images.check_manifests("worker-cad", folder)


class ReleaseTests(unittest.TestCase):
    def test_check_runs_cannot_publish(self):
        for event in ["pull_request", "workflow_dispatch", "push"]:
            with patch.dict(os.environ, GITHUB_EVENT_NAME=event):
                with self.assertRaises(ValueError):
                    publish.publish("core", Path("/unused"))

    def test_publisher_authorizes_only_a_successful_release_from_main(self):
        tag = "v2.12.0"
        revision = "a" * 40
        source = {
            "event": "release", "conclusion": "success", "head_sha": revision,
            "head_repository": {"full_name": images.REPO}, "head_branch": tag,
            "path": ".github/workflows/images.yml", "display_title": tag,
        }
        release = {"draft": False, "prerelease": False, "tag_name": tag}
        with tempfile.TemporaryDirectory() as work:
            path = Path(work) / "event.json"
            with patch.dict(os.environ, GITHUB_EVENT_NAME="workflow_run",
                            GITHUB_REPOSITORY=images.REPO, GITHUB_REF="refs/heads/main",
                            GITHUB_EVENT_PATH=str(path)):
                for override in [
                    {"event": "pull_request"}, {"event": "workflow_dispatch"},
                    {"head_repository": {"full_name": "other/repo"}},
                    {"conclusion": "failure"}, {"head_branch": "v0.1.0"},
                    {"path": "other.yml"}, {"head_sha": "HEAD"}, {"display_title": "v3.0"},
                ]:
                    path.write_text(json.dumps({"workflow_run": {**source, **override}}))
                    with self.assertRaises(ValueError):
                        publish.source_run()
                path.write_text(json.dumps({"workflow_run": source}))
                with patch.object(publish, "output", side_effect=[json.dumps(release), revision]), \
                        patch.object(publish, "run") as git:
                    self.assertIn("core", publish.authorize())
                    git.assert_called_once_with("git", "merge-base", "--is-ancestor", revision, "HEAD")
                with patch.object(publish, "output", side_effect=[json.dumps(release), "b" * 40]):
                    with self.assertRaises(ValueError):
                        publish.authorize()
                for flag in ["draft", "prerelease"]:
                    with patch.object(publish, "output", return_value=json.dumps({**release, flag: True})):
                        with self.assertRaises(ValueError):
                            publish.authorize()
                with patch.object(publish, "output", side_effect=[json.dumps(release), revision]), \
                        patch.object(publish, "run", side_effect=subprocess.CalledProcessError(1, "git")):
                    with self.assertRaises(subprocess.CalledProcessError):
                        publish.authorize()

    def test_release_names(self):
        for tag in ["v2.12", "v2.12.0", "v0.1.0", "v99.8.765"]:
            with patch.dict(os.environ, GITHUB_REPOSITORY=images.REPO, GITHUB_EVENT_NAME="release",
                            GITHUB_REF_NAME=tag, GITHUB_REF="refs/tags/" + tag):
                self.assertEqual(images.release_version(), tag)
        for tag in ["latest", "v2.12.0-rc.1", "v02.12", "v1", "v2.3/4", "v2.12.0\n", "tectonic-bundle-2023.1"]:
            with patch.dict(os.environ, GITHUB_REPOSITORY=images.REPO, GITHUB_EVENT_NAME="release",
                            GITHUB_REF_NAME=tag, GITHUB_REF="refs/tags/" + tag):
                with self.assertRaises(ValueError):
                    images.release_version()

    def test_inspection_fails_closed(self):
        for stderr in ["unauthorized", "TLS handshake timeout", "denied", "unexpected EOF"]:
            with patch.object(subprocess, "run", return_value=subprocess.CompletedProcess([], 1, "", stderr)):
                with self.assertRaises(RuntimeError):
                    publish.manifest("example", allow_missing=True)
        with patch.object(subprocess, "run", return_value=subprocess.CompletedProcess([], 1, "", "no such manifest: example")):
            self.assertIsNone(publish.manifest("example", allow_missing=True))
            with self.assertRaises(RuntimeError):
                publish.manifest("example")

    def test_index_integrity_and_retries(self):
        repo = "ghcr.io/tileforge/octoconv/core"
        ids = {"amd64": "sha256:" + "1" * 64, "arm64": "sha256:" + "2" * 64}
        index = {"manifests": [
            {"digest": "sha256:" + letter * 64, "platform": {"os": "linux", "architecture": arch}}
            for arch, letter in zip(images.ARCHES, "ab")
        ]}
        payloads = {repo + "@" + d["digest"]: {"config": {"digest": ids[d["platform"]["architecture"]]}}
                    for d in index["manifests"]}
        digest = "sha256:" + "c" * 64
        target = repo + ":v2.12.0"
        payloads[repo + "@" + digest] = index

        created = False
        concurrent = None

        def inspect(ref, *, remote=False, **_):
            if ref == target and created:
                return concurrent if remote else index
            return payloads.get(ref)

        def create(*cmd):
            nonlocal created
            if cmd[2] == "create":
                created = True
            if cmd[2] == "push":
                payloads[target] = index
                created = False

        with patch.object(publish, "run", side_effect=create) as commands, \
                patch.object(publish, "manifest", side_effect=inspect), \
                patch.object(publish, "output", return_value="Digest: " + digest):
            refs = list(payloads)[:2]
            self.assertEqual(publish.promote(repo, "v2.12.0", refs, ids), target + "@" + digest)
            self.assertEqual(commands.call_count, 2)
            commands.reset_mock()
            publish.promote(repo, "v2.12.0", refs, ids)
            commands.assert_not_called()
            for wrong in [[], [index["manifests"][0]] * 2, [*index["manifests"], index["manifests"][0]]]:
                payloads[target] = {"manifests": wrong}
                with self.assertRaises(ValueError):
                    publish.promote(repo, "v2.12.0", refs, ids)
            payloads[target] = index
            with self.assertRaises(ValueError):
                publish.promote(repo, "v2.12.0", refs, {**ids, "arm64": "different"})
            commands.assert_not_called()
            # Another writer claims the tag while the local index is built.
            del payloads[target]
            concurrent = {"manifests": []}
            with self.assertRaises(ValueError):
                publish.promote(repo, "v2.12.0", refs, ids)
            commands.assert_called_once_with("docker", "manifest", "create", target, *refs)


if __name__ == "__main__":
    unittest.main()
