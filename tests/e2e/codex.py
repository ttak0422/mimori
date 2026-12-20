"""Deterministic Codex app-server fixture. It never runs the requested command."""
import json
import os
from pathlib import Path
import sys

assert sys.argv[1:4] == ["app-server", "--listen", "stdio://"]
assert os.environ["FIXTURE_PROVIDER_KEY"] == "test-only"
home = Path.home()
assert Path.cwd() == home / "project"
assert Path(os.environ["PWD"]) == Path.cwd()


def send(**frame):
    print(json.dumps(frame), flush=True)


def record(event):
    with (home / "events").open("a") as log:
        print(event, file=log)


def delta(text):
    send(method="item/agentMessage/delta",
         params=dict(threadId="native", turnId=turn, itemId="m", delta=text))


def finish(status):
    send(method="turn/completed",
         params=dict(threadId="native", turn=dict(id=turn, status=status)))


record("spawn")
turn = None
for line in sys.stdin:
    frame = json.loads(line)
    method = frame.get("method")
    params = frame.get("params", {})
    if method == "initialized":
        continue
    ticket = frame["id"]
    if method == "initialize":
        record(method)
        send(id=ticket, result={})
    elif method in ("thread/start", "thread/resume"):
        record(method)
        assert "model" not in params and "modelProvider" not in params
        assert params["sandbox"] == "workspace-write" and params["approvalPolicy"] == "on-request"
        resumed = method == "thread/resume"
        assert params.get("threadId") == ("native" if resumed else None)
        assert Path(params["cwd"]) == Path.cwd()
        send(id=ticket, result={"thread": {"id": "native"}})
    elif method == "turn/start":
        prompt = params["input"][0]["text"]
        record(prompt)
        assert params["threadId"] == "native"
        previous, turn = turn, "turn-" + prompt
        send(id=ticket, result={"turn": {"id": turn}})
        if resumed:
            assert previous is None and prompt == "again"
            delta("resume-ok")
        elif prompt == "follow-up":
            assert previous == "turn-first"
            # Delayed frames from the first turn must not reach the new one.
            send(method="item/agentMessage/delta",
                 params=dict(threadId="native", turnId=previous, itemId="m", delta="late-delta"))
            send(method="turn/completed", params=dict(threadId="native", turn=dict(id=previous, status="failed")))
            delta("follow-up-ok")
            finish("completed")
        else:
            assert previous is None and prompt == "first"
            delta("stream-begin")
            # No change for this turn. Neither a different item nor the
            # same item in an earlier turn can authorize it.
            change = dict(path="example.lua", kind={"type": "add"}, diff="+obsolete")
            item = dict(id="file", type="fileChange", status="inProgress", changes=[change])
            approval = dict(threadId="native", turnId=turn, itemId="file", startedAtMs=2)
            send(method="item/started", params=dict(threadId="native", turnId="old", startedAtMs=1, item=item))
            send(method="item/started", params=dict(threadId="native", turnId=turn, startedAtMs=1,
                                                   item=dict(item, id="other")))
            send(id=5, method="item/fileChange/requestApproval", params=approval)
    elif method == "turn/interrupt":
        assert params == dict(threadId="native", turnId=turn)
        record(method)
        finish("interrupted")
    elif ticket == 5:
        assert frame["result"] == {"decision": "decline"}
        send(method="item/started", params=dict(threadId="native", turnId=turn, startedAtMs=1, item=item))
        send(id=6, method="item/fileChange/requestApproval", params=approval)
        # A new snapshot must invalidate the outstanding approval.
        change["diff"] = "+fixture-approval"
        send(method="item/fileChange/patchUpdated",
             params=dict(threadId="native", turnId=turn, itemId="file", changes=[change]))
    elif ticket == 6:
        assert frame["result"] == {"decision": "decline"}
        send(id=7, method="item/fileChange/requestApproval", params=approval)
    elif ticket == 7:
        record(frame["result"]["decision"])
        choices = [dict(label=label, description="") for label in ("red", "blue")]
        send(id=8, method="item/tool/requestUserInput",
             params=dict(threadId="native", turnId=turn, itemId="ask", questions=[
                 dict(id="color", header="Choice", question="fixture-color?", options=choices)
             ]))
    else:
        assert ticket == 8
        record(frame["result"]["answers"]["color"]["answers"][0])
        delta("stream-end")
        finish("completed")
