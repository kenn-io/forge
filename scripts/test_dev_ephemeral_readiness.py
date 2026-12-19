import contextlib
import io
import json
import os
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.request
from http.server import BaseHTTPRequestHandler, HTTPServer
from importlib import import_module
from pathlib import Path
from unittest.mock import patch

inspector = import_module("skills.dev-ephemeral-running-instances.scripts.list_running_instances")
PROCESS_FIELDS = (
    ("pid", "pid_started_at"),
    ("backend_pid", "backend_started_at"),
    ("frontend_pid", "frontend_started_at"),
)


class InspectorArgumentsTest(unittest.TestCase):
    def test_probe_timeout_must_be_positive_finite_and_representable(self):
        for value in ("-1", "0", "nan", "inf", "1e20"):
            stderr = io.StringIO()
            with (
                self.subTest(value=value),
                patch.object(sys, "argv", ["inspector", "--timeout", value]),
                contextlib.redirect_stderr(stderr),
            ):
                with self.assertRaises(SystemExit) as error:
                    inspector.parse_args()
                self.assertEqual(error.exception.code, 2)
                self.assertIn("--timeout must be", stderr.getvalue())


class DevEphemeralReadinessTest(unittest.TestCase):
    def setUp(self):
        home = Path(self.enterContext(tempfile.TemporaryDirectory()))
        env = {"PATH": os.environ["PATH"], "HOME": str(home), "NO_PROXY": "*"}
        self.enterContext(patch.dict(os.environ, env, clear=True))
        self.status = home / "custom run" / "dev-ephemeral.json"
        self.status.parent.mkdir()
        self.backend_requests = []
        self.frontend_requests = []
        self.entered = threading.Event()
        self.finished = threading.Event()
        self.release_trickle = threading.Event()
        self.remaining_deadline = None
        self.addCleanup(self.release_trickle.set)
        fixture = self

        class Backend(BaseHTTPRequestHandler):
            def do_GET(self):
                fixture.backend_requests.append(self.path)
                self.send_response(200)
                self.end_headers()

            def log_message(self, *args):
                pass

        class Frontend(Backend):
            def do_GET(self):
                fixture.frontend_requests.append(self.path)
                if self.path == "/frontend/redirect":
                    self.send_response(302)
                    self.send_header("Location", fixture.data["backend_url"] + "/other")
                    self.end_headers()
                    return
                if self.path == "/frontend/exit":
                    fixture.children[0].stdin.close()
                    fixture.children[0].wait(timeout=2)
                if self.path == "/frontend/trickle":
                    fixture.entered.set()
                    try:
                        self.wfile.write(b"HTTP/1.1 200 OK\r\n")
                        self.wfile.write(b"X-Test: abc\r\n")
                        self.wfile.flush()
                        fixture.remaining_deadline = signal.getitimer(signal.ITIMER_REAL)[0]
                        signal.pthread_kill(threading.main_thread().ident, signal.SIGALRM)
                        if not fixture.release_trickle.wait(timeout=5):
                            fixture.finished.set()
                            self.wfile.write(b"\r\n")
                    except ConnectionError:
                        pass
                    return
                late = (
                    self.path == "/frontend/late"
                    and fixture.frontend_requests.count(self.path) == 1
                )
                self.send_response(503 if late else 200)
                self.end_headers()

        def listen(handler):
            server = self.enterContext(HTTPServer(("127.0.0.1", 0), handler))
            thread = threading.Thread(target=server.serve_forever, args=(0.01,))
            thread.start()
            self.addCleanup(thread.join)
            self.addCleanup(server.shutdown)
            return f"http://127.0.0.1:{server.server_port}"

        self.children = [
            self.enterContext(
                subprocess.Popen(
                    [sys.executable, "-c", "import sys; sys.stdin.read()"],
                    stdin=subprocess.PIPE,
                )
            )
            for _ in range(2)
        ]
        self.data = {
            "pid": os.getpid(),
            "backend_pid": self.children[0].pid,
            "frontend_pid": self.children[1].pid,
            "backend_url": listen(Backend) + "/backend",
            "frontend_url": listen(Frontend) + "/frontend",
        }
        for key, field in PROCESS_FIELDS:
            self.data[field] = subprocess.check_output(
                ["ps", "-p", str(self.data[key]), "-o", "lstart="], text=True, timeout=2
            ).strip()

    def inspect(self, *args):
        stdout, stderr = io.StringIO(), io.StringIO()
        with (
            patch.object(sys, "argv", ["inspector", *args]),
            contextlib.redirect_stdout(stdout),
            contextlib.redirect_stderr(stderr),
        ):
            code = inspector.main()
        return code, stdout.getvalue(), stderr.getvalue()

    def test_unreachable_frontend_is_degraded_and_times_out(self):
        port = self.enterContext(socket.socket())
        port.bind(("127.0.0.1", 0))
        self.data["frontend_url"] = f"http://127.0.0.1:{port.getsockname()[1]}"
        discovered = Path.home() / ".codex/worktrees/one/kenn-forge/tmp/run/dev-ephemeral.json"
        discovered.parent.mkdir(parents=True)
        discovered.write_text(json.dumps(self.data))
        code, output, _ = self.inspect("--format", "json")
        self.assertEqual(code, 0)
        [row] = json.loads(output)
        self.assertEqual(row["status"], "degraded")
        self.assertEqual(row["status_file"], str(discovered))
        self.assertEqual(row["backend_url_status"], "http:200")

        discovered.rename(self.status)
        with (
            patch.dict(os.environ, {"http_proxy": self.data["backend_url"], "NO_PROXY": ""}),
            patch.object(urllib.request, "_opener", None),
            patch.object(
                inspector.time, "sleep", side_effect=lambda _: signal.raise_signal(signal.SIGALRM)
            ),
        ):
            code, output, error = self.inspect("--wait-ready", str(self.status))
        self.assertEqual(code, 1)
        self.assertEqual(self.backend_requests, ["/backend", "/backend"])
        self.assertIn("DEGRADED", output)
        self.assertIn("Timed out", error)
        self.assertIn(self.data["frontend_url"], error)
        self.assertIn(str(self.status), error)

    def test_wait_rechecks_both_urls_until_live(self):
        self.data["frontend_url"] += "/late"
        self.status.write_text(json.dumps(self.data))
        with contextlib.chdir(self.status.parent):
            code, output, error = self.inspect("--wait-ready", self.status.name, "--format", "json")
        self.assertEqual(code, 0, error)
        [row] = json.loads(output)
        self.assertEqual(Path(row["status_file"]), self.status.resolve())
        self.assertEqual(row["status"], "live")
        self.assertEqual(self.backend_requests, ["/backend"] * 2)
        self.assertEqual(self.frontend_requests, ["/frontend/late"] * 2)

    def test_redirect_counts_without_probing_the_target(self):
        self.data["frontend_url"] += "/redirect"
        self.status.write_text(json.dumps(self.data))
        code, output, error = self.inspect("--wait-ready", str(self.status), "--format", "json")
        self.assertEqual(code, 0, error)
        self.assertEqual(json.loads(output)[0]["frontend_url_status"], "http:302")
        self.assertEqual(self.backend_requests, ["/backend"])

    def test_process_start_times_across_terminal_environments(self):
        for key, field in PROCESS_FIELDS:
            stamp = subprocess.check_output(
                ["ps", "-p", str(self.data[key]), "-o", "lstart="],
                env=dict(os.environ, TZ="UTC", LC_ALL="C"),
                text=True,
                timeout=2,
            ).strip()
            self.data[field] = stamp + " UTC"
        self.status.write_text(json.dumps(self.data))
        with patch.dict(os.environ, {"TZ": "Pacific/Honolulu", "LC_ALL": "en_US.UTF-8"}):
            code, _, error = self.inspect("--wait-ready", str(self.status))
        self.assertEqual(code, 0, error)

    def test_unreaped_child_is_not_alive(self):
        child = self.children[0]
        child.stdin.close()
        # waitid(WNOWAIT) is unavailable on macOS with Python 3.11.
        deadline = time.monotonic() + 5
        while time.monotonic() < deadline:
            state = subprocess.check_output(
                ["ps", "-p", str(child.pid), "-o", "state="], text=True, timeout=2
            )
            if state.strip().startswith("Z"):
                break
            time.sleep(0.01)
        else:
            self.fail("fixture child did not enter zombie state")
        self.status.write_text(json.dumps(self.data))
        code, _, error = self.inspect("--wait-ready", str(self.status))
        self.assertEqual(code, 1)
        self.assertIn("backend pid", error)

    def test_each_pid_is_required_even_when_both_urls_respond(self):
        with subprocess.Popen([sys.executable, "-c", "pass"]) as exited:
            exited.wait()
        for key, field in PROCESS_FIELDS:
            for case, replacement in (
                ("dead", {key: exited.pid}),
                ("reused", {field: "Mon Jan  1 00:00:00 2001"}),
                ("missing", {field: ""}),
            ):
                with self.subTest(key=key, case=case):
                    self.status.write_text(json.dumps({**self.data, **replacement}))
                    code, output, error = self.inspect(
                        "--wait-ready", str(self.status), "--format", "json"
                    )
                    self.assertEqual(code, 1)
                    self.assertIn(str(self.status), error)
                    self.assertEqual(json.loads(output)[0]["status"], "degraded")
                    self.assertEqual(self.backend_requests, [])
                    self.assertEqual(self.frontend_requests, [])

    def test_malformed_url_identifies_the_field_and_status_file(self):
        for key in ("backend_url", "frontend_url"):
            with self.subTest(key=key):
                self.status.write_text(json.dumps({**self.data, key: "not-a-url"}))
                code, output, error = self.inspect(
                    "--wait-ready", str(self.status), "--format", "json"
                )
                self.assertEqual(code, 1)
                [row] = json.loads(output)
                self.assertEqual(row["status"], "invalid")
                self.assertIn(key, error)
                self.assertIn(str(self.status), error)

    def test_child_exiting_during_final_probe_prevents_success(self):
        self.data["frontend_url"] += "/exit"
        self.status.write_text(json.dumps(self.data))
        code, _, error = self.inspect("--wait-ready", str(self.status))
        self.assertEqual(code, 1)
        self.assertIn("backend pid", error)

    def test_deadline_interrupts_lookup_and_trickling_headers(self):
        def slow_lookup(_):
            self.entered.set()
            self.remaining_deadline = signal.getitimer(signal.ITIMER_REAL)[0]
            signal.raise_signal(signal.SIGALRM)
            self.finished.set()
            return "fixture"

        self.data["frontend_url"] += "/trickle"
        self.status.write_text(json.dumps(self.data))
        for operation in ("lookup", "headers"):
            self.entered.clear()
            self.finished.clear()
            self.release_trickle.clear()
            self.remaining_deadline = None
            with (
                self.subTest(operation=operation),
                patch.object(inspector, "branch_name", side_effect=slow_lookup)
                if operation == "lookup"
                else contextlib.nullcontext(),
            ):
                try:
                    code, _, error = self.inspect("--wait-ready", str(self.status))
                finally:
                    self.release_trickle.set()
                self.assertTrue(self.entered.is_set())
                self.assertIsNotNone(self.remaining_deadline)
                self.assertGreater(self.remaining_deadline, 0)
                self.assertFalse(self.finished.is_set())
                self.assertEqual(code, 1)
                self.assertIn("Timed out", error)
                self.assertIn(str(self.status), error)
                if operation == "headers":
                    self.assertIn(self.data["frontend_url"], error)
