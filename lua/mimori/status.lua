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
  idle = { "Idle", "MimoriMuted" },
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
  if t.status == "waiting" or (t.pending_children or 0) > 0 or t.needs_input then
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
  if a.pinned and b.pinned and (a.pin_order or 0) ~= (b.pin_order or 0) then
    return (a.pin_order or 0) < (b.pin_order or 0)
  end
  if a.updated ~= b.updated then
    return a.updated > b.updated
  end
  return key(a.ref) < key(b.ref)
end
function M.retry_time(t)
  local at = t.retry_at or 0
  if at > os.time() * 1000 then
    return os.date("%H:%M:%S", math.ceil(at / 1000))
  end
end
function M.label(t)
  if t.stale then
    return "Offline", "MimoriError"
  end
  if t.transfer_pending then
    return "Transfer pending", "MimoriWaiting"
  end
  if t.transferred then
    return "Read-only · transferred", "Comment"
  end
  if (t.pending_children or 0) > 0 then
    return "Input · " .. t.pending_children, "MimoriWaiting"
  end
  local retry = M.retry_time(t)
  if
    retry
    and (t.run or "") == ""
    and t.questions == 0
    and t.approvals == 0
    and (t.status == "failed" or t.status == "disconnected" or t.needs_input or t.goal_state == "limited")
  then
    return "Retry " .. retry, "MimoriWaiting"
  end
  if t.goal_state == "armed" then
    return "Goal · next manual send", "MimoriWaiting"
  end
  if t.goal_state == "limited" then
    return "Goal limit", "MimoriWaiting"
  end
  if t.needs_input then
    return "Needs input", "MimoriWaiting"
  end
  if t.questions > 0 then
    return "Question", "MimoriWaiting"
  end
  if t.reviewer and t.review_state == "needs_input" then
    return "Review needs input", "MimoriWaiting"
  end
  if t.reviewer and (t.review_state == "unknown" or t.review_delivery == "unconfirmed") then
    return "Review unconfirmed", "MimoriError"
  end
  if (t.active_children or 0) > 0 and (not t.review_child or t.active_children > 1) and t.run == "" then
    return "Delegating", "MimoriRunning"
  end
  if t.review_child and t.review_state == "waiting" then
    return "Reviewer asks", "MimoriWaiting"
  end
  if t.review_child and t.run == "" and t.review_active then
    return "Reviewing", "MimoriRunning"
  end
  local item = labels[t.status] or { "Unknown", "MimoriMuted" }
  return item[1], item[2]
end
function M.snapshot()
  return vim.deepcopy(view or { threads = {}, errors = {} })
end
-- An empty or unavailable profile is still a completed initial read.
function M.ready()
  for _, profile in ipairs(profiles.all) do
    if not groups[profile.id] then
      return false
    end
  end
  return true
end
function M.find(ref)
  return index[key(ref)]
end
function M.relation(t)
  if t.reviewer then
    return "↳ Review · "
  end
  if t.delegated then
    return "↳ " .. (t.role ~= "" and t.role or "Agent") .. " · "
  end
  return t.parent and "↳ BTW · " or ""
end
function M.counts(t)
  local values = {}
  for _, pair in ipairs({
    { t.pending_children, "?" },
    { (t.active_children or 0) + (t.native_children or 0), "▶" },
    { t.unread_reports, "↓" },
    { t.unknown_children, "!" },
  }) do
    if (pair[1] or 0) > 0 then
      table.insert(values, pair[2] .. pair[1])
    end
  end
  return table.concat(values, " ")
end
-- The dashboard can show settled conversations separately. Sidebar consumers
-- still get only active conversations, including any that need attention.
function M.visibility(t)
  if t.archived then
    return nil
  end
  if
    t.stale
    or t.status == "waiting"
    or t.status == "failed"
    or t.status == "disconnected"
    or (t.pending_children or 0) > 0
    or (t.unknown_children or 0) > 0
    or t.needs_input
  then
    return "active"
  end
  if t.snoozed or (t.snoozed_until or 0) > os.time() * 1000 then
    return nil
  end
  return t.settled and "settled" or "active"
end
function M.visible(t, all)
  return all or M.visibility(t) == "active"
