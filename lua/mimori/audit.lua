-- Local drafting only. Selecting a topic never reads the repository, other
-- sessions, service accounts or configuration.
local M = {}

M.topics = {
  {
    "Evidence and retention",
    "Map which project events and measurements are recorded, what is missing for a diagnosis, and the privacy cost. Suggest the minimum data and retention needed.",
  },
  {
    "CPU and memory",
    "Trace a representative run. Separate CPU, peak memory and contention from idle time. Find the limiting step and a way to verify it under load.",
  },
  {
    "Tool latency",
    "Identify repeated tool calls and where elapsed time accumulates. Separate queueing, execution and network waits. Count overlapping calls only once on the critical path.",
  },
  {
    "Slow user flows",
    "Pick one slow user action. Trace its critical path and look for work that can be avoided. Include large inputs, a slow connection and interruption where relevant.",
  },
  {
    "Repeated failures",
    "Group recurring failures by observable symptom. Check whether they share a cause. Specify a minimal reproducer, a failing control and a regression test that separates the old and fixed behaviors.",
  },
  {
    "Redundant code",
    "Find duplicate behavior and unnecessary indirection. For each candidate, look for a caller, compatibility need or failure mode that justifies keeping it.",
  },
  {
    "Cost and waiting",
    "Trace avoidable queries, payloads, idle jobs and retries. Distinguish resource cost from time saved by a user. State the volume and unit price assumptions behind estimates.",
  },
  {
    "PR and issue triage",
    "Assess only the supplied pull requests and issues against the current code. Explain duplicates, resolved cases and uncertainties. Flag recent activity and list what would need human confirmation.",
  },
  {
    "Test quality",
    "Distinguish slow, flaky and ineffective tests. Identify real regressions each test catches, its unique coverage and any missing negative controls. Preserve uncertainty when run histories are missing.",
  },
  {
    "CI critical path",
    "Trace the longest dependent chain of jobs. Separate queueing, setup, builds and tests. Evaluate caching and parallel runs against wall time, runner cost and coverage.",
  },
}

function M.draft(topic, scope)
  local lines = {
    "Conduct a read-only audit of this project. Use the project constraints and define an observable success criterion.",
    "Use only in-scope code and supplied evidence. Do not read unrelated histories, change settings, edit files or publish anything.",
    topic[2],
    "Rank findings by impact and risk. Give evidence, a comparable baseline and a reproducible check for each. Label estimates and unmeasured targets explicitly.",
  }
  if scope and scope ~= "" then
    table.insert(lines, 1, "Scope · " .. scope)
  end
  return lines
end

return M
