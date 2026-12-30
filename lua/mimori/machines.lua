-- The dashboard, selectors and handoff inspection use Neovim windows only.
-- Every command targets a link ID, independent of the active project.
local client = require("mimori.context.client")
local profiles = require("mimori.profiles")
local reader = require("mimori.reader")
local questions = require("mimori.questions")
local clean = require("mimori.context.view").clean
local M = {}
local function warn(text)
  vim.notify("Mimori · " .. clean(text), vim.log.levels.WARN)
end
local function call(args, input, done)
  vim.list_extend(args, { "--state-dir", profiles.root })
  return client.run(args, nil, function(value, err)
    if err then
      return warn(err)
    end
    done(value)
  end, input, args[1] == "transfer" and 185000 or 50000)
end
local function pick(items, title, valid, done)
  if #items == 0 then
    return warn("No available destinations")
  end
  vim.ui.select(items, {
    prompt = title,
    format_item = function(x)
      return clean(x.label)
    end,
  }, function(x)
    if x and valid() then
      done(x)
    end
  end)
end
local function ask(title, valid, done)
  questions.answer({ Questions = { { ID = "input", Text = title, AllowOther = true } } }, function(answer)
    if valid() and answer.input and answer.input[1] then
      done(answer.input[1])
    end
  end)
end
local function confirm(message)
  return vim.fn.confirm(message, "&Continue\n&Cancel", 2) == 1
end
local function choices(repositories)
  local out = {}
  for _, r in ipairs(repositories or {}) do
    table.insert(
      out,
      { id = r.ID, label = table.concat({ r.Name, r.Origin, r.Branch, r.Head:sub(1, 10), r.ID }, " · ") }
    )
  end
  return out
end
local function receipt(data, refresh)
  refresh()
  local msg = table.concat({ data.Status, data.Reason or "", data.ID }, "  ")
  vim.notify("Mimori · " .. clean(msg))
end
local function inventory(p)
  local lines = {
    "Destination   " .. clean(p.Project) .. " · " .. clean(p.Driver) .. " · " .. (p.Plan and "plan" or "run"),
    "Device   " .. clean(p.Environment),
    p.SummaryOnly and "Summary only" or (p.Turns .. " saved turns"),
    ("%d bytes · %d omitted"):format(p.Bytes, p.Omitted),
  }
  for i, s in ipairs(p.Sources or {}) do
    table.insert(
      lines,
      (i == 1 and "Move   " or "Keep read-only   ")
        .. clean(s.Title)
        .. " · "
        .. clean(s.Branch)
        .. " · "
        .. clean(s.Head):sub(1, 12)
    )
  end
  for _, x in ipairs(p.Pause or {}) do
    table.insert(lines, "Pause   " .. clean(x))
  end
  for _, x in ipairs(p.Problems or {}) do
    table.insert(lines, "Blocked   " .. clean(x))
  end
  return table.concat(lines, "\n")
end
local function transfer(row, m, valid, refresh)
  local function prepare(repo, summary)
    local function args(action)
      local a = { "transfer", action, "--machine", m.ID, "--thread", row.ref.id, "--provider", row.ref.profile }
      if repo then
        vim.list_extend(a, { "--repository", repo })
      end
      if summary then
        vim.list_extend(a, { "--summary-file", "-" })
      end
      return a
    end
    call(args("inspect"), summary, function(p)
      if not valid() then
        return
      end
      if not repo and #(p.Candidates or {}) > 1 then
        return pick(choices(p.Candidates), "Select a matching checkout", valid, function(x)
          prepare(x.id, summary)
        end)
      end
      local report = inventory(p)
      if not p.Proof or p.Proof == "" or #(p.Problems or {}) > 0 then
        return reader.show(report, "Mimori · Transfer checks", false)
      end
      local dest = p.Destination
      local message = report
        .. "\n"
        .. clean(dest.Origin)
        .. " · "
        .. clean(dest.ID)
        .. "\nTransfer to "
        .. clean(m.Info.Device.Name)
        .. "? The source becomes read-only."
      if confirm(message) and valid() then
        local request = args("start")
        vim.list_extend(request, { "--proof", p.Proof, "--confirm" })
        call(request, summary, function(reply)
          receipt(reply, refresh)
        end)
      end
    end)
  end
  pick(
    { { label = "Inspect saved conversation" }, { label = "Provide a handoff summary only", summary = true } },
    "Transfer scope",
    valid,
    function(x)
      if x.summary then
        return ask("Handoff summary", valid, function(s)
          prepare(nil, s)
        end)
      end
      prepare()
    end
  )
