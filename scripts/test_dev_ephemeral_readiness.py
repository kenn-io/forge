import contextlib
import io
import json
import os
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


class DevEphemeralReadinessTest(unittest.TestCase):
    def setUp(self):
        home = Path(self.enterContext(tempfile.TemporaryDirectory()))
        env = {"PATH": os.environ["PATH"], "HOME": str(home), "NO_PROXY": "*"}
        self.enterContext(patch.dict(os.environ, env, clear=True))
        self.status = home / "custom run" / "dev-ephemeral.json"
        self.status.parent.mkdir()
        self.requests = []
        fixture = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                fixture.requests.append(self.path)
                if self.path == "/frontend/exit":
                    fixture.children[0].stdin.close()
                    fixture.children[0].wait(timeout=2)
                if self.path == "/frontend/trickle":
                    try:
                        self.wfile.write(b"HTTP/1.1 200 OK\r\n")
                        for _ in range(20):
                            self.wfile.write(b"X-Test: abc\r\n")
                            time.sleep(0.08)
                        self.wfile.write(b"\r\n")
                    except ConnectionError:
                        pass
                    return
                late = self.path == "/frontend/late" and fixture.requests.count(self.path) == 1
                self.send_response(503 if late else 200)
                self.end_headers()

            def log_message(self, *args):
                pass

        server = self.enterContext(HTTPServer(("127.0.0.1", 0), Handler))
        thread = threading.Thread(target=server.serve_forever, args=(0.01,))
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        url = f"http://127.0.0.1:{server.server_port}"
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
            "backend_url": url + "/backend",
            "frontend_url": url + "/frontend",
        }
        for key, field in (
            ("pid", "pid_started_at"),
            ("backend_pid", "backend_started_at"),
            ("frontend_pid", "frontend_started_at"),
        ):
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
        with patch.object(inspector, "READY_TIMEOUT", 0.1):
            code, output, error = self.inspect("--wait-ready", str(self.status))
        self.assertEqual(code, 1)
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
        self.assertEqual(self.requests, ["/backend", "/frontend/late"] * 2)

    def test_each_pid_is_required_even_when_both_urls_respond(self):
        with subprocess.Popen([sys.executable, "-c", "pass"]) as exited:
            exited.wait()
        for key in ("pid", "backend_pid", "frontend_pid"):
            with self.subTest(key=key):
                self.status.write_text(json.dumps({**self.data, key: exited.pid}))
                code, output, _ = self.inspect("--wait-ready", str(self.status), "--format", "json")
                self.assertEqual(code, 1)
                [row] = json.loads(output)
                self.assertEqual(row["status"], "degraded")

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

    def test_probe_timeout_must_be_positive_and_finite(self):
        for value in ("-1", "0", "nan", "inf"):
            with self.subTest(value=value):
                with self.assertRaises(SystemExit) as error:
                    self.inspect("--wait-ready", str(self.status), "--timeout", value)
                self.assertEqual(error.exception.code, 2)

    def test_reused_pids_and_ports_cannot_pass(self):
        for key in ("pid_started_at", "backend_started_at", "frontend_started_at"):
            for value in ("prior process", ""):
                with self.subTest(key=key, value=value):
                    self.status.write_text(json.dumps({**self.data, key: value}))
                    code, _, error = self.inspect("--wait-ready", str(self.status))
                    self.assertEqual(code, 1)
                    self.assertIn(str(self.status), error)
        for key in ("pid_started_at", "backend_started_at", "frontend_started_at"):
            del self.data[key]
        self.status.write_text(json.dumps(self.data))
        code, _, error = self.inspect("--wait-ready", str(self.status))
        self.assertEqual(code, 1)
        self.assertIn("start time", error)
        self.assertEqual(self.requests, [])

    def test_child_exiting_during_final_probe_prevents_success(self):
        self.data["frontend_url"] += "/exit"
        self.status.write_text(json.dumps(self.data))
        code, _, error = self.inspect("--wait-ready", str(self.status))
        self.assertEqual(code, 1)
        self.assertIn("backend pid", error)

    def test_trickling_headers_cannot_extend_the_readiness_deadline(self):
        self.data["frontend_url"] += "/trickle"
        self.status.write_text(json.dumps(self.data))
        start = time.monotonic()
        with patch.object(inspector, "READY_TIMEOUT", 0.5):
            code, _, error = self.inspect("--wait-ready", str(self.status))
        self.assertLess(time.monotonic() - start, 1.3)
        self.assertEqual(code, 1)
        self.assertIn(self.data["frontend_url"], error)
        self.assertIn(str(self.status), error)

    def test_branch_lookup_shares_the_readiness_deadline(self):
        self.status.write_text(json.dumps(self.data))
        with (
            patch.object(inspector, "READY_TIMEOUT", 0.1),
            patch.object(inspector, "branch_name", side_effect=lambda _: time.sleep(1)),
        ):
            code, _, error = self.inspect("--wait-ready", str(self.status))
        self.assertEqual(code, 1)
        self.assertIn("Timed out", error)
        self.assertIn(str(self.status), error)

    def test_proxy_cannot_answer_for_a_closed_port(self):
        reserved = self.enterContext(socket.socket())
        reserved.bind(("127.0.0.1", 0))
        self.data["frontend_url"] = f"http://127.0.0.1:{reserved.getsockname()[1]}"
        self.status.write_text(json.dumps(self.data))
        with (
            patch.dict(os.environ, {"http_proxy": self.data["backend_url"], "NO_PROXY": ""}),
            patch.object(urllib.request, "_opener", None),
            patch.object(inspector, "READY_TIMEOUT", 0.3),
        ):
            code, _, error = self.inspect("--wait-ready", str(self.status))
        self.assertEqual(code, 1)
        self.assertIn(self.data["frontend_url"], error)
        self.assertNotIn(self.data["frontend_url"], self.requests)
