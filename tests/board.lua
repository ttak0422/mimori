-- Real CLI and private Work DB. No provider, external credentials or network.
local api, fn = vim.api, vim.fn
vim.opt.runtimepath:prepend(arg[1] or ".")
local cli = assert(arg[2], "pass path to mimori")
local mimori, status = require("mimori"), require("mimori.status")
local context = require("mimori.context.client")
local root, now = fn.tempname(), os.time()
fn.mkdir(root, "p", 448)
local function work(...)
  local args = { cli, "work", ... }
  vim.list_extend(args, { "--state-dir", root })
  local r = vim.system(args, { text = true }):wait(5000)
  assert(r.code == 0, r.stderr)
  return vim.json.decode(r.stdout)
end
local function text()
  return table.concat(api.nvim_buf_get_lines(0, 0, -1, false), "\n")
end
local function key(s)
  api.nvim_feedkeys(vim.keycode(s), "xt", false)
end
local function await(s)
  assert(
    vim.wait(3000, function()
      return text():find(s, 1, true)
    end, 10),
    s .. "\n" .. text()
  )
end
local function cursor()
  return api.nvim_get_current_line()
end
local function select_line(s)
  for i, line in ipairs(api.nvim_buf_get_lines(0, 0, -1, false)) do
    if line:find(s, 1, true) then
      api.nvim_win_set_cursor(0, { i, 0 })
      return
    end
  end
  error(s .. "\n" .. text())
end

local calls, notices, offline = {}, {}, {}
local slow = true
vim.notify = function(s)
  table.insert(notices, s)
end
fn["goda#register"] = function() end
local main = {
  ID = "same",
  Title = "設定を移行する",
  Status = "completed",
  Result = "turn1",
  Unread = true,
  ReviewChild = "review",
  ReviewState = "waiting",
  Updated = (now - 60) * 1000,
  Cwd = root,
}
local child = {
  ID = "review",
  ParentID = "same",
  ReviewID = "receipt",
  ReviewState = "waiting",
  Run = "turn2",
  Title = "Read-only review",
  Status = "waiting",
  Questions = 1,
  Native = "private-handle",
  Cwd = root,
}
local done = {
  ID = "same",
  Title = "Branch B",
  Cwd = root,
  ActualModel = "resolved",
  Status = "completed",
  Unread = true,
  Result = "turnB",
  Updated = (now - 7200) * 1000,
}
local running = { ID = "run", Cwd = root, Title = "Review CI", Run = "live", Status = "running", Queued = 2 }
local idle = { ID = "idle", Title = "ログを整理", Cwd = root, Status = "completed" }
local rows = {
  codex = { main, child, running, idle, { ID = "hidden", Title = "archived", Archived = true, Status = "completed" } },
  ["claude-code"] = { done },
}
require("mimori.client").request = function(p, q, cb)
  table.insert(calls, { profile = p.id, q = q })
  if offline[p.id] then
    return cb({ Error = "private-error" })
  end
  if q.Op == "read" then
    assert(p.id == "claude-code" and q.ID == "same" and q.Run == "turnB")
    done.Unread = false
  elseif q.Op == "archive" then
    assert(p.id == "codex" and q.ID == "idle" and q.Value)
    idle.Archived = true
  else
    assert(q.Op == "list", q.Op)
  end
  if p.id == "codex" and slow == true then
    slow = function()
      slow = nil
      cb({ Threads = rows[p.id] })
    end
    return
  end
  cb({ Threads = rows[p.id] or {}, ID = q.ID, Text = "private-body" })
end

