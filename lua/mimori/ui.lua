-- Presentation belongs to Mimori. Each window shows a normal, independently
-- hideable buffer. A late RPC must never move the user out of another window.
local api, fn = vim.api, vim.fn
local client = require("mimori.client")
local profiles = require("mimori.profiles")
local status = require("mimori.status")
local M = {}
local opts, list, all, release, group, work
local chats, drafts = {}, {}
local ns = api.nvim_create_namespace("mimori")
local function warn(msg)
  vim.notify("Mimori: " .. msg, vim.log.levels.WARN)
end
local function clean(text)
  return ((text or ""):gsub("[%c]", " "))
end
local function valid(buf)
  -- :bdelete leaves an unloaded handle without the scratch settings or maps.
  return buf and api.nvim_buf_is_loaded(buf)
end
local function visible(buf)
  return valid(buf) and #fn.win_findbuf(buf) > 0
end
local function buffer(name, ft)
  local buf = api.nvim_create_buf(false, true)
  local bo = vim.bo[buf]
  bo.bufhidden = "hide"
  bo.swapfile = false
  bo.undofile = false
  bo.modeline = false
  if ft ~= "mimori-input" then
    bo.undolevels = -1
    bo.modifiable = false
  end
  api.nvim_buf_set_name(buf, "mimori://" .. name)
  bo.filetype = ft
  if ft == "mimori" then
    -- Keep ordinary Markdown visible, even without a parser or a GUI.
    if not pcall(vim.treesitter.start, buf, "markdown") then
      bo.syntax = "markdown"
    end
  end
  return buf
end
local function show(buf, input)
  local win
  for _, w in ipairs(api.nvim_tabpage_list_wins(0)) do
    if api.nvim_win_get_buf(w) == buf then
      win = w
      break
    end
  end
  if win then
    api.nvim_set_current_win(win)
  elseif vim.tbl_contains({ "mimori-list", "mimori", "mimori-work" }, vim.bo.filetype) and not input then
    win = api.nvim_get_current_win()
    api.nvim_win_set_buf(win, buf)
  else
    local split = input and "below" or opts.split
    local config = { split = split }
    if split == "below" or split == "above" then
      config.height = input and 5 or math.max(8, math.floor(vim.o.lines * 0.42))
    else
      config.width = math.max(28, math.floor(vim.o.columns * 0.45))
    end
    win = api.nvim_open_win(buf, true, config)
  end
  local wo = vim.wo[win]
  wo.wrap, wo.linebreak, wo.number, wo.relativenumber, wo.signcolumn = true, true, false, false, "no"
  wo.cursorline = vim.bo[buf].filetype == "mimori-list"
  local function hint(action, default, label)
    if opts.keys[action] == false then
      return ""
    end
    return "  " .. (opts.keys[action] or default) .. " " .. label
  end
  local title
  if wo.cursorline then
    title = (all and "Mimori · All" or "Mimori")
      .. hint("new", "n", "new")
      .. hint("open", "<CR>", "open")
      .. hint("pin", "p", "pin")
      .. hint("archive", "a", "archive")
      .. hint("toggle_archived", "A", "all")
  elseif vim.bo[buf].filetype == "mimori-work" then
    title = "Mimori · Work" .. hint("refresh", "r", "refresh") .. hint("close", "q", "close")
  elseif not input then
    title = "Mimori"
      .. hint("reply", "i", "reply")
      .. hint("stop", "x", "stop")
      .. hint("read", "m", "read")
      .. hint("list", "<BS>", "threads")
  end
  if title then
    wo.winbar = title:gsub("%%", "%%%%")
  end
  return win
end
local function bind(buf, action, key, run, mode)
  local custom = opts.keys[action]
  if custom == false then
    return
  end
  vim.keymap.set(
    mode or "n",
    custom or key,
    run,
    { buffer = buf, nowait = true, silent = true, desc = "Mimori " .. action }
  )
end
local function hide()
  if #api.nvim_tabpage_list_wins(0) > 1 then
    api.nvim_win_hide(0)
  else
    vim.cmd("enew")
  end
