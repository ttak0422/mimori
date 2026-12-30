import {
  createSdkMcpServer,
  query,
  tool,
} from "@anthropic-ai/claude-agent-sdk";
import { z } from "zod";
import { isAbsolute } from "node:path";

// Only forward explicitly selected business credentials and configuration.
// No fallback to a personal Anthropic key or an inherited provider selector.
const allowed = new Set([
  "PATH",
  "HOME",
  "CLAUDE_CONFIG_DIR",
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
  "CLAUDE_CODE_MAX_RETRIES",
  "AWS_ENDPOINT_URL_BEDROCK",
  "ANTHROPIC_BEDROCK_BASE_URL",
]);

function legacyEnvironment(provider, env) {
  if (provider === "claude") {
    for (const key of Object.keys(env)) {
      if (!["PATH", "HOME", "CLAUDE_CONFIG_DIR"].includes(key))
        throw new Error("Unexpected personal Claude environment key");
    }
    if (
      !isAbsolute(env.HOME) ||
      (env.CLAUDE_CONFIG_DIR && !isAbsolute(env.CLAUDE_CONFIG_DIR))
    )
      throw new Error("Expected absolute Claude home and configuration paths");
    return { ...env, CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1" };
  }
  if (provider !== "bedrock") throw new Error("Unknown Claude provider");
  for (const key of Object.keys(env)) {
    if (!allowed.has(key))
      throw new Error("Unexpected provider environment key");
  }
  if (
    !isAbsolute(env.HOME) ||
    !isAbsolute(env.CLAUDE_CONFIG_DIR) ||
    !env.AWS_REGION
  ) {
    throw new Error(
      "Explicit home, Claude configuration and AWS region required",
    );
  }
  return {
    ...env,
    CLAUDE_CODE_USE_BEDROCK: "1",
    CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
  };
}

// All Mimori tools take only required string fields. The Go runtime owns
// the caller identity, allowed operations, and validation of each value.
function reviewServer(specs, call) {
  const tools = specs.map(({ name, description, inputSchema }) => {
    const shape = Object.fromEntries(
      inputSchema.required.map((k) => [k, z.string()]),
    );
    return tool(
      name,
      description,
      shape,
      async (args, extra) => {
        const result = await call(name, args, extra.signal);
        return {
          content: [
            { type: "text", text: result?.text || "Tool call expired" },
            ...(result?.success && result.image
              ? [{ type: "image", data: result.image, mimeType: "image/png" }]
              : []),
          ],
          isError: result?.success !== true,
        };
      },
      { alwaysLoad: true },
    );
  });
  return createSdkMcpServer({ name: "mimori", tools });
}

// A streamed prompt keeps one CLI alive across turns. A string prompt
// retains the single-turn behavior used by the legacy adapters.
export function start({
  cwd,
  env,
  model,
  effort,
  plan,
  reviewer,
  reviewTools,
  instructions,
  callReview,
  prompt,
  resume,
  forkFrom,
  tools,
  decide,
  ask,
  provider,
  cli,
}) {
  const streaming =
    provider === "claude-code" &&
    typeof prompt?.[Symbol.asyncIterator] === "function";
  if (
    !isAbsolute(cwd) ||
    (provider === "bedrock"
      ? !model?.trim() || cli
      : !cli || !isAbsolute(cli)) ||
    (!streaming && (typeof prompt !== "string" || !prompt.trim())) ||
    !Array.isArray(tools)
  ) {
    throw new Error(
      "Explicit cwd, CLI or Bedrock model, prompt and tool list required",
    );
  }
  let closed = false;
  let stopping = false;
  // Restrict the exposed tools too. User settings may pre-authorize tools
  // before canUseTool runs, and a prompt alone cannot enforce read-only use.
  if (reviewer && (!streaming || resume || forkFrom || !reviewTools?.length))
    throw new Error("Expected a fresh read-only reviewer");
  const specs = streaming ? (reviewTools ?? []) : [];
  const allowed = specs.map(({ name }) => "mcp__mimori__" + name);
  const enabled = reviewer
    ? []
    : plan
      ? tools.filter((t) =>
          ["Read", "Glob", "Grep", "AskUserQuestion"].includes(t),
        )
      : tools;
  const q = query({
    prompt,
    options: {
      cwd,
      // Leaving env unset lets the installed CLI inherit the bridge's launch
      // environment. Credentials never need to travel in a request frame.
      ...(provider === "claude-code"
        ? { settingSources: ["user"] }
        : { settingSources: [], env: legacyEnvironment(provider, env) }),
      ...(provider === "bedrock" ? {} : { pathToClaudeCodeExecutable: cli }),
      ...(provider !== "claude" && model ? { model } : {}),
      ...(provider === "claude-code" && effort ? { effort } : {}),
      includePartialMessages: true,
      resume: forkFrom || resume,
      forkSession: Boolean(forkFrom),
      tools: enabled,
      strictMcpConfig: true,
      // On resume Claude may retain old definitions for prompt caching.
      // Deny the namespace as well as omitting the server on a continuation.
      ...(streaming && !specs.length && (instructions || forkFrom)
        ? { disallowedTools: ["mcp__mimori"] }
        : {}),
      ...(specs.length
        ? {
            mcpServers: { mimori: reviewServer(specs, callReview) },
          }
        : {}),
      ...(streaming && instructions
        ? {
            systemPrompt: reviewer
              ? instructions
              : {
                  type: "preset",
                  preset: "claude_code",
                  append: instructions.replaceAll(
                    /\bmimori_([a-z_]+)/g,
                    "mcp__mimori__mimori_$1",
                  ),
                },
          }
        : {}),
      ...(reviewer
        ? {
            persistSession: false,
            settings: { disableAllHooks: true },
            settingsDelivery: "initialize",
          }
        : {}),
      permissionMode: plan ? "plan" : "default",
      // The CLI's default workflow relies on a writable plan file.
      ...(plan
        ? {
            planModeInstructions: reviewer
              ? instructions
              : "Inspect the code and ask clarifying questions as needed. " +
                "Mimori displays the plan in chat. Write, Edit and ExitPlanMode are unavailable. " +
                "Return the full proposed plan and verification steps in your final message.",
          }
        : {}),
      canUseTool: async (name, input, context) => {
        const deny = { behavior: "deny", message: "No active approval" };
        if (closed || stopping || context.signal.aborted) return deny;
        if (allowed.includes(name))
          return { behavior: "allow", updatedInput: input };
        if (reviewer) return deny;
        if (plan && !enabled.includes(name))
          return { behavior: "deny", message: "Plan mode is read-only." };
        try {
          if (name === "AskUserQuestion") {
            const answers = await ask?.(
              structuredClone(input.questions),
              context.signal,
            );
            if (!answers || closed || stopping || context.signal.aborted)
              return deny;
            return {
              behavior: "allow",
              updatedInput: { questions: input.questions, answers },
            };
          }
          const approved = await decide?.(
            name,
            structuredClone(input),
            context.signal,
          );
          if (
            approved === true &&
            !closed &&
            !stopping &&
            !context.signal.aborted
          ) {
            return { behavior: "allow", updatedInput: input };
          }
        } catch {
          // Approval transport errors cannot authorize the tool.
        }
        return deny;
      },
    },
  });
  function close() {
    if (!closed) {
      closed = true;
      q.close();
    }
  }
  return {
    close,
    async stopTask(id) {
      if (closed || stopping) throw new Error("Closed Claude task");
      await q.stopTask(id);
    },
    async interrupt() {
      if (closed || stopping) return;
      stopping = true;
      await q.interrupt();
    },
    async *messages() {
      try {
        for await (const message of q) {
          if (message.type !== "result") {
            yield { type: "message", message };
            continue;
          }
          // Bedrock auth failures may have subtype "success" with is_error.
          const ok =
            message.subtype === "success" && message.is_error === false;
          yield {
            type: "result",
            status: ok ? "completed" : "failed",
            interruptRequested: stopping,
            sessionId: message.session_id,
            message,
          };
          if (!streaming || !ok || stopping) return;
        }
        throw new Error("Claude stream closed without a result");
      } finally {
        close();
      }
    },
  };
}
