"""Compare the same v1 fixture on two mimori-goda builds, one execution per build.

The two readers use the actual editor socket protocol. Only the provider is fake.
No real provider binary, credentials, user settings or repositories are needed.
"""

import argparse
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
import json
import math
import os
from pathlib import Path
import resource
import shlex
import socket
from statistics import median
import subprocess
import sys
from tempfile import TemporaryDirectory
from time import monotonic, perf_counter_ns, sleep, time_ns


def provider():
    assert sys.argv[2:5] == ["app-server", "--listen", "stdio://"]
    assert os.environ["MIMORI_BENCH"] == "1"

    def send(**frame):
        print(json.dumps(frame, ensure_ascii=False), flush=True)

    for line in sys.stdin:
        frame = json.loads(line)
        method = frame.get("method")
        if not method or method == "initialized":
            continue
        ticket = frame["id"]
        if method == "initialize":
            send(id=ticket, result={})
        elif method in ("thread/start", "thread/resume"):
            native = frame["params"].get("threadId", f"native-{perf_counter_ns()}")
            send(id=ticket, result=dict(thread=dict(id=native), model="fixture"))
        elif method == "turn/start":
            turn = f"turn-{perf_counter_ns()}"
            send(id=ticket, result=dict(turn=dict(id=turn)))
            send(method="item/agentMessage/delta",
                 params=dict(threadId=native, turnId=turn, itemId="m", delta="日本語の応答\n" * 65536))
            params = dict(threadId=native, turnId=turn, itemId="ask",
                          questions=[dict(id="c", header="選択", question="次に進みますか？")])
            # Python <3.10 on macOS has process-local perf_counter epochs.
            Path("stamp").write_text(str(time_ns()))
            send(id="ask", method="item/tool/requestUserInput", params=params)
        elif method == "turn/interrupt":
            send(id=ticket, result={})
            send(method="turn/completed",
                 params=dict(threadId=native, turn=dict(id=turn, status="interrupted")))
        else:
            raise ValueError(method)


def fixture(root):
    directory, repo = root / "codex", root / "project"
    directory.mkdir(mode=0o700)
    repo.mkdir(mode=0o700)
    stub = root / "codex-bin"
    stub.mkdir()
    script = stub / "codex"
    argv = [sys.executable, str(Path(__file__).resolve()), "--fixture"]
    script.write_text("#!/bin/sh\nexec " + shlex.join(argv) + ' "$@"\n')
    script.chmod(0o700)
    env = dict(PATH=f"{stub}:/usr/bin:/bin", HOME=str(root), TMPDIR=str(root),
               MIMORI_BENCH="1", LANG="en_US.UTF-8", PYTHONUTF8="1")
    rows = []
    for i in range(600):
        row = dict(ID=f"chat-{i:03}", Title=f"設計と確認 {i}", Cwd=str(repo), Updated=i + 1,
                   Status="completed", Archived=i >= 100, Result=f"turn-{i:03}",
                   Transcript="PRIVATE 本文を一覧に含めない\n" * (2600 if i < 2 else 450))
        if 50 <= i < 100:
            row["ParentID"] = f"chat-{i-50:03}"
        rows.append(row)
    file = directory / "threads.json"
    file.write_text(json.dumps(rows, ensure_ascii=False))
    file.chmod(0o600)
    return directory, repo, env


def histogram(times):
    return dict(n=len(times), median_ms=round(median(times), 3),
                p95_ms=round(sorted(times)[math.ceil(.95 * len(times)) - 1], 3))


def usage(path):
    return sum(p.stat().st_size for p in path.rglob("*") if p.is_file())


