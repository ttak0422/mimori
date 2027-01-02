-- The editor owns a single board buffer. A mounted board shares the normal
-- summary subscription. Work and explicit PR reads run outside that queue.
local api, fn = vim.api, vim.fn
local client = require("mimori.context.client")
local items = require("mimori.board.items")
local profiles = require("mimori.profiles")
local status = require("mimori.status")
local terminal = require("mimori.terminal")
local view = require("mimori.board.view")
local ns = api.nvim_create_namespace("mimori-board")
local M = {}

function M.highlights()
  local dark = vim.o.background == "dark"
  for name, colors in pairs({
    Needs = { "#f2a06b", "#9b420a" },
    Done = { "#87d7a1", "#186239" },
    Waiting = { "#b5a1eb", "#7542a3" },
    Working = { "#75bffa", "#0c629e" },
    Idle = { "#969eab", "#5b6575" },
    Rule = { "#414957", "#bdc5d2" },
    Link = { "#a1c6ef", "#265896" },
  }) do
    api.nvim_set_hl(0, "MimoriBoard" .. name, {
      default = true,
      fg = colors[dark and 1 or 2],
      bold = name ~= "Link" and name ~= "Rule",
    })
  end
  api.nvim_set_hl(0, "MimoriBoardTitle", { default = true, bold = true })
end

local function windows(buf)
  if not api.nvim_buf_is_loaded(buf) then
    return {}
  end
  local tab = api.nvim_get_current_tabpage()
  return vim.tbl_filter(function(w)
    return api.nvim_win_get_tabpage(w) == tab
  end, fn.win_findbuf(buf))
end

local function cancel(request)
  if request and request.process then
    pcall(request.process.kill, request.process, "sigterm")
  end
end

local function stamp(name)
  local st, _, code = vim.uv.fs_lstat(profiles.root .. "/" .. (name or "work.db"))
  if not st then
    return code
  end
  return table.concat({ st.ino, st.size, st.mtime.sec, st.mtime.nsec }, ":")
end

