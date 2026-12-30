// The SDK may deliver events for an earlier turn between two prompts.
// Bind task and tool IDs at creation instead of consulting the latest run.
export function trackTasks(send) {
  const tasks = new Map();
  const tools = new Map();
  const kind = (value) => {
    if (/workflow/i.test(value)) return "claude-workflow";
    if (/monitor/i.test(value)) return "claude-monitor";
    if (/bash|shell/i.test(value)) return "claude-shell";
    return "claude-agent";
  };
  function emit(item, state, extra = {}) {
    if (!item?.run || item.ended) return;
    if (["completed", "stopped", "failed"].includes(state)) item.ended = true;
    send({
      run: item.run,
      kind: "background",
      job: {
        kind: item.kind,
        native: item.id,
        nativeRun: item.nativeRun,
        tool: item.tool,
        title: item.title,
        state,
        ...extra,
      },
    });
  }
  function record(m, run) {
    const previous = tasks.get(m.task_id);
    if (previous?.nativeRun && m.run_id && previous.nativeRun > m.run_id) return;
    const fresh = previous?.nativeRun && m.run_id && previous.nativeRun < m.run_id;
    const origin = tools.get(m.tool_use_id);
    let item = fresh ? origin : previous ?? origin;
    if (!item || (item.id && item.id !== m.task_id)) {
      if (!run || tasks.size >= 512 || !m.task_id) return;
      item = { run, kind: kind(m.task_type), tool: m.tool_use_id };
    }
    item.id = m.task_id;
    if (m.run_id) item.nativeRun = m.run_id;
    if (m.task_type) item.kind = kind(m.task_type);
    if (m.tool_use_id) item.tool = m.tool_use_id;
    item.background = m.is_backgrounded ?? item.background;
    item.title = m.workflow_name ?? m.subagent_type ?? item.title ?? item.kind;
    tasks.set(item.id, item);
    if (item.tool) tools.set(item.tool, item);
    const finished = m.subtype === "task_notification";
    emit(item, finished ? m.status : "running", finished ? { report: m.summary } : {});
  }
  function observe(m, run) {
    if (m.type === "system" && m.subtype === "background_tasks_changed") {
      const live = new Set();
      for (const entry of m.tasks ?? []) {
        live.add(entry.task_id);
        record({ ...entry, is_backgrounded: true }, run);
      }
      for (const [id, item] of tasks) {
        if (item.background && !live.has(id) && !item.ended) emit(item, "unknown");
      }
      return true;
    }
    if (m.type === "system" && ["task_started", "task_notification", "task_progress", "task_updated"].includes(m.subtype)) {
      record(m, run);
      return true;
    }
    if (m.parent_tool_use_id) {
      const parent = tools.get(m.parent_tool_use_id);
      if (m.type === "assistant" && parent && !m.error) {
        const report = (m.message?.content ?? []).filter((p) => p.type === "text").map((p) => p.text).join("\n");
        emit(parent, "running", { model: m.message?.model, report });
      }
      // Child deltas, results and model aliases never enter parent text.
      return true;
    }
    if (m.type === "assistant" && run) {
      for (const p of m.message?.content ?? []) {
        if (p.type !== "tool_use" || !p.id || tools.has(p.id) || tools.size >= 512) continue;
        if (!["Agent", "Task", "Monitor", "Workflow"].includes(p.name) && !(p.name === "Bash" && p.input?.run_in_background)) continue;
        const pending = Array.from(tasks.values()).find((v) => v.tool === p.id);
        const item = pending ?? {
          run, kind: kind(p.name), tool: p.id,
          background: p.name === "Workflow" || p.name === "Monitor" || p.input?.run_in_background === true,
        };
        tools.set(p.id, item);
        emit(item, "running");
      }
    }
    if (m.type === "user" && Array.isArray(m.message?.content)) {
      for (const p of m.message.content) {
        if (p.type !== "tool_result") continue;
        const item = tools.get(p.tool_use_id);
        if (!item) continue;
        if (p.is_error) emit(item, "failed");
        // A background tool result acknowledges launch, not completion.
        else if (!item.background && !item.id) emit(item, "completed");
      }
    }
    return false;
  }
  async function stop(message, handle) {
    const item = tasks.get(message.stopTask);
    if (!item || !item.id || item.ended || item.run !== message.run || item.nativeRun !== message.nativeRun) return;
    try {
      await handle.stopTask(item.id);
    } catch {
      emit(item, "unknown");
    }
  }
  return { observe, stop };
}
