// One SDK query per child. Only the parent may answer a live tool request.
import { createInterface } from "node:readline";
import { start } from "./bedrock.js";

const input = createInterface({ input: process.stdin });
const send = (event) => process.stdout.write(JSON.stringify(event) + "\n");
const pending = new Map();
let handle;
let sequence = 0;

function request(event, signal) {
  const id = String(++sequence);
  return new Promise((resolve) => {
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
  let streamed = false;
  let hasText = false;
  function writeText(text) {
    if (text.trim()) hasText = true;
    send({ kind: "text", text });
  }
  for await (const event of handle.messages()) {
    const m = event.message;
    if (event.type === "result") {
      // The terminal result can be the only source of answer text.
      if (event.status === "completed" && !hasText && m.result)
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
    } else if (m.type === "system" && m.subtype === "init") {
      send({ kind: "session", id: m.session_id });
    } else if (m.type === "stream_event") {
      const e = m.event;
      if (e.type === "message_start") streamed = false;
      if (
        e.type === "content_block_delta" &&
        e.delta.type === "text_delta" &&
        e.delta.text
      ) {
        streamed = true;
        writeText(e.delta.text);
      }
    } else if (m.type === "assistant") {
      // The SDK repeats complete text blocks after streaming their deltas.
      for (const part of m.message.content) {
        if (part.type === "text" && (streamed || part.text))
          writeText((streamed ? "" : part.text) + "\n");
        if (part.type === "tool_use")
          send({ kind: "activity", text: part.name });
      }
    }
  }
}
function fail() {
  send({
    kind: "end",
    status: "failed",
    text: "Claude SDK connection failed. Check the selected Claude runtime and authentication.",
  });
  handle?.close();
  input.close();
}
input.on("close", () => {
  for (const reply of pending.values()) reply(null);
  handle?.close();
});
input.on("line", (line) => {
  const msg = JSON.parse(line);
  if (!handle) run(msg).then(() => input.close(), fail);
  else if (msg.stop) handle.interrupt().catch(fail);
  else pending.get(msg.id)?.(msg);
});
