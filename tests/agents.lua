-- Exercise the real board, queue and reader with a virtual second editor.
vim.opt.runtimepath:prepend(arg[1] or ".")
local api, fn = vim.api, vim.fn
local mimori, status, reader = require("mimori"), require("mimori.status"), require("mimori.reader")
local answer = {
  Status = "completed",
  MessageID = "one",
  Answer = "## 完了",
  MessageRole = "assistant",
  ContentType = "text/markdown",
  Final = true,
}
assert(reader.complete(answer))
for _, bad in ipairs({
  { MessageRole = "tool" },
  { ContentType = "text/html" },
  { Final = false },
  { MessageID = "" },
  { Partial = true },
  { Status = "running" },
}) do
  assert(not reader.complete(vim.tbl_extend("force", answer, bad)))
end
local root = fn.tempname()
fn.mkdir(root, "p", 448)
fn["goda#register"] = function() end
local now = os.time() * 1000
local rows, queues, asked, notify, shows = {}, {}, 0, {}, 0
local function text()
  return table.concat(api.nvim_buf_get_lines(0, 0, -1, false), "\n")
end
local function key(s)
  api.nvim_feedkeys(vim.keycode(s), "xt", false)
end
local function current()
  return vim.b.mimori_thread
end
local parent = {
  ID = "main",
  Title = "親の会話",
  Cwd = root,
  Status = "completed",
  Result = "first",
  PendingChildren = 1,
  ActiveChildren = 50,
  UnreadReports = 3,
  UnknownChildren = 1,
  Updated = now,
}
table.insert(rows, parent)
for i = 1, 50 do
  table.insert(rows, {
    ID = "child" .. i,
    Title = "処理中の依頼" .. i,
    TaskID = "task" .. i,
    ParentID = "main",
    Cwd = root,
    Role = "implementation",
    Run = "run" .. i,
    Driver = "claude-code",
    Status = i == 49 and "waiting" or "running",
    Questions = i == 49 and 1 or 0,
    Updated = now - i,
  })
  table.insert(
    rows,
    { ID = "ordinary" .. i, Title = "一般" .. i, Cwd = root, Status = "completed", Updated = now - i * 100 }
  )
end
local cmds = {}
local function mock(profile, q, done)
  local foreign = profile.id ~= "codex"
  if q.Op == "thread" then
    table.insert(cmds, q)
    if q.Action == "result" then
      return done({
        Protocol = 2,
        Records = {
          {
            ID = q.Run,
            MessageID = "msg",
            Status = "completed",
            Answer = "## 日本語\n\n```go\nfmt.Println(22)\n```",
            Input = "not part of answer",
          },
        },
      })
    elseif q.Action == "artifact" then
      return done({ Protocol = 2, Figures = { { ID = "fig", Run = "first", Title = "推移" } } })
    end
    return done({ Protocol = 2 })
  end
  assert(q.Op == "list", q.Op)
  if q.ID then
    asked = asked + 1
  end
  done({
    Threads = foreign and {} or rows,
    ID = q.ID,
    Text = q.ID and "会話\nテキスト" or nil,
    Figures = q.ID and { { Run = "first", Title = "推移", ID = "fig" } } or nil,
    Queue = q.ID and queues or nil,
    QueueVersions = { q1 = "v1", q2 = "v2" },
  })
end
require("mimori.client").request = mock
vim.notify = function(s)
  table.insert(notify, s)
