-- All grouping is derived from the public thread snapshot. Reading the board
-- neither acknowledges a result nor consumes a review delivery.
local status = require("mimori.status")
local context = require("mimori.context.view")
local M = {}

local sections = {
  { id = "needs", title = "Needs you", short = "ask", icon = "?", hl = "MimoriBoardNeeds" },
  { id = "done", title = "Done · unseen", short = "new", icon = "✓", hl = "MimoriBoardDone" },
  { id = "waiting", title = "Waiting", short = "wait", icon = "…", hl = "MimoriBoardWaiting" },
  { id = "working", title = "Working", short = "run", icon = "▶", hl = "MimoriBoardWorking" },
  { id = "idle", title = "Idle", short = "idle", icon = "○", hl = "MimoriBoardIdle" },
  { id = "offline", title = "Offline", short = "off", icon = "!", hl = "MimoriError" },
  { id = "settled", title = "Settled", hl = "MimoriBoardIdle" },
}

-- GitHub canonicalizes owner and repository case. Keep the original URL
-- for display and requests. Vault names and local paths are case-sensitive.
function M.target(r)
  return r.source == "github-pr" and r.target:lower() or r.target
end

function M.identity(r)
  return table.concat({ r.source, M.target(r), r.vault or "" }, "\0")
end

-- Work orders blocked entries first. The first project supplies the label,
-- but every explicitly linked resource stays reachable, including equal
-- Track IDs in different vaults. Never match based on the title or cwd.
function M.index(records)
  assert(vim.islist(records))
  local by_thread = {}
  for _, work in ipairs(records) do
    assert(type(work.project) == "string" and vim.islist(work.sessions) and vim.islist(work.references))
    for _, s in ipairs(work.sessions) do
      assert(type(s.provider) == "string" and type(s.id) == "string")
      local key = status.key({ profile = s.provider, id = s.id })
      local entry = by_thread[key] or { project = context.clean(work.project), links = {}, seen = {} }
      by_thread[key] = entry
      if work.blocked and not entry.blocked then
        entry.blocked = context.clean(work.blocked)
      end
      if work.verification then
        local summary = entry.verification or { total = 0, passed = 0, failed = 0, repeated = 0 }
        local v = work.verification
        for field, count in pairs(summary) do
          assert(type(v[field]) == "number" and v[field] >= 0 and v[field] % 1 == 0)
          summary[field] = count + v[field]
        end
        assert(v.total > 0 and v.passed + v.failed <= v.total and v.repeated <= v.failed)
        entry.verification = summary
      end
      for _, r in ipairs(work.references) do
        assert(context.labels[r.source] and type(r.target) == "string" and r.target ~= "")
        local id = M.identity(r)
        if not entry.seen[id] then
          entry.seen[id] = true
          table.insert(entry.links, r)
        end
      end
    end
  end
  return by_thread
end

-- Keep the two sources independent. A coordinator refresh must also be
-- able to remove a link without touching cached Work verification counts.
function M.combine(work, activity, checks)
  local out = vim.deepcopy(work)
  local attached, monitored = {}, {}
  for _, e in ipairs(activity and activity.Entries or {}) do
    if e.Kind == "link" then
      table.insert(attached, e)
    elseif e.Kind == "watch" and e.Status == "watching" and e.Health and e.Target then
      local target = e.Target:lower()
      local last = checks[target]
      if not last or (last.at and last.at < (e.Updated or 0) / 1000) then
        local hl = ({
          ["CI failed"] = "MimoriError",
          conflict = "MimoriError",
          approved = "MimoriDone",
          ["changes requested"] = "MimoriError",
        })[e.Health]
        checks[target] = {
          text = context.clean(e.Health),
          hl = hl or "MimoriMuted",
          at = (e.Updated or 0) / 1000,
          stale = e.Reason ~= nil,
          monitor = true,
        }
      end
      monitored[target] = true
    end
  end
  for target, summary in pairs(checks) do
    if summary.monitor and not monitored[target] then
      checks[target] = nil
    end
  end
  table.sort(attached, function(a, b)
    local x, y = a.Position or 0, b.Position or 0
    if x == y then
      return a.ID < b.ID
    end
    return x < y
  end)
  for _, e in ipairs(attached) do
    local key = status.key({ profile = e.Provider, id = e.Thread })
    local entry = out[key] or { links = {}, seen = {} }
    local ref =
      { source = e.Source, target = e.Target, link_id = e.ID, review_only = e.ReviewOnly, position = e.Position }
    local id = M.identity(ref)
    if entry.seen[id] then
      for i, r in ipairs(entry.links) do
        if M.identity(r) == id then
          table.remove(entry.links, i)
          break
        end
      end
    end
    entry.direct = (entry.direct or 0) + 1
    table.insert(entry.links, entry.direct, ref)
    entry.seen[id] = true
    out[key] = entry
  end
  return out
end

function M.label(r)
  local target = r.target
  local repo, number = target:match("/([^/]+)/[^/]+/(%d+)$")
  if r.source == "github-pr" or r.source == "github-issue" or r.source == "bitbucket" then
    return repo and (repo .. "#" .. number) or context.labels[r.source]
  elseif r.source == "track" then
    return "Track #" .. target
  elseif r.source == "worktree" then
    return vim.fs.basename(target)
  end
  return target:match("/issue/([^/]+)") or target:match("/browse/([^/]+)") or context.labels[r.source]
