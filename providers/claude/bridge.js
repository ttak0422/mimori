// One SDK query per child. Only the parent may answer a live tool request.
import { randomUUID } from "node:crypto";
import { createInterface } from "node:readline";
import { PassThrough } from "node:stream";
import { start } from "./bedrock.js";
import { trackTasks } from "./tasks.js";

const tasks = trackTasks(send);

const input = createInterface({ input: process.stdin });
const pending = new Map();
let handle;
let prompts;
let active;
let lastRun;
let sequence = 0;

function send(event) {
  process.stdout.write(JSON.stringify({ run: active?.run, ...event }) + "\n");
}

function finishTurn() {
  clearTimeout(active?.receiptTimeout);
  for (const reply of pending.values()) reply(null);
  active = undefined;
}

function warnUnconfirmedSteers() {
  if (active?.unconfirmed.size)
    send({
      kind: "text",
      text: "\n[Claude did not confirm receiving all corrections. Check the conversation before retrying.]\n",
    });
}

function userMessage(content) {
  return {
    type: "user",
    uuid: randomUUID(),
    message: { role: "user", content },
    parent_tool_use_id: null,
  };
}

function steer({ run, id, steer: text }) {
  const reject = (text) => send({ run, kind: "steer_error", id, text });
  if (!active || active.run !== run || active.stopping)
    return reject("Claude turn has changed");
  if (!handle || !prompts?.writable)
    return reject("Claude streaming input is unavailable");
  if (typeof id !== "string" || !id || typeof text !== "string" || !text.trim())
    return reject("Invalid steering request");
  if (active.steers.has(id)) return reject("Steering request already accepted");
  // A Claude result can identify at most 64 sends, including the original.
  if (active.steers.size >= 63)
    return reject("Too many steering requests in this turn");
  const message = userMessage(text);
  active.steers.add(id);
  active.unconfirmed.add(message.uuid);
  // "next" folds into the current turn after live tools finish. "now"
  // can interrupt Claude, which is a different action.
  prompts.write({ ...message, priority: "next", origin: { kind: "human" } });
  send({ kind: "steered", id });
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

async function run({
  provider,
  cli,
  prompt,
  resume,
  forkFrom,
  model,
  effort,
  plan,
  reviewer,
  reviewTools,
  instructions,
}) {
  handle = start({
    cwd: process.cwd(),
    env: provider === "claude-code" ? undefined : legacyProcessEnv(provider),
    provider,
    cli,
    prompt,
    model,
    effort,
    plan,
    reviewer,
    reviewTools,
    instructions,
    callReview: async (tool, args, signal) => {
      const reply = await request(
        { kind: "tool", tool, arguments: args },
        signal,
      );
      return reply?.toolResult;
    },
    resume: resume || undefined,
    forkFrom,
    decide,
    ask,
    tools: ["Read", "Glob", "Grep", "Edit", "Write", "Bash", "AskUserQuestion",
      ...(provider === "claude-code" && !reviewer ? ["Agent", "Monitor", "Workflow", "TaskStop"] : []),
    ],
  });
  function writeText(text) {
    if (text.trim()) active.hasText = true;
    send({ kind: "text", text });
  }
  // Init can name an alias. Prefer the top-level assistant's resolved model
  // when it becomes available, ignoring subagent and synthetic error frames.
  function reportModel(value) {
    if (
      typeof value !== "string" ||
      !value ||
      value === "<synthetic>" ||
      value === active.model
    )
      return;
    active.model = value;
    send({ kind: "model", model: value });
  }
  for await (const event of handle.messages()) {
    // Informational SDK events may arrive between completed turns.
    const m = event.message;
    if (tasks.observe(m, active?.run) || !active) continue;
    if (active.unconfirmed.size && !m.parent_tool_use_id) {
      for (const uuid of m.user_message_uuids ?? [m.user_message_uuid]) {
        // Once the next reply starts, let it run as long as needed,
        // including time spent on tools and waiting for approvals.
        if (active.unconfirmed.delete(uuid))
          clearTimeout(active.receiptTimeout);
      }
    }
    if (event.type === "result") {
      // The terminal result can be the only source of answer text.
      if (event.status === "completed" && !active.hasText && m.result)
        writeText(m.result);
      // Claude can finish before picking up a steer. The CLI will then
      // answer it in another native turn. Keep both results under the
      // original run, even if the first predates the CLI's queue update.
      if (
        event.status === "completed" &&
        !active.stopping &&
        active.unconfirmed.size
      ) {
        if (active.hasText) writeText("\n");
        active.hasText = false;
        active.streamed = false;
        clearTimeout(active.receiptTimeout);
        // A hook can silently drop a message, and old CLIs may omit UUIDs.
        // Retire the connection rather than replay or release it for reuse.
        active.receiptTimeout = setTimeout(fail, 30_000);
        continue;
      }
      warnUnconfirmedSteers();
      send({
        kind: "end",
        tokens: (m.usage?.input_tokens ?? 0) + (m.usage?.output_tokens ?? 0),
        id: event.sessionId,
        status: event.status,
        ...(event.status === "completed"
          ? { report: m.result || active.report || "" }
          : {}),
        text:
          event.status === "failed"
            ? m.result || m.errors?.join("\n") || "Claude failed"
            : "",
      });
      finishTurn();
    } else if (m.type === "system" && m.subtype === "init") {
      send({ kind: "session", id: m.session_id });
      reportModel(m.model);
    } else if (m.type === "stream_event") {
      const e = m.event;
      if (e.type === "message_start") {
        if (!m.parent_tool_use_id) reportModel(e.message?.model);
        active.streamed = false;
      }
      if (
        e.type === "content_block_delta" &&
        e.delta.type === "text_delta" &&
        e.delta.text
      ) {
        active.streamed = true;
        writeText(e.delta.text);
      }
    } else if (m.type === "assistant") {
      if (!m.parent_tool_use_id && !m.error) reportModel(m.message.model);
      if (
        !m.parent_tool_use_id &&
        !m.error &&
        !m.message.content.some((part) => part.type === "tool_use")
      ) {
        const report = m.message.content
          .filter((part) => part.type === "text")
          .map((part) => part.text)
          .join("\n");
        if (report.trim()) active.report = report;
      }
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
  warnUnconfirmedSteers();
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
  // Only a steer may contribute more input to a live run. Reject overlapping
  // runs and immediate replays before writing to the SDK.
  const { run: id, prompt } = msg;
  if (active || typeof prompt !== "string" || !prompt.trim()) return fail();
  if (id !== undefined && (typeof id !== "string" || !id)) return fail();
  if (handle && (!prompts || !id || id === lastRun)) return fail();

  active = {
    run: id,
    streamed: false,
    hasText: false,
    stopping: false,
    steers: new Set(),
    unconfirmed: new Set(),
  };
  lastRun = id;
  if (!handle) {
    if (msg.provider === "claude-code" && id)
      prompts = new PassThrough({ objectMode: true });
    run({ ...msg, prompt: prompts ?? prompt }).then(() => input.close(), fail);
  }
  // Keep reviewer text out of the SDK system prompt.
  prompts?.write(
    userMessage(
      msg.reviewReport || msg.turnData
        ? [prompt, msg.turnData, msg.reviewReport]
            .filter((text) => typeof text === "string" && text.length)
            .map((text) => ({ type: "text", text }))
        : prompt,
    ),
  );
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
    if ("stopTask" in msg) return void tasks.stop(msg, handle);
    if ("steer" in msg) return steer(msg);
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
