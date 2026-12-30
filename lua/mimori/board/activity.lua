-- Native Neovim controls for the local coordinator. A summary refresh never
-- starts a service or reads the input, output or prompt of a workflow.
local api = vim.api
local client = require("mimori.context.client")
local reader = require("mimori.reader")
local profiles = require("mimori.profiles")
local clean = require("mimori.context.view").clean
local M = {}

function M.load(done)
  return client.run({ "coordinator", "dashboard", "--state-dir", profiles.root }, nil, function(data, err)
    if not data or not vim.islist(data.Entries) then
      return done(nil, err or "Invalid coordinator snapshot")
    end
    done(data)
  end)
end

local function time(ms)
  if not ms or ms == 0 then
    return ""
  end
  return os.date("%m/%d %H:%M", math.floor(ms / 1000))
end

function M.row(e)
  local pending = (e.Pending or 0) > 0
  local kind = "idle"
  if
    pending
    or vim.tbl_contains({
      "failed",
      "paused",
      "blocked",
      "uncertain",
      "error",
      "needs_input",
      "disconnected",
      "rejected",
      "revoked",
      "mismatch",
      "expired",
      "cancel_unconfirmed",
      "choose",
      "offline",
    }, e.Status)
  then
    kind = "needs"
  elseif e.Status == "running" or e.Status == "dispatching" then
    kind = "working"
  elseif e.Status == "waiting" or e.Status == "watching" or e.Status == "enabled" or e.Status == "cancelling" then
    kind = "waiting"
  end
  local note = e.Reason or e.Step or e.Health
  local label = clean(e.Kind) .. " · " .. clean(e.Name)
  if not note and e.Next then
    note = "next " .. time(e.Next)
  end
  return {
    entry = e,
    key = "@" .. e.Kind .. "/" .. e.ID,
    group = kind,
    request = pending,
    title = label,
    reason = clean(note or e.Source or ""),
    thread = { updated = e.Updated or 0 },
  }
end

local function details(e, data)
  local out = { e.Name .. " · " .. e.Status, e.ID }
  for _, key in ipairs({
    "Source",
    "Thread",
    "Run",
    "Subject",
    "Reason",
    "Provider",
    "Target",
    "Head",
    "LastRun",
    "LastResult",
  }) do
    local v = data[key] or e[key]
    if v and type(v) == "string" and v ~= "" then
      table.insert(out, key .. "  " .. clean(v))
    end
  end
  if e.Next then
    table.insert(out, "Next  " .. time(e.Next))
  end
  for _, step in ipairs(vim.fn.sort(vim.tbl_keys(data.Nodes or {}))) do
    local n = data.Nodes[step]
    table.insert(out, "")
    table.insert(out, step .. " · " .. clean(n.State) .. "  " .. time(n.Started))
    if n.Question then
      table.insert(out, clean(n.Question))
    end
    if n.Reason then
      table.insert(out, clean(n.Reason))
    end
    for _, d in ipairs(n.Decisions or {}) do
      table.insert(out, clean(table.concat({ time(d.At), d.Actor, d.Choice, d.State, d.Reason }, "  ")))
    end
    if n.Output ~= nil then
      table.insert(out, vim.json.encode(n.Output))
    end
  end
  return reader.show(table.concat(out, "\n"), "Mimori · " .. clean(e.Kind), false)
end

function M.watch(row, link, host, refresh)
  local ref = row.thread.ref
  local function run(args, cb)
    vim.list_extend(args, { "--state-dir", profiles.root })
    client.run(args, nil, function(data, err)
      if err then
        host.warn(err)
        return refresh()
      end
      cb(data)
    end)
  end
  local prompt = link.review_only and "Watch in review mode" or "Watch and notify this conversation"
  if vim.fn.confirm(prompt .. " · " .. clean(link.target) .. "?", "&Watch\n&Cancel", 2) ~= 1 then
    return
  end
  local function start(l)
    run({ "watch", "start", "--id", l.ID }, refresh)
  end
  if link.link_id then
    return start({ ID = link.link_id })
  end
  run(
    { "link", "add", "--provider", ref.profile, "--thread", ref.id, "--source", link.source, "--target", link.target },
    start
  )
end

