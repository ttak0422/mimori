// One SDK query per child. Only the parent may answer a live tool request.
import { createInterface } from "node:readline";
import { PassThrough } from "node:stream";
import { start } from "./bedrock.js";

const input = createInterface({ input: process.stdin });
const pending = new Map();
let handle;
let prompts;
let active;
let lastRun;
let sequence = 0;

function send(event) {
  process.stdout.write(JSON.stringify({ run: active.run, ...event }) + "\n");
}

function finishTurn() {
  for (const reply of pending.values()) reply(null);
  active = undefined;
}

async function request(event, signal) {
  if (!active || active.stopping || signal.aborted) return null;
  const owner = active;
  const id = String(++sequence);
  const reply = await new Promise((resolve) => {
    const finish = (reply) => {
      pending.delete(id);
      signal.removeEventListener("abort", cancel);
      resolve(reply);
    };
    const cancel = () => {
      finish(null);
      send({ kind: "expired", id });
    };
    pending.set(id, finish);
    signal.addEventListener("abort", cancel, { once: true });
    send({ ...event, id });
  });
  return active === owner && !owner.stopping ? reply : null;
}

async function decide(name, args, signal) {
  const text = name + "\n" + JSON.stringify(args, null, 2);
  const reply = await request({ kind: "approval", text }, signal);
  return reply?.allow === true;
}

async function ask(items, signal) {
  // The SDK keys answers by verbatim question text. Use short local IDs on
  // the editor wire, and reject duplicates instead of conflating answers.
  if (
    !items?.length ||
    new Set(items.map((q) => q.question)).size !== items.length
  )
    return null;
  const questions = items.map(({ question, options, multiSelect }, i) => ({
    id: "q" + i,
    text: [
      question,
      ...options.map((o) => o.label + " — " + o.description),
    ].join("\n"),
    options: options.map((o) => o.label),
    multi: multiSelect === true,
    allowOther: true,
  }));
  const reply = await request(
    { kind: "question", text: "Claude asks", questions },
    signal,
  );
  if (!reply?.answers) return null;
  const answers = [];
  for (const [i, q] of questions.entries()) {
    const values = reply.answers[q.id];
    if (
      !Array.isArray(values) ||
      !values.length ||
      (!q.multi && values.length > 1) ||
      !values.every((v) => typeof v === "string" && v.trim())
    )
      return null;
    answers.push([items[i].question, values.join(", ")]);
  }
  return Object.fromEntries(answers);
}

function legacyProcessEnv(provider) {
  const env = {};
  const keys = ["PATH", "HOME", "CLAUDE_CONFIG_DIR"];
  if (provider === "bedrock")
    keys.push(
      "AWS_REGION",
      "AWS_PROFILE",
      "AWS_CONFIG_FILE",
      "AWS_SHARED_CREDENTIALS_FILE",
      "AWS_ACCESS_KEY_ID",
      "AWS_SECRET_ACCESS_KEY",
      "AWS_SESSION_TOKEN",
      "AWS_BEARER_TOKEN_BEDROCK",
      "AWS_EC2_METADATA_DISABLED",
      "AWS_MAX_ATTEMPTS",
      "AWS_ENDPOINT_URL_BEDROCK",
      "ANTHROPIC_BEDROCK_BASE_URL",
      "CLAUDE_CODE_MAX_RETRIES",
    );
  for (const key of keys) if (process.env[key]) env[key] = process.env[key];
  return env;
}

async function run({ provider, cli, prompt, resume, model }) {
  handle = start({
    cwd: process.cwd(),
    env: provider === "claude-code" ? undefined : legacyProcessEnv(provider),
    provider,
    cli,
    prompt,
    model,
    resume: resume || undefined,
    decide,
    ask,
    tools: ["Read", "Glob", "Grep", "Edit", "Write", "Bash", "AskUserQuestion"],
  });
  function writeText(text) {
    if (text.trim()) active.hasText = true;
    send({ kind: "text", text });
  }
  for await (const event of handle.messages()) {
    // Informational SDK events may arrive between completed turns.
    if (!active) continue;
    const m = event.message;
    if (event.type === "result") {
      // The terminal result can be the only source of answer text.
      if (event.status === "completed" && !active.hasText && m.result)
        writeText(m.result);
      send({
        kind: "end",
        id: event.sessionId,
        status: event.status,
        text:
          event.status === "failed"
            ? m.result || m.errors?.join("\n") || "Claude failed"
            : "",
      });
      finishTurn();
    } else if (m.type === "system" && m.subtype === "init") {
      send({ kind: "session", id: m.session_id });
    } else if (m.type === "stream_event") {
      const e = m.event;
      if (e.type === "message_start") active.streamed = false;
      if (
        e.type === "content_block_delta" &&
        e.delta.type === "text_delta" &&
        e.delta.text
      ) {
        active.streamed = true;
        writeText(e.delta.text);
      }
    } else if (m.type === "assistant") {
      // The SDK repeats complete text blocks after streaming their deltas.
      for (const part of m.message.content) {
        if (part.type === "text" && (active.streamed || part.text))
          writeText((active.streamed ? "" : part.text) + "\n");
        if (part.type === "tool_use")
          send({ kind: "activity", text: part.name });
      }
    }
  }
}
function fail() {
  // A live query may already have acted. EOF lets the parent distinguish
  // a lost connection from a provider-reported terminal failure.
  if (active && !(handle && prompts))
    send({
      kind: "end",
      status: "failed",
      text: "Claude SDK connection failed. Check the selected Claude runtime and authentication.",
    });
  input.close();
}
function begin(msg) {
  // The parent sends at most one outstanding prompt. Reject overlap and
  // an immediate replay instead of queueing either on a live CLI.
  const { run: id, prompt } = msg;
  if (active || typeof prompt !== "string" || !prompt.trim()) return fail();
  if (id !== undefined && (typeof id !== "string" || !id)) return fail();
  if (handle && (!prompts || !id || id === lastRun)) return fail();

  active = { run: id, streamed: false, hasText: false, stopping: false };
  lastRun = id;
  if (!handle) {
    if (msg.provider === "claude-code" && id)
      prompts = new PassThrough({ objectMode: true });
    run({ ...msg, prompt: prompts ?? prompt }).then(() => input.close(), fail);
  }
  prompts?.write({
    type: "user",
    message: { role: "user", content: prompt },
    parent_tool_use_id: null,
  });
}

process.stdout.on("error", () => input.close());
input.on("close", () => {
  process.stdin.destroy();
  finishTurn();
  prompts?.end();
  handle?.close();
});
input.on("line", (line) => {
  if (input.closed) return;
  try {
    const msg = JSON.parse(line);
    if ("prompt" in msg) return begin(msg);
    if (!active || msg.run !== active.run || active.stopping) return;
    if (msg.stop) {
      active.stopping = true;
      handle.interrupt().catch(fail);
    } else pending.get(msg.id)?.(msg);
  } catch {
    fail();
  }
});
