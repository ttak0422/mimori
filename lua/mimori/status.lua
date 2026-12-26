-- Public status projection. Never pass the conversation, wire handles,
-- provider activity or approval text to sidebar/statusline consumers.
local fn = vim.fn
local profiles, client = require("mimori.profiles"), require("mimori.client")
local M = {}
local timer, opts, groups, view, subscribers, details, on_detail
local index = {}
local function key(ref)
  return ref.profile .. "/" .. ref.id
end
M.key = key
local labels = {
  running = { "Running", "MimoriRunning" },
  waiting = { "Approval", "MimoriWaiting" },
  stopping = { "Stopping", "MimoriWaiting" },
  disconnected = { "Disconnected", "MimoriError" },
  completed = { "Done", "MimoriDone" },
  failed = { "Failed", "MimoriError" },
  interrupted = { "Stopped", "MimoriMuted" },
}
local function clean(s)
  return (s or ""):gsub("[%c]", " ")
end
local function rank(t)
  if t.archived then
    return 6
  end
  if t.status == "waiting" then
    return 0
  end
  if t.stale or t.status == "disconnected" or t.status == "failed" then
    return 1
  end
  if t.unread then
    return 2
  end
  if t.pinned then
    return 3
  end
  if t.run ~= "" then
    return 4
  end
  return 5
end
local function order(a, b)
  if rank(a) ~= rank(b) then
    return rank(a) < rank(b)
  end
  if a.updated ~= b.updated then
    return a.updated > b.updated
  end
  return key(a.ref) < key(b.ref)
end
function M.label(t)
  if t.stale then
    return "Offline", "MimoriError"
  end
  if t.questions > 0 then
    return "Question", "MimoriWaiting"
  end
  local item = labels[t.status] or { "Unknown", "MimoriMuted" }
  return item[1], item[2]
end
function M.snapshot()
  return vim.deepcopy(view or { threads = {}, errors = {} })
end
function M.find(ref)
  return index[key(ref)]
end
function M.title(t)
  local pending = (t.queued or 0) > 0 and ("  +%d queued"):format(t.queued) or ""
  return (t.parent and "↳ BTW · " or "") .. (t.plan and "Plan · " or "") .. t.title .. pending
end

function M.truncate(s, width)
  if fn.strdisplaywidth(s) <= width then
    return s
  end
  if width < fn.strdisplaywidth("…") then
    return ""
  end
  -- Measure whole prefixes so tabs and wide characters keep their screen
  -- widths. Treat combining characters as part of the preceding character.
  local lo, hi = 0, fn.strchars(s, 1)
  while hi - lo > 1 do
    local mid = math.floor((lo + hi) / 2)
    if fn.strdisplaywidth(fn.strcharpart(s, 0, mid, 1) .. "…") <= width then
      lo = mid
    else
      hi = mid
    end
  end
  return fn.strcharpart(s, 0, lo, 1) .. "…"
end

function M.rows(snapshot, options)
  local truncate = M.truncate
  options = options or {}
  local width = options.width or 48
  local lines = {}
  local hidden = 0
  for _, t in ipairs(snapshot.threads) do
    if not t.archived or options.archived then
      if options.limit and #lines >= options.limit then
        hidden = hidden + 1
      else
        local label, hl = M.label(t)
        local prefix = options.show_status == false and "" or label .. "  "
        local text = prefix .. (t.unread and "● " or "") .. (t.pinned and "★ " or "") .. M.title(t)
        table.insert(lines, { text = truncate(text, width), hl = hl, ref = vim.deepcopy(t.ref) })
      end
    end
  end
  if hidden > 0 then
    table.insert(lines, { text = truncate("+" .. hidden .. " more", width), hl = "MimoriMuted" })
  end
  for id in pairs(snapshot.warnings or {}) do
    table.insert(lines, { text = truncate(id .. " · save failed", width), hl = "MimoriError" })
  end
  for id in pairs(snapshot.errors or {}) do
    table.insert(lines, { text = truncate(id .. " · unavailable", width), hl = "MimoriError" })
  end
  if #lines == 0 then
    lines[1] = { text = truncate("No threads", width), hl = "MimoriMuted" }
  end
  return lines
end

local function running()
  for _, t in ipairs(view.threads) do
    if t.run ~= "" then
      return true
    end
  end
  return false
end
local function sync()
  if not timer then
    return
  end
  if next(subscribers) or next(details) or (opts.notify and running()) then
    if not timer:is_active() then
      local own = timer
      timer:start(
        opts.interval,
        opts.interval,
        vim.schedule_wrap(function()
          if timer == own and (next(subscribers) or next(details) or (opts.notify and running())) then
            M.refresh()
          end
        end)
      )
    end
  else
    timer:stop()
  end
