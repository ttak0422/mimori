-- One context browser per editing tab, or one per shared host panel.
-- Results are never directly sent to a harness.
local api = vim.api
local client = require("mimori.context.client")
local view = require("mimori.context.view")
local M = { lookup = client.lookup }
local browsers, settings = {}, {}
local navigate, refresh
local function warn(text)
  vim.notify("Mimori: " .. text, vim.log.levels.WARN)
end

local function alive(v)
  return browsers[v.key] == v and api.nvim_buf_is_loaded(v.buf)
end

local function active(v)
  return alive(v) and api.nvim_get_current_buf() == v.buf
end

local function stop_watch(v)
  if v.watch_leave then
    api.nvim_del_autocmd(v.watch_leave)
    v.watch_leave = nil
  end
  if v.watching then
    v.watching:stop()
    v.watching:close()
    v.watching = nil
  end
end

local function cancel(v)
  v.ticket = nil
  if v.process then
    pcall(v.process.kill, v.process, "sigterm")
  end
  v.process, v.loading = nil, false
end

local function ready(v)
  return active(v)
    and (v.page.kind == "home" or v.page.result ~= nil)
    and not v.loading
    and not v.page.error
    and not v.writing
    and not v.preparing
end

local function changed()
  api.nvim_exec_autocmds("User", { pattern = "MimoriContextChanged", modeline = false })
end

-- Sidebars get display metadata only. Asking for a summary makes no request.
function M.summary()
  local v = browsers.panel or browsers[require("mimori.layout").new_key()]
  local item = v and v.page and v.page.item
  if not item or not alive(v) or vim.fn.bufwinid(v.buf) < 0 then
    return
  end
  local ci, color = view.checks(item)
  return {
    label = view.label(item),
    state = item.state,
    review = item.review,
    checks = ci,
    hl = color,
    stale = v.page.error ~= nil,
    watching = v.watching ~= nil,
  }
end

local function cursor(v, n)
  if not active(v) then
    return
  end
  if not n then
    for i = 1, api.nvim_buf_line_count(v.buf) do
      if v.rows[i] then
        n = i
        break
      end
    end
  end
  api.nvim_win_set_cursor(0, { math.min(n or 1, api.nvim_buf_line_count(v.buf)), 0 })
end

local function draw(v)
  if not alive(v) then
    return
  end
  view.draw(v)
  changed()
end

local function row(v)
  return v.rows[api.nvim_win_get_cursor(0)[1]] or {}
end

local function prompt(v, label, default, done)
  local page = v.page
  vim.ui.input({ prompt = label, default = default }, function(s)
    if active(v) and v.page == page and s and vim.trim(s) ~= "" then
      done(vim.trim(s))
    end
  end)
end

local function reference(ref)
  return { source = ref.source, target = ref.target, vault = ref.vault }
end

local function is_detail(q)
  return q.target or (not q.query and not q.list and (q.source == "github-pr" or q.source == "worktree"))
end

local function watch(v)
  if v.watching then
    stop_watch(v)
    return draw(v)
  end
  local item = v.page.item
  if not ready(v) or not item or item.source ~= "github-pr" or (item.state ~= "OPEN" and item.state ~= "DRAFT") then
    return warn("Open a GitHub PR before watching")
  end
  local timer = assert(vim.uv.new_timer())
  v.watching = timer
  -- Switching tabs can leave the buffer displayed in a hidden window
  -- without firing BufWinLeave. Stop before any later timer tick.
  v.watch_leave = api.nvim_create_autocmd("TabLeave", {
    once = true,
    callback = function()
      v.watch_leave = nil
      stop_watch(v)
      vim.schedule(function()
        draw(v)
      end)
    end,
  })
  local ms = math.max(15000, settings.watch_interval or 60000)
  timer:start(
    ms,
    ms,
    vim.schedule_wrap(function()
      if not alive(v) or v.watching ~= timer then
        return
      end
      if vim.fn.bufwinid(v.buf) < 0 then
        stop_watch(v)
        return
      end
      if not v.loading and not v.writing then
        refresh(v, true)
      end
    end)
  )
  draw(v)
