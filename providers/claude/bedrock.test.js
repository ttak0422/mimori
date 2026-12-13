import http from "node:http";
import assert from "node:assert/strict";
import fs from "node:fs";
import os from "node:os";
import { crc32 } from "node:zlib";
const join = Buffer.concat;
function u32(n) {
  const b = Buffer.alloc(4);
  b.writeUInt32BE(n);
  return b;
}
function frame(data) {
  const headers = join(
    Object.entries({
      ":message-type": "event",
      ":event-type": "chunk",
      ":content-type": "application/json",
    }).map(([k, v]) =>
      join([
        Buffer.from([k.length]),
        Buffer.from(k),
        Buffer.from([7, 0, v.length]),
        Buffer.from(v),
      ]),
    ),
  );
  const body = Buffer.from(
    JSON.stringify({
      bytes: Buffer.from(JSON.stringify(data)).toString("base64"),
    }),
  );
  const pre = join([
    u32(headers.length + body.length + 16),
    u32(headers.length),
  ]);
  const packet = join([pre, u32(crc32(pre)), headers, body]);
  return join([packet, u32(crc32(packet))]);
}
let turn = 0;
function stream(res, home) {
  const tool = ++turn === 1;
  const events = [
    {
      type: "message_start",
      message: {
        id: "msg_" + turn,
        type: "message",
        role: "assistant",
        content: [],
        model: "claude-sonnet-4-5",
        stop_reason: null,
        usage: { input_tokens: 3, output_tokens: 0 },
      },
    },
    {
      type: "content_block_start",
      index: 0,
      content_block: tool
        ? { type: "tool_use", name: "Write", id: "toolu_fixture", input: {} }
        : { type: "text", text: "" },
    },
    {
      type: "content_block_delta",
      index: 0,
      delta: tool
        ? {
            type: "input_json_delta",
            partial_json: JSON.stringify({
              file_path: home + "/example.txt",
              content: "fixture",
            }),
          }
        : { type: "text_delta", text: "OK" },
    },
    { type: "content_block_stop", index: 0 },
    {
      type: "message_delta",
      delta: {
        stop_reason: tool ? "tool_use" : "end_turn",
        stop_sequence: null,
      },
      usage: { output_tokens: 1 },
    },
    { type: "message_stop" },
  ];
  res.writeHead(200, {
    "content-type": "application/vnd.amazon.eventstream",
    "x-amzn-bedrock-content-type": "application/json",
  });
  res.end(join(events.map(frame)));
}
import { start } from "./bedrock.js";
import test from "node:test";

test("Bedrock SDK with a local event stream", async (t) => {
  const home = fs.mkdtempSync(os.tmpdir() + "/mimori-claude-");
  let reject = false,
    requests = 0;

  let stall;
  const server = http.createServer((req, res) => {
    req.resume();
    if (req.url.includes("invoke-with-response-stream")) {
      requests++;
      if (stall) {
        stall(res);
        return;
      }
      if (!reject) return stream(res, home);
    }
    res.writeHead(403, {
      "Content-Type": "application/json",
      "x-amzn-errortype": "AccessDeniedException",
    });
    res.end(JSON.stringify({ message: "fixture access denied" }));
  });
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  const env = {
    PATH: process.env.PATH,
    HOME: home,
    CLAUDE_CONFIG_DIR: home + "/.claude",

    AWS_ENDPOINT_URL_BEDROCK: "http://127.0.0.1:" + server.address().port,
    AWS_MAX_ATTEMPTS: "1",
    CLAUDE_CODE_MAX_RETRIES: "0",

    AWS_EC2_METADATA_DISABLED: "true",
    AWS_REGION: "us-east-1",
    AWS_ACCESS_KEY_ID: "fixture",
    AWS_SECRET_ACCESS_KEY: "fixture",

    ANTHROPIC_BEDROCK_BASE_URL: "http://127.0.0.1:" + server.address().port,
  };

  t.after(() => {
    server.closeAllConnections();
    server.close();
    fs.rmSync(home, { recursive: true, force: true });
  });
  const options = {
    cwd: home,
    env,
    model: "us.anthropic.claude-sonnet-4-5-20250929-v1:0",
    prompt: "fixture",
    tools: ["Write"],
  };
  assert.throws(
    () => start({ ...options, env: { ...env, ANTHROPIC_API_KEY: "fixture" } }),
    /Unexpected/,
  );
  async function drain(handle) {
    t.after(handle.close);
    const results = [];
    for await (const event of handle.messages())
      if (event.type === "result") results.push(event);
    assert.equal(results.length, 1);
    return results[0];
  }
  async function run(allow, resume) {
    let asked = 0;
    const result = await drain(
      start({
        ...options,
        resume,
        decide: async (name, input) => {
          if (
            name !== "Write" ||
            input.file_path !== home + "/example.txt" ||
            input.content !== "fixture"
          )
            return false;
          asked++;
          return allow;
        },
      }),
    );
    assert.equal(result.status, "completed");
    assert.equal(result.message.result, "OK");
    assert.equal(asked, resume ? 0 : 1);
    return result.sessionId;
  }
  const id = await run(false);
  assert.ok(id);
  assert.ok(!fs.existsSync(home + "/example.txt"));
  assert.equal(await run(false, id), id);
  turn = 0;
  await run(true);
  assert.equal(fs.readFileSync(home + "/example.txt", "utf8"), "fixture");

  const waiting = new Promise((resolve) => {
    stall = resolve;
  });
  const active = start({ ...options, tools: [] });
  const drainResult = drain(active);
  const streamResponse = await Promise.race([
    waiting,
    drainResult.then(() => {
      throw new Error("expected open stream");
    }),
  ]);
  const closed = new Promise((resolve) =>
    streamResponse.once("close", resolve),
  );
  await active.interrupt();
  await closed;
  const interrupted = await drainResult;
  assert.equal(interrupted.interruptRequested, true);
  assert.notEqual(interrupted.status, "completed");
  stall = undefined;

  reject = true;
  requests = 0;
  const denied = await drain(start(options));
  assert.ok(requests > 0);
  assert.equal(denied.status, "failed");
  assert.equal(denied.message.is_error, true);
  assert.match(denied.message.result, /AWS authentication failed/);
});
