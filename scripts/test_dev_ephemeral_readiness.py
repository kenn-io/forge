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
        self.home = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.status = self.home / "worktrees" / "one" / "kenn-forge" / "tmp" / "run" / "dev-ephemeral.json"
        self.status.parent.mkdir(parents=True)
        self.requests = {"backend": 0, "frontend": 0}
        self.frontend_late = False
        self.frontend_redirect = False
        self.clock = 0.0
        fixture = self

        class Handler(BaseHTTPRequestHandler):
            def do_GET(self):
                name = self.path.strip("/")
                fixture.requests[name] = fixture.requests.get(name, 0) + 1
                if name == "frontend" and fixture.frontend_redirect:
                    self.send_response(302)
                    self.send_header("Location", "/missing")
                    self.end_headers()
                    return
                late = name == "frontend" and fixture.frontend_late and fixture.requests[name] == 1
                self.send_response(404 if name == "missing" else 503 if late else 200)
                self.end_headers()

            def log_message(self, *args):
                pass

        def listen():
            server = self.enterContext(HTTPServer(("127.0.0.1", 0), Handler))
            thread = threading.Thread(target=server.serve_forever, args=(0.01,))
            thread.start()
            self.addCleanup(thread.join)
            self.addCleanup(server.shutdown)
            return f"http://127.0.0.1:{server.server_port}"

        children = [self.enterContext(subprocess.Popen([sys.executable, "-c", "import sys; sys.stdin.read()"], stdin=subprocess.PIPE)) for _ in range(2)]
        self.data = {"pid": os.getpid(), "backend_pid": children[0].pid, "frontend_pid": children[1].pid, "backend_url": listen() + "/backend", "frontend_url": listen() + "/frontend"}
        self.enterContext(patch.dict(os.environ, {"HTTP_PROXY": "http://127.0.0.1:9", "http_proxy": "http://127.0.0.1:9"}, clear=True))

    def run_inspector(self, *args):
        self.status.write_text(json.dumps(self.data))
        out, err = io.StringIO(), io.StringIO()
        def sleep(seconds):
            self.clock += seconds
        with (patch.object(sys, "argv", ["inspector", *map(str, args)]),
              patch.object(inspector.time, "monotonic", side_effect=lambda: self.clock),
              patch.object(inspector.time, "sleep", side_effect=sleep),
              contextlib.redirect_stdout(out), contextlib.redirect_stderr(err)):
            code = inspector.main()
        return code, json.loads(out.getvalue()), err.getvalue()

    def test_refused_frontend_expires_and_discovery_finds_file(self):
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        self.data["frontend_url"] = f"http://127.0.0.1:{port}/frontend"
        code, rows, err = self.run_inspector("--wait-ready", self.status, "--format", "json")
        self.assertEqual(code, 1)
        self.assertEqual(rows[0]["status"], "degraded")
        self.assertIn(self.data["frontend_url"], err)
        self.assertIn(str(self.status), err)
        self.assertEqual(self.clock, 180)
        _, rows, _ = self.run_inspector("--worktrees-root", self.home / "worktrees", "--format", "json")
        self.assertEqual(rows[0]["status_file"], str(self.status))

    def test_retries_both_urls(self):
        self.frontend_late = True
        code, rows, _ = self.run_inspector("--wait-ready", self.status, "--format", "json")
        self.assertEqual(code, 0)
        self.assertEqual(rows[0]["status"], "live")
        self.assertEqual(self.requests, {"backend": 2, "frontend": 2})

    def test_redirect_is_ready_without_requesting_target(self):
        self.frontend_redirect = True
        code, rows, _ = self.run_inspector("--wait-ready", self.status, "--format", "json")
        self.assertEqual(code, 0)
        self.assertEqual(rows[0]["status"], "live")
        self.assertNotIn("missing", self.requests)

    def test_malformed_url_is_degraded(self):
        self.data["frontend_url"] = "bad"
        code, rows, err = self.run_inspector("--wait-ready", self.status, "--format", "json")
        self.assertEqual(code, 1)
        self.assertEqual(rows[0]["status"], "degraded")
        self.assertNotIn("Traceback", err)
        self.assertIn("bad", err)
        self.assertIn(str(self.status), err)

    def test_dead_pid_skips_requests(self):
        for field in ("pid", "backend_pid", "frontend_pid"):
            with self.subTest(field=field):
                original = self.data[field]
                self.data[field] = 0
                code, _, _ = self.run_inspector("--wait-ready", self.status, "--format", "json")
                self.assertEqual(code, 1)
                self.assertEqual(self.requests, {"backend": 0, "frontend": 0})
                self.assertEqual(self.clock, 0)
                self.data[field] = original

    def test_deadline_expires_between_probes(self):
        def probe(url, timeout):
            self.clock += 181
            return inspector.Check(True, "http:200")

        with patch.object(inspector, "http_check", side_effect=probe) as check:
            code, rows, err = self.run_inspector("--wait-ready", self.status, "--format", "json")
        self.assertEqual(check.call_count, 1)
        self.assertEqual(code, 1)
        self.assertEqual(rows[0]["status"], "degraded")
        self.assertIn(self.data["frontend_url"], err)
        self.assertIn(str(self.status), err)

    def test_all_dead_pids_report_unchecked_urls(self):
        for field in ("pid", "backend_pid", "frontend_pid"):
            self.data[field] = 0
        code, rows, _ = self.run_inspector("--wait-ready", self.status, "--format", "json")
        self.assertEqual(code, 1)
        self.assertEqual(rows[0]["reason"], "no recorded PIDs are alive")
        self.assertEqual(self.requests, {"backend": 0, "frontend": 0})