end

refresh = function(v, background)
  local page = v.page
  if page.kind == "home" or v.loading or (page.result and (v.writing or v.preparing)) then
    return
  end
  local ticket = {}
  local anchor = page.query and page.query.graph and page.result and row(v).ref
  local sequence = page.kind == "evidence" and page.result and active(v) and row(v).sequence
  local focus = page.focus
  if page.kind == "work" and page.result and not focus and active(v) then
    local current = row(v)
    if type(current.work) == "table" then
      focus = { id = current.work.id, task = current.task and current.task.id }
    end
  end
  v.ticket, v.loading = ticket, true
  if not background then
    draw(v)
  end
  local function receive(result, err)
    if not alive(v) or v.page ~= page or v.ticket ~= ticket then
      return
    end
    v.ticket, v.loading, v.process = nil, false, nil
    local first = not page.result
    if not err and (page.kind == "work" or page.kind == "evidence") then
      if not vim.islist(result) then
        err = "Invalid Work list"
      elseif
        page.kind == "evidence"
        and (
          #result == 0
          or vim.iter(result):any(function(a)
            return type(a) ~= "table"
              or type(a.verification) ~= "table"
              or a.verification.task ~= page.task.id
              or type(a.verification.check) ~= "table"
          end)
        )
      then
        err = "Invalid verification history"
      else
        result = { items = result }
      end
    end
    local item
    if not err and page.query and page.query.graph then
      if not require("mimori.context.graph").valid(result, page.query.target) then
        err = "Invalid PR graph"
      end
    elseif not err and page.query and is_detail(page.query) then
      item = result.items[1]
      if #result.items ~= 1 or not item then
        err = "Missing detail"
      end
    end
    if err then
      page.error = (first and "" or "Refresh failed · ") .. err
      if v.watching then
        stop_watch(v)
        warn("Watch stopped: " .. err)
      end
    else
      if v.watching and item then
        local old = page.item
        if
          old.state ~= item.state
          or old.review ~= item.review
          or old.head ~= item.head
          or not vim.deep_equal(old.checks, item.checks)
          or not vim.deep_equal(old.comments, item.comments)
        then
          vim.notify(
            "Mimori: "
              .. view.label(item)
              .. " · "
              .. item.state
              .. " · "
              .. (view.checks(item) or item.review or "Updated")
          )
        end
        if item.state ~= "OPEN" and item.state ~= "DRAFT" then
          stop_watch(v)
        end
      end
      page.result, page.item, page.error = result, item, nil
      -- Pin a resolved branch or numeric shortcut to its canonical resource.
      -- Refreshing after another checkout cannot silently follow a different PR.
      if item then
        page.query = reference(item)
        if v.host.on_item then
          v.host.on_item(item)
        end
      end
    end
    draw(v)
    if not err and sequence then
      for i = 1, api.nvim_buf_line_count(v.buf) do
        if v.rows[i] and v.rows[i].sequence == sequence then
          return cursor(v, i)
        end
      end
      cursor(v, 1)
    elseif not err and page.kind == "work" and focus then
      page.focus = nil
      for i = 1, api.nvim_buf_line_count(v.buf) do
        local entry = v.rows[i]
        if entry and entry.work.id == focus.id and (not focus.task or entry.task and entry.task.id == focus.task) then
          return cursor(v, i)
        end
      end
      -- Don't move an action to a different Work record if this one vanished.
      cursor(v, 1)
    elseif not err and page.query and page.query.graph then
      local target = anchor and anchor.target or result.graph.focus
      local fallback
      for i = 1, api.nvim_buf_line_count(v.buf) do
        local ref = v.rows[i] and v.rows[i].ref
        if ref and ref.target == target then
          return cursor(v, i)
        end
        if ref and ref.target == result.graph.focus and not fallback then
          fallback = i
        end
      end
      cursor(v, fallback)
    elseif first and not err then
      cursor(v, item and 1 or nil)
    end
  end
  if page.kind == "log" then
    local source = page.source
    v.process = client.run(
      { "github", "logs", source.target, source.head, page.check.url },
      v.host.cwd,
      function(result, err)
        if not result or not result.log then
          return receive(nil, err or "Missing job log")
        end
        receive({ items = {}, log = result.log })
      end
    )
  elseif page.kind == "work" then
    local filter = page.session and { provider = page.session.profile, session = page.session.id }
      or { project = page.project }
    v.process = client.work("list", filter, receive)
  elseif page.kind == "evidence" then
    v.process = client.work("history", { id = page.id, task = page.task.id }, receive)
  else
    v.process = client.lookup(vim.tbl_extend("force", page.query, { cwd = v.host.cwd }), receive)
  end
