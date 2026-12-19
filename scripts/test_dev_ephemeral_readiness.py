import contextlib
import io
import json
import os
import socket
import subprocess
import sys
import tempfile
import threading
import unittest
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
        requests = self.requests

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                requests.append(self.path)
                late = self.path == "/frontend/late" and requests.count(self.path) == 1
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
        children = [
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
            "backend_pid": children[0].pid,
            "frontend_pid": children[1].pid,
            "backend_url": url + "/backend",
            "frontend_url": url + "/frontend",
        }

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
