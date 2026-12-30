"""Measure the complete CLI read for 100 linked sessions and 800 checks."""

import argparse
import json
from pathlib import Path
from statistics import median
import subprocess
from tempfile import TemporaryDirectory
from time import perf_counter_ns


def measure(cli, state):
    def work(*args):
        return subprocess.check_output([cli, "work", *args, "--state-dir", state], timeout=15)

    # Use public operations so this fixture also exercises the real schema.
    # Keep setup and the first read outside the timing window.
    evidence = "private evidence " + "x" * 400
    for idx in range(100):
        item = json.loads(work("start", "--project", "bench", "--text", "Cold start"))
        wid = item["id"]
        work("link", "--id", wid, "--provider", "codex", "--session", f"example-{idx}")
        for n in range(1, 9):
            work("expect", "--id", wid, "--text", f"Case {n}", "--unit", "ms",
                 "--before", "300", "--at-most", "200")
            if n <= 6:
                for attempt in range(2 if n == 6 else 1):
                    work("verify", "--id", wid, "--task", str(n), "--by", f"run-{attempt}",
                         "--text", evidence, "--after", "190" if n <= 3 else "220")

    def read():
        return work("list", "--board")

    reference = read()
    rows = json.loads(reference)
    expected = {"total": 8, "passed": 3, "failed": 3, "repeated": 1}
    if (len(rows) != 100 or b"private evidence" in reference
            or any(row["verification"] != expected for row in rows)):
        raise ValueError("unexpected board projection")

    times = []
    for _ in range(25):
        start = perf_counter_ns()
        output = read()
        times.append((perf_counter_ns() - start) / 1_000_000)
        if output != reference:
            raise ValueError("board changed during measurement")
    return dict(samples=len(times), median_ms=median(times), min_ms=min(times),
                max_ms=max(times), response_bytes=len(reference))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("cli", type=Path, help="path to the mimori executable")
    with TemporaryDirectory() as root:
        print(json.dumps(measure(parser.parse_args().cli.resolve(), Path(root) / "state")))