end

function M.start(row, mode, refresh)
  if not row or row.parent or row.stale or row.transferred or row.reviewer or row.delegated or row.external then
    return warn("Select an active local parent conversation")
  end
  local valid = reader.origin()
  call({ "environment", "list" }, nil, function(links)
    if not valid() then
      return
    end
    local options = {}
    for _, m in ipairs(links) do
      local g = m.Info.Grant
      if
        (m.Status == "connected" or m.Status == "offline")
        and g.Scope ~= "read"
        and (mode == "remote" or g.AllowTransfer)
      then
        table.insert(options, {
          value = m,
          label = table.concat(
            { m.Info.Device.Name, g.Project, g.Provider, g.Scope, m.Status, m.Info.Device.ID:sub(1, 10) },
            " · "
          ),
        })
      end
    end
    if #options == 0 then
      return warn("No eligible links. Check :MimoriDashboard or mimori environment list.")
    end
    pick(options, "Select a destination", valid, function(x)
      local m = x.value
      if mode == "transfer" then
        return transfer(row, m, valid, refresh)
      end
      ask("Remote task · send only the assignment", valid, function(text)
        if
          not confirm(
            "Send this assignment to " .. clean(x.label) .. " and return the report to " .. clean(row.title) .. "?"
          ) or not valid()
        then
          return
        end
        local q = {
          Provider = row.ref.profile,
          Thread = row.ref.id,
          Machine = m.ID,
          Key = vim.fn.sha256(row.ref.id .. m.ID .. tostring(vim.uv.hrtime())),
          Prompt = text,
          Plan = row.plan or false,
        }
        call({ "remote", "start", "--input", "-" }, vim.json.encode(q), function(reply)
          receipt(reply, refresh)
        end)
      end)
    end)
  end)
end

local function remoteThreads(id, offset, valid)
  local args = { "environment", "threads", "--id", id, "--offset", tostring(offset) }
  call(args, nil, function(list)
    if not valid() then
      return
    end
    local rows = {}
    for _, x in ipairs(list.Threads or {}) do
      table.insert(rows, { label = clean(x.Status) .. " · " .. clean(x.Title) .. " · " .. x.ID, id = x.ID })
    end
    if list.Partial and tonumber(list.Next) then
      table.insert(rows, { label = "Next page", next = tonumber(list.Next) })
    end
    pick(rows, "Remote conversations · read-only", valid, function(x)
      if x.next then
        return remoteThreads(id, x.next, valid)
      end
      call({ "environment", "read", "--id", id, "--thread", x.id }, nil, function(v)
        if valid() then
          reader.show((v.Text or "") .. (v.Partial and "\n[partial]" or ""), x.label, false)
        end
      end)
    end)
  end)
end

local function details(e, d)
  if e.Kind == "transfer" then
    return reader.show(
      inventory(d) .. "\n" .. clean(d.Reason) .. "\n" .. clean(d.DestinationThread),
      "Mimori · Transfer",
      false
    )
  end
  local lines = { clean(e.Name) .. " · " .. clean(d.Status), d.ID }
  if e.Kind == "machine" then
    local g = d.Info.Grant
    table.insert(lines, "Device  " .. d.Info.Device.ID)
    table.insert(lines, clean(g.Project) .. " · " .. g.Provider .. " · " .. g.Scope)
    table.insert(lines, ("Active %d · Waiting %d"):format(d.Info.Active, d.Info.Waiting))
    table.insert(lines, "Expires  " .. os.date("%Y-%m-%d %H:%M", math.floor(g.Expires / 1000)))
    for _, x in ipairs(choices(d.Info.Repositories)) do
      table.insert(lines, clean(x.label))
    end
  else
    for _, key in ipairs({ "Environment", "Driver", "RemoteThread", "RemoteRun", "Activity", "Notification" }) do
      if d[key] and d[key] ~= "" then
        table.insert(lines, key .. "  " .. clean(d[key]))
      end
    end
    if d.NeedsLocal then
      table.insert(lines, "Approval or private input is required on the destination.")
    end
    for _, x in ipairs(d.Turns or {}) do
      table.insert(lines, clean(x.Run) .. " · " .. clean(x.Status) .. (x.Partial and " · partial" or ""))
      if x.Answer then
        table.insert(lines, x.Answer)
      end
    end
  end
  if d.Reason then
    table.insert(lines, clean(d.Reason))
  end
  return reader.show(table.concat(lines, "\n"), "Mimori · " .. e.Kind, false)