end

navigate = function(v, page, back)
  if not active(v) then
    return
  end
  stop_watch(v)
  cancel(v)
  if not back and v.page then
    v.page.cursor = api.nvim_win_get_cursor(0)[1]
    table.insert(v.history, v.page)
    if #v.history > 20 then
      table.remove(v.history, 1)
    end
  end
  v.page = page
  if page.kind == "home" or page.result then
    draw(v)
    cursor(v, page.cursor)
  else
    refresh(v)
  end
end

local function search(v, source)
  if not source or source == "worktree" then
    return warn("Choose a service to search")
  end
  prompt(v, view.labels[source] .. " search: ", "", function(term)
    navigate(v, { query = { source = source, query = term } })
  end)
end

local function open(v)
  if not ready(v) then
    return
  end
  local r = row(v)
  if r.ref and r.ref.source == "delegation" then
    local page = v.page
    return require("mimori.agents").task(r.ref.target, v.host.session, function()
      return ready(v) and v.page == page
    end)
  elseif r.ref then
    navigate(v, { query = reference(r.ref) })
  elseif r.session then
    v.host.session(r.session)
  elseif r.query then
    if r.query.prompt then
      return search(v, r.query.source)
    end
    navigate(v, { query = r.query })
  elseif r.work == true then
    navigate(v, { kind = "work" })
  elseif type(r.work) == "table" then
    v.host.work(r.work.project)
  elseif v.page.item then
    local page, item = v.page, v.page.item
    require("mimori.context.open").target(item, r, v.host.cwd, function()
      return ready(v) and v.page == page and v.page.item == item
    end)
  end
end

-- Work writes never travel down the cancellable lookup path. A late
-- completion reports what happened, without replacing the current view.
local function write(v, action, fields, done)
  if v.writing then
    return warn("Work update pending")
  end
  local page = v.page
  v.writing = true
  client.work(action, fields, function(record, err)
    v.writing = nil
    if err then
      if fields["if-seq"] and alive(v) and v.page == page then
        page.error = "Check Work before retrying · refresh to see current results"
        draw(v)
      end
      return warn(err .. ". Check Work before retrying.")
    end
    for _, p in ipairs(v.history) do
      if p.kind == "work" then
        p.result = nil
      end
    end
    if active(v) and v.page == page and done then
      done(record)
    else
      vim.notify("Mimori: Updated " .. view.clean(record.title))
      if alive(v) and v.page.kind == "work" then
        cancel(v)
        refresh(v)
      end
    end
  end)
end

