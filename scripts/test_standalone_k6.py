"""Run the k6 orchestration tests without a Docker daemon."""
from base64 import b64decode
from contextlib import nullcontext, redirect_stderr, redirect_stdout
from io import StringIO
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import standalone_k6 as bench


class K6Test(unittest.TestCase):
    def test_launcher_allows_warm_setup_drain_and_cleanup(self):
        for profile, minutes, duration in (("soak", 1, 60), ("soak", 60, 3600), ("smoke", 30, 480)):
            spec = dict(profile=profile, minutes=minutes, workload="warm")
            budget, phases = bench.launch_budget(spec)
            self.assertEqual(phases, {"setupSeconds": 180, "teardownSeconds": 120})
            self.assertEqual(budget, duration + 180 + 180 + 120 + 60)
            spec["workload"] = "mixed"
            self.assertEqual(bench.launch_budget(spec), (duration + 240, {}))

    def test_inputs_use_real_fixtures(self):
        for kind in bench.load.CASES:
            payload = bench.payload(kind, 0, "abc")
            self.assertEqual(payload["kind"], kind)
            self.assertTrue(payload["mime"].startswith("multipart/form-data; boundary="))
            self.assertTrue(payload["body"])

    def test_preview_payloads_are_single_library_files(self):
        for kind in bench.API_CASES:
            item = bench.payload(kind, 0, "demo", library=True)
            (name, original), = bench.load.fixture(kind, 0, "demo")[2]
            self.assertEqual(item["mime"], "application/octet-stream")
            self.assertEqual(item["name"], name)
            self.assertEqual(b64decode(item["body"]), original)
            self.assertIn(item["target"], ("webp", "png"))

    @patch.object(bench, "query", return_value=1)
    @patch.object(bench, "run")
    def test_api_workloads_and_cli_options(self, run, query):
        run.return_value = {"exit_code": 0, "verified": 1, "iterations": 1}
        with tempfile.TemporaryDirectory() as root:
            for index, extra in enumerate((["--workload", "sync", "--wait", "0"],
                                           ["--workload", "warm", "--profile", "load", "--vus", "2"],
                                           ["--workload", "previews"], ["--workload", "async"])):
                path = Path(root) / str(index)
                argv = ["k6", "--project", "octoconv-bench-isolated", "--output", str(path), *extra]
                with patch("sys.argv", argv), redirect_stdout(StringIO()):
                    bench.main()
                spec = run.call_args.args[1]
                self.assertEqual([group[0]["kind"] for group in spec["inputs"]], list(bench.API_CASES))
                self.assertEqual(spec.get("wait"), 0 if index == 0 else None)
                self.assertEqual(spec.get("users"), 2 if index == 1 else None)
                self.assertEqual(len(spec["inputs"][2]), 1 if index == 1 else 5)

    @patch.object(bench, "run")
    def test_bad_api_options_stop_before_creating_a_client(self, run):
        for extra in (["--workload", "sync", "--wait", "31"], ["--workload", "previews", "--wait", "5"],
                      ["--profile", "load", "--vus", "9"], ["--profile", "spike", "--vus", "2"]):
            argv = ["k6", "--project", "octoconv-bench-isolated", "--output", "unused", *extra]
            with patch("sys.argv", argv), redirect_stderr(StringIO()), self.assertRaises(SystemExit):
                bench.main()
        run.assert_not_called()

    @patch.object(bench.subprocess, "check_output", return_value="runner\n")
    def test_pinned_network_and_no_credential_argument(self, create):
        with self.assertRaises(ValueError):
            bench.create("unrelated")
        self.assertEqual(bench.create("b" * 64), "runner")
        command = create.call_args.args[0]
        self.assertIn("container:" + "b" * 64, command)
        self.assertIn("--read-only", command)
        self.assertIn("--tmpfs", command)
        self.assertNotIn("docker.sock", " ".join(command))

    @patch.object(bench, "query", return_value=0)
    @patch.object(bench.load, "check_project", return_value=(8080, "files.localhost:19100"))
    @patch.object(bench.load, "containers", return_value=["a", "b"])
    @patch.object(bench.load, "client")
    def test_missing_metrics_blocks_load_before_issuing_key(self, client, *_):
        with self.assertRaises(SystemExit):
            bench.run("octoconv-bench-test", {})
        client.assert_not_called()

    @patch.object(bench, "query", return_value=1)
    @patch.object(bench.load, "check_project", return_value=(8080, "files.localhost:19100"))
    @patch.object(bench.load, "containers", return_value=["a", "b"])
    @patch.object(bench.load, "compose", return_value="a")
    @patch.object(bench.load, "client", return_value=nullcontext("private"))
    @patch.object(bench, "create", return_value="runner")
    @patch.object(bench.subprocess, "run")
    def test_interrupt_discards_only_test_container(self, run, *_):
        run.side_effect = [KeyboardInterrupt(), None]
        with self.assertRaises(KeyboardInterrupt):
            bench.run("octoconv-bench-test", {"profile": "smoke"})
        launch, cleanup = run.call_args_list
        self.assertNotIn("private", str(launch.args))
        self.assertEqual(json.loads(launch.kwargs["input"])["key"], "private")
        self.assertEqual(cleanup.args[0], ["docker", "rm", "-f", "runner"])

    @patch.object(bench, "run")
    @patch.object(bench, "query")
    def test_failed_threshold_or_missing_write_preserves_summary(self, query, run):
        for status, observed in ((99, 1), (0, None), (0, 2)):
            run.return_value = {"exit_code": status, "verified": 1, "iterations": 1}
            query.return_value = observed
            with tempfile.TemporaryDirectory() as root:
                path = Path(root) / "out.json"
                argv = ["k6", "--project", "octoconv-bench-test", "--output", str(path)]
                with patch("sys.argv", argv), redirect_stdout(StringIO()), self.assertRaises(SystemExit):
                    bench.main()
                self.assertEqual(json.loads(path.read_text())["prometheus_verified"], observed)
                with patch("sys.argv", argv), self.assertRaises(FileExistsError):
                    bench.main()

    def test_dashboard_filters_job_series_by_run(self):
        dashboard = bench.load.DEPLOY / "benchmark/dashboard.json"
        charts = json.loads(dashboard.read_text())["panels"]
        self.assertEqual(len(charts), 16)
        self.assertEqual(len(set(p["id"] for p in charts)), len(charts))
        queries = [target["expr"] for panel in charts for target in panel["targets"]]
        for name in ("k6_oc_cold_ms_p95", "k6_oc_warm_ms_p95", "k6_oc_repeat_ms_p95",
                     "k6_oc_direct_total", "k6_oc_deferred_total", "k6_oc_throttled_total",
                     "octoconv_job_outcomes_total", "octoconv_job_duration_seconds_bucket", "octoconv_queue_depth"):
            self.assertTrue(any(name in expr for expr in queries), name)
        for panel in charts:
            self.assertEqual(panel["datasource"]["uid"], "octoconv")
            expr = panel["targets"][0]["expr"]
            if "octoconv_queue_depth" in expr:
                self.assertIn('queue!="webhook"', expr)
                self.assertTrue(panel["title"].startswith("Conversion queues"))
            for series in panel["targets"]:
                if "k6_" in series["expr"]:
                    self.assertIn("$run", series["expr"])
