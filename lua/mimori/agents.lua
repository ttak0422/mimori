local status = require("mimori.status")
local reader = require("mimori.reader")
local M = {}
local function warn(text)
  vim.notify("Mimori · " .. text, vim.log.levels.WARN)
end
local function select(items, prompt, cb)
  if #items == 0 then
    return warn("No entries")
  end
  local here = reader.origin()
  vim.ui.select(items, {
    prompt = "Mimori · " .. prompt,
    format_item = function(item)
      return item.label
    end,
  }, function(item)
    if item and here() then
      cb(item)
    end
  end)
end
local function has_request(t)
  return t.status == "waiting" or t.needs_input or (t.pending_children or 0) > 0
end

-- Retain the identity of every descendant, including questions hidden
-- behind a child. Never select by a row number after an asynchronous refresh.
function M.family(row)
  local root, visited = row, {}
  while root.delegated and root.parent and not visited[status.key(root.ref)] do
    visited[status.key(root.ref)] = true
    root = status.find(root.parent) or root
  end
  local index = {}
  for _, t in ipairs(status.snapshot().threads) do
    if t.parent and (t.delegated or t.reviewer) then
      local id = status.key(t.parent)
      index[id] = index[id] or {}
      table.insert(index[id], t)
    end
  end
  local items, seen = {}, {}
  local function add(t, depth)
    local id = status.key(t.ref)
    if seen[id] then
      return
    end
    seen[id] = true
    local label = status.label(t)
    if status.key(row.ref) ~= id then
      table.insert(items, {
        label = ("%s%s · %s · %s · %s"):format(
          ("  "):rep(depth),
          label,
          status.title(t),
          t.driver or t.ref.profile,
          t.cwd:gsub("%c", " ")
        ),
        ref = t.ref,
        request = has_request(t),
        row = t,
      })
    end
    for _, child in ipairs(index[id] or {}) do
      add(child, depth + 1)
    end
  end
  add(root, 0)
  return items
end

function M.pick(row, open)
  if not row then
    return warn("Choose a conversation")
  end
  local items, ordered = M.family(row), {}
  for _, wanted in ipairs({ true, false }) do
    for _, v in ipairs(items) do
      if not not v.request == wanted then
        table.insert(ordered, v)
      end
    end
  end
  if #ordered == 0 and (row.background or 0) > 0 then
    return M.jobs(row)
  end
  select(ordered, "Parent and delegates", function(v)
    if not status.find(v.ref) then
      return warn("That thread is no longer available")
    end
    open(v.ref)
  end)
end

function M.task(target, open, here)
  local profile, parent, task = target:match("^([^/]+)/([^/]+)/([^/]+)$")
  if not task then
    return warn("Invalid delegation reference")
  end
  return status.control({ profile = profile, id = parent }, "task", { Decision = task }, function(res, err)
    if err or not here() then
      return
    end
    local info = res.Task
    if not info or info.taskId ~= task then
      return warn("This delegation is unavailable")
    end
    if info.report and info.report ~= "" then
      local report = info.report
      if info.summary and type(info.evidence) == "table" then
        local lines = { info.summary }
        for _, field in ipairs({ "evidence", "changes", "tests" }) do
          if #info[field] > 0 then
            table.insert(lines, "")
            table.insert(lines, field:sub(1, 1):upper() .. field:sub(2))
            for _, s in ipairs(info[field]) do
              table.insert(lines, "- " .. s)
            end
          end
        end
        report = table.concat(lines, "\n")
      end
      return reader.show(report, "Delegation · " .. task:sub(1, 8), false)
    end
    if info.current then
      return open({ profile = profile, id = info.threadId })
    end
    warn("Earlier delegation · " .. info.state .. " · No saved report")
  end)
end

function M.figures(row)
  if not row or row.stale then
    return warn("Select a current conversation")
  end
  local here = reader.origin()
  status.control(row.ref, "artifact", {}, function(res, err)
    if err or not here() then
      return
    end
    local items = {}
    for _, f in ipairs(res.Figures or {}) do
      table.insert(items, { label = ("%s  ·  %s"):format(f.Title, f.Run:sub(1, 8)), figure = f })
    end
    select(items, "Open a figure", function(item)
      require("mimori.context.client").figure(row.ref, item.figure, warn)
    end)
  end)
