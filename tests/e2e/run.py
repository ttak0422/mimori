"""Run isolated editors against the real Goda host and local Codex fixtures."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import struct
import subprocess
import sys
import tempfile
import time

here = Path(__file__).resolve().parent


def stop_daemon(home):
    # Use the process serving this test's unique profile, even if the
    # Codex fixture failed to start. No PID files or process name matches.
    profile = home / "state/codex"
    digest = hashlib.sha256(os.fsencode(profile)).hexdigest()
    endpoint = Path(f"/tmp/mimori-{os.getuid()}-{digest}/run.sock")
    if endpoint.is_socket():
        with socket.socket(socket.AF_UNIX) as connection:
            connection.settimeout(3)
            connection.connect(str(endpoint))
            if sys.platform == "darwin":
                pid = connection.getsockopt(0, 2)  # SOL_LOCAL, LOCAL_PEERPID
            else:
                creds = connection.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12)
                pid, _, _ = struct.unpack("iII", creds)
            if pid <= 1 or os.getsid(pid) != pid:
                raise RuntimeError("expected a detached daemon for the test profile")
            os.kill(pid, signal.SIGTERM)
        deadline = time.monotonic() + 5
        with (profile / "daemon.lock").open() as lock:
            while True:
                try:
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    break
                except BlockingIOError:
                    if time.monotonic() > deadline:
                        raise
                    time.sleep(0.02)
        endpoint.unlink(missing_ok=True)
    if endpoint.parent.is_dir():
        endpoint.parent.rmdir()


def check(home, args, scenario):
    (home / "project").mkdir()
    (home / "bin").mkdir()
    (home / "alias").symlink_to(home / "state", target_is_directory=True)
    codex = home / "bin/codex"
    fixture = "review.py" if scenario == "review" else "codex.py"
    codex.write_text(f"#!{sys.executable}\n" + (here / fixture).read_text())
    codex.chmod(0o700)
    nvim = shutil.which("nvim")
    assert nvim, "nvim must be on PATH"

    def editor(step, expected):
        env = dict(HOME=home, PATH=codex.parent, NVIM_APPNAME=f"nvim-{step}",
                   FIXTURE_PROVIDER_KEY="test-only",
                   MIMORI_TEST_HOST=args.host.resolve(), MIMORI_TEST_STEP=step,
                   MIMORI_STATE_DIR=home / ("alias" if step in ("approve", "answer") else "state"),
                   MIMORI_TEST_CLAUDE="1" if args.with_claude else "0",
                   MIMORI_TEST_GODA=args.goda.resolve(), MIMORI_TEST_PLUGIN=args.plugin.resolve())
        if args.work_cli:
            env["MIMORI_TEST_CLI"] = args.work_cli.resolve()
        subprocess.run([nvim, "--headless", "-u", "NONE", "-i", "NONE", "-n",
                        "-l", here / "editor.lua"], env=env, cwd=home / "project",
                       check=True, timeout=30)
        events = (home / "events").read_text().splitlines()
        assert events == expected, (step, events)

    if scenario == "history":
        # A saved native ID with no local transcript, as in the original index.
        profile = home / "state/codex"
        profile.mkdir(parents=True, mode=0o700)
        profile.parent.chmod(0o700)
        index = profile / "threads.json"
        cwd = str(home / "project")
        old = dict(ID="old", Title="Old conversation", Cwd=cwd, Native="prior",
                   Status="completed", Updated=10, Unread=True)
        # Starting a daemon just to cache history must not replay unsent work.
        pending = dict(ID="side", ParentID="old", Title="Side chat", Cwd=cwd, Native="branch",
                       Status="running", Run="later", Runs=[dict(ID="later", Phase="accepted")],
                       Outbox=dict(Run="later", Prompt="do not send", Until=int(time.time() * 1000) + 60000))
        index.write_text(json.dumps([old, pending]))
        index.chmod(0o600)
        (home / "events").touch()
        read = ["spawn", "initialize", "thread/read"]
        events = read + read + ["thread/turns/list"]
        try:
            editor("disabled", [])
            editor("import", events)
            stop_daemon(home)
            assert "private-" not in index.read_text()
            assert any(t.get("Outbox", {}).get("Run") == "later" for t in json.loads(index.read_text())["Threads"])
            editor("cached", events)
        finally:
            stop_daemon(home)
        return
    if scenario == "review":
        started = ["spawn", "request", "reviewer"]
        done = started + ["answered", "continued"]
        try:
            editor("delegate", started)
            editor("answer", done)
            stop_daemon(home)
            editor("restored", done)
            for name in ("orchestration.db", "codex/threads.json"):
                assert b"private-" not in (home / "state" / name).read_bytes()
        finally:
            stop_daemon(home)
        return
    launch = ["spawn", "initialize"]
    started = launch + ["thread/start", "first"]
    answered = started + ["thread/fork", "question", "more", "accept", "blue", "sketch revised"] + launch + ["model/list", "follow-up"]
    answered += ["turn/steer queued correction", "turn/steer direct correction"]
    try:
        editor("start", started)
        if args.with_claude:
            # Make a second CLI discoverable after the initial choice. Neither
            # changing that choice nor opening a draft should invoke this CLI.
            claude = home / "bin/claude"
            claude.write_text(f"#!{sys.executable}\nfrom pathlib import Path\n"
                              "(Path.home() / 'claude-invoked').touch()\nraise SystemExit(1)\n")
            claude.chmod(0o700)
        editor("approve", answered)
        stop_daemon(home)
        editor("resume", answered + launch + ["thread/resume", "again", "turn/interrupt"])
        assert not (home / "claude-invoked").exists()
    finally:
        stop_daemon(home)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("host", type=Path, help="mimori-goda executable")
    parser.add_argument("goda", type=Path, help="goda.vim runtime path")
    parser.add_argument("plugin", type=Path, nargs="?", default=here.parents[1])
    parser.add_argument("--with-claude", action="store_true", help="exercise a host built with the Claude SDK")
    parser.add_argument("--work-cli", type=Path, help="test work snapshots with this mimori executable")
    args = parser.parse_args()
    for scenario in ("chat", "review", "history"):
        with tempfile.TemporaryDirectory() as tmp:
            check(Path(tmp).resolve(), args, scenario)
    print("Goda harness selection, approval, reconnect, question, process reuse, steer, history, resume, interrupt and review passed")