end
function M.title(t)
  local pending = (t.queued or 0) > 0 and ("  +%d queued"):format(t.queued) or ""
  local prefix = M.relation(t)
  local counts = M.counts(t)
  if counts ~= "" then
    prefix = counts .. "  " .. prefix
  end
  if t.group and t.group ~= "" then
    prefix = prefix .. "[" .. t.group .. "] "
  end
  return prefix .. (t.plan and "Plan · " or "") .. (t.review_parent_title or t.title) .. pending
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
    if
      M.visible(t, options.archived) and (not t.delegated or options.expanded or not t.parent or not M.find(t.parent))
    then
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
    if t.run ~= "" or (t.active_children or 0) > 0 or (t.background or 0) > 0 or (t.unread_reports or 0) > 0 then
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
    -- Resolve against this response, including when the reviewer comes
    -- first. A retained snapshot must not read titles from a newer one.
    local parent_titles = {}
    for _, v in ipairs(r.Threads) do
      if v.ReviewChild then
        parent_titles[v.ID] = clean(v.Title)
      end
    end
    for _, v in ipairs(r.Threads) do
      local t = {
        ref = { profile = p.id, id = v.ID },
        parent = v.ParentID and { profile = p.id, id = v.ParentID } or nil,
        reviews = v.Reviews or false,
        reviewer = (v.ReviewID or "") ~= "",
        review_parent_title = v.ReviewID and v.Title == "Read-only review" and parent_titles[v.ParentID] or nil,
        review_child = v.ReviewChild and { profile = p.id, id = v.ReviewChild } or nil,
        review_state = v.ReviewState,
        review_delivery = v.ReviewDelivery,
        review_active = v.ReviewState
            and vim.tbl_contains({ "accepted", "starting", "running", "waiting", "stopping" }, v.ReviewState)
          or false,
        resumable = (v.Native or "") ~= "" or v.WaitingStart or false,
        delegated = (v.TaskID or "") ~= "",
        task_id = v.TaskID,
        role = clean(v.Role),
        driver = clean(v.Driver or p.id),
        instance = clean(v.Instance),
        project = clean(v.Project),
        branch = clean(v.Branch),
        active_children = v.ActiveChildren or 0,
        native_children = v.NativeChildren or 0,
        pending_children = v.PendingChildren or 0,
        unknown_children = v.UnknownChildren or 0,
        unread_reports = v.UnreadReports or 0,
        goal_state = clean(v.GoalState),
        goal_reason = clean(v.GoalReason),
        goal_turns = v.GoalTurns or 0,
        background = v.Background or 0,
        waiting_jobs = v.WaitingJobs or 0,
        snoozed_until = v.SnoozedUntil or 0,
        snoozed = v.Snoozed or false,
        pin_order = v.PinOrder or 0,
        organize_after = clean(v.OrganizeAfter),
        settled = v.Settled or false,
        settled_at = v.SettledAt,
        group = clean(v.Group),
        transferred = v.Transferred or false,
        external = (v.ExternalGrant or "") ~= "",
        transfer_pending = v.TransferPending or false,
        transfer_target = clean(v.TransferTarget),
        transfer_thread = clean(v.TransferThread),
        needs_input = v.NeedInput or false,
        paused_reason = clean(v.PausedReason),
        elapsed = v.ElapsedMS or 0,
        tokens = v.UsedTokens or 0,
        family_run = v.FamilyRun or "",
        first_result = v.FirstResult or "",
        retry_at = v.RetryAt or 0,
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
        and (prev.run ~= "" or v.FirstNotify and t.first_result ~= "" and prev.first_result == "")
        and (
          v.FirstNotify and t.first_result ~= "" and prev.first_result == "" and t.status == "completed"
          or t.run == "" and (t.status == "failed" or t.status == "disconnected")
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

-- Versioned reads return just the selected record. Merging that partial
-- result as a full profile would make unrelated conversations disappear.
function M.control(ref, action, options, done, write)
  local profile = profiles.by_id[ref.profile]
  if not profile then
    return
  end
  local req = vim.tbl_extend("force", options or {}, { Op = "thread", Action = action, Protocol = 2, ID = ref.id })
  client.request(profile, req, function(res)
    local err = (res.Error or "") ~= "" and res.Error or nil
    if not err and res.Protocol ~= 2 then
      err = "Update the Mimori daemon to use this operation"
    end
    if err then
      vim.notify("Mimori · " .. err, vim.log.levels.WARN)
    end
    if done then
      done(res, err)
    end
    if write then
      M.refresh()
    end
  end)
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