end

function M.goal(row)
  if not row or row.stale or row.delegated or row.transferred then
    return warn("Choose an active parent conversation")
  end
  local here = reader.origin()
  status.control(row.ref, "goal-status", {}, function(reply, err)
    if err or not here() then
      return
    end
    local g = reply.Goal
    local function change(action, q)
      if not here() then
        return
      end
      if g then
        q.Expected = g.ID
        q.GoalRevision = g.Revision
      end
      status.control(row.ref, "goal-" .. action, q, nil, true)
    end
    if not g then
      return vim.ui.input({ prompt = "Goal condition: " }, function(condition)
        if not condition or vim.trim(condition) == "" or not here() then
          return
        end
        if
          vim.fn.confirm(
            "Save and pursue this goal for up to 8 turns, 100,000 tokens or 24 hours?\n" .. condition,
            "&Start\n&Cancel",
            2
          ) == 1
        then
          change("set", { Prompt = condition })
        end
      end)
    end
    local options = { { label = "Details and evidence" } }
    if g.State == "running" or g.State == "continuing" or g.State == "armed" then
      table.insert(options, { op = "pause", label = "Pause goal" })
    end
    if g.State == "limited" or g.State == "paused" or g.State == "armed" then
      local limited = g.State == "limited"
        or g.UsedTokens >= g.MaxTokens
        or g.Turns >= g.MaxTurns
        or (g.RetryAt or 0) > 0
      table.insert(
        options,
        { op = limited and "resume-limit" or "resume", label = limited and "Review limits and resume" or "Resume goal" }
      )
    end
    table.insert(options, { op = "clear", label = "Clear goal" })
    local title = "Goal · " .. g.State .. " · " .. g.Turns .. "/" .. g.MaxTurns
    select(options, title, function(action)
      if not action.op then
        local lines = {
          title,
          g.Driver,
          g.Condition,
          g.Reason or "",
          g.UsedTokens .. " / " .. g.MaxTokens .. " tokens",
          "Expires " .. os.date("%Y-%m-%d %H:%M", math.floor(g.Expires / 1000)),
          g.Evidence or "",
        }
        if g.RetryAt then
          table.insert(lines, "Retry after " .. os.date("%Y-%m-%d %H:%M", math.floor(g.RetryAt / 1000)))
        end
        return reader.show(table.concat(lines, "\n"), "Mimori · Goal", false)
      end
      local function submit(q)
        local prompt = action.label .. " · " .. g.Condition
        if q.MaxTurns then
          prompt = prompt .. "\n" .. q.MaxTurns .. " turns · " .. q.MaxTokens .. " tokens"
        end
        if here() and vim.fn.confirm(prompt .. "?", "&Continue\n&Cancel", 2) == 1 then
          change(action.op, q)
        end
      end
      if action.op == "resume-limit" then
        vim.ui.input(
          { prompt = "Total turn and token limits: ", default = g.MaxTurns .. " " .. g.MaxTokens },
          function(value)
            if not value then
              return
            end
            local turns, tokens = value:match("^(%d+)%s+(%d+)$")
            if not turns then
              return warn("Enter two positive integers")
            end
            submit({ MaxTurns = tonumber(turns), MaxTokens = tonumber(tokens) })
          end
        )
      else
        submit({})
      end
    end)
  end)
end

