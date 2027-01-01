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
        self.assertEqual(len(plan), 22)
        for family in ("image", "document", "av"):
            self.assertEqual(plan["worker-" + family], self.services[family + "-optimize"]["build"])
        self.assertEqual(plan["worker-image-cutout"]["dockerfile"], "Dockerfile.cutout")
        self.assertEqual(plan["worker-diagram"], self.services["diagram"]["build"])
        self.assertEqual(plan["worker-tabular"], self.services["tabular"]["build"])
        self.assertEqual(plan["worker-ocr"], self.services["ocr-searchable"]["build"])
        for name in ("antivirus", "antivirus-daemon", "antivirus-updates"):
            self.assertEqual(plan["worker-antivirus"], self.services[name]["build"])
        self.assertEqual(plan["worker-docparse"], self.services["docparse"]["build"])
        self.assertEqual(plan["worker-cad"]["dockerfile"], "Dockerfile")
        self.assertEqual(plan["worker-cad"], self.services["cad-fingerprint"]["build"])
        self.assertIn("cad-fingerprint", images.TOOLS["worker-cad"])
        self.assertEqual(plan["worker-caddraw"]["dockerfile"], "Dockerfile.drawing")
        self.assertIn("chromium-headless-shell", plan["worker-html"]["dockerfile_inline"])
        self.assertIn("ADD --checksum=", plan["worker-tectonic"]["dockerfile_inline"])
        self.assertNotIn("ui", plan)
        for name, path in images.CORE.items():
            self.assertTrue((images.ROOT / path).is_file(), name)

    def test_pandoc_checks_real_converters_in_a_separate_image(self):
        for arch in images.ARCHES:
            with self.subTest(arch=arch), patch.object(images, "catalog", return_value=images.recipes(self.services)), \
                 patch.object(images, "checkout", return_value=(Path("/worker"), "f" * 40)), \
                 patch.object(images, "run") as run, patch.object(images, "inspect_image") as inspect:
                images.build("worker-pandoc", arch, "test", "a" * 40)
                tag = images.local_name("worker-pandoc", arch)
                inspect.assert_called_once_with(tag, arch, "test", "a" * 40)
                build, test_build, test_run, smoke = [call.args for call in run.call_args_list]
                self.assertNotIn("--target", build)
                self.assertIn(tag, build)
                self.assertIn(f"linux/{arch}", test_build)
                self.assertEqual(test_build[test_build.index("--target") + 1], "integration")
                self.assertEqual(test_build[test_build.index("-t") + 1], test_run[-1])
                self.assertNotEqual(test_run[-1], tag)
                self.assertEqual(test_run[test_run.index("--network") + 1], "none")
                self.assertIn("--cap-drop=ALL", test_run)
                self.assertIn(tag, smoke)

    def test_incomplete_or_unpinned_catalog(self):
        for role in ["archive", "image-optimize", "document-optimize", "image-cutout", "diagram", "tabular", "ocr-searchable", "av-storyboard", "av-optimize", "document-pdf", "document-template", "caddraw-diff", "cad-drawing", "cad-fingerprint", "cad-repair", "cad-diff", "cad-render", "caddraw-convert", "html-render", "ocr", "image-render"]:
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

    def test_preview_builds_match_their_family(self):
        for family in images.RENDERERS:
            services = deepcopy(self.services)
            build = services[family + "-render"]["build"]
            build["context"] = build["context"].split("#")[0] + "#" + "a" * 40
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

    def test_only_verified_archives_are_staged(self):
        repo = "ghcr.io/tileforge/octoconv/core"
        sha = "a" * 40
        ids = ["sha256:" + digit * 64 for digit in "12"]
        digests = ["sha256:" + digit * 64 for digit in "34"]
        with patch.object(publish, "source_run", return_value=("v2.12", sha)), \
                patch.dict(os.environ, GITHUB_RUN_ID="11", GITHUB_RUN_ATTEMPT="2"), \
                patch.object(publish, "run") as docker, \
                patch.object(publish, "inspect_image", side_effect=[ids[0], ValueError("wrong arch"), *ids]), \
                patch.object(publish, "output", side_effect=[f"tag: digest: {d} size: 123" for d in digests]) as push, \
                patch.object(publish, "promote") as promote:
            with self.assertRaises(ValueError):
                publish.publish("core", Path("/verified"))
            push.assert_not_called()
            self.assertTrue(all(c.args[:3] == ("docker", "image", "load") for c in docker.call_args_list))
            publish.publish("core", Path("/verified"))
            self.assertEqual([c.args for c in push.call_args_list],
                             [("docker", "push", f"{repo}:build-11-2-{a}") for a in images.ARCHES])
            promote.assert_called_once_with(repo, "v2.12", [f"{repo}@{d}" for d in digests],
                                            dict(zip(images.ARCHES, ids)))

    def test_only_the_requested_tag_can_be_missing(self):
        missing = subprocess.CompletedProcess([], 1, "", "ERROR: ghcr.io/org/app:v1.2: not found")
        with patch.object(subprocess, "run", return_value=missing) as check:
            self.assertIsNone(publish.manifest("ghcr.io/org/app:v1.2", allow_missing=True))
            self.assertIn("--raw", check.call_args.args[0])
            with self.assertRaises(RuntimeError):
                publish.manifest("ghcr.io/org/app:v1.3", allow_missing=True)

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

        concurrent = None

        def inspect(ref, **_):
            return payloads.get(ref)

        def prepare(*cmd):
            if "--dry-run" in cmd:
                if concurrent is not None:
                    payloads[target] = concurrent
                return json.dumps(index)
            return "Digest: " + digest

        def create(*cmd):
            self.assertEqual(cmd[:6], ("docker", "buildx", "imagetools", "create", "--tag", target))
            payloads[target] = index

        with patch.object(publish, "run", side_effect=create) as commands, \
                patch.object(publish, "manifest", side_effect=inspect), \
                patch.object(publish, "output", side_effect=prepare):
            refs = list(payloads)[:2]
            self.assertEqual(publish.promote(repo, "v2.12.0", refs, ids), target + "@" + digest)
            commands.assert_called_once_with("docker", "buildx", "imagetools", "create", "--tag", target, *refs)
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
            # Another writer claims the tag during the dry run.
            del payloads[target]
            concurrent = {"manifests": []}
            with self.assertRaises(ValueError):
                publish.promote(repo, "v2.12.0", refs, ids)
            commands.assert_not_called()


if __name__ == "__main__":
    unittest.main()
