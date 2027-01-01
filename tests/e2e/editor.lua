-- Each step uses a new Neovim process and the same private Mimori state.
local env = vim.env
local step = env.MIMORI_TEST_STEP
local reviewing = step == "delegate" or step == "answer" or step == "restored"
vim.opt.runtimepath:prepend(env.MIMORI_TEST_GODA)
vim.opt.runtimepath:prepend(env.MIMORI_TEST_PLUGIN)
local mimori = require("mimori")
local status = require("mimori.status")
local choices, confirmations = 0, 0
vim.ui.select = function(items, _, choose)
  choices = choices + 1
  if step == "start" or step == "delegate" then
    assert(#items == 1 and items[1].provider == "codex", "only the local CLI should be offered")
    choose(items[1], 1)
  elseif step == "approve" then
    assert(items[2] == "blue")
    choose(items[2], 2)
  else
    error("unexpected harness prompt on resume")
  end
end
vim.fn.confirm = function(message, options)
  confirmations = confirmations + 1
  assert(options:find(step == "approve" and "Allow" or "Stop"), options)
  if step == "approve" then
    assert(message:find("example.lua", 1, true) and message:find("+fixture-approval", 1, true))
    assert(not message:find("+obsolete", 1, true))
  end
  return 1
end
local config = { binary = env.MIMORI_TEST_HOST }
if reviewing then
  config.history = false
  config.reviews = true
elseif step == "disabled" then
  config.history = false
end
mimori.setup(config)

local function text()
  return table.concat(vim.api.nvim_buf_get_lines(0, 0, -1, false), "\n")
end

local function await(label, test)
  if not vim.wait(10000, test, 20) then
    error(("Timeout in %s waiting for %s\n%s\n%s"):format(step, label, vim.inspect(status.snapshot()), text()))
  end
end

local function thread()
  return vim.iter(status.snapshot().threads):find(function(t)
    return not t.parent
  end)
end

local function branch()
  return vim.iter(status.snapshot().threads):find(function(t)
    return t.parent
  end)
end

local function chat(state, message)
  await(message, function()
    return thread() and thread().status == state and vim.bo.filetype == "mimori" and text():find(message, 1, true)
  end)
  assert(#vim.api.nvim_list_tabpages() == 2 and #vim.api.nvim_tabpage_list_wins(0) == 1, "extra chat windows")
end

local function submit(command, name)
  vim.cmd(command)
  await("composer", function()
    return vim.bo.filetype == "mimori-input"
  end)
  local tab = vim.api.nvim_get_current_tabpage()
  vim.cmd.stopinsert()
  if name then
    local prompt = text()
    vim.fn.feedkeys(vim.keycode("o/name " .. name .. "<CR>"), "xt")
    assert(not thread() and text() == prompt, "naming an unsent draft must leave the prompt alone")
    vim.cmd.stopinsert()
  end
  vim.fn.feedkeys(vim.keycode("<CR>"), "xt")
  await("submitted draft", function()
    return vim.bo.filetype == "mimori"
  end)
  assert(vim.api.nvim_get_current_tabpage() == tab, "send replaced the session tab")
end

local function change_harness(cancel)
  local picker = vim.ui.select
  local offered
  vim.ui.select = function(items, _, choose)
    offered = {}
    for i, item in ipairs(items) do
      offered[item.provider] = i
    end
    local index = offered["claude-code"]
    if cancel then
      choose(nil)
    else
      choose(items[index], index)
    end
  end
  vim.cmd("MimoriProfile")
  await("available harnesses", function()
    return offered ~= nil
  end)
  vim.ui.select = picker
  assert(offered.codex and offered["claude-code"] and not offered.claude and not offered.bedrock, vim.inspect(offered))
end

-- Read the CLI's private database via the packaged Goda host. No harness
-- should be selected, even on the first use of an empty state directory.
if env.MIMORI_TEST_CLI and step == "start" then
  local function work(...)
    local cmd = { env.MIMORI_TEST_CLI, "work", ... }
    local result = vim.system(cmd, { text = true }):wait(5000)
    assert(result.code == 0, result.stderr)
    return vim.json.decode(result.stdout)
  end
  vim.cmd("MimoriWork")
  await("empty work list", function()
    return vim.bo.filetype == "mimori-work" and text():find("No work", 1, true)
  end)
  assert(not vim.uv.fs_stat(env.MIMORI_STATE_DIR))
  local w = work("start", "--project", "editor", "--text", "進捗", "--token", "start")
  work("add", "--id", w.id, "--text", "check the sidebar")
  work("expect", "--id", w.id, "--text", "board latency", "--unit", "ms", "--before", "300", "--at-most", "200")
  work("verify", "--id", w.id, "--task", "2", "--by", "fixture", "--after", "185", "--text", "100 sessions")
  work("start", "--project", "other", "--text", "filtered out")
  vim.cmd("MimoriWork editor")
  await("project work", function()
    return text():find(w.id, 1, true) and text():find("[ ] 1", 1, true)
  end)
  assert(text():find("進捗", 1, true) and not text():find("filtered out", 1, true))
  assert(text():find("300 ms → 185 ms", 1, true) and text():find("100 sessions", 1, true), text())
  work("done", "--id", w.id, "--task", "1")
  vim.fn.feedkeys("r", "xt")
  await("updated work", function()
    return text():find("[x] 1", 1, true)
  end)
  vim.fn.feedkeys("q", "xt")
  assert(choices == 0 and #vim.fn.readdir(env.MIMORI_STATE_DIR) == 1)
elseif env.MIMORI_TEST_CLI and step == "approve" then
  -- This editor reaches the same data through the state directory alias.
  local result
  mimori.list_work("editor", function(items, err)
    result = items or err
  end)
  await("reopened work", function()
    return result ~= nil
  end)
  assert(#result == 1 and result[1].tasks[1].done and result[1].title == "進捗", vim.inspect(result))
  assert(result[1].checks["2"].latest.result == "pass" and not result[1].tasks[2].done)
end

if step == "disabled" or step == "import" or step == "cached" then
  vim.cmd("Mimori")
  await("previous conversation in list", function()
    return thread() and vim.fn.search("Old conversation", "cw") > 0
  end)
  if step ~= "cached" then
    assert(#vim.fn.readfile(env.HOME .. "/events") == 0, "list started Codex")
  end
  mimori.open(thread().ref)
  if step == "disabled" then
    chat("completed", "No conversation history saved")
    return
  end
  if step == "import" then
    chat("completed", "Could not load Codex history")
    assert(not text():find("private-", 1, true))
    -- Background polling must not start another process after a failure.
    mimori.refresh()
    vim.fn.writefile({}, env.HOME .. "/retry")
    vim.cmd("MimoriRefresh")
  end
  chat("completed", "過去の回答")
  assert(text():find("You\n過去の質問\n\ncodex\n過去の回答", 1, true))
  assert(not text():find("private-", 1, true) and not vim.inspect(status.snapshot()):find("過去", 1, true))
  assert(thread().unread and thread().updated == 10 and thread().run == "")
  return
end

local saved = env.HOME .. "/thread-id"
if reviewing then
  if step == "delegate" then
    submit("MimoriNew request separate review")
    chat("completed", "Question for you")
    assert(thread().review_state == "waiting" and branch().reviewer)
    assert(vim.deep_equal(thread().review_child, branch().ref))
    assert(not text():find("private-", 1, true))
    vim.fn.writefile({ thread().ref.id, branch().ref.id }, saved)
    return
  end
  if step == "restored" then
    -- The first entry into a restarted editor can be an embedded board.
    -- Neither a previously open Mimori tab nor a warm CLI is required.
    local api = vim.api
    local win, buf = api.nvim_get_current_win(), api.nvim_get_current_buf()
    api.nvim_buf_set_lines(buf, 0, -1, false, { "untouched", "work in progress" })
    api.nvim_win_set_cursor(win, { 2, 3 })
    vim.wo[win].winbar = "host"
    vim.cmd("MimoriDashboard!")
    await("cold dashboard", function()
      return vim.bo.filetype == "mimori-board" and text():find("request separate review", 1, true)
    end)
    assert(api.nvim_get_current_win() == win and #api.nvim_list_wins() == 1 and #api.nvim_list_tabpages() == 1)
    assert(not text():find("private-", 1, true) and not text():find("NEEDS YOU", 1, true))
    vim.fn.feedkeys("q", "xt")
    assert(api.nvim_get_current_buf() == buf and vim.wo[win].winbar == "host")
    assert(vim.bo.modified and text() == "untouched\nwork in progress")
    assert(vim.deep_equal(api.nvim_win_get_cursor(win), { 2, 3 }))
  end
  vim.cmd("Mimori")
  await("review list", function()
    return thread() and branch() and text():find("request separate review", 1, true)
  end)
  assert(vim.deep_equal(vim.fn.readfile(saved), { thread().ref.id, branch().ref.id }))
  assert(not vim.inspect(status.snapshot()):find("private-", 1, true))
  if step == "restored" then
    assert(thread().review_delivery == "delivered" and branch().status == "completed")
    vim.cmd("MimoriBoard")
    assert(text():find("request separate review", 1, true) and not text():find("NEEDS YOU", 1, true))
    assert(#require("mimori.agents").family(thread()) == 1 and not text():find("↳ Review", 1, true))
    assert(not text():find("private-", 1, true))
    return
  end
  mimori.open(thread().ref)
  chat("completed", "Question for you")
  vim.fn.feedkeys("B", "xt")
  assert(vim.bo.filetype == "mimori-board" and text():find("NEEDS YOU  1", 1, true))
  assert(thread().pending_children == 1 and thread().active_children == 1)
  assert(not text():find("WAITING  1", 1, true) and not text():find("private-", 1, true))
  assert(text():find("1 request", 1, true), text())
  local select = vim.ui.select
  vim.ui.select = function(items, _, choose)
    assert(#items == 1 and items[1].request and items[1].ref.id == branch().ref.id)
    choose(items[1])
  end
  vim.fn.feedkeys("gC", "xt")
  vim.ui.select = select
  await("isolated question", function()
    return text():find("private-review-question", 1, true)
  end)
  assert(not text():find("BTW", 1, true) and not text():find("review accepted", 1, true))
  assert(vim.b.mimori_parent == status.key(thread().ref))
  vim.fn.feedkeys("y", "xt")
  assert(vim.api.nvim_win_get_config(0).relative ~= "")
  vim.api.nvim_buf_set_lines(0, 0, -1, false, { "private-answer" })
  vim.fn.feedkeys(vim.keycode("<CR>"), "xt")
  await("review received", function()
    return thread().review_delivery == "delivered" and text():find("private-report", 1, true)
  end)
  vim.fn.feedkeys("R", "xt")
  await("parent summary", function()
    return vim.b.mimori_thread == status.key(thread().ref)
      and thread().status == "completed"
      and text():find("parent-summary", 1, true)
  end)
  assert(#vim.api.nvim_tabpage_list_wins(0) == 2, "the child review should remain alongside the parent")
  assert(not text():find("private-", 1, true))
  return
end
if step == "start" then
  submit("MimoriNew first", "前の名前")
  chat("waiting", "fixture-approval")
  assert(thread().title == "前の名前")
  assert(text():find("fixture-small", 1, true) and thread().actual_model == "fixture-small")
  assert(text():find("example.lua", 1, true) and not text():find("+obsolete", 1, true))
  assert(text():find("stream-begin", 1, true), "missing delta before approval")
  assert(choices == 1 and thread().ref.profile == "codex")
  local snapshot = status.snapshot()
  local row = status.rows(snapshot, { width = 20 })[1]
  assert(row.ref.id == thread().ref.id and row.hl and vim.fn.strdisplaywidth(row.text) <= 20)
  assert(thread().approvals == 1 and thread().questions == 0)
  assert(not vim.inspect(snapshot):find("fixture-approval", 1, true))
  assert(not vim.inspect(snapshot):find("stream-begin", 1, true))
  vim.fn.writefile({ thread().ref.id }, saved)
else
  vim.cmd("Mimori")
  await("thread list", function()
    return thread() and vim.bo.filetype == "mimori-list"
  end)
  assert(thread().ref.id == vim.fn.readfile(saved)[1])
  local expected = step == "approve" and "前の名前" or "別の名前"
  assert(thread().title == expected and text():find(expected, 1, true), "missing title in the reopened list")
  mimori.open(thread().ref)
  if step == "approve" then
    chat("waiting", "fixture-approval")
    local parent = vim.api.nvim_get_current_win()
    submit("MimoriSend /btw question")
    await("BTW reply", function()
      return branch() and branch().status == "completed" and text():find("question-ok", 1, true)
    end)
    local right = vim.api.nvim_get_current_win()
    assert(vim.api.nvim_win_get_position(right)[2] > vim.api.nvim_win_get_position(parent)[2])
    assert(vim.deep_equal(branch().parent, thread().ref) and branch().ref.id ~= thread().ref.id)
    assert(vim.wo.winbar:find("BTW") and not text():find("fixture-approval", 1, true))
    assert(thread().approvals == 1 and thread().status == "waiting")
    submit("MimoriSend more")
    await("BTW follow-up", function()
      return branch().status == "completed" and text():find("more-ok", 1, true)
    end)
    assert(vim.api.nvim_get_current_win() == right and text():find("question-ok", 1, true))
    vim.fn.feedkeys("a", "xt")
    await("archive branch", function()
      return branch().archived
    end)
    vim.fn.feedkeys("q", "xt")
    assert(vim.api.nvim_get_current_win() == parent and not text():find("question", 1, true))
    chat("waiting", "fixture-approval")
    vim.cmd("MimoriSend sketch")
    vim.cmd.stopinsert()
    local pending_run, draft = thread().run, vim.api.nvim_get_current_buf()
    vim.fn.feedkeys(vim.keycode("o/rename 別の名前<CR>"), "xt")
    await("rename during approval", function()
      return thread().title == "別の名前" and text() == "sketch"
    end)
    assert(vim.api.nvim_get_current_buf() == draft and thread().run == pending_run)
    assert(thread().approvals == 1 and thread().queued == 0 and branch().title == "question")
    vim.cmd.stopinsert()
    vim.fn.feedkeys(vim.keycode("o/plan<CR>"), "xt")
    assert(text() == "sketch" and vim.b.mimori_header:find("Queue") and vim.b.mimori_header:find("Plan"))
    vim.fn.feedkeys(vim.keycode("<C-s>"), "xt")
    chat("waiting", "Queued")
    assert(thread().queued == 1 and not thread().plan and thread().approvals == 1)
    assert(not vim.inspect(status.snapshot()):find("sketch"))
    local select = vim.ui.select
    vim.ui.select = function(items, _, choose)
      assert(items[1].op == "queue-edit" and items[1].version and items[1].label:find("sketch"))
      choose(items[1])
    end
    vim.fn.feedkeys("Q", "xt")
    await("edit queue", function()
      return thread().queued == 1 and vim.bo.filetype == "mimori-queue"
    end)
    vim.ui.select = select
    assert(text() == "sketch" and vim.b.mimori_header:find("Plan"))
    vim.cmd.stopinsert()
    vim.fn.feedkeys(vim.keycode("A revised<Esc><CR>"), "xt")
    chat("waiting", "sketch revised")
    assert(thread().queued == 1 and thread().approvals == 1, "editing must preserve the queue slot")
    vim.fn.feedkeys("y", "xt")
    chat("waiting", "fixture-color?")
    assert(thread().questions == 1 and thread().approvals == 0)
    vim.fn.feedkeys("y", "xt")
    chat("completed", "proposed steps")
    assert(thread().plan and thread().queued == 0 and text():find("stream-end", 1, true))
    assert(not text():find("fixture-approval", 1, true), "approval leaked into saved chat")
    assert(choices == 1 and thread().unread)
    local picker = vim.ui.select
    vim.ui.select = function(items, opts, choose)
      if opts.prompt:find("Effort") then
        assert(vim.deep_equal(items, { "", "medium", "high" }))
        choose("high")
      else
        assert(vim.tbl_contains(items, "fixture-small") and vim.tbl_contains(items, "fixture-large"))
        choose("fixture-large")
      end
    end
    vim.fn.feedkeys("I", "xt")
    assert(text() == "Implement the plan above." and not vim.b.mimori_header:find("Plan"))
    vim.api.nvim_buf_set_lines(0, 0, -1, false, { "follow-up" })
    vim.cmd.stopinsert()
    assert(vim.b.mimori_header:find("fixture-small", 1, true))
    vim.fn.feedkeys(vim.keycode("o/model<CR>"), "xt")
    await("model selection", function()
      return vim.b.mimori_header:find("fixture-large · high", 1, true)
    end)
    vim.ui.select = picker
    assert(text() == "follow-up" and thread().model == "" and thread().effort == "")
    vim.cmd.stopinsert()
    vim.fn.feedkeys(vim.keycode("<CR>"), "xt")
    chat("running", "follow-up-ok")
    local run = thread().run
    vim.cmd("MimoriSend queued correction")
    vim.cmd.stopinsert()
    vim.fn.feedkeys(vim.keycode("<C-s>"), "xt")
    chat("running", "queued correction")
    assert(thread().queued == 1 and thread().run == run)
    vim.ui.select = function(items, opts, choose)
      for i, item in ipairs(items) do
        local label = opts.format_item(item)
        if label:find("Steer", 1, true) and label:find("queued correction", 1, true) then
          return choose(item, i)
        end
      end
      error("No steer action for queued correction")
    end
    vim.fn.feedkeys("Q", "xt")
    chat("running", "queue-steered")
    vim.ui.select = picker
    assert(thread().queued == 0 and thread().run == run)
    vim.cmd("MimoriSend direct correction")
    vim.cmd.stopinsert()
    vim.cmd("MimoriSteer")
    chat("completed", "draft-steered")
    assert(thread().result == run and thread().queued == 0)
    for _, message in ipairs({ "queued correction", "direct correction" }) do
      local _, count = text():gsub(message, "")
      assert(count == 1, text())
    end
    assert(not thread().plan)
    assert(text():find("fixture-large · high", 1, true) and thread().model == "fixture-large")
    assert(thread().effort == "high" and vim.wo.winbar:find("fixture-large · high", 1, true))
    assert(thread().ref.id == vim.fn.readfile(saved)[1])
    assert(thread().approvals == 0 and thread().questions == 0 and thread().unread)
    assert(text():find("stream-end", 1, true) and not text():find("late-delta", 1, true))
    vim.fn.feedkeys("m", "xt")
    await("mark read", function()
      return not thread().unread
    end)
    vim.fn.feedkeys("p", "xt")
    await("pin", function()
      return thread().pinned
    end)
    vim.fn.feedkeys("a", "xt")
    await("archive", function()
      return thread().archived
    end)
    assert(not status.rows(status.snapshot())[1].ref)
    vim.cmd("MimoriAll")
    await("archived list", function()
      return text():find("Archived")
    end)
    assert(vim.fn.search("別の名前", "cw") > 0)
    vim.fn.feedkeys("a", "xt")
    await("unarchive", function()
      return not thread().archived
    end)
    if env.MIMORI_TEST_CLAUDE == "1" then
      change_harness(true)
    end
  else
    -- The runner stopped the daemon. Verify saved history before a new turn.
    chat("completed", "follow-up-ok")
    assert(text():find("queued correction", 1, true) and text():find("direct correction", 1, true))
    assert(not text():find("question-ok", 1, true) and vim.deep_equal(branch().parent, thread().ref))
    mimori.open(branch().ref)
    await("saved BTW transcript", function()
      return text():find("more-ok", 1, true)
    end)
    assert(not text():find("follow-up-ok", 1, true))
    vim.fn.feedkeys("q", "xt")
    chat("completed", "follow-up-ok")
    assert(
      thread().model == "fixture-large" and thread().effort == "high" and text():find("fixture-large · high", 1, true)
    )
    assert(text():find("stream-end", 1, true) and not text():find("fixture-approval", 1, true))
    assert(thread().pinned and not thread().archived and not thread().unread)
    submit("MimoriSend again")
    chat("running", "resume-ok")
    vim.fn.feedkeys("x", "xt")
    chat("interrupted", "resume-ok")
    vim.cmd("MimoriNew unsent")
    await("second composer", function()
      return vim.bo.filetype == "mimori-input"
    end)
    assert(choices == 0, "profile selection must survive editor restarts")
    assert(vim.b.mimori_header:find("Codex") and text() == "unsent")
    assert(vim.b.mimori_header:find("fixture-large · high", 1, true))
    if env.MIMORI_TEST_CLAUDE == "1" then
      change_harness(false)
      assert(vim.b.mimori_header:find("Claude") and text() == "unsent")
      assert(vim.b.mimori_header:find("Harness default", 1, true))
      vim.cmd("tabnew")
      vim.cmd("MimoriNew another")
      await("explicitly changed harness", function()
        return vim.bo.filetype == "mimori-input" and vim.b.mimori_header:find("Claude")
      end)
      assert(choices == 0 and thread().ref.profile == "codex")
    end
  end
  assert(confirmations == 1)
end
assert(not package.loaded.komado)