function M.open(e, current, host, refresh)
  local group = ({
    run = "workflow",
    schedule = "schedule",
    watch = "watch",
    goal = "goal",
    remote = "remote",
    machine = "environment",
    transfer = "transfer",
  })[e.Kind]
  local here = reader.origin()
  local function valid()
    local row = current()
    return here() and row and row.entry and row.entry.ID == e.ID and row.entry.Kind == e.Kind
  end
  local function read(args, done)
    vim.list_extend(args, { "--state-dir", profiles.root })
    client.run(args, nil, function(data, err)
      if not valid() then
        return
      end
      if err then
        return host.warn(err)
      end
      done(data)
    end)
  end
  local function choose(entries, prompt, cb)
    vim.ui.select(entries, {
      prompt = prompt,
      format_item = function(i)
        return i.label or i
      end,
    }, function(i)
      if i and valid() then
        cb(i)
      end
    end)
  end
  local function control(op, q, revision)
    if not valid() then
      return
    end
    q.ID = e.ID
    q.Key = q.Key or vim.fn.sha256(e.ID .. op .. tostring(vim.uv.hrtime()))
    local args = { group, op, "--state-dir", profiles.root, "--input", "-" }
    if revision then
      vim.list_extend(args, { "--revision", tostring(revision) })
    end
    client.run(args, nil, function(_, err)
      if err then
        host.warn(err)
      end
      refresh()
    end, vim.json.encode(q))
  end
  local function approve(data, key)
    read({ "workflow", "definition", "--name", data.Definition, "--version", data.Version }, function(def)
      local choices
      for _, step in ipairs(def.Steps or {}) do
        if step.Name == key and step.Kind == "approval" then
          choices = step.Choices
        end
      end
      if not choices then
        return host.warn("Approval is no longer available")
      end
      local n = data.Nodes[key]
      choose(choices, clean(n.Question), function(choice)
        vim.ui.input({ prompt = "Reason for " .. clean(choice) .. ": " }, function(reason)
          if not reason or vim.trim(reason) == "" then
            return
          end
          control("approve", { Step = key, Choice = choice, Reason = reason, Expected = n.Ticket })
        end)
      end)
    end)
  end
  local function menu(data)
    if e.Kind == "machine" or e.Kind == "remote" or e.Kind == "transfer" then
      return require("mimori.machines").manage(e, data, valid, host, refresh)
    end
    local opts = {}
    if e.Kind == "run" then
      for _, key in ipairs(vim.fn.sort(vim.tbl_keys(data.Nodes or {}))) do
        local n = data.Nodes[key]
        if n.State == "approval" then
          table.insert(opts, { label = "Answer · " .. clean(n.Question), step = key, op = "approve" })
        end
        if n.State == "blocked" and data.Status == "paused" then
          table.insert(opts, { label = "Retry · " .. key, step = key, op = "resume" })
        end
      end
    end
    table.insert(opts, { label = "Details" })
    if e.Thread and e.Provider then
      table.insert(opts, { label = "Open conversation", op = "thread" })
    end
    if e.Kind == "watch" and data.Status == "watching" then
      table.insert(opts, { label = "Stop watching", op = "stop" })
    elseif e.Kind == "schedule" then
      table.insert(opts, {
        label = data.Status == "paused" and "Resume" or "Pause",
        op = data.Status == "paused" and "resume" or "pause",
      })
      if data.Status ~= "paused" then
        table.insert(opts, { label = "Run now", op = "run" })
      end
    elseif e.Kind == "run" and (data.Status == "running" or data.Status == "paused") then
      table.insert(opts, {
        label = data.Status == "paused" and "Resume" or "Pause",
        op = data.Status == "paused" and "resume" or "pause",
      })
      table.insert(opts, { label = "Cancel workflow", op = "cancel" })
    end
    choose(opts, clean(e.Name), function(opt)
      if opt.op == "thread" then
        return host.open({ profile = e.Provider, id = e.Thread })
      end
      if not opt.op then
        return details(e, data)
      end
      if opt.op == "approve" then
        return approve(data, opt.step)
      end
      if vim.fn.confirm(opt.label .. " · " .. clean(e.Name) .. "?", "&Continue\n&Cancel", 2) ~= 1 then
        return
      end
      if e.Kind == "watch" then
        return read({ "watch", "stop", "--id", e.ID, "--revision", tostring(data.Rev) }, refresh)
      end
      control(opt.op, { Step = opt.step }, data.Rev)
    end)
  end
  if not group then
    return details(e, e)
  end
  read({ group, "show", "--id", e.ID }, menu)
end

return M