local pr = "https://github.com/owner/store/pull/76"
local function check_settled()
  local recent = {}
  for i = 1, 7 do
    recent[i] = {
      ID = "settled" .. i,
      Title = "Finished " .. i,
      Cwd = root,
      Status = "completed",
      Settled = true,
      SettledAt = (now - i * 60) * 1000,
      Updated = (now - (10 - i) * 3600) * 1000,
      Pinned = i == 7,
      Unread = i == 1,
    }
  end
  -- Older snapshots have no settle time. Pins and unread replies do not
  -- displace the conversations most recently marked settled.
  recent[3].SettledAt, recent[3].Updated = nil, recent[3].SettledAt
  rows.codex = {
    running,
    { ID = "old", Title = "Archived", Settled = true, Archived = true },
    { ID = "later", Title = "Sleeping", Settled = true, Snoozed = true },
    { ID = "ask", Title = "Follow up", Settled = true, Status = "failed" },
  }
  rows["claude-code"] = recent
  status.refresh()
  local body = text()
  assert(body:find("NEEDS YOU  1") and body:find("WORKING  1") < body:find("SETTLED  7"), body)
  assert(not body:find("Archived") and not body:find("Sleeping") and not body:find("DONE · UNSEEN"), body)
  assert(not body:find("Finished 6") and not body:find("Finished 7"), body)
  assert(#status.rows(status.snapshot()) == 2)
  select_line("Review CI")
  key(">")
  assert(cursor():find("1m"), cursor())
  for i = 1, 5 do
    assert(cursor():find("Finished " .. i), cursor())
    key("j")
  end
  assert(cursor():find("Show 2 more") and fn.line(".") == fn.line("$"))
  local requests = #calls
  key("a")
  key("o")
  key("<CR>")
  assert(#calls == requests and cursor():find("Finished 6") and text():find("Show less"), text())
  key("<CR>")
  assert(vim.b.mimori_thread == "claude-code/settled6")
  key("B")
  assert(cursor():find("Finished 6"), cursor())
  key("2j")
  assert(cursor():find("Show less"), cursor())
  key("<CR>")
  assert(cursor():find("Show 2 more") and not text():find("Finished 6"))
  recent[1].Settled, recent[1].SettledAt = false, nil
  status.refresh()
  assert(cursor():find("Show 1 more") and text():find("DONE · UNSEEN  1"), text())
  recent[2].Archived = true
  status.refresh()
  assert(text():find("SETTLED  5") and not text():find("Show ") and fn.line(".") == 1, text())
  key("gW")
  assert(not text():find("SETTLED"))
  key("gW")
  assert(text():find("SETTLED  5") and text():find("Conversations"))
  key("gW")
end

local function check()
  vim.o.columns, vim.o.lines = 148, 38
  mimori.setup({
    state_dir = root,
    interval = 60000,
    notify = false,
    context = { cli = cli },
    keys = { stop = false, board_next_group = ">", board_prev_group = "<" },
  })
  vim.cmd("MimoriBoard")
  local board = api.nvim_get_current_buf()
  assert(text():find("Branch B", 1, true) and not cursor():find("Branch B", 1, true))
  slow()
  assert(vim.bo.filetype == "mimori-board" and not vim.bo.modifiable and not vim.wo.wrap and vim.wo.cursorline)
  assert(not vim.uv.fs_stat(root .. "/work.db") and fn.maparg("x", "n") == "")
  assert(fn.maparg("]", "n") == "" and fn.maparg(">", "n") ~= "")
  assert(not text():find("archived") and not text():find("private"))
  for _, r in ipairs(calls) do
    assert(r.q.Op == "list" and r.q.ID == nil, "board fetched a transcript")
  end
  for _, needle in ipairs({
    "NEEDS YOU  1",
    "DONE · UNSEEN  1",
    "WAITING  1",
    "WORKING  1",
    "IDLE  1",
    "↳ Review · 設定",
    "Reviewer needs input",
    "resolved",
    "2h",
    "+2 queued",
  }) do
    assert(text():find(needle, 1, true), needle .. "\n" .. text())
  end
  assert(cursor():find("1 question", 1, true), cursor())
  key("j")
  assert(cursor():find("Branch B", 1, true))
  key(">")
  assert(cursor():find("Reviewer needs input", 1, true))
  key("<lt>")
  assert(cursor():find("Branch B", 1, true))
  key("<Up>")
  assert(cursor():find("question", 1, true))
  key("<Down>")
  key("<CR>")
  assert(vim.b.mimori_thread == "claude-code/same" and done.Unread)
  key("B")
  assert(api.nvim_get_current_buf() == board and cursor():find("Branch B", 1, true))
  key("m")
  assert(main.Unread and not done.Unread and not text():find("DONE · UNSEEN", 1, true))
  assert(cursor():find("Branch B", 1, true), cursor())
  key("?")
  assert(text():find("check PR", 1, true) and cursor():find("Branch B", 1, true))
  key("?")
  key("k")
  assert(cursor():find("Review CI", 1, true))
  running.Status, running.Approvals = "waiting", 2
  status.refresh()
  assert(cursor():find("2 approvals", 1, true), cursor())
  running.Status, running.Approvals = "running", 0
  status.refresh()
  assert(cursor():find("Review CI", 1, true), cursor())
  vim.cmd("MimoriBoard")
  assert(api.nvim_get_current_buf() == board and #api.nvim_list_tabpages() == 2)

  local w = work("start", "--project", "orders", "--text", "private-work")
  work("link", "--id", w.id, "--provider", "codex", "--session", "idle")
  work("attach", "--id", w.id, "--source", "github-pr", "--target", pr)
  work("attach", "--id", w.id, "--source", "linear", "--target", "https://linear.app/demo/issue/OPS-12/ticket")
  work("block", "--id", w.id, "--text", "Waiting for Aya")
  local lookup, calls_to_pr = context.lookup, {}
  context.lookup = function(query, cb)
    local job = { query = query, cb = cb }
    function job:kill()
      self.cancelled = true
    end
    table.insert(calls_to_pr, job)
    return job
  end
  key("r")
  await("Waiting for Aya")
  assert(cursor():find("Review CI", 1, true))
  assert(text():find("WAITING  2", 1, true) and text():find("store#76", 1, true) and text():find("OPS-12", 1, true))
  assert(not text():find("private") and #calls_to_pr == 0)
  select_line("orders")
  key("gP")
  local request = table.remove(calls_to_pr)
  assert(request.query.graph and request.query.target == pr)
  request.cb({
    graph = { repository = "owner/store", default = "trunk", focus = pr },
    items = {
      {
        source = "github-pr",
        title = "Protocol",
        target = pr,
        key = "#76",
        branch = "update",
        state = "OPEN",
        pull = { base = "trunk", authored = true },
      },
    },
  })
  assert(cursor():find("● #76", 1, true) and text():find("PR graph", 1, true), text())
  key("q")
  assert(api.nvim_get_current_buf() == board and cursor():find("orders", 1, true))
  key("c")
  local first = assert(calls_to_pr[1])
  assert(first.query.summary and first.query.target == pr and first.query.cwd == root)
  key("c")
  local second = assert(calls_to_pr[2])
  assert(first.cancelled)
  local item = {
    source = "github-pr",
    title = "private-title",
    target = pr,
    state = "OPEN",
    review = "APPROVED",
    checks = { { status = "SUCCESS" }, { status = "SUCCESS" } },
  }
  -- GitHub may return a differently capitalized version of the same owner/repo.
  local canonical = "https://github.com/Owner/Store/pull/76"
  second.cb({ items = { vim.tbl_extend("force", item, { target = canonical }) } })
  first.cb(nil, "late")
  assert(text():find("CI 2/2", 1, true) and not text():find("private"))
  key("c")
  calls_to_pr[3].cb(nil, "unavailable")
  assert(text():find("stale CI 2/2", 1, true), text())
  key("c")
  calls_to_pr[4].cb({ items = { vim.tbl_extend("force", item, { target = pr .. "3" }) } })
  assert(text():find("stale CI 2/2", 1, true))
  local pick
  vim.ui.select = function(links, opts, cb)
    assert(#links == 2 and opts.format_item(links[1]):find("store#76", 1, true))
    pick = function()
      cb(links[1])
    end
  end
  key("o")
  key("j")
  pick()
  assert(#calls_to_pr == 4 and api.nvim_get_current_buf() == board)
  select_line("orders")
  key("o")
  pick()
  assert(vim.bo.filetype == "mimori-context" and calls_to_pr[5].query.target == pr and not calls_to_pr[5].query.summary)
  item.checks, item.review = { { name = "test", status = "FAILURE" } }, "CHANGES_REQUESTED"
  calls_to_pr[5].cb({ items = { item } })
  key("q")
  assert(
    api.nvim_get_current_buf() == board and text():find("CI 1 failed", 1, true) and not text():find("private"),
    text()
  )

  local read, reply = context.work
  context.work = function(action, fields, cb)
    assert(action == "list" and fields.board == "true")
    reply = cb
  end
  key("r")
  reply(nil, "private work error")
  assert(text():find("stale links", 1, true) and text():find("store#76", 1, true))
  assert(not text():find("Waiting for Aya", 1, true))
  key("c")
  assert(#calls_to_pr == 5)
  local alt = "https://github.com/owner/a-very-long-repository-name-for-this-stack/pull/12345"
  local session = { provider = "codex", id = "idle" }
  local records = {}
  for _, vault in ipairs({ "/a", "/b" }) do
    table.insert(records, {
      project = "orders",
      sessions = { session },
      references = {
        { source = "github-pr", target = pr },
        { source = "github-pr", target = alt },
        { source = "track", target = "99", vault = vault },
      },
    })
  end
  key("r")
  reply(records)
  vim.ui.select = function(links, opts, cb)
    if #links == 4 then
      assert(opts.format_item(links[3]) ~= opts.format_item(links[4]))
    else
      assert(#links == 2 and links[2].target == alt)
      cb(links[2])
    end
  end
  key("o")
  key("c")
  local latest = table.remove(calls_to_pr)
  assert(latest.query.target == alt)
  latest.cb({ items = { vim.tbl_extend("force", item, { target = alt }) } })
  assert(cursor():find("#12345 CI 1 failed", 1, true), cursor())
  assert(text():find("#12345 changes requested · store#76", 1, true), text())
  local view = require("mimori.board.view")
  local fixture = {
    snapshot = status.snapshot(),
    links = require("mimori.board.items").index(records),
    checks = { [alt] = vim.tbl_extend("force", view.checks(item), { order = 1 }) },
  }
  for _, width in ipairs({ 32, 40, 65, 66, 104, 105, 140 }) do
    local page = view.draw(fixture, width, now, {})
    local lines = table.concat(page.lines, "\n")
    assert(lines:find("#12345 CI 1 failed", 1, true) and lines:find("#12345 changes requested", 1, true), lines)
    for _, line in ipairs(page.lines) do
      assert(fn.strdisplaywidth(line) <= width, line)
    end
  end
  context.work = read
  key("r")
  await("Waiting for Aya")
  key("c")
  key("<BS>")
  assert(vim.bo.filetype == "mimori-list")
  assert(calls_to_pr[6].cancelled)
  calls_to_pr[6].cb({ items = { item } })
  assert(vim.bo.filetype == "mimori-list")
  context.lookup = lookup
  work("complete", "--id", w.id)
  key("B")
  assert(vim.wait(2000, function()
    return not text():find("store#76", 1, true)
  end))
  select_line("ログ")
  offline.codex = true
  status.refresh()
  assert(text():find("OFFLINE", 1, true) and not text():find("private"))
  local count = #calls
  key("a")
  assert(#calls == count and not idle.Archived)
  offline.codex = false
  status.refresh()
  assert(cursor():find("ログ", 1, true), cursor())
  key("a")
  assert(idle.Archived and not text():find("ログ", 1, true))
  count = #calls
  key("a")
  assert(#calls == count, "archive selected the replacement row")
  -- The board may open a local terminal. This is distinct from a provider
  -- process and a different thread in the same directory owns another job.
  vim.o.shell = fn.exepath("sh")
  select_line("Review CI")
  key("T")
  local job = vim.b.terminal_job_id
  assert(job and vim.bo.buftype == "terminal")
  vim.cmd.stopinsert()
  key("q")
  assert(api.nvim_get_current_buf() == board)
  key("r")
  assert(cursor():find("1 shell", 1, true), cursor())
  key("T")
  assert(vim.b.terminal_job_id == job)
  vim.cmd.stopinsert()
  key("q")
  api.nvim_chan_send(job, "exit\n")
  fn.jobwait({ job }, 1500)
  key("r")
  assert(not text():find("1 shell", 1, true))
  check_settled()
  key("q")
  assert(vim.bo.filetype ~= "mimori-board")
  assert(vim.v.errmsg == "", vim.v.errmsg)
end
local ok, err = xpcall(check, debug.traceback)
fn.delete(root, "rf")
assert(ok, err)
print("Board follows profile/thread, unread results, live Work links and scoped PR checks")
