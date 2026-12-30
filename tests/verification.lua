-- Real Work CLI, private database, local Neovim. The only provider requests
-- permitted here are reads. Preparing evidence must never send a turn.
local api, fn = vim.api, vim.fn
vim.opt.runtimepath:prepend(arg[1] or ".")
local cli, root = assert(arg[2]), fn.tempname()
fn.mkdir(root, "p", 448)
local mimori = require("mimori")
local notes, choices, inputs = {}, {}, {}
local function work(...)
  local args = { cli, "work", ... }
  vim.list_extend(args, { "--state-dir", root })
  local r = vim.system(args, { text = true }):wait(5000)
  assert(r.code == 0, r.stderr)
  return vim.json.decode(r.stdout)
end
local function body()
  return table.concat(api.nvim_buf_get_lines(0, 0, -1, false), "\n")
end
local function key(s)
  vim.cmd.stopinsert()
  fn.feedkeys(vim.keycode(s), "xt")
end
local function expect(s)
  assert(
    vim.wait(3000, function()
      local text = body()
      return text:find(s, 1, true) and not text:find("Refreshing", 1, true) and not text:find("Loading…", 1, true)
    end, 10),
    s .. "\n" .. body() .. "\n" .. vim.inspect(notes)
  )
end
local function choose(s, ...)
  choices = type(s) == "table" and s or { s }
  inputs = { ... }
  key("gV")
  assert(#inputs == 0 and #choices == 0, vim.inspect({ inputs, choices, notes }))
end
local function find(s)
  for n, line in ipairs(api.nvim_buf_get_lines(0, 0, -1, false)) do
    if line:find(s, 1, true) then
      api.nvim_win_set_cursor(0, { n, 0 })
      return
    end
  end
  error(s .. "\n" .. body())
end
local function test()
  vim.notify = function(s)
    table.insert(notes, s)
  end
  fn["goda#register"] = function() end
  local thread = { ID = "A", Title = "Board", Status = "completed", Cwd = root, Native = "run", Reviews = true }
  require("mimori.client").request = function(p, q, done)
    assert(q.Op == "list", q.Op)
    done({ Threads = p.id == "codex" and { thread } or {}, ID = q.ID, Text = "Answer" })
  end
  local select = function(options, opts, cb)
    local name = assert(table.remove(choices, 1), opts.prompt)
    for _, opt in ipairs(options) do
      if vim.startswith(opts.format_item(opt), name) then
        return cb(opt)
      end
    end
    error("option missing: " .. name)
  end
  vim.ui.select = select
  vim.ui.input = function(opts, cb)
    cb(assert(table.remove(inputs, 1), opts.prompt))
  end
  local w = work("start", "--project", "demo", "--text", "Load sessions")
  work("link", "--id", w.id, "--provider", "codex", "--session", "A")
  local unrelated = work("start", "--project", "demo", "--text", "private other")
  work("link", "--id", unrelated.id, "--provider", "claude-code", "--session", "A")
  mimori.setup({ state_dir = root, notify = false, interval = 60000, context = { cli = cli } })
  vim.cmd("MimoriBoard")
  expect("demo")
  key("W")
  expect("Load sessions")
  assert(not body():find("private other", 1, true))
  choose({ "Add a task", "Measurement · at most" }, "初回描画", "ms", "300", "200")
  expect("≤ 200 ms")
  assert(api.nvim_get_current_line():find("初回描画", 1, true) and body():find("UNCHECKED"))
  choose("Record measurement", "220", "test runner", "trial 1")
  expect("300 ms → 220 ms")
  assert(body():find("FAIL"))
  choose("Record measurement", "210", "test runner", "/plan no execution")
  expect("2 failures")
  key("q")
  expect("Work 0/1")
  assert(body():find("1 failed", 1, true) and body():find("1 repeat", 1, true), body())
  assert(not body():find("test runner", 1, true) and not body():find("初回描画", 1, true))
  local items, view = require("mimori.board.items"), require("mimori.board.view")
  local records = work("list", "--board")
  local extra = {
    project = "second",
    sessions = records[1].sessions,
    references = {},
    verification = { total = 2, passed = 1, failed = 0, repeated = 0 },
  }
  local data =
    { snapshot = require("mimori.status").snapshot(), links = items.index({ records[1], extra }), checks = {} }
  for _, width in ipairs({ 32, 40, 65, 66, 105, 140 }) do
    local p = view.draw(data, width, os.time(), {})
    local lines = table.concat(p.lines, "\n")
    assert(lines:find("Work 1/3", 1, true) and lines:find("1 repeat", 1, true), lines)
    if width >= 66 then
      assert(lines:find("1 unchecked", 1, true), lines)
    end
    for _, line in ipairs(p.lines) do
      assert(fn.strdisplaywidth(line) <= width, line)
    end
  end
  data.stale = true
  assert(not table.concat(view.draw(data, 140, os.time(), {}).lines, "\n"):find("Work 1/3", 1, true))
  key("W")
  expect("2 failures")
  find("初回描画")
  key("a")
  assert(vim.bo.filetype == "mimori-input" and body():find("regression test", 1, true), body())
  assert(not body():find("trial 1", 1, true), "a included an unselected record")
  assert(body():find("> /plan no execution", 1, true) and not next(require("mimori.composer").commands(0)))
  key("q")
  key("W")
  expect("2 failures")
  find("初回描画")
  choose("Draft independent review")
  assert(vim.bo.filetype == "mimori-input" and body():find("separate read-only reviewer", 1, true), body())
  assert(body():find("Check this acceptance condition", 1, true), "original draft overwritten")
  key("q")
  key("W")
  expect("2 failures")
  find("初回描画")
  -- An asynchronous picker must not target a replacement selection.
  local late
  vim.ui.select = function(items, _, cb)
    late = function()
      cb(items[1])
    end
  end
  key("gV")
  find("Load sessions")
  late()
  vim.ui.select = select
  find("初回描画")
  work("report", "--id", w.id, "--text", "edited outside the UI")
  choose("Record measurement", "190", "tester", "stale pass")
  expect("Check Work before retrying")
  assert(work("list", "--provider", "codex", "--session", "A")[1].checks["1"].attempts == 2)
  key("r")
  expect("2 failures")
  find("初回描画")
  choose("Record measurement", "200", "operator", "inclusive threshold")
  expect("PASS")
  assert(body():find("[ ] 1", 1, true))
  choose("Mark this task done")
  expect("[x] 1")
  choose("Record unchecked", "operator", "new revision")
  expect("new revision")
  assert(body():find("[ ] 1", 1, true) and body():find("UNCHECKED"))
  choose({ "Change condition", "Pass or fail" }, "カーソルを維持")
  expect("カーソルを維持")
  assert(not body():find("2 failures", 1, true))
  choose("Record failure", "QA", "lost selection")
  expect("lost selection")
  choose("Record pass", "QA", "replayed on 100 threads")
  expect("replayed on 100 threads")
  key("gH")
  expect("Verification history")
  expect("trial 1")
  assert(body():find("300 ms → 220 ms", 1, true) and body():find("≤ 200 ms", 1, true), body())
  assert(not body():find("edited outside", 1, true))
  assert(body():find("replayed on 100 threads") < body():find("trial 1"))
  -- The first failure under the revised condition has no partner. Never
  -- pair it with an earlier condition on the very same task.
  find("lost selection")
  key("gV")
  assert(notes[#notes]:find("two failures", 1, true), vim.inspect(notes))
  find("trial 1")
  key("r")
  expect("trial 1")
  assert(api.nvim_get_current_line():find("220 ms", 1, true), api.nvim_get_current_line())
  key("-")
  expect("カーソルを維持")
  key("q")
  vim.cmd("MimoriBoard")
  expect("Work 1/1 · passed")
  assert(not body():find("1 repeat", 1, true))
  key("W")
  expect("カーソルを維持")
  find("初回描画")
  key("gH")
  expect("Verification history")
  find("/plan no execution")
  key("gV")
  assert(vim.bo.filetype == "mimori-input", body())
  local pair = assert(body():match("Compare these two failures.*"), body())
  assert(pair:find("trial 1", 1, true) < pair:find("/plan no execution", 1, true))
  assert(pair:find("220 ms", 1, true) and pair:find("210 ms", 1, true))
  assert(not pair:find("lost selection") and not pair:find("inclusive threshold"))
  assert(not next(require("mimori.composer").commands(0)))
  key("q")
  key("W")
  expect("カーソルを維持")
  find("初回描画")
  choose("Mark this task done")
  expect("[x] 1")
  work("complete", "--id", w.id)
  key("r")
  expect("No unfinished work linked")
  assert(api.nvim_win_get_cursor(0)[1] == 1)
  assert(vim.v.errmsg == "", vim.v.errmsg)
end
local ok, err = xpcall(test, debug.traceback)
fn.delete(root, "rf")
assert(ok, err)
print("Work verification, measurements, repeated failures, stale edits and review drafts passed")
