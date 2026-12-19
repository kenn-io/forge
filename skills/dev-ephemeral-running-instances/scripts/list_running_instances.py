#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# ///
"""List kenn-forge dev-ephemeral instances across Codex worktrees."""

from __future__ import annotations

import argparse
import http.client
import json
import os
import shlex
import signal
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass
from pathlib import Path
from typing import Any

READY_TIMEOUT = 180


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        # Classify the selected listener's 3xx, without contacting its target.
        return None


DIRECT_HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())


class ReadinessExpired(Exception):
    pass


@dataclass(frozen=True)
class Check:
    alive: bool
    detail: str


@dataclass(frozen=True)
class Instance:
    status: str
    worktree: str
    run_dir: str
    branch: str
    status_file: str
    pid: str
    pid_check: Check
    backend_pid: str
    backend_pid_check: Check
    frontend_pid: str
    frontend_pid_check: Check
    backend_url: str
    backend_http_check: Check
    frontend_url: str
    frontend_http_check: Check
    reason: str


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        description="List kenn-forge dev-ephemeral instances and health checks."
    )
    source = parser.add_mutually_exclusive_group()
    source.add_argument(
        "--worktrees-root",
        default=str(Path.home() / ".codex" / "worktrees"),
        help="Root directory containing Codex git worktrees.",
    )
    source.add_argument(
        "--wait-ready",
        type=Path,
        metavar="STATUS_FILE",
        help=f"Wait up to {READY_TIMEOUT}s for this stack only. Exit 1 unless live.",
    )
    parser.add_argument(
        "--timeout",
        type=float,
        default=1.5,
        help="HTTP probe timeout in seconds.",
    )
    parser.add_argument(
        "--format",
        choices=("text", "json"),
        default="text",
        help="Output format.",
    )
    parser.add_argument(
        "--status",
        choices=("all", "live", "degraded", "stale", "invalid"),
        default="all",
        help="Filter rows by classification.",
    )
    parser.add_argument(
        "--exclude-worktree",
        action="append",
        default=[],
        help="Worktree path to exclude from output; may be passed more than once.",
    )
    parser.add_argument(
        "--emit-stop-commands",
        action="store_true",
        help="Print clean dev-ephemeral stop commands for matching non-invalid rows.",
    )
    args = parser.parse_args()
    if not 0 < args.timeout <= threading.TIMEOUT_MAX:
        parser.error(f"--timeout must be positive and at most {threading.TIMEOUT_MAX:g} seconds")
    if args.wait_ready and (
        args.status != "all" or args.exclude_worktree or args.emit_stop_commands
    ):
        parser.error("--wait-ready cannot be combined with listing filters or stop commands")
    return args


def discover_status_files(worktrees_root: Path) -> list[Path]:
    if not worktrees_root.exists():
        return []
    return sorted(worktrees_root.glob("*/kenn-forge/tmp/**/dev-ephemeral.json"))


def find_worktree(path: Path) -> Path:
    for parent in path.parents:
        if (parent / ".git").exists():
            return parent
    marker = "/tmp/"
    text = str(path)
    if marker in text:
        return Path(text.split(marker, 1)[0])
    return path.parent


def branch_name(worktree: Path) -> str:
    branch = run_git(worktree, ["branch", "--show-current"])
    if branch:
        return branch
    short_sha = run_git(worktree, ["rev-parse", "--short", "HEAD"])
    if short_sha:
        return f"detached HEAD ({short_sha})"
    return "unknown"


def run_git(worktree: Path, args: list[str]) -> str:
    try:
        result = subprocess.run(
            ["git", "-C", str(worktree), *args],
            check=False,
            text=True,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
        )
    except OSError:
        return ""
    if result.returncode != 0:
        return ""
    return result.stdout.strip()


def pid_check(pid: Any, started_at: Any) -> Check:
    if type(pid) is not int or pid <= 0 or not isinstance(started_at, str) or not started_at:
        return Check(False, "missing pid or start time")
    # Match tools/devephemeral.processStartTime. Unmarked legacy timestamps
    # still use the launcher's local time and locale.
    env = None
    if started_at.endswith(" UTC"):
        env = dict(os.environ, TZ="UTC", LC_ALL="C")
        started_at = started_at.removesuffix(" UTC")
    try:
        state, actual = (
            subprocess.check_output(
                ["ps", "-p", str(pid), "-o", "state=", "-o", "lstart="],
                env=env,
                text=True,
                stderr=subprocess.DEVNULL,
            )
            .strip()
            .split(None, 1)
        )
    except (OSError, ValueError, subprocess.CalledProcessError):
        return Check(False, "cannot verify process")
    if state.startswith("Z"):
        return Check(False, "zombie")
    if actual != started_at:
        return Check(False, "start time mismatch")
    return Check(True, "alive")