def measure(executable, root, samples):
    directory, repo, env = fixture(root)
    digest = sha256(os.fsencode(directory)).hexdigest()
    sockdir = Path(f"/tmp/mimori-{os.getuid()}-{digest}")
    endpoint = sockdir / "run.sock"
    if sockdir.exists():
        raise FileExistsError(sockdir)
    db_bytes = usage(directory)

    def call(op="list", **kwargs):
        request = dict(Op=op, Provider="codex", Dir=str(directory), **kwargs)
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as s:
            s.settimeout(8)
            s.connect(str(endpoint))
            s.sendall(json.dumps(request).encode() + b"\n")
            with s.makefile("rb") as reader:
                data = reader.readline()
        result = json.loads(data)
        if result.get("Error") or result.get("Warning"):
            raise RuntimeError((result["Error"], result["Warning"]))
        if op == "list" and not kwargs and (b"PRIVATE" in data or result["Text"] or result["Pending"]):
            raise AssertionError("summary included private data")
        return result, len(data)

    def read_history(i):
        response, n = call(ID=f"chat-{i:03}")
        assert response["Text"].startswith("PRIVATE")
        return n

    def until(thread, check):
        deadline = monotonic() + 6
        while monotonic() < deadline:
            response, _ = call()
            row = next(r for r in response["Threads"] if r["ID"] == thread)
            if check(row):
                return row
            if row["Status"] in ("failed", "disconnected"):
                raise RuntimeError(row)
            sleep(.005)
        raise TimeoutError(row)

    result = dict(fixture_bytes=db_bytes)
    proc = subprocess.Popen([executable, "serve", directory, "codex"], cwd=root, env=env)
    try:
        deadline = monotonic() + 10
        while not endpoint.exists():
            if proc.poll() is not None or monotonic() > deadline:
                raise RuntimeError("daemon start failed")
            sleep(.005)
        response, n = call()
        assert len(response["Threads"]) == 600
        result["list_bytes"] = n
        timings, notices, stops, ended = [], [], [], []
        with ThreadPoolExecutor(max_workers=2) as readers:
            for idx in range(25):
                activity = [readers.submit(read_history, i) for i in range(2)]
                start = perf_counter_ns()
                call()
                timings.append((perf_counter_ns() - start) / 1e6)
                for future in activity:
                    result["detail_bytes"] = future.result()
            for _ in range(samples):
                stamp = repo / "stamp"
                stamp.unlink(missing_ok=True)
                response, _ = call("send", Cwd=str(repo), Prompt="試験")
                thread = response["ID"]
                row = until(thread, lambda r: r["Questions"] > 0)
                delay = time_ns() - int(stamp.read_text())
                if delay < 0:
                    raise ValueError("wall clock moved between provider and editor")
                notices.append(delay / 1e6)
                activity = [readers.submit(read_history, i) for i in range(2)]
                start = perf_counter_ns()
                call("stop", ID=thread, Run=row["Run"])
                stops.append((perf_counter_ns() - start) / 1e6)
                until(thread, lambda r: r["Status"] == "interrupted" and not r["Run"])
                ended.append((perf_counter_ns() - start) / 1e6)
                for future in activity:
                    future.result()
        result.update(summary=histogram(timings), question=histogram(notices),
                      stop=histogram(stops), interrupted=histogram(ended))
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
            raise
        finally:
            endpoint.unlink(missing_ok=True)
            if sockdir.exists():
                sockdir.rmdir()

    assert proc.returncode == 0, proc.returncode
    stats = resource.getrusage(resource.RUSAGE_CHILDREN)
    backup = directory / "threads.v1.json"
    result.update(cpu_s=round(stats.ru_utime + stats.ru_stime, 3),
                  peak_rss_mib=round(stats.ru_maxrss / (1048576 if sys.platform == "darwin" else 1024), 2),
                  growth_bytes=usage(directory) - db_bytes,
                  backup_bytes=backup.stat().st_size if backup.exists() else 0)
    return result


if __name__ == "__main__":
    if sys.argv[1:2] == ["--fixture"]:
        provider()
    else:
        parser = argparse.ArgumentParser(description=__doc__)
        parser.add_argument("goda", type=Path, help="path to a mimori-goda binary")
        parser.add_argument("--samples", type=int, default=10, choices=range(1, 51))
        args = parser.parse_args()
        with TemporaryDirectory() as tmp:
            print(json.dumps(measure(args.goda.resolve(), Path(tmp).resolve(), args.samples)))