end
function M.manage(e, d, valid, host, refresh)
  local opts = {}
  local function add(label, op, value)
    table.insert(opts, { label = label, op = op, value = value })
  end
  local done = vim.tbl_contains({ "completed", "cancelled", "failed", "expired" }, d.Status)
  if e.Kind == "remote" then
    if d.Status == "choose" then
      add("Choose destination repository", "choose")
    end
    for _, q in ipairs(d.Questions or {}) do
      if
        not q.Secret
        and q.Questions
        and #q.Questions > 0
        and not vim.iter(q.Questions):any(function(v)
          return v.Secret
        end)
      then
        add("Answer · " .. clean(q.Questions[1].Text), "answer", q)
      end
    end
  end
  add("Details", "details")
  if e.Thread and e.Provider then
    add("Open local conversation", "thread")
  end
  if e.Kind == "machine" then
    add("Check connection", "probe")
    add("Browse remote conversations", "threads")
    if d.Status ~= "disconnected" then
      add("Disconnect", "disconnect")
    end
  elseif e.Kind == "remote" then
    if done and d.RemoteRun and d.Status ~= "expired" then
      add("Follow up on the destination", "send")
    end
    if not done and d.Status ~= "choose" then
      add("Synchronize", "sync")
    end
    if not done and not d.Cancel then
      add("Cancel remote task", "cancel")
    end
  elseif not done then
    add("Reconcile transfer", "resume")
    add("Withdraw if still unreceived", "abort")
  end
  pick(opts, clean(e.Name), valid, function(x)
    local op = x.op
    if op == "thread" then
      return host.open({ profile = e.Provider, id = e.Thread })
    end
    if op == "details" then
      return details(e, d)
    end
    if op == "threads" then
      return remoteThreads(e.ID, 0, valid)
    end
    if e.Kind == "remote" then
      local function submit(q)
        if not valid() then
          return
        end
        q.ID, q.Rev, q.Run = e.ID, d.Rev, d.RemoteRun
        local args = { "remote", op, "--input", "-" }
        if op == "choose" then
          table.insert(args, "--confirm")
        end
        call(args, vim.json.encode(q), refresh)
      end
      if op == "choose" then
        return pick(choices(d.Candidates), "Approve destination", valid, function(c)
          if confirm("Run on " .. clean(c.label) .. "?") then
            submit({ Repository = c.id })
          end
        end)
      elseif op == "answer" then
        return questions.answer(x.value, function(answers)
          submit({ Decision = x.value.ID, Answers = answers })
        end)
      elseif op == "send" then
        return ask("Remote follow-up", valid, function(text)
          if confirm("Follow up on " .. clean(d.RemoteThread) .. "?") then
            submit({ Key = vim.fn.sha256(e.ID .. tostring(vim.uv.hrtime())), Prompt = text })
          end
        end)
      end
      if op == "sync" or confirm(x.label .. " · " .. clean(e.Name) .. "?") then
        submit({})
      end
      return
    end
    local args = { e.Kind == "machine" and "environment" or "transfer", op, "--id", e.ID }
    if op == "probe" then
      return call(args, nil, refresh)
    end
    if not confirm(x.label .. " · " .. clean(e.Name) .. "?") or not valid() then
      return
    end
    vim.list_extend(args, { "--revision", tostring(d.Rev) })
    if op == "resume" and d.SummaryOnly and (d.Status == "preparing" or d.Status == "sending") then
      return ask("Repeat the approved summary", valid, function(text)
        vim.list_extend(args, { "--summary-file", "-" })
        call(args, text, refresh)
      end)
    end
    call(args, nil, refresh)
  end)
end
return M
