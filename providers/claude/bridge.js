// One SDK query per child. Only the parent may answer a live tool request.
import { createInterface } from "node:readline";
import { start } from "./bedrock.js";

const input = createInterface({ input: process.stdin });
const send = (event) => process.stdout.write(JSON.stringify(event) + "\n");
const pending = new Map();
let handle;
let sequence = 0;

function decide(name, args, signal) {
  const id = String(++sequence);
  return new Promise((resolve) => {
    const finish = (allow) => {
      pending.delete(id);
      signal.removeEventListener("abort", cancel);
      resolve(allow);
    };
    const cancel = () => { finish(false); send({ kind: "expired", id }); };
    pending.set(id, finish);
    signal.addEventListener("abort", cancel, { once: true });
    send({ kind: "approval", id, text: name + "\n" + JSON.stringify(args, null, 2) });
  });
}

async function run({ prompt, resume, model }) {
  const env = {};
  for (const key of [
    "PATH", "HOME", "CLAUDE_CONFIG_DIR", "AWS_REGION", "AWS_PROFILE",
    "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE", "AWS_ACCESS_KEY_ID",
    "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN", "AWS_BEARER_TOKEN_BEDROCK",
    "AWS_EC2_METADATA_DISABLED", "AWS_MAX_ATTEMPTS", "AWS_ENDPOINT_URL_BEDROCK",
    "ANTHROPIC_BEDROCK_BASE_URL", "CLAUDE_CODE_MAX_RETRIES",
  ]) if (process.env[key]) env[key] = process.env[key];
  handle = start({
    cwd: process.cwd(), env, prompt, model, resume: resume || undefined, decide,
    tools: ["Read", "Glob", "Grep", "Edit", "Write", "Bash"],
  });
  for await (const event of handle.messages()) {
    const m = event.message;
    if (event.type === "result") {
      send({ kind: "end", id: event.sessionId, status: event.status,
        text: event.status === "failed" ? (m.result || m.errors?.join("\n") || "Claude failed") : "" });
    } else if (m.type === "system" && m.subtype === "init") {
      send({ kind: "session", id: m.session_id });
    } else if (m.type === "assistant") {
      for (const part of m.message.content) {
        if (part.type === "text") send({ kind: "text", text: part.text + "\n" });
        if (part.type === "tool_use") send({ kind: "activity", text: part.name });
      }
    }
  }
}
function fail() {
  send({ kind: "end", status: "failed", text: "Claude SDK connection failed. Check Bedrock settings." });
  handle?.close();
  input.close();
}
input.on("close", () => { for (const reply of pending.values()) reply(false); handle?.close(); });
input.on("line", (line) => {
  const msg = JSON.parse(line);
  if (!handle) run(msg).then(() => input.close(), fail);
  else if (msg.stop) handle.interrupt().catch(fail);
  else pending.get(msg.id)?.(msg.allow === true);
});
