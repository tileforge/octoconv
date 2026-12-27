"""Exercise the release load runner without Docker or a live API."""
from contextlib import nullcontext, redirect_stderr, redirect_stdout
from io import BytesIO, StringIO
import json
from pathlib import Path
import tempfile
import threading
import unittest
from unittest.mock import patch
import uuid
import zipfile

import standalone_load as load

PROJECT = "octoconv-bench-ci"
ENDPOINT = "files.localhost:19100"
JOB = str(uuid.UUID(int=1))
PATH = f"/octoconv/results/{JOB}/0-result.zip?X-Amz-Signature=a%2Fb&part=1"
LINK = f"https://{ENDPOINT}{PATH}"


def archive(files):
    output = BytesIO()
    with zipfile.ZipFile(output, "w") as z:
        for name, data in files:
            z.writestr(name, data)
    return output.getvalue()


class LoadTest(unittest.TestCase):
    @patch.object(load, "compose")
    def test_project_and_loopback_only(self, compose):
        with self.assertRaises(ValueError):
            load.check_project("octoconv-standalone")
        compose.assert_not_called()
        model = {"name": PROJECT, "services": {"ui": {"labels": {"io.octoconv.ui-source": "true"}}}}
        config = json.dumps(model)
        for replies in ([json.dumps({"name": "other"})], [json.dumps({"name": PROJECT, "services": {}})],
                        [config, "0.0.0.0:8080"], [config, "127.0.0.1:8080", "other:19100"]):
            compose.side_effect = replies
            with self.assertRaises(ValueError):
                load.check_project(PROJECT)
        compose.side_effect = [config, "127.0.0.1:8080", ENDPOINT]
        self.assertEqual(load.check_project(PROJECT), (8080, ENDPOINT))

    @patch.object(load, "check_project")
    def test_bad_arguments_before_docker(self, check):
        for flags in ("--levels 8 8", "--levels 9", "--count 201", "--count 0", "--cases cad cad",
                      "--cases cad image --count 1"):
            args = ["load", "--project", PROJECT, "--output", "report", *flags.split()]
            with patch("sys.argv", args), redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                load.main()
        check.assert_not_called()

    def test_fixtures_and_contents(self):
        for case in load.CASES:
            for index in range(5 if case == "cad" else 1):
                operation, target, files = load.fixture(case, index, "sample")
                body, mime = load.encode(operation, target, files)
                self.assertIn(b"Content-Disposition", body)
                self.assertTrue(mime.startswith("multipart/form-data; boundary="))
                self.assertTrue(all(content and content in body for _, content in files))
        files = [("one", b"sample"), ("two", b"test")]
        self.assertTrue(load.verify("archive", files, archive(files)))
        self.assertFalse(load.verify("archive", files, archive([("one", b"bad"), files[1]])))
        self.assertTrue(load.verify("pandoc", files, archive([("word/document.xml", b"<p>one</p>")])))
        self.assertFalse(load.verify("pandoc", files, archive([("word/document.xml", b"<p>other</p>")])))
        for case in ("cad", "image", "document"):
            self.assertFalse(load.verify(case, files, b"error page"))

    def test_signed_path_and_api_key_separation(self):
        self.assertEqual(load.download_path(LINK, ENDPOINT, JOB), PATH)
        for link in (LINK.split("?")[0], LINK.replace("https:", "http:"), LINK.replace(ENDPOINT, "remote"),
                     LINK.replace(JOB, "another"), LINK.replace("X-Amz-Signature", "other")):
            with self.assertRaises(ValueError):
                load.download_path(link, ENDPOINT, JOB)
        with self.assertRaises(ValueError):
            load.fetch(8080, PATH, "private")

    @patch.object(load.time, "sleep")
    @patch.object(load, "fetch")
    def test_download_once_without_key(self, fetch, sleep):
        files = [("item", b"ok")]
        fetch.side_effect = [(202, json.dumps({"job_id": JOB})),
                             (200, json.dumps({"job_id": JOB, "status": "done", "download_url": LINK})),
                             (200, archive(files))]
        result = load.execute(8080, ENDPOINT, "private", "archive", (files, b"body", "mime"))
        self.assertEqual(result["outcome"], "ok")
        self.assertEqual(fetch.call_count, 3)
        fetch.assert_called_with(8080, PATH)
        self.assertNotIn("private", json.dumps(result))
        self.assertNotIn("Signature", json.dumps(result))

    @patch.object(load.time, "sleep")
    @patch.object(load, "fetch")
    @patch.object(load, "verify")
    def test_unreadable_zip_members(self, verify, fetch, sleep):
        for problem in (RuntimeError, NotImplementedError, EOFError):
            verify.side_effect = problem("unreadable")
            fetch.side_effect = [(202, json.dumps({"job_id": JOB})),
                                 (200, json.dumps({"job_id": JOB, "status": "done", "download_url": LINK})),
                                 (200, b"archive")]
            row = load.execute(None, ENDPOINT, "key", "archive", ([], b"body", "mime"))
            self.assertEqual(row["outcome"], "verify_" + problem.__name__)

    @patch.object(load, "containers", return_value=["core", "ui"])
    @patch.object(load, "HTTPConnection")
    def test_no_reconnect_or_replacement(self, http, containers):
        with load.connections(8080, ["core", "ui"], 1) as slots:
            self.assertFalse(slots[0].auto_open)
            slots[0].connect.assert_called_once()
        slots[0].close.assert_called_once()
        with self.assertRaises(ValueError), load.connections(8080, ["core", "other"], 1):
            self.fail("deployment changed before credentials could be sent")

    @patch.object(load, "compose")
    def test_failed_cleanup_hands_off_disposal(self, compose):
        for replies, expected in (([TimeoutError()], "bench-"),
                                  ([f"client id: {JOB}\napi key (once): private", TimeoutError()], JOB)):
            compose.side_effect = replies
            error = StringIO()
            with redirect_stderr(error), self.assertRaises(TimeoutError), load.client(PROJECT):
                pass
            self.assertIn("Discard the disposable project " + PROJECT, error.getvalue())
            self.assertIn(expected, error.getvalue())
            self.assertNotIn("private", error.getvalue())

    @patch.object(load, "connections", return_value=nullcontext([None]))
    @patch.object(load, "wait")
    @patch.object(load, "execute")
    def test_interrupt_does_not_drain_the_queue(self, execute, wait, connections):
        started = threading.Event()
        stopped = threading.Event()

        def run(*args):
            started.set()
            self.assertTrue(stopped.wait(3))
            return {"outcome": "ok", "elapsed_ms": 1}

        def interrupt(_):
            self.assertTrue(started.wait(3))
            raise KeyboardInterrupt

        wait.side_effect = interrupt
        execute.side_effect = run
        # Signal completion only once the main thread has stopped admission.
        with patch.object(load, "Event", return_value=stopped):
            result = load.measure(8080, ENDPOINT, [], "private", ["archive"], 10, 1)
        execute.assert_called_once()
        self.assertTrue(result["interrupted"])
        self.assertEqual(result["jobs"], 1)
        self.assertEqual(result["outcomes"], {"ok": 1})

    @patch.object(load, "containers", return_value=["core", "ui"])
    @patch.object(load, "connections", return_value=nullcontext([None]))
    @patch.object(load, "check_project", return_value=(8080, ENDPOINT))
    @patch.object(load, "compose")
    @patch.object(load, "fetch", return_value=(429, b""))
    def test_rejection_stops_next_stage_and_revokes_key(self, fetch, compose, check, connections, containers):
        compose.side_effect = [f"client id: {JOB}\napi key (once): private", ""]
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / "measurements.jsonl"
            args = ["load", "--project", PROJECT, "--output", str(path), "--levels", "1", "4", "--count", "1"]
            with patch("sys.argv", args), redirect_stdout(StringIO()), redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                load.main()
            result = json.loads(path.read_text())
            self.assertEqual(result["outcomes"], {"create_429": 1})
            self.assertIsNone(result["p95_ms"])
            self.assertEqual(result["goodput"], 0)
            self.assertNotIn("private", path.read_text())
            fetch.assert_called_once()
            self.assertEqual(compose.call_args.args[-3:], ("revoke", JOB, "primary"))
            with patch("sys.argv", args), self.assertRaises(FileExistsError):
                load.main()
            self.assertEqual(compose.call_count, 2)

    def test_nearest_rank(self):
        self.assertEqual(load.percentile(list(range(100, 0, -1)), 95), 95)
        self.assertEqual(load.percentile([2, 3, 1], 50), 2)
        self.assertIsNone(load.percentile([], 99))
