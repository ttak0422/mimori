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
    elif method == "thread/read":
        assert params == {"threadId": "prior"}
        record(method)
        if not (home / "retry").exists():
            send(id=ticket, error={"code": -1, "message": "private-error"})
        else:
            send(id=ticket, result={"thread": {"id": "prior", "cwd": str(Path.cwd())}})
    elif method == "thread/turns/list":
        assert params["threadId"] == "prior" and params["itemsView"] == "full"
        record(method)
        send(id=ticket, result={"data": [{"itemsView": "full", "items": [
            {"type": "userMessage", "content": [{"type": "text", "text": "過去の質問"}]},
            {"type": "commandExecution", "aggregatedOutput": "private-output"},
            {"type": "agentMessage", "text": "過去の回答"},
        ]}]})
    elif method == "model/list":
        record(method)
        send(id=ticket, result={"data": [
            {"model": "fixture-small", "supportedReasoningEfforts": [{"reasoningEffort": "low"}]},
            {"model": "fixture-large", "supportedReasoningEfforts": [
                {"reasoningEffort": "medium"}, {"reasoningEffort": "high"}]},
        ]})
    elif method == "thread/fork":
        record(method)
        assert params["threadId"] == "native" and turn == "turn-first"
        assert Path(params["cwd"]) == Path.cwd()
        assert params["sandbox"] == "workspace-write" and params["approvalPolicy"] == "on-request"
        send(id=ticket, result={"thread": {"id": "branch", "forkedFromId": "native"}, "model": "fixture-small"})
    elif method in ("thread/start", "thread/resume"):
        record(method)
        assert "modelProvider" not in params
        assert params["sandbox"] == "workspace-write" and params["approvalPolicy"] == "on-request"
        resumed = method == "thread/resume"
        assert params.get("threadId") == ("native" if resumed else None)
        assert Path(params["cwd"]) == Path.cwd()
        assert params.get("model") == ("fixture-large" if resumed else None)
        send(id=ticket, result={"thread": {"id": "native"}, "model": params.get("model", "fixture-small")})
    elif method == "turn/start" and params["threadId"] == "branch":
        prompt = params["input"][0]["text"]
        assert prompt in ("question", "more") and turn == "turn-first"
        record(prompt)
        branch_turn = "branch-" + prompt
        send(id=ticket, result={"turn": {"id": branch_turn}})
        send(method="item/agentMessage/delta",
             params=dict(threadId="branch", turnId=branch_turn, itemId="m", delta=prompt + "-ok"))
        send(method="turn/completed",
             params=dict(threadId="branch", turn=dict(id=branch_turn, status="completed")))
    elif method == "turn/start":
        prompt = params["input"][0]["text"]
        record(prompt)
        assert params["threadId"] == "native"
        default_model = prompt in ("first", "sketch revised")
        assert params.get("model") == (None if default_model else "fixture-large")
        assert params.get("effort") == (None if default_model else "high")
        previous, turn = turn, "turn-" + prompt
        send(id=ticket, result={"turn": {"id": turn}})
        if resumed:
            assert previous is None and prompt == "again"
            delta("resume-ok")
        elif prompt == "sketch revised":
            assert previous == "turn-first"
            assert params["collaborationMode"]["mode"] == "plan"
            assert params["sandboxPolicy"]["type"] == "readOnly" and params["approvalPolicy"] == "never"
            send(method="item/completed", params=dict(threadId="native", turnId=turn,
                 item=dict(type="plan", id="proposal", text="proposed steps")))
            finish("completed")
        elif prompt == "follow-up":
            assert previous == "turn-sketch revised"
            assert params["collaborationMode"]["mode"] == "default"
            assert params["sandboxPolicy"]["type"] == "workspaceWrite"
            # Delayed frames from the first turn must not reach the new one.
            send(method="item/agentMessage/delta",
                 params=dict(threadId="native", turnId=previous, itemId="m", delta="late-delta"))
            send(method="turn/completed", params=dict(threadId="native", turn=dict(id=previous, status="failed")))
            delta("follow-up-ok")
            # Keep this turn open for both the queued and direct corrections.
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
    elif method == "turn/steer":
        assert turn == "turn-follow-up"
        assert params["threadId"] == "native" and params["expectedTurnId"] == turn
        assert not {"model", "effort", "collaborationMode", "sandboxPolicy"}.intersection(params)
        item, = params["input"]
        assert item["type"] == "text"
        record(method + " " + item["text"])
        send(id=ticket, result={"turnId": turn})
        if item["text"] == "queued correction":
            delta("queue-steered")
        else:
            assert item["text"] == "direct correction"
            delta("draft-steered")
            finish("completed")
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
