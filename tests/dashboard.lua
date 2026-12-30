-- Native window host and a disposable coordinator. No WebView, provider,
-- browser, network account, plugin or pre-existing project is involved.
vim.opt.runtimepath:prepend(arg[1] or ".")
local api, fn = vim.api, vim.fn
local cli = assert(arg[2])
local root = fn.tempname()
local function run(args, input)
  local argv = vim.list_extend({ cli }, args)
  vim.list_extend(argv, { "--state-dir", root })
  local result = vim.system(argv, { text = true, stdin = input and vim.json.encode(input) or nil }):wait(5000)
  assert(result.code == 0, result.stderr)
  return vim.json.decode(result.stdout)
end
fn["goda#register"] = function() end
local calls = {}
require("mimori.client").request = function(_, q, cb)
  assert(q.Op == "list" and not q.ID, "read a conversation body")
  cb({ Threads = {} })
end
local function text()
  return table.concat(api.nvim_buf_get_lines(0, 0, -1, false), "\n")
end
local function key(s)
  api.nvim_feedkeys(vim.keycode(s), "xt", false)
end
local function await(s)
  assert(
    vim.wait(5000, function()
      return text():find(s, 1, true)
    end, 10),
    text() .. " " .. vim.inspect(calls)
  )
end
local function check()
  local board = require("mimori.board.items")
  local ref = { profile = "codex", id = "parent" }
  local pr = "https://github.com/user/repo/pull/"
  local sessionKey = require("mimori.status").key(ref)
  local work = board.index({
    {
      project = "sample",
      sessions = { { provider = ref.profile, id = ref.id } },
      references = {
        { source = "github-pr", target = pr .. "7" },
      },
    },
  })
  local checks = {}
  local combined = board.combine(work, {
    Entries = {
      {
        Provider = ref.profile,
        Thread = ref.id,
        Kind = "link",
        ID = "seven",
        Source = "github-pr",
        Target = pr .. "7",
        Position = 2,
        ReviewOnly = true,
      },
      {
        Provider = ref.profile,
        Thread = ref.id,
        Kind = "link",
        ID = "eight",
        Source = "github-pr",
        Target = pr .. "8",
        Position = 1,
      },
      { Kind = "watch", ID = "eight", Status = "watching", Target = pr .. "8", Health = "CI failed", Updated = 1500 },
    },
  }, checks)
  assert(
    #work[sessionKey].links == 1
      and #combined[sessionKey].links == 2
      and combined[sessionKey].links[1].link_id == "eight"
  )
  assert(combined[sessionKey].links[2].review_only and checks[pr .. "8"].hl == "MimoriError")
  assert(#board.combine(work, nil, checks)[sessionKey].links == 1 and not next(checks))
  local def = {
    Name = "release",
    Version = "v1",
    Steps = { { Kind = "approval", Name = "confirm", Choices = { "yes", "no" }, Prompt = "Review checked changes?" } },
  }
  run({ "workflow", "define", "--input", "-" }, def)
  local accepted = run({ "workflow", "start", "--key", "editor", "--name", "release" })
  local nvim = require("mimori")
  vim.o.columns, vim.o.lines = 40, 22
  vim.notify = function(s)
    table.insert(calls, s)
  end
  nvim.setup({ state_dir = root, context = { cli = cli }, notify = false, interval = 60000 })
  local win, buf = api.nvim_get_current_win(), api.nvim_get_current_buf()
  vim.cmd("MimoriDashboard!")
  await("release")
  assert(not text():find("checked changes", 1, true) and text():find("NEEDS YOU", 1, true), text())
  assert(vim.bo.buftype == "nofile" and vim.bo.filetype == "mimori-board")
  assert(api.nvim_get_current_win() == win and #api.nvim_list_wins() == 1)
  key("gW")
  await("Workflows")
  assert(api.nvim_get_current_line():find("release", 1, true), api.nvim_get_current_line())
  local answered = false
  vim.ui.select = function(items, _, choose)
    if type(items[1]) == "table" then
      assert(items[1].op == "approve")
    end
    choose(items[1])
  end
  vim.ui.input = function(opts, cb)
    assert(opts.prompt:find("yes", 1, true))
    answered = true
    cb("approved in Neovim")
  end
  key("<CR>")
  assert(
    vim.wait(5000, function()
      return answered
    end, 10),
    vim.inspect(calls)
  )
  await("completed")
  local current = run({ "workflow", "show", "--id", accepted.ID })
  assert(current.Status == "completed" and current.Nodes.confirm.Decisions[1].Reason == "approved in Neovim")
  key("gW")
  assert(not text():find("release", 1, true))
  key("gW")
  await("release")
  assert(#api.nvim_list_wins() == 1)
  key("q")
  assert(api.nvim_get_current_buf() == buf)
end
local function machine_actions()
  local machines = require("mimori.machines")
  local cli = require("mimori.context.client")
  local q = require("mimori.questions")
  local prev, ask, confirm, select = cli.run, q.answer, fn.confirm, vim.ui.select
  local sent = {}
  local n = 0
  local function refresh()
    n = n + 1
  end
  local desired
  vim.ui.select = function(items, _, cb)
    for _, item in ipairs(items) do
      if item.op == desired then
        return cb(item)
      end
    end
    cb(items[1])
  end
  fn.confirm = function()
    return 1
  end
  q.answer = function(prompt, done)
    done({ [prompt.Questions[1].ID] = { "approved" } })
  end
  local function call(args, _, done, input)
    table.insert(sent, { args = args, body = input and vim.json.decode(input) })
    if args[2] == "list" then
      return done({
        {
          ID = "machine",
          Status = "connected",
          Info = {
            Device = { Name = "worker", ID = "device" },
            Grant = { Project = "app", Scope = "run", Provider = "codex", AllowTransfer = true },
          },
        },
      })
    end
    if args[2] == "inspect" then
      return done({
        Project = "app",
        Driver = "codex",
        Environment = "device",
        Proof = "pinned",
        Bytes = 52,
        Omitted = 0,
        Turns = 1,
        Destination = { Origin = "example/app", ID = "repo" },
      })
    end
    done({ ID = "task", Status = "completed" })
  end
  cli.run = call
  local e = { Kind = "remote", ID = "task", Name = "work" }
  local d = {
    Status = "needs_input",
    RemoteRun = "run",
    Rev = 9,
    Questions = {
      { ID = "identity", Questions = { { ID = "question", Text = "Next?" } } },
    },
  }
  local function manage(ok)
    machines.manage(e, d, function()
      return ok
    end, {}, refresh)
  end
  desired = "answer"
  manage(false)
  assert(#sent == 0, "stale panel answered")
  manage(true)
  assert(
    sent[1].args[2] == "answer"
      and sent[1].body.Run == "run"
      and sent[1].body.Answers.question[1] == "approved"
      and sent[1].body.Decision == "identity"
      and sent[1].body.Rev == 9
  )
  desired = "cancel"
  manage(true)
  assert(sent[2].args[2] == "cancel" and sent[2].body.ID == "task")
  desired = nil
  local row = { ref = { profile = "codex", id = "parent" }, title = "parent" }
  machines.start(row, "remote", refresh)
  assert(sent[4].body.Machine == "machine" and sent[4].body.Thread == "parent" and sent[4].body.Prompt == "approved")
  machines.start(row, "transfer", refresh)
  assert(
    sent[6].args[2] == "inspect"
      and sent[7].args[2] == "start"
      and vim.tbl_contains(sent[7].args, "pinned")
      and vim.tbl_contains(sent[7].args, "--confirm")
  )
  assert(n == 4)
  cli.run, q.answer, fn.confirm, vim.ui.select = prev, ask, confirm, select
end
local ok, err = xpcall(function()
  check()
  machine_actions()
end, debug.traceback)
pcall(run, { "coordinator", "stop" })
fn.delete(root, "rf")
if not ok then
  error(err)
end
print("mimori dashboard ok")
vim.cmd("qa!")