end

local function apply(p, r)
  local old = groups[p.id]
  if r.Threads then
    local g = { threads = {}, warning = r.Warning }
    for _, v in ipairs(r.Threads) do
      local t = {
        ref = { profile = p.id, id = v.ID },
        parent = v.ParentID and { profile = p.id, id = v.ParentID } or nil,
        resumable = (v.Native or "") ~= "",
        plan = v.Plan or false,
        queued = v.Queued or 0,
        can_steer = v.CanSteer or false,
        title = clean(v.Title),
        model = clean(v.Model),
        effort = clean(v.Effort),
        actual_model = clean(v.ActualModel),
        cwd = v.Cwd or "",
        status = v.Status,
        updated = v.Updated or 0,
        run = v.Run or "",
        result = v.Result or "",
        unread = v.Unread,
        pinned = v.Pinned,
        archived = v.Archived,
        questions = v.Questions or 0,
        approvals = v.Approvals or 0,
      }
      local prev = M.find(t.ref)
      if
        opts.notify
        and prev
        and not prev.stale
        and prev.run ~= ""
        and (
          t.run == "" and (t.status == "failed" or t.status == "disconnected")
          or t.status == "waiting"
            and (prev.status ~= "waiting" or prev.questions ~= t.questions or prev.approvals ~= t.approvals)
        )
      then
        local label = M.label(t)
        vim.notify(
          "Mimori · " .. label .. " · " .. M.title(t),
          t.status == "failed" and vim.log.levels.ERROR or vim.log.levels.INFO
        )
      end
      table.insert(g.threads, t)
    end
    groups[p.id] = g
  else
    local g = vim.deepcopy(old or { threads = {} })
    g.err = r.Error or "Unavailable"
    for _, t in ipairs(g.threads) do
      t.stale = true
    end
    groups[p.id] = g
  end
  if vim.deep_equal(old, groups[p.id]) then
    return
  end
  view = { threads = {}, errors = {}, warnings = {} }
  index = {}
  for id, g in pairs(groups) do
    view.errors[id] = g.err
    if (g.warning or "") ~= "" then
      view.warnings[id] = g.warning
    end
    vim.list_extend(view.threads, g.threads)
    for _, t in ipairs(g.threads) do
      index[key(t.ref)] = t
    end
  end
  table.sort(view.threads, order)
  sync()
  for cb in pairs(subscribers) do
    local ok, err = pcall(cb, M.snapshot())
    if not ok then
      vim.notify(tostring(err), vim.log.levels.ERROR)
    end
  end
end

function M.request(ref, req, done, join)
  local profile = profiles.by_id[ref.profile]
  assert(profile, "unknown Mimori profile")
  req.ID = ref.id
  client.request(profile, req, function(r)
    local error_msg = (r.Error or "") ~= "" and r.Error or nil
    if r.Threads or req.Op == "list" and not req.ID then
      apply(profile, r)
    end
    if r.ID and r.ID ~= "" then
      on_detail({ profile = profile.id, id = r.ID }, r)
    elseif error_msg and req.Op == "list" and req.ID then
      on_detail(ref, r)
    end
    if error_msg and req.Op ~= "list" then
      vim.notify("Mimori: " .. error_msg, vim.log.levels.ERROR)
      M.refresh()
    end
    if done then
      done(r, error_msg)
    end
  end, join)
end

function M.refresh()
  if not timer then
    return
  end
  for _, p in ipairs(profiles.all) do
    local active = false
    for _, ref in pairs(details) do
      if ref.profile == p.id then
        active = true
        M.request(ref, { Op = "list" }, function(_, err)
          if err then
            M.request({ profile = p.id }, { Op = "list" })
          end
        end)
      end
    end
    if not active then
      M.request({ profile = p.id }, { Op = "list" })
    end
  end
end
function M.watch(refs)
  details = refs
  sync()
end
function M.subscribe(callback)
  assert(timer, "Call require('mimori').setup() before subscribing")
  callback(M.snapshot())
  subscribers[callback] = true
  sync()
  M.refresh()
  local owner = subscribers
  return function()
    owner[callback] = nil
    sync()
  end
end
function M.close()
  if timer then
    timer:close()
    timer = nil
  end
end
function M.setup(config, callback)
  M.close()
  index = {}
  opts, on_detail = config, callback
  timer = assert(vim.uv.new_timer())
  groups, view, subscribers, details = {}, { threads = {}, errors = {}, warnings = {} }, {}, {}
end
return M