end
api.nvim_create_user_command("NagiMarkdown", function()
  shows = shows + 1
end, {})
local function check()
  vim.o.columns = 32
  vim.o.lines = 26
  mimori.setup({ state_dir = root, notify = false, interval = 60000, context = { cli = arg[2] } })
  local home = api.nvim_get_current_win()
  local src = api.nvim_get_current_buf()
  vim.wo[home].number = true
  api.nvim_buf_set_lines(src, 0, -1, false, { "unrelated", "keep me" })
  api.nvim_win_set_cursor(home, { 2, 2 })
  local split = api.nvim_open_win(src, false, { split = "below", win = home })
  local before = #api.nvim_list_wins()
  local mounted = mimori.dashboard.mount(split)
  assert(api.nvim_get_current_win() == home and #api.nvim_list_wins() == before)
  assert(api.nvim_win_get_buf(split) == mounted.buf and vim.bo[mounted.buf].filetype == "mimori-board")
  assert(#api.nvim_buf_get_extmarks(mounted.buf, api.nvim_get_namespaces()["mimori-board"], 0, -1, {}) > 0)
  mounted.refresh()
  mounted.unmount()
  assert(api.nvim_win_get_buf(split) == src and api.nvim_get_current_win() == home)
  local scratch = api.nvim_create_buf(false, true)
  vim.bo[scratch].bufhidden = "wipe"
  api.nvim_buf_set_lines(scratch, 0, -1, false, { "component host", "draft" })
  api.nvim_win_set_buf(split, scratch)
  api.nvim_win_set_cursor(split, { 2, 1 })
  vim.wo[split].winbar = "Host bar"
  local temporary = mimori.dashboard.mount(split)
  assert(temporary == mimori.dashboard.mount(split))
  assert(api.nvim_buf_is_loaded(scratch) and vim.bo[scratch].bufhidden == "wipe")
  temporary.unmount()
  temporary.unmount()
  assert(
    api.nvim_win_get_buf(split) == scratch
      and api.nvim_win_get_cursor(split)[1] == 2
      and vim.wo[split].winbar == "Host bar"
  )
  vim.wo[split].winfixbuf = true
  assert(not pcall(mimori.dashboard.mount, split) and api.nvim_win_get_buf(split) == scratch)
  vim.wo[split].winfixbuf = false
  local swapped = mimori.dashboard.mount(split)
  api.nvim_win_set_buf(split, src)
  swapped.unmount()
  assert(api.nvim_win_get_buf(split) == src and api.nvim_get_current_win() == home)
  api.nvim_win_close(split, true)
  vim.cmd("MimoriDashboard!")
  key("q")
  assert(api.nvim_get_current_buf() == src and vim.wo[home].number and text() == "unrelated\nkeep me")
  assert(api.nvim_win_get_cursor(home)[1] == 2)
  vim.cmd("MimoriBoard")
  assert(asked == 0, "listing requested a transcript")
  local groups = require("mimori.board.items").group(status.snapshot(), {}, false)
  local n = 0
  for _, g in ipairs(groups) do
    n = n + #g.rows
  end
  assert(n == 51 and #groups[1].rows == 1 and groups[1].rows[1].thread.ref.id == "main", n)
  assert(not text():find("処理中の依頼", 1, true))
  assert(fn.maparg("gC", "n") ~= "")
  local limited = rows[3]
  limited.Status, limited.Instance, limited.Driver, limited.RetryAt = "failed", "team", "claude-code", now + 60000
  status.refresh()
  assert(text():find("Retry at", 1, true), text())
  local row = status.find({ profile = "codex", id = limited.ID })
  local before_confirm, before_select = fn.confirm, vim.ui.select
  vim.ui.select = function(items, _, cb)
    assert(items[1].mode == "resume-provider")
    cb(items[1])
  end
  fn.confirm = function(prompt)
    assert(prompt:find("team", 1, true))
    return 1
  end
  require("mimori.agents").organize(row)
  local sent = cmds[#cmds]
  assert(
    sent.Action == "resume-provider"
      and sent.Instance == "team"
      and sent.Target == "claude-code"
      and sent.Until == limited.RetryAt
  )
  fn.confirm, vim.ui.select = before_confirm, before_select
  limited.Status, limited.Instance, limited.Driver, limited.RetryAt = "completed", nil, nil, nil
  status.refresh()
  for _, width in ipairs({ 32, 40 }) do
    vim.o.columns = width
    status.refresh()
    assert(api.nvim_get_current_line():find("request", 1, true), api.nvim_get_current_line())
    vim.ui.select = function(items, _, choose)
      assert(#items == 50 and items[1].ref.id == "child49" and items[1].request)
      choose(items[1])
    end
    key("gC")
    assert(current() == "codex/child49", vim.inspect(current()))
    key("B")
    assert(vim.bo.filetype == "mimori-board")
  end
  key("<CR>")
  assert(current() == "codex/main" and text():find("推移", 1, true), text())
  local w, b = api.nvim_get_current_win(), api.nvim_get_current_buf()
  local start = api.nvim_win_get_cursor(w)
  key("gA")
  assert(vim.bo.filetype == "markdown" and vim.bo.readonly and not vim.bo.modifiable and not vim.bo.swapfile)
  assert(text():find("fmt.Println", 1, true) and not text():find("not part", 1, true) and shows == 1)
  key("q")
  assert(
    api.nvim_get_current_buf() == b
      and api.nvim_get_current_win() == w
      and vim.deep_equal(api.nvim_win_get_cursor(w), start)
  )
  vim.cmd("1,2MimoriMarkdown")
  assert(text() == table.concat(api.nvim_buf_get_lines(b, 0, 2, false), "\n") and shows == 2)
  key("q")
  reader.show("![remote](https://example.invalid)\n![local](secret)", "Unsafe", true)
  assert(shows == 2 and text():find("![local]", 1, true))
  key("q")
  local opened = false
  require("mimori.context.client").figure = function(ref, f)
    assert(ref.id == "main" and f.ID == "fig")
    opened = true
  end
  vim.ui.select = function(items, _, choose)
    choose(items[1])
  end
  key("gF")
  assert(opened and api.nvim_get_current_buf() == b)
  queues = { { ID = "q1", Prompt = "一つ目", Payload = "protected file" }, { ID = "q2", Prompt = "二番目" } }
  local function select_action(op)
    vim.ui.select = function(items, _, choose)
      for _, item in ipairs(items) do
        if item.op == op then
          return choose(item)
        end
      end
      error("No " .. op)
    end
    require("mimori.queue").open({ profile = "codex", id = "main" }, function()
      return false
    end, function()
      error("lost payload")
    end)
  end
  select_action("resume-queue")
  assert(cmds[#cmds].Expected == "v1" and cmds[#cmds].Decision == "q1")
  select_action("queue-edit")
  assert(text() == "一つ目")
  api.nvim_buf_set_lines(0, 0, -1, false, { "編集", "二行目" })
  key("<C-s>")
  assert(cmds[#cmds].Prompt == "編集\n二行目" and cmds[#cmds].Expected == "v1" and api.nvim_get_current_buf() == b)
  select_action("queue-move")
  assert(cmds[#cmds].Expected == "v1" and cmds[#cmds].Before == "")
  key("i")
  api.nvim_buf_set_lines(0, 0, -1, false, { "草稿" })
  status.refresh()
  assert(text() == "草稿" and not vim.bo.readonly)
end
local ok, err = xpcall(check, debug.traceback)
fn.delete(root, "rf")
if not ok then
  error(err .. " " .. vim.inspect(notify))
end
print("mimori agents ok")
vim.cmd("qa!")
