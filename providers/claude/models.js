// Read the installed CLI's catalog using only SDK initialization. There is
// no user message, saved session, project settings or tool execution.
import { query } from "@anthropic-ai/claude-agent-sdk";
import { PassThrough } from "node:stream";

const prompts = new PassThrough({ objectMode: true });
const q = query({
  prompt: prompts,
  options: {
    pathToClaudeCodeExecutable: process.argv[2],
    settingSources: ["user"],
    strictMcpConfig: true,
    tools: [],
    persistSession: false,
  },
});
const timer = setTimeout(() => q.close(), 4000);
try {
  const models = await q.supportedModels();
  // Older CLIs can report support without enumerating levels. Only offer
  // settings the selected model actually advertises.
  const catalog = models.map(({ value, supportsEffort, supportedEffortLevels }) => ({
    model: value,
    efforts: supportsEffort === false ? undefined : supportedEffortLevels,
  }));
  process.stdout.write(JSON.stringify(catalog));
} finally {
  clearTimeout(timer);
  prompts.end();
  q.close();
}
