import http from "node:http";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";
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
function stream(res, home, question) {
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
        ? {
            type: "tool_use",
            name: question ? "AskUserQuestion" : "Write",
            id: "toolu_fixture",
            input: {},
          }
        : { type: "text", text: "" },
    },
    {
      type: "content_block_delta",
      index: 0,
      delta: tool
        ? {
            type: "input_json_delta",
            partial_json: JSON.stringify(
              question || {
                file_path: home + "/example.txt",
                content: "fixture",
              },
            ),
          }
        : { type: "text_delta", text: "O" },
    },
    ...(tool
      ? []
      : [
          {
            type: "content_block_delta",
            index: 0,
            delta: { type: "text_delta", text: "K" },
          },
        ]),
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

function spawnBridge(t, cwd, env) {
  const child = spawn(
    process.execPath,
    [fileURLToPath(new URL("./bridge.js", import.meta.url))],
    { cwd, env, stdio: ["pipe", "pipe", "inherit"] },
  );
  t.after(() => child.kill());
  return child;
}

test("Bedrock SDK with a local event stream", async (t) => {
  const home = fs.mkdtempSync(os.tmpdir() + "/mimori-claude-");
  let reject = false,
    requests = 0;

  let stall, question;
  const bodies = [];
  const server = http.createServer((req, res) => {
    req.setEncoding("utf8");
    let body = "";
    req.on("data", (chunk) => {
      body += chunk;
    });
    req.on("end", () => {
      bodies.push(body);
    });
    if (req.url.includes("invoke-with-response-stream")) {
      requests++;
      if (stall) {
        stall(res);
        return;
      }
      if (!reject) return stream(res, home, question);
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
    provider: "bedrock",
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
  const fork = await drain(
    start({ ...options, forkFrom: id, prompt: "child-only-question" }),
  );
  assert.equal(fork.status, "completed");
  assert.ok(fork.sessionId);
  assert.notEqual(fork.sessionId, id);
  assert.ok(
    bodies.some(
      (body) =>
        body.includes("toolu_fixture") && body.includes("child-only-question"),
    ),
  );
  bodies.length = 0;
  assert.equal(await run(false, id), id);
  assert.ok(bodies.some((body) => body.includes("toolu_fixture")));
  assert.ok(!bodies.some((body) => body.includes("child-only-question")));
  turn = 0;
  await run(true);
  assert.equal(fs.readFileSync(home + "/example.txt", "utf8"), "fixture");

  // Drive the same bridge and SDK as the daemon. Answer the question through
  // stdin and check the tool result that reaches the loopback Bedrock endpoint.
  question = {
    questions: [
      {
        header: "Colors",
        question: "Select colors",
        multiSelect: true,
        options: [
          { label: "Blue", description: "Ocean" },
          { label: "Green", description: "Grass" },
        ],
      },
    ],
  };
  turn = 0;
  const child = spawnBridge(t, home, env);
  const write = (data) => child.stdin.write(JSON.stringify(data) + "\n");
  write({ provider: "bedrock", model: options.model, prompt: options.prompt });
  const events = [];
  for await (const line of createInterface({ input: child.stdout })) {
    const e = JSON.parse(line);
    events.push(e);
    if (e.kind === "question") {
      assert.equal(e.questions.length, 1);
      const q = e.questions[0];
      assert.match(q.text, /Select colors/);
      assert.deepEqual(q.options, ["Blue", "Green"]);
      assert.equal(q.multi, true);
      write({ id: "unsupported", steer: "legacy-steer-fixture" });
      write({ id: e.id, answers: { [q.id]: ["Blue", "Green"] } });
    } else if (e.kind === "approval") {
      assert.fail("question presented as tool approval");
    } else if (e.kind === "end") {
      child.stdin.end();
      break;
    }
  }
  assert.equal(events.at(-1)?.status, "completed", JSON.stringify(events));
  assert.equal(events.filter((e) => e.kind === "question").length, 1);
  assert.equal(events.find((e) => e.kind === "steer_error")?.id, "unsupported");
  assert.ok(!bodies.some((body) => body.includes("legacy-steer-fixture")));
  assert.ok(bodies.some((body) => body.includes("Blue, Green")));
  const partials = events.filter((e) => e.kind === "text").map((e) => e.text);
  assert.equal(partials.join("").trim(), "OK");
  assert.ok(partials.includes("O"), JSON.stringify(partials));
  question = undefined;

  await t.test("steering during a Claude Code tool call", async (t) => {
    turn = 0;
    bodies.length = 0;
    fs.rmSync(home + "/example.txt");
    const cli = fileURLToPath(
      import.meta.resolve(
        `@anthropic-ai/claude-agent-sdk-${process.platform}-${process.arch}/claude`,
      ),
    );
    const bridge = spawnBridge(t, home, {
      ...env,
      CLAUDE_CODE_USE_BEDROCK: "1",
      CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
    });
    const input = (msg) =>
      bridge.stdin.write(JSON.stringify({ run: "steer", ...msg }) + "\n");
    input({
      provider: "claude-code",
      model: options.model,
      cli,
      prompt: "start",
    });
    let approval, completed;
    for await (const line of createInterface({ input: bridge.stdout })) {
      const e = JSON.parse(line);
      assert.equal(e.run, "steer");
      if (e.kind === "approval") {
        approval = e.id;
        input({ id: "correction", steer: "new-instructions-fixture" });
      } else if (e.kind === "steered") {
        assert.equal(e.id, "correction");
        input({ id: approval, allow: false });
      } else if (e.kind === "end") {
        completed = e.status;
        bridge.stdin.end();
        break;
      }
    }
    assert.equal(completed, "completed");
    assert.equal(turn, 2);
    assert.ok(
      bodies.some(
        (body) =>
          body.includes("toolu_fixture") &&
          body.includes("new-instructions-fixture"),
      ),
    );
  });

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

function cliFixture(t, beforeResult = []) {
  const home = fs.mkdtempSync(os.tmpdir() + "/mimori-cli-");
  t.after(() => fs.rmSync(home, { recursive: true, force: true }));
  const cli = home + "/claude";
  // A minimal stdio fixture records the selected executable and arguments.
  fs.writeFileSync(
    cli,
    `#!/usr/bin/env node
const { createInterface } = require('node:readline');
require('node:fs').writeFileSync('launch.json', JSON.stringify({
  args: process.argv.slice(2), keys: Object.keys(process.env),
  bedrock: process.env.CLAUDE_CODE_USE_BEDROCK,
  config: process.env.CLAUDE_CONFIG_DIR,
  model: process.env.ANTHROPIC_MODEL,
  profile: process.env.AWS_PROFILE,
  region: process.env.AWS_REGION,
  receivedSession: process.env.AWS_SESSION_TOKEN === "fixture-session-token",
}));
const emit = data => console.log(JSON.stringify(data));
let prompt, original;
createInterface({ input: process.stdin }).on('line', line => {
  const msg = JSON.parse(line);
  if (msg.type === 'control_request') {
    if (msg.request.subtype === 'initialize')
      require('node:fs').writeFileSync('init.json', JSON.stringify(msg.request));
    emit({type:'control_response',response:{subtype:'success',request_id:msg.request_id,
      response:{commands:[],agents:[],models:[],account:{}}}});
    if (msg.request.subtype === 'interrupt')
      emit({type:'result',subtype:'success',session_id:'fixture',result:'Stopped',is_error:true});
  } else if (msg.type === 'user' && msg.priority === 'next') {
    require('node:fs').appendFileSync('steers', JSON.stringify(msg) + '\\n');
    const result = (result, uuid) => emit({type:'result',subtype:'success',
      session_id:'fixture',result,is_error:false,user_message_uuids:[uuid]});
    result('original', original);
    if (msg.message.content === 'lost') return process.stdin.destroy();
    if (msg.message.content === 'hold') return;
    result(msg.message.content, msg.uuid);
  } else if (msg.type === 'user' && msg.message.content === 'steer-test') {
    original = msg.uuid;
    emit({type:'system',subtype:'init',session_id:'fixture'});
  } else if (msg.type === 'user' && process.env.TEST_APPROVALS) {
    prompt = msg.message.content;
    require('node:fs').appendFileSync('calls', process.pid + ' ' + prompt + '\\n');
    if (prompt === 'crash') process.exit(1);
    emit({type:'control_request',request_id:prompt,request:{
      subtype:'can_use_tool', tool_name:'Write',input:{content:prompt},tool_use_id:'tool-'+prompt
    }});
  } else if (msg.type === 'control_response') {
    const result = prompt + ':' + msg.response.response.behavior;
    if (prompt === 'first')
      emit({type:'stream_event',event:{type:'content_block_delta',
        delta:{type:'text_delta',text:result}}});
    emit({type:'result',subtype:'success',session_id:'fixture',result,is_error:false});
  } else if (msg.type === 'user') {
    for (const message of ${JSON.stringify(beforeResult)}) emit(message);
    emit({type:'result',subtype:'success',session_id:'fixture',result:'OK',is_error:false});
  }
});
`,
    { mode: 0o700 },
  );
  const env = { HOME: home, PATH: process.env.PATH };
  return { home, cli, env };
}

function interactiveCLI(t, options = {}) {
  const { home, cli, env } = cliFixture(t);
  const child = spawnBridge(t, home, { ...env, TEST_APPROVALS: "1" });
  const write = (msg) => child.stdin.write(JSON.stringify(msg) + "\n");
  const events = createInterface({ input: child.stdout })[
    Symbol.asyncIterator
  ]();
  async function next(run, kind) {
    const { value, done } = await events.next();
    assert.equal(done, false);
    const event = JSON.parse(value);
    assert.equal(event.run, run);
    assert.equal(event.kind, kind, JSON.stringify(event));
    return event;
  }
  write({ provider: "claude-code", cli, run: "r1", prompt: "first", ...options });
  return { home, child, write, next, events };
}

test("plan mode exposes only read tools and questions and declines write requests", async (t) => {
  const { home, next } = interactiveCLI(t, { plan: true });
  assert.equal((await next("r1", "text")).text, "first:deny");
  assert.equal((await next("r1", "end")).status, "completed");
  const { args } = JSON.parse(fs.readFileSync(home + "/launch.json", "utf8"));
  const init = JSON.parse(fs.readFileSync(home + "/init.json", "utf8"));
  assert.ok(args.includes("--permission-mode=plan"));
  assert.ok(args.includes("--tools=Read,Glob,Grep,AskUserQuestion"));
  assert.match(init.planModeInstructions, /plan in chat/);
});

test("one Claude Code process serves successive turns with isolated approvals", async (t) => {
  const { home, write, next, events } = interactiveCLI(t);
  const first = await next("r1", "approval");
  write({ run: "r1", id: first.id, allow: true });
  assert.equal((await next("r1", "text")).text, "first:allow");
  assert.equal((await next("r1", "end")).status, "completed");

  write({ run: "r2", prompt: "second" });
  const second = await next("r2", "approval");
  assert.notEqual(second.id, first.id);
  write({ run: "r1", id: second.id, allow: true });
  write({ run: "r1", stop: true });
  write({ run: "r2", id: second.id, allow: false });
  assert.equal((await next("r2", "text")).text, "second:deny");
  assert.equal((await next("r2", "end")).status, "completed");

  write({ run: "r3", prompt: "third" });
  await next("r3", "approval");
  write({ run: "r3", stop: true });
  assert.equal((await next("r3", "end")).status, "failed");
  assert.equal((await events.next()).done, true);
  const calls = fs
    .readFileSync(home + "/calls", "utf8")
    .trim()
    .split("\n");
  const [pid] = calls[0].split(" ");
  assert.deepEqual(calls, [pid + " first", pid + " second", pid + " third"]);
});

test("a late steer stays with the original run across two native results", async (t) => {
  const { home, write, next } = interactiveCLI(t, { prompt: "steer-test" });
  await next("r1", "session");
  const steer = { run: "r1", id: "opaque-request-id", steer: "corrected" };
  write({ ...steer, steer: "   " });
  await next("r1", "steer_error");
  write(steer);
  write(steer);
  assert.equal((await next("r1", "steered")).id, steer.id);
  assert.equal((await next("r1", "steer_error")).id, steer.id);
  assert.equal((await next("r1", "text")).text, "original");
  assert.equal((await next("r1", "text")).text, "\n");
  assert.equal((await next("r1", "text")).text, "corrected");
  assert.equal((await next("r1", "end")).status, "completed");

  write(steer);
  await next("r1", "steer_error");
  write({ run: "r2", prompt: "second" });
  const pending = await next("r2", "approval");
  write(steer);
  await next("r1", "steer_error");
  write({ run: "r2", id: pending.id, allow: false });
  assert.equal((await next("r2", "text")).text, "second:deny");
  await next("r2", "end");
  const sent = JSON.parse(fs.readFileSync(home + "/steers", "utf8"));
  assert.equal(sent.origin.kind, "human");
  assert.ok(sent.uuid && sent.uuid !== steer.id);
});

test("losing Claude after a steering request never releases a successful run", async (t) => {
  const { write, next, events } = interactiveCLI(t, { prompt: "steer-test" });
  await next("r1", "session");
  write({ run: "r1", id: "lost-send", steer: "lost" });
  await next("r1", "steered");
  assert.equal((await next("r1", "text")).text, "original");
  assert.equal((await next("r1", "text")).text, "\n");
  assert.match((await next("r1", "text")).text, /did not confirm/);
  assert.equal((await events.next()).done, true);
});

test("stopping while Claude has a pending correction reports uncertainty", async (t) => {
  const { write, next } = interactiveCLI(t, { prompt: "steer-test" });
  await next("r1", "session");
  write({ run: "r1", id: "hold-send", steer: "hold" });
  await next("r1", "steered");
  assert.equal((await next("r1", "text")).text, "original");
  assert.equal((await next("r1", "text")).text, "\n");
  write({ run: "r1", stop: true });
  assert.match((await next("r1", "text")).text, /did not confirm/);
  assert.equal((await next("r1", "end")).status, "failed");
});

test("closing a warm bridge releases the query and CLI", async (t) => {
  const { child, next, write } = interactiveCLI(t);
  const approval = await next("r1", "approval");
  write({ run: "r1", id: approval.id, allow: true });
  await next("r1", "text");
  await next("r1", "end");
  const closed = once(child, "close");
  child.stdin.end();
  assert.deepEqual(await closed, [0, null]);
});

test("the bridge rejects a second prompt during a pending approval", async (t) => {
  const { home, write, next, events } = interactiveCLI(t);
  await next("r1", "approval");
  write({ run: "r2", prompt: "unexpected" });
  assert.equal((await events.next()).done, true);
  assert.match(fs.readFileSync(home + "/calls", "utf8"), /^\d+ first\n$/);
});

test("a lost CLI yields EOF without a synthetic result or retry", async (t) => {
  const { home, write, next, events } = interactiveCLI(t);
  const approval = await next("r1", "approval");
  write({ run: "r1", id: approval.id, allow: true });
  await next("r1", "text");
  await next("r1", "end");
  write({ run: "r2", prompt: "crash" });
  assert.equal((await events.next()).done, true);
  assert.match(
    fs.readFileSync(home + "/calls", "utf8"),
    /^(\d+) first\n\1 crash\n$/,
  );
});

async function runCLI(t, { home, cli, env }, options) {
  const child = spawnBridge(t, home, env);
  child.stdin.write(JSON.stringify({ cli, prompt: "test", ...options }) + "\n");
  const events = [];
  for await (const line of createInterface({ input: child.stdout })) {
    const event = JSON.parse(line);
    events.push(event);
    if (event.kind === "end") {
      child.stdin.end();
      break;
    }
  }
  assert.equal(events.at(-1)?.status, "completed");
  assert.equal(events.at(-1).id, "fixture");
  const output = events.filter((e) => e.kind === "text").map((e) => e.text);
  assert.equal(output.join("").trimEnd(), "OK");
  return events;
}

test("the bridge delivers the final Claude answer once", async (t) => {
  const assistant = (text) => ({
    type: "assistant",
    message: { role: "assistant", content: [{ type: "text", text }] },
  });
  for (const [name, messages] of [
    ["result only", []],
    ["empty assistant then result", [assistant("")]],
    ["complete assistant then result", [assistant("OK")]],
  ]) {
    await t.test(name, async (t) => {
      await runCLI(t, cliFixture(t, messages), { provider: "claude" });
    });
  }
});

test("Claude Code delegates settings, credentials and model to the installed CLI", async (t) => {
  const fixture = cliFixture(t);
  const { home, env } = fixture;
  const launch = () =>
    JSON.parse(fs.readFileSync(home + "/launch.json", "utf8"));
  env.CLAUDE_CONFIG_DIR = home + "/custom-config";
  fs.mkdirSync(env.CLAUDE_CONFIG_DIR);
  await runCLI(t, fixture, { provider: "claude-code" });
  const first = launch();
  assert.equal(first.config, env.CLAUDE_CONFIG_DIR);
  assert.equal(first.model, undefined);
  assert.equal(first.bedrock, undefined);
  assert.ok(first.args.includes("--setting-sources=user"));
  assert.ok(first.args.includes("--strict-mcp-config"));
  assert.ok(first.args.includes("--permission-mode=default"));
  assert.ok(first.args.includes("--permission-prompt-tool=stdio"));
  assert.ok(!first.args.some((arg) => /^--(model|effort|resume)(=|$)/.test(arg)));

  Object.assign(env, {
    CLAUDE_CODE_USE_BEDROCK: "1",
    AWS_PROFILE: "example",
    AWS_REGION: "us-east-1",
    AWS_SESSION_TOKEN: "fixture-session-token",
    ANTHROPIC_MODEL: "configured-by-cli",
  });
  const events = await runCLI(t, fixture, {
    provider: "claude-code",
    resume: "fixture",
  });
  const second = launch();
  assert.equal(second.bedrock, "1");
  assert.equal(second.profile, env.AWS_PROFILE);
  assert.equal(second.region, env.AWS_REGION);
  assert.equal(second.model, env.ANTHROPIC_MODEL);
  assert.ok(second.receivedSession);
  assert.ok(!second.args.some((arg) => /^--model(=|$)/.test(arg)));
  assert.ok(second.args.includes("--resume=fixture"));
  assert.ok(
    !JSON.stringify([events, second.args]).includes(env.AWS_SESSION_TOKEN),
  );
});

test("Claude Code resumes with an explicit model and effort and reports the resolved model", async (t) => {
  const assistant = (model, parent = null) => ({
    type: "assistant",
    parent_tool_use_id: parent,
    message: { role: "assistant", model, content: [] },
  });
  const fixture = cliFixture(t, [
    { type: "system", subtype: "init", model: "sonnet", session_id: "fixture" },
    {
      type: "stream_event",
      event: { type: "message_start", message: { model: "resolved-sonnet" } },
    },
    assistant("resolved-sonnet"),
    assistant("other", "subagent"),
    assistant("<synthetic>"),
  ]);
  const events = await runCLI(t, fixture, {
    provider: "claude-code",
    run: "run-1",
    resume: "fixture",
    model: "sonnet",
    effort: "high",
  });
  const { args } = JSON.parse(
    fs.readFileSync(fixture.home + "/launch.json", "utf8"),
  );
  assert.ok(args.includes("--model=sonnet"));
  assert.ok(args.includes("--effort=high"));
  assert.ok(args.includes("--resume=fixture"));
  assert.ok(!args.includes("--fork-session"));
  assert.deepEqual(
    events.filter((e) => e.kind === "model"),
    [
      { run: "run-1", kind: "model", model: "sonnet" },
      { run: "run-1", kind: "model", model: "resolved-sonnet" },
    ],
  );
});

test("the Claude Code bridge forks the requested session", async (t) => {
  const fixture = cliFixture(t);
  await runCLI(t, fixture, {
    provider: "claude-code",
    run: "btw",
    forkFrom: "parent",
  });
  const { args } = JSON.parse(
    fs.readFileSync(fixture.home + "/launch.json", "utf8"),
  );
  assert.ok(args.includes("--resume=parent"));
  assert.ok(args.includes("--fork-session"));
});

test("personal queries use the installed Claude CLI without provider credentials", async (t) => {
  const { home, cli, env } = cliFixture(t);
  const opts = {
    provider: "claude",
    cli,
    env,
    cwd: home,
    prompt: "test",
    tools: [],
  };
  assert.throws(() => start({ ...opts, cli: "" }), /required/);
  assert.throws(
    () => start({ ...opts, env: { ...env, AWS_PROFILE: "work" } }),
    /Unexpected/,
  );
  const handle = start(opts);
  t.after(handle.close);
  let completed = false;
  for await (const e of handle.messages()) {
    if (e.type === "result")
      completed = e.status === "completed" && e.sessionId === "fixture";
  }
  assert.ok(completed);
  const launch = JSON.parse(fs.readFileSync(home + "/launch.json", "utf8"));
  assert.ok(launch.args.includes("--setting-sources="));
  assert.ok(
    !launch.keys.some((k) =>
      /^(AWS_|ANTHROPIC_|CLAUDE_CODE_USE_BEDROCK|CLAUDE_CODE_OAUTH_TOKEN)/.test(
        k,
      ),
    ),
  );
});
