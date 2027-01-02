-- Presentation belongs to Mimori. Each window shows a normal, independently
-- hideable buffer. A late RPC must never move the user out of another window.
local api, fn = vim.api, vim.fn
local client = require("mimori.client")
local composer = require("mimori.composer")
local context = require("mimori.context")
local layout = require("mimori.layout")
local models = require("mimori.models")
local profiles = require("mimori.profiles")
local queue = require("mimori.queue")
local agents = require("mimori.agents")
local reader = require("mimori.reader")
local nagi = require("mimori.nagi")
local html = require("mimori.html")
local input_view = require("mimori.scrollback")
local status = require("mimori.status")
local voice = require("mimori.voice")
local M = {}
local opts, list, all, release, group, work, board
local chats, drafts = {}, {}
local mounts = {}
local header, panel, scrollback
local function current_draft(buf)
  buf = buf or api.nvim_get_current_buf()
  for _, d in pairs(drafts) do
    if d.buf == buf then
      return d
    end
  end
end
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
local function hint(action, default, label)
  if opts.keys[action] == false then
    return ""
  end
  return "  " .. (opts.keys[action] or default) .. " " .. label
end
local function style(win, buf)
  local wo = vim.wo[win]
  wo.wrap, wo.linebreak, wo.number, wo.relativenumber, wo.signcolumn = true, true, false, false, "no"
  wo.cursorline = vim.bo[buf].filetype == "mimori-list"
  local title
  if vim.bo[buf].filetype == "mimori-context" then
    title = panel and "Context" or "Mimori · Context"
    wo.cursorline = true
  elseif panel and wo.cursorline then
    title = all and "All sessions" or "Sessions"
  elseif panel and vim.bo[buf].filetype == "mimori-work" then
    title = "Work"
  elseif wo.cursorline then
    title = (all and "Mimori · All" or "Mimori")
      .. hint("board", "B", "board")
      .. hint("new", "n", "new")
      .. hint("open", "<CR>", "open")
      .. hint("model", "M", "model")
      .. hint("pin", "p", "pin")
      .. hint("archive", "a", "archive")
      .. hint("toggle_archived", "A", "all")
  elseif vim.bo[buf].filetype == "mimori-work" then
    title = "Mimori · Work" .. hint("refresh", "r", "refresh") .. hint("close", "q", "close")
  elseif vim.b[buf].mimori_new then
    api.nvim_win_call(win, function()
      vim.opt_local.fillchars:append({ eob = " " })
    end)
  end
  if title then
    wo.winbar = title:gsub("%%", "%%%%")
  end
end
local function show(buf, input, render_view)
  local function configure(win)
    style(win, buf)
    if render_view then
      render_view()
    end
  end
  if panel then
    return panel.show(buf, configure)
  end
  local win = layout.show(buf, input, opts.split)
  configure(win)
  return win