def valid_http_url(url: Any) -> bool:
    if not isinstance(url, str):
        return False
    try:
        parsed = urllib.parse.urlsplit(url)
        return parsed.scheme in ("http", "https") and bool(parsed.hostname) and parsed.port != 0
    except ValueError:
        return False


def http_check(url: str, timeout: float) -> Check:
    try:
        with DIRECT_HTTP.open(url, timeout=timeout) as response:
            status = response.getcode()
    except urllib.error.HTTPError as exc:
        with exc:
            return Check(200 <= exc.code < 400, f"http:{exc.code}")
    except (OSError, ValueError, http.client.HTTPException) as exc:
        return Check(False, type(exc).__name__)
    return Check(200 <= status < 400, f"http:{status}")


def make_instance(status_file: Path, timeout: float, *, wait: bool = False) -> Instance:
    worktree = status_file.parent
    run_dir = status_file.parent.name
    branch = "unknown"

    def invalid(reason: str, detail: str) -> Instance:
        failed = Check(False, detail)
        return Instance(
            status="invalid",
            worktree=str(worktree),
            run_dir=run_dir,
            branch=branch,
            status_file=str(status_file),
            pid="",
            pid_check=failed,
            backend_pid="",
            backend_pid_check=failed,
            frontend_pid="",
            frontend_pid_check=failed,
            backend_url="",
            backend_http_check=failed,
            frontend_url="",
            frontend_http_check=failed,
            reason=reason,
        )

    try:
        worktree = find_worktree(status_file)
        branch = branch_name(worktree)
        data = json.loads(status_file.read_text())
        if not isinstance(data, dict):
            return invalid("status file JSON is not an object", "not-object")
        for key in ("backend_url", "frontend_url"):
            if not valid_http_url(data.get(key)):
                return invalid(f"invalid {key}", "invalid URL")
    except (OSError, ValueError) as exc:
        return invalid(f"cannot parse status file: {type(exc).__name__}", type(exc).__name__)
    except ReadinessExpired:
        return invalid("Timed out reading stack metadata", "timeout")

    def check_pids() -> tuple[Check, Check, Check]:
        return (
            pid_check(data.get("pid"), data.get("pid_started_at")),
            pid_check(data.get("backend_pid"), data.get("backend_started_at")),
            pid_check(data.get("frontend_pid"), data.get("frontend_started_at")),
        )

    probes = {}
    pending = None
    reason = ""
    try:
        while True:
            pid_checks = check_pids()
            if wait and not all(check.alive for check in pid_checks):
                break
            for key in ("backend_url", "frontend_url"):
                pending = key
                probes[key] = http_check(data[key], timeout)
                pending = None
            if not wait:
                break
            if all(check.alive for check in probes.values()):
                # The launcher or a child may have exited during either GET.
                pid_checks = check_pids()
                break
            time.sleep(0.5)
    except ReadinessExpired:
        if pending:
            probes[pending] = Check(False, "timeout")
        elif len(probes) < 2 or all(check.alive for check in probes.values()):
            return invalid("Timed out verifying processes", "timeout")
        failures = summarize_failures({data[key]: check for key, check in probes.items()})
        reason = f"Timed out waiting for {failures}"

    launcher, backend_pid, frontend_pid = pid_checks
    backend_http = probes.get("backend_url", Check(False, "not checked"))
    frontend_http = probes.get("frontend_url", Check(False, "not checked"))
    http_checks = (backend_http, frontend_http)
    full_health = all(check.alive for check in (*pid_checks, *http_checks))
    any_health = any(check.alive for check in (*pid_checks, *http_checks))

    if full_health:
        status = "live"
    else:
        status = "degraded" if any_health else "stale"
        reason = reason or summarize_failures(
            {
                "launcher pid": launcher,
                "backend pid": backend_pid,
                "frontend pid": frontend_pid,
                "backend url": backend_http,
                "frontend url": frontend_http,
            }
        )

    return Instance(
        status=status,
        worktree=str(worktree),
        run_dir=run_dir,
        branch=branch,
        status_file=str(status_file),
        pid=str(data.get("pid", "")),
        pid_check=launcher,
        backend_pid=str(data.get("backend_pid", "")),
        backend_pid_check=backend_pid,
        frontend_pid=str(data.get("frontend_pid", "")),
        frontend_pid_check=frontend_pid,
        backend_url=str(data.get("backend_url", "")),
        backend_http_check=backend_http,
        frontend_url=str(data.get("frontend_url", "")),
        frontend_http_check=frontend_http,
        reason=reason,
    )


