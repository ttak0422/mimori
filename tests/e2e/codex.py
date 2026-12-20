"""Deterministic Codex app-server fixture. It never runs the requested command."""
import json
from pathlib import Path
import sys

assert sys.argv[1:4] == ["app-server", "--listen", "stdio://"]
home = Path.home()
assert Path.cwd() == home / "project"


def send(**frame):
    print(json.dumps(frame), flush=True)


def record(event):
    with (home / "events").open("a") as log:
        print(event, file=log)


def delta(text):
    send(method="item/agentMessage/delta",
         params=dict(threadId="native", turnId="turn", itemId="m", delta=text))


def finish(status):
    send(method="turn/completed",
         params=dict(threadId="native", turn=dict(id="turn", status=status)))


for line in sys.stdin:
    frame = json.loads(line)
    method = frame.get("method")
    params = frame.get("params", {})
    if method == "initialized":
        continue
    ticket = frame["id"]
    if method == "initialize":
        send(id=ticket, result={})
    elif method == "account/read":
        send(id=ticket, result={"account": {"type": "chatgpt"}})
    elif method in ("thread/start", "thread/resume"):
        record(method)
        resumed = method == "thread/resume"
        assert params.get("threadId") == ("native" if resumed else None)
        assert Path(params["cwd"]) == Path.cwd()
        send(id=ticket, result={"thread": {"id": "native"}})
    elif method == "turn/start":
        record(params["input"][0]["text"])
        assert params["threadId"] == "native"
        send(id=ticket, result={"turn": {"id": "turn"}})
        if resumed:
            delta("resume-ok")
        else:
            delta("stream-begin")
            send(id=7, method="item/commandExecution/requestApproval",
                 params=dict(threadId="native", turnId="turn", itemId="cmd",
                             command="echo fixture-approval"))
    elif method == "turn/interrupt":
        assert params == dict(threadId="native", turnId="turn")
        record(method)
        finish("interrupted")
    elif ticket == 7:
        record(frame["result"]["decision"])
        choices = [dict(label=label, description="") for label in ("red", "blue")]
        send(id=8, method="item/tool/requestUserInput",
             params=dict(threadId="native", turnId="turn", itemId="ask", questions=[
                 dict(id="color", header="Choice", question="fixture-color?", options=choices)
             ]))
    else:
        assert ticket == 8
        record(frame["result"]["answers"]["color"]["answers"][0])
        delta("stream-end")
        finish("completed")