function M.new(buf, host)
  local v = { buf = buf, links = {}, checks = {} }
  v.open_hint = vim.trim(host.hint("open", "Enter", ""))
  local workLinks = {}
  local page, timer, release, work, pr, version, minute, shells
  local mounted = {}
  local activity, activityVersion
  local function current()
    if api.nvim_get_current_buf() == buf and page then
      return page.rows[api.nvim_win_get_cursor(0)[1]]
    end
  end
  function v.selected()
    local row = current()
    return row and row.thread and row.thread.ref
  end

  local function draw()
    local wins = windows(buf)
    if not v.snapshot or #wins == 0 then
      return
    end
    local width, focus, now = math.huge, {}, os.time()
    local primary = {}
    local all = fn.win_findbuf(buf)
    for _, win in ipairs(all) do
      local line = api.nvim_win_get_cursor(win)[1]
      local row = page and page.rows[line]
      focus[win] = row and row.key
      primary[win] = row and page.positions[row.key] == line
    end
    for _, win in ipairs(wins) do
      local wo = vim.wo[win]
      wo.wrap, wo.cursorline, wo.foldenable, wo.list = false, true, false, false
      wo.number, wo.relativenumber, wo.signcolumn, wo.foldcolumn = false, false, "no", "0"
      local info = fn.getwininfo(win)[1]
      width = math.min(width, math.max(1, info.width - info.textoff))
    end
    minute, shells = math.floor(now / 60), terminal.active()
    local next_page = view.draw(v, width, now, shells)
    if
      not page
      or not vim.deep_equal(page.lines, next_page.lines)
      or not vim.deep_equal(page.marks, next_page.marks)
    then
      host.render(buf, next_page.lines, {})
      api.nvim_buf_clear_namespace(buf, ns, 0, -1)
      for _, mark in ipairs(next_page.marks) do
        api.nvim_buf_set_extmark(buf, ns, mark[1] - 1, mark[2], { end_col = mark[3], hl_group = mark[4] })
      end
    end
    -- Do not preselect an idle row from the fastest profile while other
    -- profiles are still returning questions. Respect any manual selection.
    local initial = not page or not page.ready or #page.order == 0
    page = next_page
    page.ready = status.ready()
    for _, win in ipairs(wins) do
      local bar = view.bar(page.groups, api.nvim_win_get_width(win), now, host.keys)
      if vim.wo[win].winbar ~= bar then
        vim.wo[win].winbar = bar
      end
    end
    -- All windows share these lines, even windows in an inactive tab.
    for _, win in ipairs(all) do
      local key = focus[win]
      if v.focus and win == api.nvim_get_current_win() then
        if page.positions[v.focus] then
          key = v.focus
          v.focus = nil
        elseif page.ready then
          v.focus = nil
        end
      end
      -- A removed thread must never leave a destructive mapping pointing at
      -- whichever thread happens to have inherited its line number.
      local pos = key and (page.positions[key] or 1) or ((initial or not mounted[win]) and page.ready and page.order[1])
      mounted[win] = true
      local cursor = api.nvim_win_get_cursor(win)[1]
      if
        pos
        and cursor ~= pos
        and (primary[win] or not key or not page.rows[cursor] or page.rows[cursor].key ~= key)
      then
        api.nvim_win_set_cursor(win, { pos, 0 })
      end
    end
  end

  local function stop_pr()
    if pr then
      cancel(pr)
      v.checks[pr.target] = pr.previous
      pr = nil
    end
  end

  local function combine()
    local links = items.combine(workLinks, v.activity, v.checks)
    v.links = links
    if pr and (not links[pr.key] or not links[pr.key].seen[pr.id]) then
      stop_pr()
    end
    local retained = {}
    for _, entry in pairs(links) do
      for _, r in ipairs(entry.links) do
        if r.source == "github-pr" then
          local target = items.target(r)
          retained[target] = v.checks[target]
        end
      end
    end
    v.checks = retained
  end
  local function read_work(force)
    local next_version = stamp()
    if not force and (work or version == next_version) then
      return
    end
    cancel(work)
    version = next_version
    if version == "ENOENT" and not next(workLinks) then
      work, v.stale = nil, false
      return
    end
    local req = {}
    work = req
    req.process = client.work("list", { board = "true" }, function(records)
      if work ~= req then
        return
      end
      work = nil
      local ok, links = pcall(items.index, records)
      v.stale = not ok
      if ok then
        workLinks = links
        combine()
      else
        stop_pr()
      end
      draw()
    end)
  end

  local function read_activity(force)
    local next_version = stamp("flow.db")
    if next_version == "ENOENT" then
      cancel(activity)
      local previous = v.activity
      activity, activityVersion, v.activity, v.activityError = nil, nil, nil, nil
      if previous then
        combine()
        draw()
      end
      return
    end
    if not force and (activity or next_version == activityVersion) then
      return
    end
    cancel(activity)
    activityVersion = next_version
    local req = {}
    activity = req
    req.process = require("mimori.board.activity").load(function(data, err)
      if activity ~= req then
        return
      end
      activity = nil
      if data then
        v.activity = data
        combine()
      end
      v.activityError = err
      if err then
        activityVersion = nil
      end
      draw()
    end)
  end
  function v.enter()
    local row = current()
    if row and row.first_extra then
      v.settled_expanded = not v.settled_expanded
      v.focus = v.settled_expanded and row.first_extra or nil
      v.help = nil
      draw()
      return true
    end
    if not row or not row.entry then
      return false
    end
    if v.activityError then
      host.warn("Refresh to check the current coordinator state")
    else
      require("mimori.board.activity").open(row.entry, current, host, function()
        if release then
          read_activity(true)
        end
      end)
    end
    return true
  end
  function v.close()
    cancel(activity)
    activity, activityVersion = nil, nil
    mounted = {}
    if release then
      release()
      release = nil
    end
    if timer then
      timer:close()
      timer = nil
    end
    if work then
      cancel(work)
      work, version = nil, nil
    end
    stop_pr()
  end

  function v.sync()
    if #windows(buf) == 0 then
      return v.close()
    end
    if not release then
      release = status.subscribe(function(snapshot)
        v.snapshot = snapshot
        draw()
      end)
      read_work(v.stale)
      read_activity(false)
      local own = assert(vim.uv.new_timer())
      timer = own
      own:start(
        5000,
        5000,
        vim.schedule_wrap(function()
          if timer == own and #windows(buf) > 0 then
            read_work(false)
            read_activity(false)
            if minute ~= math.floor(os.time() / 60) or not vim.deep_equal(shells, terminal.active()) then
              draw()
            end
          end
        end)
      )
    else
      draw()
    end
  end

  function v.refresh()
    status.refresh()
    read_work(true)
    read_activity(true)
    draw()
  end

  function v.remember(item)
    if item.source == "github-pr" then
      local summary = view.checks(item)
      summary.at = os.time()
      summary.order = vim.uv.hrtime()
      v.checks[items.target(item)] = summary
      draw()
    end
  end

  local function inspect(row, link)
    stop_pr()
    local target = items.target(link)
    local req = { key = row.key, id = items.identity(link), target = target, previous = v.checks[target] }
    pr = req
    v.checks[req.target] = { text = "checking…", hl = "MimoriMuted", order = vim.uv.hrtime() }
    draw()
    local q = { source = "github-pr", target = link.target, summary = true, cwd = row.thread.cwd }
    req.process = client.lookup(q, function(result, err)
      if pr ~= req then
        return
      end
      pr = nil
      local item = result and #result.items == 1 and result.items[1]
      if not item or item.source ~= q.source or type(item.target) ~= "string" or items.target(item) ~= req.target then
        local last = req.previous and req.previous.at and req.previous
        v.checks[req.target] = last and vim.tbl_extend("force", last, { stale = true, order = vim.uv.hrtime() })
          or { text = "unavailable", hl = "MimoriError", order = vim.uv.hrtime() }
        draw()
        if api.nvim_get_current_buf() == buf then
          host.warn(err or "PR unavailable")
        end
        return
      end
      v.remember(item)
    end)
  end

  local function choose(action)
    local row = current()
    if not row or not row.thread then
      return
    end
    if row.entry then
      return v.enter()
    end
    if row.thread.stale or work or v.stale then
      return host.warn("Wait for a current thread and Work links")
    end
    local links = vim.tbl_filter(function(link)
      return action == "open" or link.source == "github-pr"
    end, row.work and row.work.links or {})
    local win = api.nvim_get_current_win()
    local function open(r)
      if not r then
        return
      end
      local now = current()
      if
        not now
        or api.nvim_get_current_win() ~= win
        or row.key ~= now.key
        or now.thread.stale
        or work
        or v.stale
        or not now.work
        or not now.work.seen[items.identity(r)]
      then
        return host.warn("Selection changed. Choose the link again.")
      end
      if action == "watch" then
        if activity or v.activityError then
          return host.warn("Wait for a current watch list")
        end
        require("mimori.board.activity").watch(now, r, host, function()
          if api.nvim_buf_is_loaded(buf) then
            read_activity(true)
          end
        end)
      elseif action == "checks" then
        inspect(now, r)
      else
        host.context({ source = r.source, target = r.target, vault = r.vault, graph = action == "graph" or nil })
      end
    end
    if #links == 0 then
      return host.warn(action == "open" and "No Work links for this session" or "No linked GitHub PR")
    elseif #links == 1 then
      return open(links[1])
    end
    vim.ui.select(links, {
      prompt = action == "open" and "Open Work link" or "Choose GitHub PR",
      format_item = function(r)
        return items.label(r) .. "   " .. (r.vault or r.target)
      end,
    }, open)
  end

  local function move(step, section)
    if not page then
      return
    end
    local row = current()
    local start = row and page.positions[row.key] or api.nvim_win_get_cursor(0)[1]
    local positions = section and page.heads or page.order
    local remaining = vim.v.count1
    for k = 1, #positions do
      local pos = positions[step > 0 and k or #positions + 1 - k]
      if (pos - start) * step > 0 and (not section or not row or page.rows[pos].group ~= row.group) then
        remaining = remaining - 1
        if remaining == 0 then
          return api.nvim_win_set_cursor(0, { pos, 0 })
        end
      end
    end
  end

  for _, m in ipairs({
    { "board_next", "j", 1 },
    { "board_down", "<Down>", 1 },
    { "board_prev", "k", -1 },
    { "board_up", "<Up>", -1 },
    { "board_next_group", "]", 1, true },
    { "board_prev_group", "[", -1, true },
  }) do
    host.bind(buf, m[1], m[2], function()
      move(m[3], m[4])
    end)
  end
  host.bind(buf, "board_link", "o", function()
    choose("open")
  end)
  host.bind(buf, "board_checks", "c", function()
    choose("checks")
  end)
  host.bind(buf, "board_watch", "gw", function()
    choose("watch")
  end)
  host.bind(buf, "pr_graph", "gP", function()
    choose("graph")
  end)
  host.bind(buf, "board_filter", "gW", function()
    if not v.mode then
      v.mode = "activity"
    elseif v.mode == "activity" then
      v.mode = "sessions"
    else
      v.mode = nil
    end
    page = nil
    draw()
  end)
  host.bind(buf, "board_help", "?", function()
    local selected = current()
    if v.help and v.help.key == (selected and selected.key) then
      v.help = nil
    else
      v.help = { key = selected and selected.key }
      for _, pair in ipairs({
        { "open", "Enter", "open", "read", "m", "mark read" },
        { "board_prev_group", "[", "prev group", "board_next_group", "]", "next group" },
        { "board_link", "o", "open link", "board_checks", "c", "check PR" },
        { "linked_work", "W", "Work & verification", "board_watch", "gw", "watch PR" },
        { "pr_graph", "gP", "PR graph", "context", "C", "context" },
        { "board_filter", "gW", "workflows / sessions / all" },
        { "agents", "gC", "delegates", "jobs", "gJ", "background tasks" },
        { "runs", "gL", "run history", "organize", "gO", "organize" },
        { "goal", "gT", "goal and limits" },
        { "remote", "gR", "delegate remotely", "transfer", "gX", "transfer conversation" },
        { "terminal", "T", "shell", "review", "R", "parent/review" },
        { "diff", "D", "diff", "list", "Backspace", "sessions" },
      }) do
        local line = host.hint(unpack(pair, 1, 3)) .. (pair[4] and host.hint(unpack(pair, 4, 6)) or "")
        if line ~= "" then
          table.insert(v.help, vim.trim(line))
        end
      end
    end
    draw()
    if v.help and v.help.key then
      vim.cmd("normal! zt")
    end
  end)
  return v
end

return M