end
local function render(buf, lines, highlights, follow)
  if not valid(buf) then
    return
  end
  local count = api.nvim_buf_line_count(buf)
  local windows = {}
  for _, win in ipairs(fn.win_findbuf(buf)) do
    if follow and api.nvim_win_get_cursor(win)[1] == count then
      windows[win] = true
    end
  end
  local old = api.nvim_buf_get_lines(buf, 0, -1, false)
  local first = 1
  while first <= #lines and lines[first] == old[first] do
    first = first + 1
  end
  if first <= #lines or first <= #old then
    vim.bo[buf].modifiable = true
    api.nvim_buf_set_lines(buf, first - 1, -1, false, vim.list_slice(lines, first))
    vim.bo[buf].modifiable = false
  end
  api.nvim_buf_clear_namespace(buf, ns, 0, -1)
  for line, hl in pairs(highlights) do
    api.nvim_buf_set_extmark(buf, ns, line - 1, 0, { end_col = #lines[line], hl_group = hl })
  end
  for win in pairs(windows) do
    api.nvim_win_set_cursor(win, { #lines, 0 })
  end
end
local function add_text(lines, text)
  for _, line in ipairs(vim.split(text, "\n", { plain = true })) do
    table.insert(lines, (line:gsub("[%z\1-\8\11-\31\127]", " ")))
  end
end

function M.list_work(project, done)
  client.list_work(profiles.root, project or "", done)
end

function M.refresh()
  if work and work.buf == api.nvim_get_current_buf() then
    M.work(work.project)
  else
    status.refresh()
  end
end

local function draw_work(view, err)
  local lines = { view.project == "" and "All projects" or clean(view.project) }
  local marks = { [1] = "MimoriRole" }
  local function line(text, hl)
    table.insert(lines, clean(text))
    marks[#lines] = hl
  end
  if err then
    line((view.items and "Refresh failed · " or "") .. err, "MimoriError")
  elseif not view.items then
    line("Loading…", "MimoriMuted")
  elseif #view.items == 0 then
    line("No work", "MimoriMuted")
  end
  local colors = { active = "MimoriRunning", blocked = "MimoriWaiting", completed = "MimoriDone" }
  for _, w in ipairs(view.items or {}) do
    line("")
    line(w.status .. "  ·  " .. w.project .. "  ·  " .. w.title, colors[w.status])
    line("  ID  " .. w.id, "MimoriMuted")
    for _, task in ipairs(w.tasks) do
      line(("  [%s] %s  %s"):format(task.done and "x" or " ", task.id, task.title))
    end
    for _, session in ipairs(w.sessions) do
      line("  " .. session.provider .. "  ·  " .. session.id, "MimoriMuted")
    end
    for _, activity in ipairs(w.recent) do
      line("  " .. activity.kind .. "  ·  " .. activity.text, "MimoriMuted")
    end
  end
  render(view.buf, lines, marks)
end

function M.work(project)
  project = project or ""
  if not work or not valid(work.buf) then
    work = { buf = buffer("work", "mimori-work") }
    vim.bo[work.buf].bufhidden = "wipe"
    bind(work.buf, "close", "q", hide)
    bind(work.buf, "refresh", "r", M.refresh)
    api.nvim_create_autocmd("BufWipeout", {
      buffer = work.buf,
      once = true,
      callback = function()
        work = nil
      end,
    })
  end
  -- Each filter or refresh owns its reply, even when two requests use the
  -- same project. Keep the last successful snapshot only for that filter.
  local view = { buf = work.buf, project = project, items = work.project == project and work.items or nil }
  work = view
  show(view.buf)
  draw_work(view)
  M.list_work(project, function(items, err)
    if work ~= view or not visible(view.buf) then
      return
    end
    view.items = items or view.items
    draw_work(view, err)
  end)
end

local function draw_chat(c)
  if not visible(c.buf) then
    return
  end
  local row = status.find(c.ref)
  local d = c.data or {}
  local label, hl = "Loading", "MimoriMuted"
  if row then
    label, hl = status.label(row)
  end
  local lines = { profiles.by_id[c.ref.profile].label .. "  ·  " .. label }
  local marks = { [1] = hl }
  if row then
    table.insert(lines, clean(row.cwd))
    if row.pinned then
      lines[1] = lines[1] .. "  ★"
    end
    if row.unread then
      lines[1] = lines[1] .. "  ●"
    end
    if row.archived then
      table.insert(lines, "Archived")
    end
  end
  if (d.Error or "") ~= "" then
    table.insert(lines, clean(d.Error))
    marks[#lines] = "MimoriError"
  end
  if (d.Warning or "") ~= "" then
    table.insert(lines, clean(d.Warning))
    marks[#lines] = "MimoriError"
  end
  table.insert(lines, "")
  if (d.Text or "") ~= "" then
    add_text(lines, d.Text)
    for i, line in ipairs(lines) do
      if i > 3 and (line == "You" or line == profiles.by_id[c.ref.profile].provider) then
        marks[i] = "MimoriRole"
      end
    end
  elseif row and row.run == "" then
    table.insert(lines, "No transcript saved. Reply to resume the harness session.")
  end
  if c.activity and c.activity ~= "" then
    table.insert(lines, clean(c.activity))
    marks[#lines] = "MimoriMuted"
  end
  if d.Draft and d.Draft ~= "" then
    table.insert(
      lines,
      d.resumable and "Failed · reply to edit your last message"
        or "Failed · reply to edit your draft in a new thread"
    )
    marks[#lines] = "MimoriError"
  end
  local pending = d.Pending or {}
  if #pending > 0 and not c.error then
    local prompt = pending[1]
    local question = prompt.Questions and #prompt.Questions > 0
    table.insert(lines, "")
    table.insert(lines, (question and "Question" or "Approval") .. "  ·  " .. #pending .. " pending")
    marks[#lines] = "MimoriWaiting"
    add_text(lines, prompt.Text)
    for _, q in ipairs(prompt.Questions or {}) do
      add_text(lines, q.Text)
    end
    local accept = opts.keys.allow == false and ""
      or (opts.keys.allow or "y") .. (question and " answer" or " allow once")
    local deny = opts.keys.deny == false and "" or (opts.keys.deny or "d") .. (question and " decline" or " deny")
    table.insert(lines, accept .. "    " .. deny)
    marks[#lines] = "MimoriWaiting"
  end
  render(c.buf, lines, marks, true)
end
function M.detail(ref, response)
  local c = chats[status.key(ref)]
  if not c or not valid(c.buf) then
    return
  end
  local activity, run, metadata, resumable
  for _, s in ipairs(response.Threads or {}) do
    if s.ID == ref.id then
      activity, run = s.Activity, s.Run
      resumable = (s.Native or "") ~= ""
      metadata = { s.Status, s.Pinned, s.Archived, s.Unread }
      c.result = s.Result
      break
    end
  end
  local data = {
    Text = response.Text,
    Pending = response.Pending,
    Error = response.Error,
    Warning = response.Warning,
    Draft = response.Draft,
    resumable = resumable,
  }
  if (response.Error or "") ~= "" then
    data.Text = c.data and c.data.Text
  end
  if
    vim.deep_equal(c.data, data)
    and c.activity == activity
    and c.run == run
    and vim.deep_equal(metadata, c.metadata)
  then
    return
  end
  c.metadata = metadata
  c.error = (response.Error or "") ~= ""
  c.data, c.activity, c.run = data, activity, run
  draw_chat(c)
end

local function decide(c, accept)
  local p = c.data and c.data.Pending and c.data.Pending[1]
  if not p or c.error then
    warn("No current request")
    return
  end
  local run = c.run
  local function send(op, answers)
    local current = c.data and c.data.Pending and c.data.Pending[1]
    if c.run ~= run or not current or current.ID ~= p.ID then
      warn("Request has changed")
      return
    end
    status.request(c.ref, { Op = op, Run = run, Decision = p.ID, Answers = answers })
  end
  if accept and p.Questions and #p.Questions > 0 then
    require("mimori.questions").answer(p, function(answers)
      send("answer", answers)
    end)
    return
  end
  local label = accept and "Allow" or "Deny"
  local row = status.find(c.ref)
  if not row or row.stale then
    warn("Refresh before deciding")
    return
  end
  if
    fn.confirm(
      label .. " once?  " .. profiles.by_id[c.ref.profile].label .. "\n" .. clean(row.cwd) .. "\n" .. p.Text,
      "&" .. label .. "\n&Cancel",
      2
    ) == 1
  then
    send(accept and "allow" or "deny")
  end
end

local function selected()
  local buf = api.nvim_get_current_buf()
  if list and buf == list.buf then
    return list.refs[api.nvim_win_get_cursor(0)[1]]
  end
  for _, c in pairs(chats) do
    if buf == c.buf then
      return c.ref
    end
  end
end
local function action(op)
  local ref = selected()
  local t = ref and status.find(ref)
  if not t or t.stale then
    warn("Select a connected thread")
    return
  end
  local req = { Op = op }
  if op == "stop" then
    if t.run == "" then
      warn("No active turn")
      return
    end
    req.Run = t.run
    if fn.confirm("Stop " .. t.title .. "?", "&Stop\n&Cancel", 2) ~= 1 then
      return
    end
  elseif op == "read" then
    if not t.unread then
      return
    end
    req.Run = t.result
  elseif op == "pin" then
    req.Value = not t.pinned
  elseif op == "archive" then
    req.Value = not t.archived
  end
  status.request(ref, req)
end
function M.stop()
  action("stop")
end
local function common(buf)
  bind(buf, "close", "q", hide)
  bind(buf, "refresh", "r", status.refresh)
  bind(buf, "new", "n", function()
    M.new()
  end)
  bind(buf, "stop", "x", M.stop)
  bind(buf, "pin", "p", function()
    action("pin")
  end)
  bind(buf, "archive", "a", function()
    action("archive")
  end)
  bind(buf, "read", "m", function()
    action("read")
  end)
end
local function draw_list(snapshot)
  if not list or not visible(list.buf) then
    return
  end
  local positions = {}
  for _, w in ipairs(fn.win_findbuf(list.buf)) do
    local ref = list.refs[api.nvim_win_get_cursor(w)[1]]
    positions[w] = ref and status.key(ref) or ""
  end
  local lines, marks, refs = {}, {}, {}
  for _, t in ipairs(snapshot.threads) do
    if all or not t.archived then
      local label, hl = status.label(t)
      table.insert(
        lines,
        ("%s%s%-12s  %s  ·  %s  ·  %s"):format(
          t.unread and "● " or "  ",
          t.pinned and "★ " or "  ",
          t.archived and "Archived" or label,
          t.title,
          profiles.by_id[t.ref.profile].label,
          clean(fn.fnamemodify(t.cwd, ":~"))
        )
      )
      marks[#lines] = t.archived and "MimoriMuted" or hl
      refs[#lines] = t.ref
    end
  end
  for _, errors in ipairs({ snapshot.errors, snapshot.warnings }) do
    for id, msg in pairs(errors) do
      table.insert(lines, id .. " · " .. clean(msg))
      marks[#lines] = "MimoriError"
    end
  end
  if #lines == 0 then
    lines[1] = "No threads · n to start"
  end
  local restoring = next(list.refs) == nil
  list.refs = refs
  render(list.buf, lines, marks)
  for w, k in pairs(positions) do
    for i, ref in pairs(refs) do
      if status.key(ref) == k or (restoring and i == 1) then
        api.nvim_win_set_cursor(w, { i, 0 })
        break
      end
    end
  end
end

local function sync()
  if not group then
    return
  end
  local refs = {}
  for k, c in pairs(chats) do
    if visible(c.buf) then
      refs[k] = c.ref
    elseif not valid(c.buf) then
      chats[k] = nil
    end
  end
  status.watch(refs)
  local showing = list and visible(list.buf)
  if showing and not release then
    release = status.subscribe(draw_list)
  elseif not showing and release then
    release()
    release = nil
  end
end

function M.open(ref, include_archived)
  if not ref then
    all = include_archived or false
    if not list or not valid(list.buf) then
      list = { buf = buffer("threads", "mimori-list"), refs = {} }
      common(list.buf)
      bind(list.buf, "open", "<CR>", function()
        local target = selected()
        if target then
          M.open(target)
        end
      end)
      bind(list.buf, "toggle_archived", "A", function()
        M.open(nil, not all)
      end)
    end
    show(list.buf)
    draw_list(status.snapshot())
    sync()
    return
  end
  if not profiles.by_id[ref.profile] or type(ref.id) ~= "string" or not ref.id:match("^[%w_-]+$") then
    warn("Unknown profile or thread")
    return
  end
  local k = status.key(ref)
  local c = chats[k]
  if not c or not valid(c.buf) then
    c = { buf = buffer("chat/" .. k, "mimori"), ref = vim.deepcopy(ref) }
    chats[k] = c
    common(c.buf)
    bind(c.buf, "reply", "i", function()
      M.reply()
    end)
    bind(c.buf, "list", "<BS>", function()
      M.open()
    end)
    bind(c.buf, "allow", "y", function()
      decide(c, true)
    end)
    bind(c.buf, "deny", "d", function()
      decide(c, false)
    end)
  else
    -- Return to the exact conversation, even from a sidebar in another tab.
    -- Directory names and titles are not unique across sessions.
    local wins = fn.win_findbuf(c.buf)
    local here = api.nvim_get_current_tabpage()
    local win = vim.iter(wins):find(function(w)
      return api.nvim_win_get_tabpage(w) == here
    end)
    if not win and wins[1] then
      api.nvim_set_current_win(wins[1])
    end
  end
  show(c.buf)
  draw_chat(c)
  sync()
  status.request(c.ref, { Op = "list" })
end

local function header(d)
  if not valid(d.buf) then
    return
  end
  local text = (d.ref and "Reply" or "New thread")
    .. "  ·  "
    .. (d.profile and d.profile.label or "Choose harness")
    .. "  ·  "
    .. clean(d.cwd)
  local target = d.ref and status.find(d.ref)
  if target then
    text = text .. "  ·  " .. target.title
  end
  if opts.keys.submit ~= false then
    text = text .. "  ·  " .. (opts.keys.submit or "<C-s>") .. " send"
  end
  if not d.ref and opts.keys.profile ~= false then
    text = text .. "  ·  " .. (opts.keys.profile or "H") .. " harness"
  end
  vim.b[d.buf].mimori_header = text
  for _, w in ipairs(fn.win_findbuf(d.buf)) do
    vim.wo[w].winbar = text:gsub("%%", "%%%%")
  end
end
local function submit(d)
  if d.busy then
    return
  end
  if not d.profile then
    M.profile()
    return
  end
  local text = table.concat(api.nvim_buf_get_lines(d.buf, 0, -1, false), "\n")
  if vim.trim(text) == "" or #text > 65536 then
    warn("Enter 1–65536 bytes")
    return
  end
  if d.ref then
    local t = status.find(d.ref)
    if not t or t.stale or t.run ~= "" or t.archived then
      warn("Thread unavailable, busy or archived. Draft retained.")
      return
    end
  end
  local win = api.nvim_get_current_win()
  d.busy = true
  vim.bo[d.buf].modifiable = false
  status.request(
    d.ref or { profile = d.profile.id },
    { Op = "send", Cwd = d.cwd, Prompt = text, History = opts.history },
    function(result, err)
      -- This draft may have been wiped and replaced while the RPC was in flight.
      if drafts[d.key] ~= d then
        return
      end
      d.busy = false
      if err or not result.ID or result.ID == "" then
        if valid(d.buf) then
          vim.bo[d.buf].modifiable = true
        end
        return
      end
      drafts[d.key] = nil
      local focus = api.nvim_get_current_win() == win and api.nvim_get_current_buf() == d.buf
      if focus then
        vim.cmd("stopinsert")
      end
      if valid(d.buf) then
        api.nvim_buf_delete(d.buf, { force = true })
      end
      if focus then
        M.open({ profile = d.profile.id, id = result.ID })
      end
    end
  )
end
local function compose(ref, profile, text, cwd, tab, source, draft_key)
  local key = draft_key or (ref and status.key(ref) or ("new/" .. tab))
  local d = drafts[key]
  if not d or not valid(d.buf) then
    d = { key = key, ref = ref, profile = profile, cwd = cwd, buf = buffer("draft/" .. key, "mimori-input") }
    drafts[key] = d
    bind(d.buf, "send", "<CR>", function()
      submit(d)
    end)
    bind(d.buf, "submit", "<C-s>", function()
      submit(d)
    end, { "n", "i" })
    bind(d.buf, "close", "q", hide)
    if not ref then
      bind(d.buf, "profile", "H", M.profile)
    end
    if text and text ~= "" then
      api.nvim_buf_set_lines(d.buf, 0, -1, false, vim.split(text, "\n", { plain = true }))
    end
  elseif text and text ~= "" then
    warn("Existing draft kept. Clear it before replacing its text.")
  end
  if tab ~= api.nvim_get_current_tabpage() or (source and source ~= api.nvim_get_current_win()) then
    warn("Draft retained in the original tab. Use :MimoriNew to return.")
    return
  end
  show(d.buf, true)
  header(d)
  vim.cmd("startinsert!")
end

function M.new(text)
  local tab, cwd = api.nvim_get_current_tabpage(), fn.getcwd()
  local source = api.nvim_get_current_win()
  local d = drafts["new/" .. tab]
  if d and valid(d.buf) then
    compose(nil, d.profile, text, cwd, tab)
    return
  end
  profiles.choose(false, function(profile, err)
    if err then
      warn(err)
    end
    compose(nil, profile, text, cwd, tab, source)
  end)
end
function M.reply(text, target)
  local ref = target or selected()
  local t = ref and status.find(ref)
  if not t then
    warn("Open a thread first")
    return
  end
  local c = chats[status.key(ref)]
  local data = c and c.data
  local profile = profiles.by_id[ref.profile]
  if data and data.Draft and t.status == "failed" and c.run == t.run and (c.result or "") == t.result then
    if not text or text == "" then
      text = data.Draft
    end
    if not data.resumable then
      if profile.legacy then
        profile = nil
      end
      compose(nil, profile, text, t.cwd, api.nvim_get_current_tabpage(), nil, "retry/" .. status.key(ref))
      return
    end
  end
  compose(ref, profile, text, t.cwd, api.nvim_get_current_tabpage())
end

function M.reply_selection(text, first, last)
  local name = api.nvim_buf_get_name(0)
  local file = vim.bo.buftype == "" and name ~= "" and vim.uv.fs_realpath(name)
  if not file then
    warn("Select lines in a project file")
    return
  end
  local target
  for _, win in ipairs(api.nvim_tabpage_list_wins(0)) do
    local buf = api.nvim_win_get_buf(win)
    for _, c in pairs(chats) do
      if buf == c.buf then
        if target and target ~= c then
          warn("Leave only the intended conversation visible in this tab")
          return
        end
        target = c
      end
    end
  end
  local t = target and status.find(target.ref)
  if not t or t.stale or t.archived then
    warn("Open the intended conversation in this tab first")
    return
  end
  local root = vim.uv.fs_realpath(t.cwd)
  local relative = root and vim.fs.relpath(root, file)
  if not relative then
    warn("Selection is outside the thread's working directory")
    return
  end
  M.reply(("%s:%d-%d\n%s"):format(clean(relative), first, last, text), target.ref)
end
function M.profile()
  local buf = api.nvim_get_current_buf()
  profiles.choose(true, function(p, err)
    if err then
      warn(err)
    end
    if not p then
      return
    end
    for _, d in pairs(drafts) do
      if d.buf == buf and not d.ref and not d.busy then
        d.profile = p
        header(d)
        return
      end
    end
    vim.notify("Mimori · New threads use " .. p.label)
  end)
end
function M.close()
  if group then
    api.nvim_del_augroup_by_id(group)
    group = nil
  end
  if release then
    release()
    release = nil
  end
end
function M.setup(config)
  M.close()
  opts = config
  group = api.nvim_create_augroup("MimoriUI", { clear = true })
  api.nvim_create_autocmd({ "BufWinEnter", "BufWinLeave", "WinClosed", "TabEnter" }, {
    group = group,
    callback = function()
      vim.schedule(sync)
    end,
  })
end
return M
