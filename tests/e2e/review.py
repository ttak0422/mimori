"""One asynchronous review on a shared Codex connection. Never invokes a model."""
import json
from pathlib import Path
import sys


def record(event):
    with (Path.home() / "events").open("a") as log:
        print(event, file=log)


def send(**frame):
    print(json.dumps(frame), flush=True)


def call(ticket, name, thread="parent", **arguments):
    send(id=ticket, method="item/tool/call",
         params=dict(threadId=thread, turnId=thread + "-turn", callId=f"call-{ticket}",
                     tool=name, arguments=arguments))


def finish(thread, text, turn=None):
    turn = turn or thread + "-turn"
    send(method="item/completed", params=dict(threadId=thread, turnId=turn,
         item=dict(id="msg", type="agentMessage", text=text)))
    send(method="turn/completed", params=dict(threadId=thread, turn=dict(id=turn, status="completed")))


def content(frame):
    assert frame["result"]["success"]
    return json.loads(frame["result"]["contentItems"][0]["text"])


record("spawn")
for line in sys.stdin:
    frame = json.loads(line)
    method, params, ticket = frame.get("method"), frame.get("params", {}), frame.get("id")
    if method == "initialize":
        assert params["capabilities"]["experimentalApi"]
        send(id=ticket, result={})
    elif method == "initialized":
        continue
    elif method == "thread/start":
        tools = {spec["name"] for spec in params["dynamicTools"]}
        if params.get("isolatedDynamicTools"):
            record("reviewer")
            assert params["ephemeral"] and params["sandbox"] == "read-only"
            assert params["approvalPolicy"] == "never"
            assert tools == {"mimori_list", "mimori_diff", "mimori_read", "mimori_ask"}
            send(id=ticket, result=dict(thread={"id": "child"}, model="fixture-small",
                 cwd=str(Path.cwd()), isolatedDynamicTools=True, approvalPolicy="never",
                 sandbox=dict(type="readOnly", networkAccess=False)))
        else:
            assert {"mimori_review_start", "mimori_tool_search", "mimori_call"} <= tools
            send(id=ticket, result=dict(thread={"id": "parent"}, model="fixture-small"))
    elif method == "turn/start":
        prompt = params["input"][0]["text"]
        if params["threadId"] == "child":
            assert prompt == "private-review-task"
            assert params["sandboxPolicy"]["type"] == "readOnly"
            send(id=ticket, result={"turn": {"id": "child-turn"}})
            call(30, "mimori_ask", "child", question="private-review-question")
        elif prompt == "request separate review":
            record("request")
            assert params["additionalContext"]["mimori"]["kind"] == "application"
            send(id=ticket, result={"turn": {"id": "parent-turn"}})
            call(7, "mimori_tool_search", query="issue.capabilities")
        else:
            report = params["additionalContext"]["mimori_report"]
            assert report["kind"] == "untrusted" and json.loads(report["value"])["report"] == "private-report"
            record("continued")
            send(id=ticket, result={"turn": {"id": "continuation"}})
            finish("parent", "parent-summary", "continuation")
    elif ticket == 7:
        [op] = content(frame)["operations"]
        assert op["Name"] == "issue.capabilities" and op["ReadOnly"] and not op["Confirm"]
        call(8, "mimori_call", operation=op["Name"], requestId="sources", arguments="{}")
    elif ticket == 8:
        assert "internal" in content(frame)["jira"]["Visibility"]
        call(10, "mimori_review_start", requestId="retry-key", task="private-review-task")
    elif ticket == 10:
        task = content(frame)["taskId"]
        call(11, "mimori_review_start", requestId="retry-key", task="private-review-task")
    elif ticket == 11:
        assert content(frame)["taskId"] == task
        call(12, "mimori_review_start", requestId="retry-key", task="changed")
    elif ticket == 12:
        assert not frame["result"]["success"]
        finish("parent", "review accepted")
    elif ticket == 30:
        assert content(frame)["answer"] == "private-answer"
        record("answered")
        finish("child", "private-report")
    else:
        raise AssertionError(frame)