end
local function hide()
  local mount = mounts[api.nvim_get_current_win()]
  if mount and api.nvim_get_current_buf() == mount.buf then
    return mount.unmount()
  end
  local draft = current_draft()
  if draft and draft.back and draft.back.board then
    return M.board()
  end
  if not panel then
    if draft and draft.back then
      return M.open(draft.back.ref, draft.back.all)
    end
    return layout.hide()
  end
  local chat = chats[vim.b.mimori_thread]
  local row = chat and status.find(chat.ref)
  if draft and draft.ref then
    M.open(draft.ref)
  elseif row and row.parent then
    M.open(row.parent)
  elseif draft then
    M.open()
  else
    panel.close()
  end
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
-- A single wrapped line can be taller than the whole panel.
local function show_latest(win, buf)
  api.nvim_win_set_cursor(win, { api.nvim_buf_line_count(buf), vim.v.maxcol })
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
  local changed = first <= #lines or first <= #old
  if changed then
    vim.bo[buf].modifiable = true
    api.nvim_buf_set_lines(buf, first - 1, -1, false, vim.list_slice(lines, first))
    vim.bo[buf].modifiable = false
  end
  api.nvim_buf_clear_namespace(buf, ns, 0, -1)
  for line, hl in pairs(highlights) do
    api.nvim_buf_set_extmark(buf, ns, line - 1, 0, { end_col = #lines[line], hl_group = hl })
  end
  for win in pairs(windows) do
    show_latest(win, buf)
  end
  return changed
end
local function text_lines(text)
  local lines = vim.split(text, "\n", { plain = true })
  for i, line in ipairs(lines) do
    lines[i] = line:gsub("[%z\1-\8\11-\31\127]", " ")
  end
  return lines
end

function M.list_work(project, done)
  client.list_work(profiles.root, project or "", done)
end

function M.refresh()
  if context.refresh() then
    return
  elseif board and board.buf == api.nvim_get_current_buf() then
    board.refresh()
  elseif work and work.buf == api.nvim_get_current_buf() then
    M.work(work.project)
  else
    local chat = chats[vim.b.mimori_thread]
    if chat then
      chat.fetch_history = opts.history
    end
    status.refresh()
  end
end

local function draw_work(view, err)
  view.targets = {}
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
    require("mimori.verification").lines(w, function(text, hl, target)
      line(text, hl)
      if not err then
        view.targets[#lines] = target
      end
    end)
    for _, session in ipairs(w.sessions) do
      line("  " .. session.provider .. "  ·  " .. session.id, "MimoriMuted")
      if not err then
        view.targets[#lines] = { profile = session.provider, id = session.id }
      end
    end
    for _, ref in ipairs(w.references or {}) do
      line("  " .. ref.source .. "  ·  " .. (ref.title or ref.target), "MimoriRole")
      if not err then
        view.targets[#lines] = ref
      end
      if ref.title or ref.vault then
        line("    " .. (ref.vault and ref.vault .. "  ·  " or "") .. ref.target, "MimoriMuted")
        if not err then
          view.targets[#lines] = ref
        end
      end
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
    if not panel then
      vim.bo[work.buf].bufhidden = "wipe"
    end
    bind(work.buf, "close", "q", hide)
    bind(work.buf, "refresh", "r", M.refresh)
    bind(work.buf, "context", "C", function()
      M.context({ kind = "work", project = work.project })
    end)
    bind(work.buf, "open", "<CR>", function()
      local r = work.targets[api.nvim_win_get_cursor(0)[1]]
      if r and r.profile then
        M.open(r)
      elseif r and r.task then
        M.context({ kind = "work", project = r.work.project, focus = { id = r.work.id, task = r.task.id } })
      elseif r then
        M.context({ source = r.source, target = r.target, vault = r.vault })
      end
    end)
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
    if work ~= view or not valid(view.buf) then
      return
    end
    view.items = items or view.items
    draw_work(view, err)
  end)
end

local function model_label(model, actual, effort, compact)
  local label = model ~= "" and model or "Harness default"
  if compact then
    label = actual and actual ~= "" and actual or model ~= "" and model or "Default"
  elseif actual and actual ~= "" and actual ~= model then
    label = model == "" and actual .. " (default)" or model .. " → " .. actual
  end
  return effort and effort ~= "" and label .. " · " .. effort or label
end

-- Reserve space for the model even if the title is a long first message.
local function session_bar(win, title, model)
  local width = api.nvim_win_get_width(win)
  if not model then
    return status.truncate(title, width)
  end
  local gap = "  ·  "
  local available = width - fn.strdisplaywidth(gap)
  if available < 4 then
    return status.truncate(title, width)
  end
  model = status.truncate(model, available - math.min(8, math.floor(available / 2)))
  return status.truncate(title, available - fn.strdisplaywidth(model)) .. gap .. model
end

local function panel_reply(ref)
  if panel and panel.current() then
    local d = current_draft(panel.current())
    if d and d.ref and (not ref or status.key(d.ref) == status.key(ref)) and visible(d.buf) then
      return d
    end
  end
end

-- Figure positions refer to the daemon's transcript, before the session
-- header or any pending prompts. Never infer a turn from a role-like line.
local function add_transcript(lines, marks, text, provider, figures)
  local after, images = {}, {}
  for _, f in ipairs(figures or {}) do
    if f.Line and f.Line > 0 then
      after[f.Line] = after[f.Line] or {}
      table.insert(after[f.Line], f)
    end
  end
  for i, line in ipairs(text_lines(text)) do
    table.insert(lines, line)
    if line == "You" or line == "You · Steer" or line == "Review request" or line == provider then
      marks[#lines] = "MimoriRole"
    end
    if after[i] then
      for _, f in ipairs(after[i]) do
        table.insert(lines, "")
        table.insert(lines, "Figure  " .. clean(f.Title) .. hint("figures", "gF", "open"))
        marks[#lines] = "MimoriMuted"
        table.insert(lines, "")
        images[#images + 1] = { first = #lines - 1, last = #lines - 1, figure = f }
        table.insert(lines, "")
      end
    end
  end
  return images
end

local function draw_chat(c)
  local reply = panel_reply(c.ref)
  if not reply and not visible(c.buf) then
    return
  end
  local row = status.find(c.ref)
  local d = c.data or {}
  local figures = d.Figures or {}
  local inline = not reply and nagi.available() and (d.Text or "") ~= "" and #figures > 0 and (figures[1].Line or 0) > 0
  local label, hl = "Loading", "MimoriMuted"
  if row then
    label, hl = status.label(row)
  end
  local profile = profiles.by_id[c.ref.profile]
  local model = row and model_label(row.model, row.actual_model, row.effort, panel)
  local bar = not panel
    and (row and row.reviewer and "Review · " or row and row.delegated and row.role .. " · " or row and row.parent and "BTW · " or "")
      .. (row and row.plan and "Plan · " or "")
      .. (model or "Mimori")
      .. (row and row.reviewer and hint("review", "R", "parent") or hint(
        "reply",
        "i",
        row and row.can_steer and "queue/steer" or row and row.run ~= "" and "queue" or "reply"
      ))
      .. hint("diff", "D", "diff")
      .. hint("terminal", "T", "terminal")
      .. (row and row.plan and not row.reviewer and hint("implement", "I", "implement") or "")
      .. ((profile.legacy or row and row.reviewer) and "" or hint("model", "M", "model"))
      .. hint("stop", "x", "stop")
      .. hint("read", "m", "read")
      .. hint("list", "<BS>", "threads")
  for _, win in ipairs(fn.win_findbuf(c.buf)) do
    local escaped = (bar or session_bar(win, row and row.title or "Loading…", model)):gsub("%%", "%%%%")
    if vim.wo[win].winbar ~= escaped then
      vim.wo[win].winbar = escaped
    end
  end
  local lines, marks = {}, {}
  if not panel then
    lines[1], marks[1] = profile.label .. "  ·  " .. label, hl
    if row then
      lines[1] = lines[1]
        .. (row.plan and "  ·  Plan" or "")
        .. "  ·  "
        .. model
        .. (row.pinned and "  ★" or "")
        .. (row.unread and "  ●" or "")
      table.insert(lines, clean(row.cwd))
    end
  elseif row and row.plan and not reply then
    lines[1], marks[1] = "Plan", "MimoriMuted"
  end
  if row then
    if row.parent then
      local parent = status.find(row.parent)
      local relation = row.reviewer and "Read-only review · " or row.delegated and row.role .. " · " or "BTW · "
      table.insert(lines, relation .. (parent and parent.title or row.parent.id))
      marks[#lines] = "MimoriMuted"
    end
    if #figures > 0 and not inline then
      local extra = #figures > 1 and ("  +%d"):format(#figures - 1) or ""
      table.insert(lines, "Figure  " .. clean(figures[1].Title) .. extra .. hint("figures", "gF", "open"))
      marks[#lines] = "MimoriMuted"
    end
    local counts = status.counts(row)
    if counts ~= "" then
      table.insert(lines, "Agents  " .. counts .. hint("agents", "gC", "choose"))
      marks[#lines] = "MimoriMuted"
    end
    if row.review_child or row.reviewer or row.delegated then
      local reason = ({
        waiting = "Question for you",
        needs_input = "Request lost on restart. Send a new request to the parent.",
        unknown = "Outcome unknown. Check before retrying.",
      })[row.review_state]
      local delivery = ({
        ready = "awaiting parent",
        resuming = "returning to parent",
        delivered = "returned to parent",
        collected = "collected by parent",
        held = "no automatic continuation",
        unconfirmed = "return unconfirmed",
      })[row.review_delivery]
      table.insert(
        lines,
        (row.delegated and not row.reviewer and "Task · " or "Review · ")
          .. (reason or row.review_state or "unavailable")
          .. (delivery and " · " .. delivery or "")
          .. hint("review", "R", row.reviewer and "parent" or "open review")
      )
      marks[#lines] = row.review_state == "waiting" and "MimoriWaiting" or "MimoriMuted"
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
  if #lines > 0 then
    table.insert(lines, "")
  end
  local first, images = #lines, {}
  if (d.Text or "") ~= "" then
    images = add_transcript(lines, marks, d.Text, profile.provider, inline and figures)
  elseif not c.data then
    table.insert(lines, "Loading conversation…")
  elseif c.error then
    -- The request error above already explains why there is no text.
  elseif d.HistoryState == "loading" then
    table.insert(lines, "Loading Codex history…")
  elseif d.HistoryState == "unavailable" then
    table.insert(lines, "Could not load Codex history. Use :MimoriRefresh to retry.")
  elseif d.HistoryState == "empty" then
    table.insert(lines, "No messages found in the saved Codex session.")
  elseif row and row.reviewer and row.run == "" then
    table.insert(lines, "No review transcript saved.")
  elseif row and row.parent and not row.delegated and row.run == "" and not row.resumable then
    table.insert(lines, "No BTW session to resume. Reply to retry from the parent.")
  elseif row and row.run == "" then
    table.insert(lines, "No conversation history saved in Mimori.")
  end
  local stop = #lines
  if c.activity and c.activity ~= "" then
    table.insert(lines, clean(c.activity))
    marks[#lines] = "MimoriMuted"
  end
  if d.Draft and d.Draft ~= "" then
    table.insert(
      lines,
      row and row.resumable and "Failed · reply to edit your last message"
        or row and row.parent and "Failed · reply to retry /btw from the parent"
        or "Failed · reply to edit your draft in a new thread"
    )
    marks[#lines] = "MimoriError"
  end
  if d.Queue and #d.Queue > 0 then
    table.insert(lines, "")
    local steer = queue.steerable(row, d.Queue[1]) and hint("steer", "<C-CR>", "steer first") or ""
    table.insert(
      lines,
      (row and row.run == "" and "Queue paused" or "Queued")
        .. " · "
        .. #d.Queue
        .. steer
        .. hint("queue", "Q", "manage")
    )
    marks[#lines] = "MimoriWaiting"
    for i, item in ipairs(d.Queue) do
      table.insert(
        lines,
        ("%d. %s%s"):format(i, item.Plan and "[Plan] " or "", fn.strcharpart(clean(item.Prompt), 0, 100))
      )
    end
  end
  local pending = d.Pending or {}
  if #pending > 0 and not c.error then
    local prompt = pending[1]
    local question = prompt.Questions and #prompt.Questions > 0
    table.insert(lines, "")
    table.insert(
      lines,
      (prompt.Secret and "Private input" or question and "Question" or "Approval") .. "  ·  " .. #pending .. " pending"
    )
    marks[#lines] = "MimoriWaiting"
    vim.list_extend(lines, text_lines(prompt.Text))
    for _, q in ipairs(prompt.Questions or {}) do
      vim.list_extend(lines, text_lines(q.Text))
    end
    local accept = opts.keys.allow == false and ""
      or (opts.keys.allow or "y") .. (prompt.Secret and " provide once" or question and " answer" or " allow once")
    local deny = opts.keys.deny == false and "" or (opts.keys.deny or "d") .. (question and " decline" or " deny")
    if not reply then
      table.insert(lines, accept .. "    " .. deny)
      marks[#lines] = "MimoriWaiting"
    end
  end
  if #lines == 0 then
    lines[1], marks[1] = label, hl
  end
  -- Keep pending decisions literal, including any commands or code examples.
  local preview = nagi.prepare(c.buf, lines, #pending > 0 or (d.Text or "") == "")
  -- A reply can open straight from the list. Its virtual history borrows
  -- Markdown highlighting from the hidden conversation.
  local changed = render(c.buf, lines, marks, not reply)
  if reply then
    local kind = reply.btw and "BTW" or row and row.run ~= "" and "Queue" or "Reply"
    scrollback.show(reply.buf, lines, marks, kind .. (reply.plan and " · Plan" or ""), c.buf)
  elseif preview and nagi.refresh(c.buf, changed, first, stop) then
    html.display(c.buf, c.ref, images, first, stop, d.Text)
  else
    html.clear(c.buf)
  end
end
function M.detail(ref, response)
  local draft = panel_reply(ref) or drafts[status.key(ref)]
  if draft and visible(draft.buf) then
    header(draft)
  end
  local c = chats[status.key(ref)]
  if not c or not valid(c.buf) then
    return
  end
  local activity, run, metadata
  for _, s in ipairs(response.Threads or {}) do
    if s.ID == ref.id then
      activity, run = s.Activity, s.Run
      metadata = {
        s.Title,
        s.Status,
        s.Pinned,
        s.Archived,
        s.Unread,
        s.Model,
        s.ActualModel,
        s.Effort,
        s.Plan,
        (s.Native or "") ~= "",
        s.CanSteer,
        s.ReviewID,
        s.ReviewChild,
        s.ReviewState,
        s.ReviewDelivery,
        s.WaitingStart,
        s.ActiveChildren,
        s.PendingChildren,
        s.UnknownChildren,
        s.UnreadReports,
        s.GoalState,
        s.GoalRevision,
        s.Background,
        s.Driver,
        s.NeedInput,
        s.Group,
      }
      c.result = s.Result
      break
    end
  end
  local data = {
    Text = response.Text,
    HistoryState = opts.history and response.HistoryState or nil,
    Figures = response.Figures,
    Pending = response.Pending,
    Error = response.Error,
    Warning = response.Warning,
    Draft = response.Draft,
    Queue = response.Queue,
    QueueVersions = response.QueueVersions,
  }
  if (response.Error or "") ~= "" then
    data.Text = c.data and c.data.Text
  end
  -- Only an explicit open or refresh can start a lookup. Polls just
  -- observe the result, including when an earlier attempt failed.
  local fetch = c.fetch_history
  c.fetch_history = nil
  if
    fetch
    and (data.HistoryState == "available" or data.HistoryState == "unavailable" or data.HistoryState == "empty")
    and (visible(c.buf) or panel_reply(c.ref))
  then
    status.request(ref, { Op = "load-history", History = true })
    return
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
  if accept and p.Secret then
    local ok, secret = pcall(fn.inputsecret, "Mimori · " .. clean(p.Text) .. " › ")
    if not ok or secret == "" then
      return
    end
    if c.run ~= run or not c.data.Pending or not c.data.Pending[1] or c.data.Pending[1].ID ~= p.ID then
      return warn("Request has changed")
    end
    status.control(c.ref, "secret", { Run = run, Decision = p.ID, Upload = vim.base64.encode(secret) }, nil, true)
    return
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
  if board and buf == board.buf then
    return board.selected()
  end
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
    if t.run == "" and t.family_run ~= "" and (t.active_children > 0 or t.unread_reports > 0 or t.waiting_jobs > 0) then
      if fn.confirm("Stop all active descendants of " .. t.title .. "?", "&Stop\n&Cancel", 2) == 1 then
        status.control(ref, "stop-tree", { Run = t.family_run }, nil, true)
      end
      return
    end
    if t.run == "" and t.review_child and t.review_active then
      ref = t.review_child
      t = status.find(ref)
      if not t or t.stale or not t.reviewer then
        return warn("Refresh and check the review before stopping")
      end
    end
    if t.run == "" then
      warn("No active turn")
      return
    end
    req.Run = t.run
    local scope = (t.active_children or 0) > 0 and " and its active descendants"
      or t.review_child and t.review_active and " and its reviewer"
      or ""
    if fn.confirm("Stop " .. t.title .. scope .. "?", "&Stop\n&Cancel", 2) ~= 1 then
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
function M.review()
  local ref = selected()
  local t = ref and status.find(ref)
  if t and not t.delegated and #agents.family(t) > 1 then
    return agents.pick(t, M.open)
  end
  local other = t and ((t.reviewer or t.delegated) and t.parent or t.review_child)
  if t and not other then
    return warn(
      t.reviews and "Ask for an independent review in this thread first."
        or "Review tools are unavailable here. Start a new main thread with reviews enabled."
    )
  end
  if not other or not status.find(other) then
    return warn("Select a parent with a review or its reviewer")
  end
  M.open(other)
end
local function chosen()
  local ref = selected()
  return ref and status.find(ref)
end
function M.agents()
  agents.pick(chosen(), M.open)
end
function M.organize()
  agents.organize(chosen(), function()
    M.open()
  end)
end
function M.remote()
  require("mimori.machines").start(chosen(), "remote", M.refresh)
end
function M.transfer()
  require("mimori.machines").start(chosen(), "transfer", M.refresh)
end
function M.goal()
  agents.goal(chosen())
end
function M.jobs()
  agents.jobs(chosen())
end
function M.runs()
  agents.runs(chosen())
end
function M.figures()
  agents.figures(chosen())
end
function M.answer()
  local t = chosen()
  if not t then
    return warn("Select a conversation first")
  end
  reader.answer(t.ref, t.result)
end
local function common(buf)
  bind(buf, "agents", "gC", M.agents)
  bind(buf, "organize", "gO", M.organize)
  bind(buf, "goal", "gT", M.goal)
  bind(buf, "remote", "gR", M.remote)
  bind(buf, "transfer", "gX", M.transfer)
  bind(buf, "jobs", "gJ", M.jobs)
  bind(buf, "runs", "gL", M.runs)
  bind(buf, "figures", "gF", M.figures)
  bind(buf, "answer", "gA", M.answer)
  bind(buf, "context", "C", M.context)
  bind(buf, "linked_work", "W", function()
    local ref = selected()
    local t = ref and status.find(ref)
    if not t or t.stale then
      return warn("Select a current conversation first")
    end
    M.context({ kind = "work", session = ref })
  end)
  bind(buf, "close", "q", hide)
  bind(buf, "refresh", "r", M.refresh)
  bind(buf, "board", "B", function()
    if board and board.buf == buf then
      M.open()
    else
      M.board()
    end
  end)
  bind(buf, "new", "n", function()
    M.new()
  end)
  bind(buf, "stop", "x", M.stop)
  bind(buf, "review", "R", M.review)
  bind(buf, "model", "M", M.model)
  bind(buf, "mode", "P", M.mode)
  bind(buf, "queue", "Q", M.queue)
  bind(buf, "diff", "D", M.diff)
  bind(buf, "terminal", "T", M.terminal)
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
    if
      status.visible(t, all)
      and (all or not t.delegated or not t.parent or not status.find(t.parent) or status.find(t.parent).archived)
    then
      local label, hl = status.label(t)
      table.insert(
        lines,
        ("%s%s%-12s  %s  ·  %s  ·  %s"):format(
          t.unread and "● " or "  ",
          t.pinned and "★ " or "  ",
          t.archived and "Archived" or label,
          status.title(t),
          profiles.by_id[t.ref.profile].label .. "  ·  " .. model_label(t.model, t.actual_model, t.effort),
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
  if panel then
    for _, d in pairs(drafts) do
      if d.ref and visible(d.buf) then
        refs[status.key(d.ref)] = d.ref
      end
    end
  end
  status.watch(refs)
  for win, handle in pairs(mounts) do
    if not api.nvim_win_is_valid(win) or api.nvim_win_get_buf(win) ~= handle.buf then
      mounts[win] = nil
    end
  end
  if board then
    board.sync()
  end
  local showing = list and visible(list.buf)
  if showing and not release then
    release = status.subscribe(draw_list)
  elseif not showing and release then
    release()
    release = nil
  end
end

local function show_parent(ref)
  local parent = chats[status.key(ref)]
  if not parent or not valid(parent.buf) or fn.bufwinid(parent.buf) == -1 then
    M.open(ref)
  end
end

local function toggle()
  if panel then
    if not panel.toggle() then
      M.open(nil, all)
    else
      sync()
      if opts.panel.win() then
        status.refresh()
      end
    end
  elseif not layout.toggle(opts.split) then
    M.open(nil, all)
  end
end

function M.toggle()
  if fn.mode():sub(1, 1) ~= "i" then
    return toggle()
  end
  -- :stopinsert moves the cursor one character left after the mapping
  -- returns. Finish leaving Insert mode before switching windows.
  local win, buf = api.nvim_get_current_win(), api.nvim_get_current_buf()
  vim.cmd.stopinsert()
  vim.schedule(function()
    if api.nvim_get_current_win() == win and api.nvim_get_current_buf() == buf then
      toggle()
    end
  end)
end

local function chat_for(ref)
  local k = status.key(ref)
  local c = chats[k]
  if not c or not valid(c.buf) then
    c = { buf = buffer("chat/" .. k, "mimori"), ref = vim.deepcopy(ref) }
    vim.b[c.buf].mimori_thread = k
    chats[k] = c
    nagi.on_show(c.buf, group, function()
      draw_chat(c)
    end)
    common(c.buf)
    bind(c.buf, "steer", "<C-CR>", M.steer)
    bind(c.buf, "markdown", "gM", function()
      vim.cmd("normal! " .. vim.keycode("<Esc>"))
      reader.selection(fn.line("'<"), fn.line("'>"))
    end, "x")
    bind(c.buf, "reply", "i", function()
      M.reply()
    end)
    bind(c.buf, "implement", "I", M.implement)
    bind(c.buf, "quote", "<CR>", function()
      M.quote(c.ref)
    end, "x")
    bind(c.buf, "list", "<BS>", function()
      M.open()
    end)
    bind(c.buf, "allow", "y", function()
      decide(c, true)
    end)
    bind(c.buf, "deny", "d", function()
      decide(c, false)
    end)
  end
  return c
end

local function open_chat(ref, sent)
  if not profiles.by_id[ref.profile] or type(ref.id) ~= "string" or not ref.id:match("^[%w_-]+$") then
    warn("Unknown profile or thread")
    return
  end
  local c = chat_for(ref)
  if not panel then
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
  local row = status.find(ref)
  local parent = row and row.parent and status.find(row.parent)
  if parent and not parent.parent then
    if not panel then
      show_parent(parent.ref)
    end
    vim.b[c.buf].mimori_parent = status.key(parent.ref)
  end
  local win = show(c.buf, false, function()
    draw_chat(c)
  end)
  -- Override the saved reading position only once, after the panel has
  -- restored it. Later updates follow only while still on the last line.
  if sent then
    show_latest(win, c.buf)
  end
  c.fetch_history = not sent and opts.history
  sync()
  status.request(c.ref, { Op = "list" })
end

local function board_component()
  if not board or not valid(board.buf) then
    if board then
      board.close()
    end
    local buf = buffer("board", "mimori-board")
    board = require("mimori.board").new(buf, {
      open = M.open,
      bind = bind,
      render = render,
      context = M.context,
      hint = hint,
      keys = opts.keys,
      warn = warn,
    })
    common(buf)
    bind(buf, "open", "<CR>", function()
      if board.enter() then
        return
      end
      local ref = selected()
      if ref then
        M.open(ref)
      end
    end)
    bind(buf, "list", "<BS>", function()
      M.open()
    end)
  end
  return board
end

function M.board()
  local from = chats[vim.b.mimori_thread]
  local view = board_component()
  view.focus = from and status.key(from.ref)
  show(view.buf)
  sync()
  return view.buf
end

-- An embedding host owns the window. Mount only swaps its buffer, without
-- entering it, opening a tab, or replacing the layout supplied to setup().
function M.mount_board(win)
  win = (not win or win == 0) and api.nvim_get_current_win() or win
  assert(api.nvim_win_is_valid(win), "invalid dashboard window")
  assert(not vim.wo[win].winfixbuf, "dashboard needs a window that allows buffer changes")
  local view = board_component()
  local previous = api.nvim_win_get_buf(win)
  if previous == view.buf and mounts[win] then
    return mounts[win]
  end
  assert(previous ~= view.buf, "window already displays the dashboard")
  local pos = api.nvim_win_call(win, vim.fn.winsaveview)
  local options = {}
  for _, key in ipairs({
    "winbar",
    "wrap",
    "cursorline",
    "list",
    "number",
    "relativenumber",
    "signcolumn",
    "foldcolumn",
    "foldenable",
  }) do
    options[key] = vim.wo[win][key]
  end
  local handle = { buf = view.buf, win = win }
  local function current()
    return mounts[win] == handle and api.nvim_win_is_valid(win) and api.nvim_win_get_buf(win) == view.buf
  end
  function handle.refresh()
    if current() then
      view.refresh()
    end
  end
  function handle.unmount()
    local owned = current()
    if mounts[win] == handle then
      mounts[win] = nil
    end
    if owned then
      if not valid(previous) then
        previous = api.nvim_create_buf(true, false)
      end
      api.nvim_win_set_buf(win, previous)
      if api.nvim_win_is_valid(win) and api.nvim_win_get_buf(win) == previous then
        for k, val in pairs(options) do
          vim.wo[win][k] = val
        end
        api.nvim_win_call(win, function()
          vim.fn.winrestview(pos)
        end)
      end
      view.sync()
    end
  end
  mounts[win] = handle
  -- Hosts often use bufhidden=wipe for their scratch buffer. Keep it
  -- alive only during this swap so unmount can restore that exact view.
  local hidden = vim.bo[previous].bufhidden
  if hidden ~= "hide" then
    vim.bo[previous].bufhidden = "hide"
  end
  local ok, err = pcall(api.nvim_win_set_buf, win, view.buf)
  if api.nvim_buf_is_valid(previous) then
    vim.bo[previous].bufhidden = hidden
  end
  if not ok then
    mounts[win] = nil
    error(err)
  end
  if current() then
    view.sync()
  end
  return handle
end

function M.open(ref, include_archived)
  if ref then
    return open_chat(ref)
  end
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
end

local function set_profile(d, profile, retry)
  d.profile, d.picker = profile, nil
  d.plan = d.plan or false
  if not profile then
    return
  end
  if d.ref then
    local row = status.find(d.ref)
    d.model, d.previous_model = row.model, row.model
    d.effort, d.previous_effort = row.effort, row.effort
    d.plan, d.previous_plan = row.plan, row.plan
  elseif retry then
    d.model, d.effort = retry.model, retry.effort
    d.plan = retry.plan
  else
    local err
    d.model, err, d.effort = models.preferred(profile)
    if err then
      warn(err)
    end
  end
end

header = function(d)
  if not valid(d.buf) then
    return
  end
  local target = d.ref and status.find(d.ref)
  local kind = d.btw and "BTW"
    or target and target.delegated and "Task reply"
    or target and target.parent and "BTW reply"
    or d.ref and "Reply"
    or "New thread"
  local active = target and not d.btw and target.run ~= ""
  local actions = ""
  if active then
    actions = hint("submit", "<C-s>", "queue")
    if
      target.can_steer
      and target.run == d.steer_run
      and target.model == d.model
      and target.effort == d.effort
      and target.plan == d.plan
    then
      actions = actions .. hint("steer", "<C-CR>", "steer")
    end
  end
  local summary = d.profile and d.profile.label or "Choose harness"
  local model
  if d.profile then
    local actual = target and target.model == d.model and target.actual_model
    model = d.model and model_label(d.model, actual, d.effort, panel) or "Choose model"
    summary = summary .. "  ·  " .. model
  end
  local text = (active and "Queue" or kind) .. actions .. (d.plan and "  ·  Plan" or "") .. "  ·  " .. summary
  if d.profile and not d.profile.legacy then
    text = text .. (d.picker and "  ·  Loading models…" or "  ·  / commands  @ file")
  end
  if target and not target.parent and not d.btw and not d.profile.legacy then
    text = text .. "  ·  /btw"
  end
  text = text .. "  ·  " .. clean(d.cwd)
  if d.title then
    text = text .. "  ·  " .. d.title
  elseif target then
    text = text .. "  ·  " .. target.title
  end
  if not active and opts.keys.submit ~= false then
    text = text .. "  ·  " .. (opts.keys.submit or "<C-s>") .. " send"
  end
  if not d.ref and opts.keys.profile ~= false then
    text = text .. "  ·  " .. (opts.keys.profile or "H") .. " harness"
  end
  if d.voice then
    text = voice.label(d.voice, opts.keys.voice)
  end
  vim.b[d.buf].mimori_header = text
  for _, w in ipairs(fn.win_findbuf(d.buf)) do
    local bar = text
    if d.voice then
      bar = status.truncate(text, api.nvim_win_get_width(w))
    elseif panel then
      local title = d.title or (d.btw and "New BTW") or (target and target.title) or "New session"
      bar = session_bar(w, title, model)
    elseif not d.ref then
      local path = clean(fn.fnamemodify(d.cwd, ":~"))
      local prefix = (d.title or "Mimori") .. "  ·  "
      bar = prefix .. (fn.strdisplaywidth(prefix .. path) > api.nvim_win_get_width(w) and fn.pathshorten(path) or path)
    end
    bar = bar:gsub("%%", "%%%%")
    if vim.wo[w].winbar ~= bar then
      vim.wo[w].winbar = bar
    end
    if not d.ref then
      local hints = { hint("submit", "<C-s>", "send") }
      if voice.enabled() then
        table.insert(hints, hint("voice", "<F8>", "voice"))
      end
      if d.profile and not d.profile.legacy then
        table.insert(hints, "  / commands")
        table.insert(hints, "  @ file")
      end
      table.insert(hints, hint("profile", "H", "harness"))
      d.form = {
        label = d.plan and "New thread · Plan" or kind,
        summary = d.picker and "Loading models…" or summary,
        actions = d.voice and {} or hints,
      }
      input_view.center(w, d.buf, d.form)
    end
  end
end

-- A fork takes a snapshot of its parent even while the parent is busy.
local function unavailable(d, row)
  return not row or row.stale or row.archived or (not d.btw and row.status == "stopping")
end

local function continue_input(d)
  local source = api.nvim_get_current_win()
  vim.schedule(function()
    if api.nvim_get_current_win() == source and api.nvim_get_current_buf() == d.buf and not d.busy then
      vim.cmd("startinsert!")
    end
  end)
end

-- A BTW draft references its parent until the first send. Naming it must
-- never rename that parent, even when the parent is running.
local function rename(name, resume_insert)
  local d = current_draft()
  local fresh = d and (not d.ref or d.btw)
  local ref = d and d.ref or selected()
  local row = not fresh and ref and status.find(ref)
  if not fresh and (not row or row.stale) then
    return warn("Select a session or open a new draft")
  end
  local previous = fresh and (d.title or "") or row.title
  local win, buf = api.nvim_get_current_win(), api.nvim_get_current_buf()
  local function apply(value)
    if api.nvim_get_current_win() ~= win or api.nvim_get_current_buf() ~= buf then
      return
    end
    if d then
      if current_draft() ~= d or d.busy or d.picker then
        return
      end
      if resume_insert then
        continue_input(d)
      end
    elseif not vim.deep_equal(selected(), ref) then
      return
    end
    if value == nil then
      return
    end
    local title = fn.trim(value)
    if
      title == ""
      or fn.strchars(title) > 72
      or value:find("%c")
      or value:find("\194[\128-\159]")
      or value:find("\226\128[\168\169]")
    then
      return warn("Expected a single-line name of 1–72 characters")
    end
    if fresh then
      d.title = title
      header(d)
    elseif title ~= previous then
      status.request(ref, { Op = "rename", Title = title, PreviousTitle = previous })
    end
  end
  if not name or name == "" then
    vim.ui.input({ prompt = "Session name: ", default = previous }, apply)
  else
    apply(name)
  end
end

function M.rename(name)
  rename(name)
end

-- A model change is staged in a draft and only affects its thread on send.
-- Never retarget an outstanding picker after a tab or harness change.
local function pick_model(id, resume_insert)
  local ref = selected()
  if ref then
    local row = status.find(ref)
    if not row or row.stale or row.archived or profiles.by_id[ref.profile].legacy then
      warn("Choose an available Codex or Claude Code thread")
      return
    end
    M.reply(nil, ref)
    vim.cmd("stopinsert")
  end
  local buf = api.nvim_get_current_buf()
  local d = current_draft()
  if not d then
    warn("Use :MimoriNew or open a thread before choosing a model")
    return
  end
  if not d.profile or d.profile.legacy or d.busy then
    warn("Choose a harness in an idle draft first")
    return
  end
  local row = d.ref and status.find(d.ref)
  if d.ref and unavailable(d, row) then
    warn("Thread unavailable, busy or archived. Draft retained.")
    return
  end
  local previous, previous_effort = row and row.model, row and row.effort
  local ticket, source = {}, api.nvim_get_current_win()
  d.picker = ticket
  header(d)
  local function alive()
    if drafts[d.key] ~= d or d.picker ~= ticket then
      return false
    end
    if api.nvim_get_current_win() ~= source or api.nvim_get_current_buf() ~= buf then
      d.picker = nil
      header(d)
      return false
    end
    if d.ref then
      local latest = status.find(d.ref)
      if unavailable(d, latest) or latest.model ~= previous or latest.effort ~= previous_effort then
        d.picker = nil
        header(d)
        warn("Thread changed. Choose a model again.")
        return false
      end
    end
    return true
  end
  models.choose(d, row, id, alive, function(model, err, effort)
    d.picker = nil
    if err then
      warn(err)
    elseif model then
      d.model, d.previous_model = model, previous
      d.effort, d.previous_effort = effort, previous_effort
    end
    header(d)
    if resume_insert then
      continue_input(d)
    end
  end)
end

function M.model(id)
  pick_model(id, false)
end

function M.mode(mode)
  local ref = selected()
  if ref then
    M.reply(nil, ref)
  end
  local d = current_draft()
  if not d or d.picker or d.busy or not d.profile or d.profile.legacy then
    return warn("Choose a Codex or Claude Code draft first")
  end
  local t = d.ref and status.find(d.ref)
  if d.ref and unavailable(d, t) then
    return warn("Thread unavailable. Draft retained.")
  end
  if not mode or mode == "" then
    mode = d.plan and "default" or "plan"
  end
  if mode ~= "default" and mode ~= "plan" then
    return warn("Choose plan or default")
  end
  d.plan, d.previous_plan = mode == "plan", t and t.plan
  header(d)
  if panel and d.ref then
    draw_chat(chat_for(d.ref))
  end
end

local function send(d, steer)
  if d.voice then
    return warn("Finish or cancel voice input before sending")
  end
  if d.busy or d.picker then
    return
  end
  if not d.profile then
    M.profile()
    return
  end
  if not d.model then
    warn("Choose a model with :MimoriModel before sending")
    return
  end
  local text = table.concat(api.nvim_buf_get_lines(d.buf, 0, -1, false), "\n")
  if vim.trim(text) == "" or #text > 65536 then
    warn("Enter 1–65536 bytes")
    return
  end
  local t = d.ref and status.find(d.ref)
  if steer then
    if d.btw or not t or not t.can_steer then
      return warn("Steer needs a running turn with no pending requests. Draft retained.")
    end
    if t.run ~= d.steer_run then
      return warn("Turn changed. Reopen the reply to steer the current turn.")
    end
    if t.model ~= d.model or t.effort ~= d.effort or t.plan ~= d.plan then
      return warn("Steer uses the running model, effort and mode. Queue changes for the next turn.")
    end
  end
  if d.ref then
    if unavailable(d, t) then
      warn("Thread unavailable, busy or archived. Draft retained.")
      return
    end
    if t.plan ~= d.previous_plan then
      return warn("Thread mode changed. Use :MimoriMode plan or default to confirm.")
    end
    if not d.btw and t.run == "" and t.queued > 0 then
      return warn("Queue paused. Use :MimoriQueue before sending.")
    end
    if t.model ~= d.previous_model or t.effort ~= d.previous_effort then
      warn("Thread model or effort changed. Use :MimoriModel to confirm this reply.")
      return
    end
  end
  local win = api.nvim_get_current_win()
  d.busy, d.picker = true, nil
  vim.bo[d.buf].modifiable = false
  local req = { Op = d.btw and "btw" or "send", Cwd = d.cwd, Prompt = text, History = opts.history, Title = d.title }
  if not d.ref then
    req.Reviews = opts.reviews
  end
  if t and t.run ~= "" and not d.btw then
    req.Op, req.Run = steer and "steer" or "queue", t.run
  end
  if not d.profile.legacy then
    req.Plan, req.PreviousPlan = d.plan, d.previous_plan
    req.Model, req.PreviousModel = d.model, d.previous_model
    req.Effort, req.PreviousEffort = d.effort, d.previous_effort
  end
  status.request(d.ref or { profile = d.profile.id }, req, function(result, err)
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
    local ref = { profile = d.profile.id, id = result.ID }
    local function resume()
      open_chat(ref, true)
    end
    local reuse = opts.split == "tab" or d.btw or not d.ref
    if focus then
      vim.cmd.stopinsert()
    end
    if panel then
      panel.sent(d.buf, resume)
    elseif focus and reuse then
      -- Reuse the session window before deleting the new draft.
      resume()
    end
    if valid(d.buf) then
      api.nvim_buf_delete(d.buf, { force = true })
    end
    if not panel and focus and not reuse then
      resume()
    end
  end)
end

function M.steer()
  local d = current_draft()
  if d then
    if not d.ref or d.btw then
      return warn("Open a reply to steer a running turn")
    end
    local commands = composer.commands(d.buf)
    if next(commands) then
      return warn("Run or remove the slash command before steering")
    end
    return send(d, true)
  end
  -- Use the exact message and run displayed, never a newly fetched head.
  local ref = selected()
  local c = ref and chats[status.key(ref)]
  local row = ref and status.find(ref)
  local first = c and c.data and c.data.Queue and c.data.Queue[1]
  if not c or c.buf ~= api.nvim_get_current_buf() or not queue.steerable(row, first) or c.run ~= row.run then
    return warn("Open a reply or select an eligible queued message with :MimoriQueue")
  end
  status.request(ref, {
    Op = "steer-queued",
    Run = c.run,
    Decision = first.ID,
    Expected = c.data.QueueVersions and c.data.QueueVersions[first.ID],
  })
end

local compose
local function empty_draft(d)
  return not d.busy
    and not d.picker
    and not d.voice
    and api.nvim_buf_line_count(d.buf) == 1
    and api.nvim_buf_get_lines(d.buf, 0, 1, false)[1] == ""
end

local function btw(d, question, keep_line)
  local t = d.ref and status.find(d.ref)
  if not t or t.stale or t.archived or t.parent or d.btw or d.profile.legacy then
    warn("Use /btw in a reply to an open Codex or Claude Code main thread")
    return
  end
  local key = "btw/" .. status.key(d.ref)
  local previous = drafts[key]
  if previous and valid(previous.buf) and question ~= "" and not empty_draft(previous) then
    warn("A BTW draft already exists. Use /btw on its own to reopen it.")
    return
  end
  vim.cmd("stopinsert")
  if not keep_line then
    local line = api.nvim_win_get_cursor(0)[1]
    api.nvim_buf_set_lines(d.buf, line - 1, line, false, {})
  end
  if not panel then
    show_parent(d.ref)
    if api.nvim_get_current_buf() == d.buf and empty_draft(d) then
      layout.hide()
    end
  end
  local draft = compose(d.ref, d.profile, question, t.cwd, { key = key, btw = true })
  if question ~= "" then
    send(draft)
  end
end

local function dispatch(d, cmd, arg, keep_line)
  if cmd == "/voice" then
    if not keep_line then
      api.nvim_set_current_line("")
    end
    return M.voice()
  end
  if d.voice then
    return warn("Finish or cancel voice input before running a command")
  end
  if cmd == "/btw" then
    return btw(d, arg, keep_line)
  end
  local insert = api.nvim_get_mode().mode:sub(1, 1) == "i"
  local line = api.nvim_win_get_cursor(0)[1]
  local mode = cmd == "/plan" or cmd == "/default"
  if mode and (not d.profile or d.profile.legacy) then
    return warn("Choose Codex or Claude Code before changing mode")
  end
  if mode and d.ref and unavailable(d, status.find(d.ref)) then
    return warn("Thread unavailable. Draft retained.")
  end
  vim.cmd("stopinsert")
  if cmd == "/audit" then
    return composer.audit(d, arg, keep_line, continue_input)
  end
  if not keep_line then
    api.nvim_buf_set_lines(d.buf, line - 1, line, false, mode and arg ~= "" and { arg } or {})
    if mode and arg ~= "" then
      api.nvim_win_set_cursor(0, { line, #arg })
    end
  end
  if cmd == "/" then
    M.commands()
  elseif cmd == "/model" then
    pick_model(arg, insert)
  elseif cmd == "/name" or cmd == "/rename" then
    rename(arg, insert)
  elseif mode then
    M.mode(cmd:sub(2))
    if insert then
      continue_input(d)
    end
  elseif cmd == "/file" then
    composer.file(d)
  elseif cmd == "/diff" then
    M.diff()
  elseif cmd == "/terminal" then
    M.terminal()
  elseif cmd == "/queue" then
    M.queue()
  end
end

local function submit(d, insert_enter)
  local commands = composer.commands(d.buf)
  local command = commands[api.nvim_win_get_cursor(0)[1]]
  local cmd, arg = command and command[1], command and command[2]
  local popup = insert_enter and fn.pumvisible() ~= 0
  if popup and fn.complete_info().selected >= 0 then
    local item = fn.complete_info({ "completed" }).completed or {}
    if item.user_data == "mimori-command" then
      cmd, arg = composer.command(item.word)
    else
      api.nvim_feedkeys(vim.keycode(item.user_data == "mimori-file" and "<C-y> " or "<C-y>"), "in", false)
      return
    end
  end
  if insert_enter and (not cmd or opts.keys["slash_" .. cmd:sub(2)] == false) then
    api.nvim_feedkeys(vim.keycode(popup and "<C-e><CR>" or "<CR>"), "in", false)
    return
  end
  if d.busy or d.picker then
    return
  end
  if cmd then
    return dispatch(d, cmd, arg)
  end
  -- A paste or an unmapped Enter can leave the cursor on another line.
  for _, entry in pairs(commands) do
    local other = entry[1]
    if other and other ~= "/" then
      warn("Place the cursor on the " .. other .. " line before sending")
      return
    end
  end
  send(d)
end

compose = function(ref, profile, text, cwd, options)
  options = options or {}
  local key = options.key or status.key(ref)
  local d = drafts[key]
  if not d or not valid(d.buf) then
    d = { key = key, ref = ref, btw = options.btw, cwd = cwd, buf = buffer("draft/" .. key, "mimori-input") }
    if ref then
      local parent = d.btw and ref or status.find(ref).parent
      if parent then
        vim.b[d.buf].mimori_parent = status.key(parent)
      end
      if not d.btw then
        vim.b[d.buf].mimori_thread = status.key(ref)
      end
    end
    set_profile(d, profile, options.retry)
    drafts[key] = d
    if opts.completion ~= false then
      composer.attach(d, group)
    end
    if scrollback and ref then
      bind(d.buf, "history_up", "<PageUp>", function()
        scrollback.draw(-1)
      end, { "n", "i" })
      bind(d.buf, "history_down", "<PageDown>", function()
        scrollback.draw(1)
      end, { "n", "i" })
    end
    bind(d.buf, "mode", "P", M.mode)
    bind(d.buf, "commands", "?", M.commands)
    bind(d.buf, "context", "C", M.context)
    if voice.enabled() then
      bind(d.buf, "voice", "<F8>", M.voice, { "n", "i" })
    end
    bind(d.buf, "diff", "D", M.diff)
    bind(d.buf, "terminal", "T", M.terminal)
    bind(d.buf, "queue", "Q", M.queue)
    if ref and not d.btw and not profile.legacy then
      bind(d.buf, "steer", "<C-CR>", M.steer, { "n", "i" })
    end
    bind(d.buf, "send", "<CR>", function()
      submit(d)
    end)
    bind(d.buf, "submit", "<C-s>", function()
      submit(d)
    end, { "n", "i" })
    -- Keep Enter unmapped for users who opted out before /btw was added.
    if (opts.keys.slash_model ~= false or opts.keys.slash_btw) and (opts.keys.submit or ""):lower() ~= "<cr>" then
      -- An expression map may run before preceding typed characters land.
      vim.keymap.set("i", "<CR>", function()
        submit(d, true)
      end, { buffer = d.buf, silent = true, desc = "Mimori slash command or newline" })
    end
    bind(d.buf, "close", "q", hide)
    bind(d.buf, "model", "M", M.model)
    if not ref then
      vim.b[d.buf].mimori_new = true
      bind(d.buf, "profile", "H", M.profile)
      api.nvim_create_autocmd({ "TextChanged", "TextChangedI", "TextChangedP" }, {
        group = group,
        buffer = d.buf,
        callback = function()
          if d.form and api.nvim_get_current_buf() == d.buf then
            input_view.center(api.nvim_get_current_win(), d.buf, d.form)
          end
        end,
      })
    end
  end
  if text and text ~= "" then
    if empty_draft(d) then
      api.nvim_buf_set_lines(d.buf, 0, -1, false, vim.split(text, "\n", { plain = true }))
    else
      warn("Existing draft kept. Clear it before replacing its text.")
    end
  end
  if
    options.source
    and (
      options.source ~= api.nvim_get_current_win()
      or options.source_buf ~= api.nvim_get_current_buf()
      or (panel and options.session ~= panel.current())
    )
  then
    warn("Draft retained. Use :MimoriNew in the original tab to return.")
    return
  end
  if options.hidden then
    return d
  end
  local row = ref and status.find(ref)
  d.steer_run = row and row.run
  if not ref and board and api.nvim_get_current_buf() == board.buf then
    d.back = { board = true }
  elseif panel and not ref and api.nvim_get_current_buf() ~= d.buf then
    d.back = nil
  elseif not panel and not ref and api.nvim_get_current_buf() ~= d.buf then
    local chat = chats[vim.b.mimori_thread]
    d.back = chat and { ref = chat.ref }
    if list and list.buf == api.nvim_get_current_buf() then
      d.back = { all = all }
    end
  end
  show(d.buf, ref ~= nil, function()
    header(d)
    if scrollback and ref then
      -- Replies can be started directly from the list, before the chat
      -- has ever been displayed or its transcript fetched.
      local chat = chat_for(ref)
      draw_chat(chat)
      if not chat.data then
        chat.fetch_history = opts.history
        status.request(ref, { Op = "list" })
      end
    end
  end)
  vim.cmd("startinsert!")
  return d
end

function M.new(text)
  local cwd = fn.getcwd()
  local options = {
    key = layout.new_key(),
    source = api.nvim_get_current_win(),
    source_buf = api.nvim_get_current_buf(),
    session = panel and panel.current(),
  }
  local d = drafts[options.key]
  if d and valid(d.buf) then
    compose(nil, d.profile, text, cwd, options)
    return
  end
  profiles.choose(false, function(profile, err)
    if err then
      warn(err)
    end
    compose(nil, profile, text, cwd, options)
  end)
end
function M.reply(text, target)
  local ref = target or selected()
  local t = ref and status.find(ref)
  if not t then
    warn("Open a thread first")
    return
  end
  if t.transferred then
    return warn(
      t.transfer_pending and "Transfer awaiting confirmation. See :MimoriDashboard."
        or "This conversation has moved. The original is read-only."
    )
  end
  if t.delegated and t.review_active and t.run == "" then
    return warn("Answer the pending child or wait for its result")
  end
  if t.reviewer then
    return warn("This review is read-only. Use :MimoriReview to return to its parent.")
  end
  local c = chats[status.key(ref)]
  if t.parent and (not c or not valid(c.buf) or fn.bufwinid(c.buf) == -1) then
    M.open(ref)
    c = chats[status.key(ref)]
  end
  local data = c and c.data
  local profile = profiles.by_id[ref.profile]
  local retry = t.status == "failed" or (t.parent and t.status == "disconnected")
  local failed = data and data.Draft and retry and c.run == t.run and (c.result or "") == t.result
  if failed and (not text or text == "") then
    text = data.Draft
  end
  if t.parent and not t.delegated and t.run == "" and not t.resumable then
    local parent = status.find(t.parent)
    if not parent or parent.stale or parent.archived or t.archived then
      warn("Reopen the parent thread to retry /btw")
      return
    end
    warn("No session to resume. Send to start a new /btw from the parent.")
    compose(t.parent, profile, text, t.cwd, { key = "btw/" .. status.key(t.parent), btw = true })
    return
  end
  if failed and not t.resumable then
    if profile.legacy then
      profile = nil
    end
    compose(nil, profile, text, t.cwd, { key = "retry/" .. status.key(t.ref), retry = t })
    return
  end
  compose(ref, profile, text, t.cwd)
end

local function reply_draft(ref)
  local d = current_draft()
  if ref and not d then
    M.reply(nil, ref)
    d = current_draft()
  end
  if d and not d.busy and not d.picker and (not ref or d.key == status.key(ref)) then
    return d
  end
end

function M.voice(cancel)
  if cancel then
    return voice.cancel()
  end
  if not voice.enabled() then
    return warn("Voice input needs the macOS 26+ plugin or a configured voice.command")
  end
  local ref = selected()
  local d = reply_draft(ref)
  if not d or not vim.bo[d.buf].modifiable then
    return warn("Open an editable draft first")
  end
  voice.toggle(d, ref ~= nil)
end

function M.commands()
  local d = reply_draft(selected())
  if not d then
    return warn("Open an editable draft first")
  end
  vim.cmd("stopinsert")
  composer.menu(d, function(cmd)
    dispatch(d, cmd, "", true)
  end)
end

function M.file()
  local d = reply_draft(selected())
  if not d then
    return warn("Open an editable draft first")
  end
  vim.cmd("stopinsert")
  composer.file(d)
end

function M.implement()
  local ref = selected()
  local t = ref and status.find(ref)
  if not t or not t.plan or t.status ~= "completed" or t.stale or t.archived or t.queued > 0 then
    return warn("Select a completed plan first")
  end
  local d = reply_draft(ref)
  if not d or not empty_draft(d) then
    return warn("Existing draft kept. Use /default to switch modes.")
  end
  M.mode("default")
  api.nvim_buf_set_lines(d.buf, 0, -1, false, { "Implement the plan above." })
  vim.cmd("startinsert!")
end

local function append(d, text)
  if not d or not valid(d.buf) or d.busy or d.picker then
    return warn("Draft unavailable")
  end
  local body = table.concat(api.nvim_buf_get_lines(d.buf, 0, -1, false), "\n")
  local combined = body == "" and text or body .. "\n\n" .. text
  if #combined > 65536 then
    return warn("Select a smaller excerpt. Draft retained.")
  end
  local lines = vim.split(combined, "\n", { plain = true })
  api.nvim_buf_set_lines(d.buf, 0, -1, false, lines)
  api.nvim_win_set_cursor(0, { #lines, #lines[#lines] })
  vim.cmd("startinsert!")
end

function M.context(request)
  if request and request.source == "delegation" then
    return agents.task(request.target, M.open, reader.origin())
  end
  local d, ref = current_draft(), selected()
  local t = ref and status.find(ref)
  local original = api.nvim_get_current_buf()
  local cwd = d and d.cwd or t and t.cwd or fn.getcwd()
  local key = panel and "panel" or layout.new_key()
  local from_work = work and work.buf == original and work.project
  local function back()
    if d and drafts[d.key] == d and valid(d.buf) then
      if d.ref and not panel then
        M.open(d.ref)
      end
      compose(d.ref, d.profile, nil, d.cwd, { key = d.key, btw = d.btw })
    elseif list and list.buf == original then
      M.open(nil, all)
    elseif board and board.buf == original then
      M.board()
    elseif ref and status.find(ref) then
      M.open(ref)
    elseif from_work then
      M.work(from_work)
    else
      hide()
    end
  end
  vim.cmd.stopinsert()
  context.open({
    key = key,
    cwd = cwd,
    ref = ref or (d and not d.btw and d.ref),
    reviews = t and t.reviews and not t.reviewer,
    buffer = buffer,
    show = show,
    render = render,
    bind = bind,
    hint = hint,
    close = back,
    on_item = board and board.buf == original and board.remember or nil,
    work = M.work,
    session = M.open,
    add = function(text)
      if d then
        if drafts[d.key] ~= d or not valid(d.buf) or d.busy or d.picker or not vim.bo[d.buf].modifiable then
          return warn("Original draft unavailable")
        end
        back()
        return append(d, text)
      elseif ref then
        if not status.find(ref) then
          return warn("Original thread unavailable")
        end
        M.open(ref)
        return append(reply_draft(ref), text)
      end
      local pending = drafts[layout.new_key()]
      if pending and valid(pending.buf) then
        if pending.cwd ~= cwd then
          return warn("Existing draft belongs to another directory")
        end
        compose(nil, pending.profile, nil, cwd, { key = pending.key })
        return append(pending, text)
      end
      if fn.getcwd() ~= cwd then
        return warn("Working directory changed. Reopen the context.")
      end
      M.new(text)
    end,
  }, request)
end

function M.quote(ref)
  local region = fn.getregion(fn.getpos("v"), fn.getpos("."), { type = fn.mode() })
  vim.cmd("normal! " .. vim.keycode("<Esc>"))
  local text = "> " .. table.concat(region, "\n> ") .. "\n\n"
  append(reply_draft(ref), text)
end

local function workspace(module)
  local d, ref = current_draft(), selected()
  local t = ref and status.find(ref)
  if not d and not t then
    return warn("Select a thread or draft first")
  end
  local source = api.nvim_get_current_buf()
  vim.cmd("stopinsert")
  require("mimori." .. module).open({
    panel = panel and panel.workspace(),
    cwd = d and d.cwd or t.cwd,
    key = d and d.key or status.key(ref),
    keys = opts.keys,
    add = function(text)
      if api.nvim_get_current_buf() ~= source or (d and drafts[d.key] ~= d) then
        return warn("Original draft or conversation unavailable")
      end
      if ref then
        M.open(ref)
      end
      append(d or reply_draft(ref), text .. "\n\n")
    end,
  })
end
function M.diff()
  workspace("changes")
end
function M.terminal()
  workspace("terminal")
end

function M.queue()
  local d = current_draft()
  local ref = selected() or (d and not d.btw and d.ref)
  if not ref then
    return warn("Open a thread to manage its queue")
  end
  vim.cmd("stopinsert")
  local key = status.key(ref)
  local function can_edit()
    local draft = drafts[key]
    return not draft or not valid(draft.buf) or empty_draft(draft)
  end
  queue.open(ref, can_edit, function(item, focus)
    local t = status.find(ref)
    -- A successful removal is final. Preserve the text even if focus
    -- changed or the user started typing during the round trip.
    if not can_edit() or not t then
      local recovered = buffer("recovered/" .. item.ID, "mimori-recovered")
      render(recovered, vim.split(item.Prompt, "\n", { plain = true }), {})
      warn(("Draft changed. Recover your removed message with :sbuffer %d"):format(recovered))
      return
    end
    local draft = compose(ref, profiles.by_id[ref.profile], item.Prompt, t.cwd, { hidden = not focus })
    draft.model, draft.effort, draft.plan = item.Model, item.Effort, item.Plan
    draft.previous_model, draft.previous_effort, draft.previous_plan = t.model, t.effort, t.plan
    header(draft)
    if panel and focus then
      draw_chat(chat_for(ref))
    end
  end)
end

function M.reply_selection(text, first, last)
  local name = api.nvim_buf_get_name(0)
  local file = vim.bo.buftype == "" and name ~= "" and vim.uv.fs_realpath(name)
  if not file then
    warn("Select lines in a project file")
    return
  end
  local target
  local windows = panel and { opts.panel.win() } or layout.session_windows()
  for _, win in ipairs(windows) do
    local buf = api.nvim_win_get_buf(win)
    if panel and vim.bo[buf].filetype == "mimori-input" then
      target = chats[vim.b[buf].mimori_thread]
    end
    for _, c in pairs(chats) do
      if buf == c.buf then
        if target and target ~= c then
          warn("Leave only the intended conversation open in Mimori")
          return
        end
        target = c
      end
    end
  end
  local t = target and status.find(target.ref)
  if not t or t.stale or t.archived then
    warn("Open the intended conversation from this tab first")
    return
  end
  local root = vim.uv.fs_realpath(t.cwd)
  local relative = root and vim.fs.relpath(root, file)
  if not relative then
    warn("Selection is outside the thread's working directory")
    return
  end
  append(reply_draft(target.ref), ("%s:%d-%d\n%s"):format(clean(relative), first, last, text))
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
        set_profile(d, p)
        header(d)
        return
      end
    end
    vim.notify("Mimori · New threads use " .. p.label)
  end)
end
function M.close()
  mounts = {}
  if board then
    board.close()
    board = nil
  end
  context.close()
  voice.cancel()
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
  context.setup(config)
  group = api.nvim_create_augroup("MimoriUI", { clear = true })
  if nagi.available() then
    html.setup(group)
  end
  api.nvim_create_autocmd("WinClosed", {
    group = group,
    callback = function(args)
      mounts[tonumber(args.match)] = nil
    end,
  })
  voice.setup(opts.voice, group, header)
  panel = opts.panel and require("mimori.panel").new(opts.panel, group)
  scrollback = panel and input_view.new(opts.panel, group)
  api.nvim_create_autocmd({ "WinResized", "VimResized" }, {
    group = group,
    callback = function()
      if board then
        board.sync()
      end
      for _, win in ipairs(api.nvim_tabpage_list_wins(0)) do
        local buf = api.nvim_win_get_buf(win)
        local d = vim.bo[buf].filetype == "mimori-input" and current_draft(buf)
        if d and (not d.ref or panel) then
          header(d)
          if d.ref then
            scrollback.draw()
          end
        elseif panel and vim.bo[buf].filetype == "mimori" then
          local chat = chats[vim.b[buf].mimori_thread]
          if chat then
            draw_chat(chat)
          end
        end
      end
    end,
  })
  api.nvim_create_autocmd({ "BufWinEnter", "BufWinLeave", "WinClosed", "TabEnter" }, {
    group = group,
    callback = function()
      vim.schedule(sync)
    end,
  })
end
return M