def summarize_failures(checks: dict[str, Check]) -> str:
    failures = [f"{name} {check.detail}" for name, check in checks.items() if not check.alive]
    return "; ".join(failures)


def wait_ready(status_file: Path, timeout: float) -> Instance:
    # urllib's timeout limits individual reads. Interrupt even a peer that
    # trickles headers, and include Git and process lookups in the same budget.
    def expire(signum, frame):
        raise ReadinessExpired

    previous = signal.signal(signal.SIGALRM, expire)
    try:
        signal.setitimer(signal.ITIMER_REAL, READY_TIMEOUT)
        instance = make_instance(status_file, timeout, wait=True)
    finally:
        signal.setitimer(signal.ITIMER_REAL, 0)
        signal.signal(signal.SIGALRM, previous)
    if instance.status != "live":
        print(f"Not ready at {status_file}: {instance.reason}", file=sys.stderr)
    return instance


def instance_to_dict(instance: Instance) -> dict[str, Any]:
    return {
        "status": instance.status,
        "worktree": instance.worktree,
        "run_dir": instance.run_dir,
        "branch": instance.branch,
        "status_file": instance.status_file,
        "pid": instance.pid,
        "pid_status": instance.pid_check.detail,
        "backend_pid": instance.backend_pid,
        "backend_pid_status": instance.backend_pid_check.detail,
        "frontend_pid": instance.frontend_pid,
        "frontend_pid_status": instance.frontend_pid_check.detail,
        "backend_url": instance.backend_url,
        "backend_url_status": instance.backend_http_check.detail,
        "frontend_url": instance.frontend_url,
        "frontend_url_status": instance.frontend_http_check.detail,
        "reason": instance.reason,
    }


def print_text(instances: list[Instance]) -> None:
    if not instances:
        print("No dev-ephemeral status files found.")
        return

    for status in ("live", "degraded", "stale", "invalid"):
        rows = [instance for instance in instances if instance.status == status]
        if not rows:
            continue
        print(f"{status.upper()} ({len(rows)})")
        for instance in rows:
            print(f"- worktree: {instance.worktree}")
            print(f"  run: {instance.run_dir}")
            print(f"  branch: {instance.branch}")
            print(
                "  pids: "
                f"launcher {instance.pid} ({instance.pid_check.detail}), "
                f"backend {instance.backend_pid} ({instance.backend_pid_check.detail}), "
                f"frontend {instance.frontend_pid} ({instance.frontend_pid_check.detail})"
            )
            print(
                "  urls: "
                f"backend {instance.backend_url} ({instance.backend_http_check.detail}), "
                f"frontend {instance.frontend_url} ({instance.frontend_http_check.detail})"
            )
            if instance.reason:
                print(f"  reason: {instance.reason}")
        print()


def print_stop_commands(instances: list[Instance]) -> None:
    targets = [instance for instance in instances if instance.status != "invalid"]
    if not targets:
        print("No stoppable dev-ephemeral status files matched.")
        return

    print("STOP TARGETS")
    for instance in targets:
        print(f"- {instance.worktree}")
        print(f"  run: {instance.run_dir}")
        print(f"  status: {instance.status}")
        print(f"  status_file: {instance.status_file}")
        print(f"  backend: {instance.backend_url} ({instance.backend_http_check.detail})")
        print(f"  frontend: {instance.frontend_url} ({instance.frontend_http_check.detail})")
        if instance.reason:
            print(f"  reason: {instance.reason}")

    print()
    print("STOP COMMANDS")
    for instance in targets:
        print(f"go run ./tools/devephemeral -stop -status {shlex.quote(instance.status_file)}")


def filter_excluded_worktrees(instances: list[Instance], excluded: list[str]) -> list[Instance]:
    if not excluded:
        return instances
    excluded_paths = {str(Path(path).expanduser().resolve()) for path in excluded}
    return [
        instance
        for instance in instances
        if str(Path(instance.worktree).expanduser().resolve()) not in excluded_paths
    ]


def main() -> int:
    args = parse_args()
    if args.wait_ready:
        instances = [wait_ready(args.wait_ready.expanduser().absolute(), args.timeout)]
    else:
        status_files = discover_status_files(Path(args.worktrees_root).expanduser())
        instances = [make_instance(path, args.timeout) for path in status_files]
        instances = filter_excluded_worktrees(instances, args.exclude_worktree)
        if args.status != "all":
            instances = [instance for instance in instances if instance.status == args.status]

    if args.emit_stop_commands:
        print_stop_commands(instances)
    elif args.format == "json":
        print(json.dumps([instance_to_dict(instance) for instance in instances], indent=2))
    else:
        print_text(instances)
    return 1 if args.wait_ready and instances[0].status != "live" else 0


if __name__ == "__main__":
    sys.exit(main())