function M.jobs(row)
  if not row then
    return warn("Select a conversation")
  end
  local here = reader.origin()
  status.control(row.ref, "background-list", {}, function(res, err)
    if err or not here() then
      return
    end
    local items = {}
    for _, job in ipairs(res.Jobs or {}) do
      table.insert(items, {
        job = job,
        label = ("%s · %s · %s%s"):format(job.State, job.Kind, job.Title, job.Wait and " · wait" or ""),
      })
    end
    select(items, "Background tasks", function(item)
      local job = item.job
      local actions = { { label = "Details", op = "background-read" } }
      if not vim.tbl_contains({ "completed", "stopped", "failed" }, job.State) then
        table.insert(actions, {
          label = job.Wait and "Release wait" or "Wait for this task",
          op = "background-update",
          value = not job.Wait,
        })
        if job.State ~= "unknown" then
          table.insert(actions, { label = "Stop only this task", op = "background-stop" })
        end
      end
      select(actions, job.Title, function(action)
        if
          action.op == "background-stop"
          and vim.fn.confirm("Stop only " .. job.Title .. "?", "&Stop\n&Cancel", 2) ~= 1
        then
          return
        end
        status.control(
          row.ref,
          action.op,
          { Run = job.Run, Decision = job.ID, Value = action.value },
          function(reply, error)
            if error or action.op ~= "background-read" or not here() then
              return
            end
            local current = reply.Jobs and reply.Jobs[1]
            if not current or current.ID ~= job.ID then
              return warn("Job changed")
            end
            local lines = {
              current.Kind .. "  ·  " .. current.State,
              current.Native or current.ID,
              current.Model or "",
              current.Reason or "",
              "",
              current.Report or "",
            }
            reader.show(table.concat(lines, "\n"), current.Title, false)
          end,
          action.op ~= "background-read"
        )
      end)
    end)
  end)
end

function M.organize(row, after_delete)
  if not row or row.stale then
    return warn("Select a current conversation")
  end
  local asleep = row.snoozed or (row.snoozed_until or 0) > os.time() * 1000
  local busy = (row.run or "") ~= "" or (row.active_children or 0) > 0 or (row.background or 0) > 0
  local actions = {
    {
      label = (row.group or "") ~= "" and ("Leave group · " .. row.group) or "Group…",
      mode = (row.group or "") ~= "" and "ungroup" or "group",
    },
    {
      label = asleep and "Wake" or "Snooze for 1 hour",
      mode = "snooze",
      until_ms = asleep and 0 or (os.time() + 3600) * 1000,
    },
    {
      label = row.organize_after == "settled" and "Cancel settling"
        or row.settled and "Reopen"
        or busy and "Settle on success"
        or "Mark settled",
      mode = "settled",
      value = not row.settled and row.organize_after ~= "settled",
    },
    { label = row.unread and "Mark read" or "Mark unread", mode = "unread", value = not row.unread },
    { label = row.pinned and "Unpin" or "Pin", mode = "pin", value = not row.pinned },
    {
      label = row.organize_after == "archive" and "Cancel archiving"
        or row.archived and "Unarchive"
        or busy and "Archive on success"
        or "Archive",
      mode = "archive",
      value = not row.archived and row.organize_after ~= "archive",
    },
    { label = "Generate title from saved request", mode = "regenerate-title" },
    { label = "Title history", mode = "titles" },
    { label = "Delete conversation…", mode = "delete" },
  }
  if not asleep then
    table.insert(actions, 3, { label = "Snooze until woken", mode = "snooze", value = true })
  end
  local retry = status.retry_time(row)
  if retry and not row.transferred and not row.external then
    table.insert(actions, 1, { label = "Resume provider before " .. retry .. "…", mode = "resume-provider" })
  end
  select(actions, row.title, function(a)
    if a.mode == "resume-provider" then
      local instance = row.instance ~= "" and row.instance or row.driver
      if
        vim.fn.confirm("Clear the retry timer for " .. instance .. "? No message will be sent.", "&Resume\n&Cancel", 2)
        == 1
      then
        status.control(row.ref, a.mode, { Target = row.driver, Instance = instance, Until = row.retry_at }, nil, true)
      end
      return
    end
    local q = { Mode = a.mode, Value = a.value, Until = a.until_ms }
    if a.mode == "regenerate-title" then
      if vim.fn.confirm("Use the last saved user request as the visible title?", "&Use request\n&Cancel", 2) == 1 then
        status.control(row.ref, a.mode, { PreviousTitle = row.title, Run = row.result }, nil, true)
      end
      return
    elseif a.mode == "titles" then
      local here = reader.origin()
      return status.control(row.ref, a.mode, {}, function(r, e)
        if e or not here() then
          return
        end
        local lines = { row.title, "" }
        for _, change in ipairs(r.Titles or {}) do
          table.insert(lines, os.date("%F %R", math.floor(change.At / 1000)) .. " · " .. change.Source)
          table.insert(lines, change.Previous .. " → " .. change.Title)
        end
        reader.show(table.concat(lines, "\n"), "Title history", false)
      end)
    elseif a.mode == "ungroup" then
      q.Expected = row.group
    elseif a.mode == "archive" or a.mode == "settled" then
      q.Run = (row.run or "") ~= "" and row.run or row.result
    end
    if a.mode == "delete" then
      if
        vim.fn.confirm(
          "Delete saved messages for " .. row.title .. "? Files in the checkout are kept.",
          "&Delete\n&Cancel",
          2
        ) ~= 1
      then
        return
      end
      return status.control(
        row.ref,
        "delete",
        { Expected = row.result ~= "" and row.result or row.ref.id },
        function(_, err)
          if not err then
            after_delete()
          end
        end,
        true
      )
    end
    if a.mode == "group" then
      return vim.ui.input({ prompt = "Group (empty to clear): ", default = row.group or "" }, function(s)
        if s ~= nil then
          q.Group = s
          status.control(row.ref, "organize", q, nil, true)
        end
      end)
    end
    status.control(row.ref, "organize", q, nil, true)
  end)