end

local function count(n, unit)
  return tostring(n) .. " " .. unit .. (n == 1 and "" or "s")
end

local function classify(t, blocked, visibility)
  if t.stale then
    return "offline", "Last known state"
  end
  if t.transfer_pending then
    return "needs", "Transfer pending · reconcile in dashboard"
  end
  if t.transferred then
    return "idle", "Read-only · transferred to " .. (t.transfer_target or ""):sub(1, 10)
  end
  if t.questions + t.approvals > 0 then
    local asks = {}
    if t.questions > 0 then
      table.insert(asks, count(t.questions, "question"))
    end
    if t.approvals > 0 then
      table.insert(asks, count(t.approvals, "approval"))
    end
    return "needs", table.concat(asks, " · "), true
  end
  if (t.pending_children or 0) > 0 then
    return "needs", count(t.pending_children, "request") .. " from children", true
  end
  local retry = status.retry_time(t)
  if
    retry
    and t.run == ""
    and (t.status == "failed" or t.status == "disconnected" or t.needs_input or t.goal_state == "limited")
  then
    return "needs", "Retry at " .. retry .. " · " .. (t.instance ~= "" and t.instance or t.driver or t.ref.profile)
  end
  if t.goal_state == "limited" or t.goal_state == "paused" or t.goal_state == "armed" then
    return "needs", "Goal · " .. t.goal_state .. " · " .. t.goal_reason
  end
  if t.goal_state == "continuing" then
    return "working", "Goal · continuing"
  end
  if t.needs_input then
    return "needs",
      t.paused_reason and t.paused_reason ~= "" and t.paused_reason or "Input needed · open details",
      true
  end
  if (t.unknown_children or 0) > 0 then
    return "needs", "Child outcome unconfirmed"
  end
  if t.status == "waiting" then
    return "needs", "Input requested", true
  end
  if t.reviewer then
    if t.review_state == "needs_input" then
      return "needs", "Review needs input", true
    elseif t.review_state == "unknown" or t.review_delivery == "unconfirmed" then
      return "needs", "Review unconfirmed"
    end
  end
  if t.status == "failed" or t.status == "disconnected" then
    return "needs", t.status == "failed" and "Failed" or "Disconnected"
  end
  if t.run ~= "" or t.status == "running" or t.status == "stopping" then
    return "working", t.status == "stopping" and "Stopping" or nil
  end
  if (t.active_children or 0) > (t.review_child and 1 or 0) or (t.waiting_jobs or 0) > 0 then
    return "waiting", "Waiting for delegated work"
  end
  if t.review_child and t.review_active then
    return "waiting", t.review_state == "waiting" and "Reviewer needs input" or "Waiting for review"
  end
  if t.review_child and t.review_delivery == "ready" then
    return "waiting", "Review ready for parent"
  end
  if (t.unread_reports or 0) > 0 then
    return "waiting", "Reports ready for parent"
  end
  if visibility == "settled" then
    return "settled"
  end
  if t.unread and t.status == "completed" then
    return "done"
  end
  if blocked then
    return "waiting", blocked
  end
  if t.queued > 0 then
    return "needs", count(t.queued, "queued message")
  end
  return "idle", t.status == "interrupted" and "Stopped" or nil
end

local function before(a, b)
  if a.group == "settled" then
    if a.settled_at ~= b.settled_at then
      return a.settled_at > b.settled_at
    end
    return a.key < b.key
  end
  if a.request ~= b.request then
    return a.request
  end
  local x, y = a.thread, b.thread
  if (x.pinned or false) ~= (y.pinned or false) then
    return x.pinned or false
  end
  if x.pinned and y.pinned and (x.pin_order or 0) ~= (y.pin_order or 0) then
    return (x.pin_order or 0) < (y.pin_order or 0)
  end
  if x.updated ~= y.updated then
    return x.updated > y.updated
  end
  return a.key < b.key
end

function M.group(snapshot, links, stale, activity, mode)
  local groups, by_id = {}, {}
  for _, kind in ipairs(sections) do
    local section = { kind = kind, rows = {} }
    by_id[kind.id] = section
    table.insert(groups, section)
  end
  for _, t in ipairs(snapshot.threads) do
    local visibility = status.visibility(t)
    if
      mode ~= "activity"
      and visibility
      and (not t.delegated or not t.parent or not status.find(t.parent) or status.find(t.parent).archived)
    then
      local key = status.key(t.ref)
      local work = links[key]
      local blocked = work and not stale and work.blocked
      local group, reason, request = classify(t, blocked, visibility)
      table.insert(by_id[group].rows, {
        key = key,
        thread = t,
        group = group,
        settled_at = group == "settled" and (t.settled_at or t.updated) or nil,
        reason = reason,
        request = request == true,
        work = work,
        blocked = blocked,
      })
    end
  end
  if activity and mode ~= "sessions" then
    for _, entry in ipairs(activity.Entries) do
      if entry.Kind ~= "link" then
        local row = require("mimori.board.activity").row(entry)
        table.insert(by_id[row.group].rows, row)
      end
    end
  end
  for _, section in ipairs(groups) do
    table.sort(section.rows, before)
  end
  return groups
end

return M