local function verify(v)
  local page, r, win = v.page, row(v), api.nvim_get_current_win()
  if page.kind == "evidence" and ready(v) then
    if not r.previous then
      return warn("Select the later of two failures under the same condition")
    end
    return v.host.add(require("mimori.verification").brief(r, "compare"))
  end
  if page.kind ~= "work" or not ready(v) or type(r.work) ~= "table" then
    return warn("Select a current Work record or task")
  end
  if r.work.status == "completed" then
    return warn("Resume completed work before editing")
  end
  require("mimori.verification").menu(r, {
    current = function()
      return ready(v) and v.page == page and api.nvim_get_current_win() == win and row(v) == r
    end,
    reviews = v.host.reviews,
    draft = v.host.add,
    save = function(action, fields)
      write(v, action, fields, function(record)
        page.focus = { id = r.work.id, task = fields.task or record.tasks[#record.tasks].id }
        refresh(v)
      end)
    end,
  })
end

local function create_work(v, done)
  local project = v.page.project
  prompt(v, "Project: ", project and project ~= "" and project or vim.fs.basename(v.host.cwd), function(project)
    prompt(v, "Work title: ", v.page.item and v.page.item.title or "", function(title)
      write(v, "start", { project = project, text = title }, done)
    end)
  end)
end

local function link(v, session, task)
  if not ready(v) then
    return
  end
  local page, origin = v.page, v.host
  local ref = session and v.host.ref or page.item
  if task then
    local child = origin.ref and require("mimori.status").find(origin.ref)
    if not child or not child.task_id or not child.parent or child.stale then
      return warn("Open context from a delegated conversation")
    end
    ref = {
      source = "delegation",
      target = table.concat({ child.ref.profile, child.parent.id, child.task_id }, "/"),
      title = child.title,
    }
  end
  if session and not v.host.ref then
    return warn("Open context from a saved conversation first")
  end
  if not ref then
    return warn("Open an item to attach it to Work")
  end
  local function current()
    return ready(v) and v.page == page and v.host == origin and (session or task or page.item == ref)
  end
  local function attach(w)
    if not current() then
      return
    end
    local fields = session and { provider = ref.profile, session = ref.id } or reference(ref)
    if not session then
      fields.title = ref.title
    end
    fields.id = w.id
    write(v, session and "link" or "attach", fields, function(saved)
      vim.notify("Mimori: Linked to " .. view.clean(saved.title))
      if page.kind == "work" then
        refresh(v)
      end
    end)
  end
  local selected = row(v).work
  if type(selected) == "table" and session and not page.session then
    return attach(selected)
  end
  client.work("list", {}, function(items, err)
    if not current() then
      return
    end
    if err or not vim.islist(items) then
      return warn(err or "Invalid Work list")
    end
    local choices = {}
    for _, w in ipairs(items) do
      if w.status ~= "completed" then
        table.insert(choices, w)
      end
    end
    table.insert(choices, {})
    vim.ui.select(choices, {
      prompt = "Attach to Work",
      format_item = function(w)
        return w.id and (w.project .. "  ·  " .. w.title .. "  ·  " .. w.id:sub(1, 8)) or "+ New work"
      end,
    }, function(w)
      if not w or not current() then
        return
      end
      if w.id then
        attach(w)
      else
        create_work(v, attach)
      end
    end)
  end)
end

local function detach(v)
  if not ready(v) then
    return
  end
  local r = row(v)
  if not r.ref or not r.work then
    return warn("Select an attached reference in Work")
  end
  local fields = reference(r.ref)
  fields.id = r.work.id
  if vim.fn.confirm("Detach " .. view.label(r.ref) .. " from " .. r.work.title .. "?", "&Detach\n&Cancel", 2) == 1 then
    write(v, "detach", fields, function()
      refresh(v)
    end)
  end
end

local function quote(v, visual)
  if not visual and ready(v) and row(v).verification then
    return v.host.add(require("mimori.verification").brief(row(v)))
  end
  local item = v.page.item or v.page.source
  if not ready(v) or not item then
    return warn("Open a current item first")
  end
  local excerpt
  if visual then
    excerpt = table.concat(vim.fn.getregion(vim.fn.getpos("v"), vim.fn.getpos("."), { type = vim.fn.mode() }), "\n")
    vim.cmd("normal! " .. vim.keycode("<Esc>"))
  else
    if v.page.kind == "log" then
      excerpt = v.page.check.name .. " · " .. v.page.check.status .. "\n" .. v.page.result.log
    end
    local c = row(v).comment
    if c then
      excerpt = (c.author or "") .. "  " .. (c.path or "") .. "\n" .. (c.body or "")
    end
  end
  local text = view.quote(item, excerpt)
  if #text > 65536 then
    return warn("Select a smaller excerpt. Draft retained.")
  end
  v.host.add(text)
end

local function can_publish(item)
  return item and (item.source == "github-pr" or item.source == "github-issue" or item.source == "worktree")
end

local function publish(v)
  local page, item = v.page, v.page.item
  if not ready(v) or not can_publish(item) then
    return warn("Open a GitHub item or worktree to publish")
  end
  stop_watch(v)
  local selected, check = row(v).comment, row(v).check
  require("mimori.context.github").start(v, selected, function()
    return ready(v) and v.page == page and v.page.item == item
  end, function(failure)
    -- The user can navigate during the write. Keep the outcome on the
    -- original page even if it has since moved into navigation history.
    if failure then
      page.error = "Verify the remote state before another write."
    else
      page.result, page.item = nil, nil
    end
    if alive(v) and v.page == page then
      if failure then
        draw(v)
      else
        refresh(v)
      end
    end
  end, check)
end

local function logs(v)
  local item, check = v.page.item, row(v).check
  if not ready(v) or not item or item.source ~= "github-pr" or not item.head or not check or not check.url then
    return warn("Select a failed GitHub Actions check")
  end
  navigate(v, { kind = "log", source = item, check = check })
end

local function install(v)
  local function bind(name, key, f, mode)
    v.host.bind(v.buf, name, key, f, mode)
  end
  bind("open", "<CR>", function()
    open(v)
  end)
  bind("close", "q", function()
    stop_watch(v)
    cancel(v)
    v.host.close()
  end)
  bind("back", "-", function()
    navigate(v, table.remove(v.history) or { kind = "home" }, true)
  end)
  bind("refresh", "r", function()
    refresh(v)
  end)
  bind("context_search", "s", function()
    local q = row(v).query or v.page.query
    search(v, q and q.source)
  end)
  bind("context_add", "a", function()
    quote(v, false)
  end)
  bind("context_add", "a", function()
    quote(v, true)
  end, "x")
  bind("context_attach_task", "gD", function()
    link(v, false, true)
  end)
  bind("context_attach", "l", function()
    link(v, false)
  end)
  bind("context_session", "L", function()
    link(v, true)
  end)
  bind("context_detach", "x", function()
    detach(v)
  end)
  bind("context_publish", "p", function()
    publish(v)
  end)
  bind("context_log", "gL", function()
    logs(v)
  end)
  bind("pr_guide", "gG", function()
    local item = v.page.item
    if not ready(v) or not item or item.source ~= "github-pr" or not item.head then
      return warn("Select a GitHub PR first")
    end
    local reader = require("mimori.reader")
    local valid = reader.origin()
    client.run({ "github", "guide", item.target, item.head }, v.host.cwd, function(guide, err)
      if not valid() or v.page.item ~= item then
        return
      end
      if err then
        return warn(err)
      end
      reader.show(
        table.concat({
          item.target,
          item.head,
          guide.Focus,
          guide.Summary,
          table.concat(guide.Sections or {}, "\n"),
          guide.Truncated and "Truncated" or "",
        }, "\n\n"),
        "Mimori · PR guide",
        false
      )
    end)
  end)
  bind("pr_graph", "gP", function()
    local ref = v.page.item or row(v).ref
    if not ready(v) or not ref or ref.source ~= "github-pr" then
      return warn("Select a GitHub PR first")
    end
    navigate(v, { query = { source = ref.source, target = ref.target, graph = true } })
  end)
  bind("context_watch", "w", function()
    watch(v)
  end)
  bind("context_work", "W", function()
    navigate(v, { kind = "work" })
  end)
  bind("work_verify", "gV", function()
    verify(v)
  end)
  bind("work_history", "gH", function()
    local r = row(v)
    if not ready(v) or v.page.kind ~= "work" or not r.verification then
      return warn("Select a task with a verification condition")
    end
    navigate(v, { kind = "evidence", id = r.work.id, task = r.task })
  end)
  bind("new", "n", function()
    if v.page.kind == "work" and not v.page.session then
      create_work(v, function()
        refresh(v)
      end)
    end
  end)
  v.hints = function()
    local hint = v.host.hint
    local h = hint("open", "<CR>", "open")
    if v.page.kind == "evidence" then
      h = hint("context_add", "a", "draft from record") .. hint("work_verify", "gV", "compare failures")
    elseif v.page.kind == "log" then
      h = hint("context_add", "a", "draft")
    elseif v.page.item then
      h = h .. hint("context_add", "a", "draft") .. hint("context_attach", "l", "link")
      if v.page.item.source ~= "worktree" then
        h = h .. hint("context_search", "s", "search")
      end
      if can_publish(v.page.item) then
        h = h .. hint("context_publish", "p", "publish")
      end
      if v.page.item.source == "github-pr" then
        h = h .. hint("pr_graph", "gP", "graph") .. hint("context_log", "gL", "log") .. hint("pr_guide", "gG", "guide")
        h = h .. hint("context_watch", "w", v.watching and "stop" or "watch")
      end
    elseif v.page.kind == "work" then
      h = h
        .. hint("work_verify", "gV", "verify")
        .. hint("work_history", "gH", "history")
        .. hint("context_add", "a", "draft check")
        .. (v.page.session and hint("context_work", "W", "all work") or hint("new", "n", "new"))
        .. hint("context_detach", "x", "detach")
    elseif v.page.query and v.page.query.source == "github-pr" then
      h = h .. hint("pr_graph", "gP", "graph") .. hint("context_search", "s", "search")
    else
      h = h .. hint("context_search", "s", "search")
    end
    if v.host.ref then
      h = h .. hint("context_session", "L", "link session")
    end
    if v.page.kind ~= "work" then
      h = h .. hint("context_work", "W", "work")
    end
    if v.page.kind ~= "home" then
      h = h .. hint("refresh", "r", "refresh") .. hint("back", "-", "back")
    end
    return vim.trim(h .. hint("close", "q", "close"))
  end
  api.nvim_create_autocmd({ "BufWinLeave", "BufWipeout" }, {
    buffer = v.buf,
    callback = function(ev)
      if ev.event == "BufWipeout" then
        stop_watch(v)
        cancel(v)
        if browsers[v.key] == v then
          browsers[v.key] = nil
        end
      else
        stop_watch(v)
        cancel(v)
      end
      vim.schedule(changed)
    end,
  })
  api.nvim_create_autocmd("BufWinEnter", {
    buffer = v.buf,
    callback = function()
      vim.schedule(function()
        if alive(v) and v.page then
          if v.page.kind ~= "home" and not v.page.result and not v.page.error and not v.loading then
            refresh(v)
          else
            draw(v)
          end
        end
      end)
    end,
  })
end

function M.open(host, request)
  if request and request.source and not view.labels[request.source] then
    return warn("Unknown context source")
  end
  local v = browsers[host.key]
  if v and not alive(v) then
    v = nil
  end
  if not v then
    v = { buf = host.buffer("context/" .. host.key, "mimori-context"), key = host.key, host = host }
    browsers[host.key] = v
    install(v)
  elseif not active(v) then
    v.host = host
  end
  v.history = {}
  host.show(v.buf)
  if request and request.prompt then
    navigate(v, { kind = "home" }, true)
    search(v, request.source)
  elseif request and request.source then
    navigate(v, { query = request }, true)
  elseif request and request.kind == "work" then
    navigate(v, request, true)
  else
    navigate(v, { kind = "home" }, true)
  end
end

function M.refresh()
  for _, v in pairs(browsers) do
    if active(v) then
      refresh(v)
      return true
    end
  end
  return false
end

function M.close()
  for _, v in pairs(browsers) do
    stop_watch(v)
    cancel(v)
  end
  browsers = {}
end

function M.setup(opts)
  settings = opts.context or {}
  client.setup(opts)
end

return M