end

function M.runs(row, offset)
  if not row then
    return warn("Select a conversation")
  end
  local here = reader.origin()
  status.control(row.ref, "history", { Limit = 25, Offset = offset or 0, Reverse = true }, function(result, err)
    if err or not here() then
      return
    end
    local entries = {}
    for _, rec in ipairs(result.Records or {}) do
      local elapsed = (rec.Ended or os.time() * 1000) - (rec.Started or 0)
      local label = ("%s · %s · %s · %.1fs · %d tokens"):format(
        rec.ID:sub(1, 8),
        rec.Status,
        rec.Origin or "",
        elapsed / 1000,
        rec.Tokens or 0
      )
      table.insert(entries, { label = label, rec = rec })
    end
    if result.Partial then
      table.insert(entries, { label = "Older runs…", next = tonumber(result.Next) })
    end
    if offset and offset > 0 then
      table.insert(entries, { label = "Newer runs…", next = math.max(0, offset - 25) })
    end
    select(entries, "Runs · " .. row.title, function(entry)
      if entry.next then
        return M.runs(row, entry.next)
      end
      local rec = entry.rec
      local actions = { { label = "Activity and outcome", kind = "detail" } }
      if reader.complete(rec) then
        table.insert(actions, { label = "Open answer", kind = "answer" })
      end
      if rec.Before and rec.After then
        table.insert(actions, { label = "Changes in this run", kind = "diff" })
      end
      select(actions, entry.label, function(a)
        if a.kind == "answer" then
          return reader.answer(row.ref, rec.ID)
        end
        if a.kind == "diff" then
          return status.control(row.ref, "diff", { Run = rec.ID }, function(res, e)
            if not e and here() then
              reader.show(res.Text .. (res.Partial and "\n[truncated]" or ""), "Run changes", false)
            end
          end)
        end
        local lines = {
          entry.label,
          row.cwd,
          (rec.Driver or "") .. " · " .. (rec.ActualModel or rec.Model or "default"),
          "Run " .. rec.ID,
        }
        if rec.ActivitiesPartial then
          table.insert(lines, "[Earlier activity omitted]")
        end
        for _, event in ipairs(rec.Activities or {}) do
          table.insert(lines, os.date("%H:%M:%S", math.floor(event.At / 1000)) .. "  " .. event.Text)
        end
        for _, k in ipairs({ "Failure", "FileError", "Input", "Answer" }) do
          if rec[k] then
            table.insert(lines, "\n" .. k .. "\n" .. rec[k])
          end
        end
        if rec.Partial then
          table.insert(lines, "[Some text was omitted]")
        end
        if result.Threads and result.Threads[1] and result.Threads[1].PausedReason then
          table.insert(lines, result.Threads[1].PausedReason)
        end
        local retry_at = status.retry_time(row)
        if retry_at then
          table.insert(lines, "Retry at " .. retry_at .. " · :MimoriOrganize to resume the provider")
        end
        if rec.Status == "waiting" then
          table.insert(lines, "Open the conversation to answer a pending request.")
        end
        if rec.FileError then
          table.insert(lines, "Check the current checkout before restoring changes.")
        end
        reader.show(table.concat(lines, "\n"), "Run details", false)
      end)
    end)
  end)
end
return M
