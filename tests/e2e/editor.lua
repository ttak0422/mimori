-- Each step uses a new Neovim process and the same private Mimori state.
local env = vim.env
local step = env.MIMORI_TEST_STEP
vim.opt.runtimepath:prepend(env.MIMORI_TEST_GODA)
vim.opt.runtimepath:prepend(env.MIMORI_TEST_PLUGIN)
local mimori = require("mimori")
local status = require("mimori.status")
local choices, confirmations = 0, 0
vim.ui.select = function(items, _, choose)
  choices = choices + 1
  if step == "start" then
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
mimori.setup({
  binary = env.MIMORI_TEST_HOST,
  history = true,
})

local function text()
  return table.concat(vim.api.nvim_buf_get_lines(0, 0, -1, false), "\n")
end

local function await(label, test)
  if not vim.wait(10000, test, 20) then
    error(("Timeout in %s waiting for %s\n%s\n%s"):format(step, label, vim.inspect(status.snapshot()), text()))
  end
end

local function thread()
  return status.snapshot().threads[1]
end

local function chat(state, message)
  await(message, function()
    return thread() and thread().status == state and vim.bo.filetype == "mimori" and text():find(message, 1, true)
  end)
end

local function submit(command)
  vim.cmd(command)
  await("composer", function()
    return vim.bo.filetype == "mimori-input"
  end)
  vim.cmd.stopinsert()
  vim.fn.feedkeys(vim.keycode("<CR>"), "xt")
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
  assert(
    offered.codex and offered["claude-code"] and not offered.claude and not offered.bedrock,
    vim.inspect(offered)
  )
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
  work("start", "--project", "other", "--text", "filtered out")
  vim.cmd("MimoriWork editor")
  await("project work", function()
    return text():find(w.id, 1, true) and text():find("[ ] 1", 1, true)
  end)
  assert(text():find("進捗", 1, true) and not text():find("filtered out", 1, true))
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
end

local saved = env.HOME .. "/thread-id"
if step == "start" then
  submit("MimoriNew first")
  chat("waiting", "fixture-approval")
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
  mimori.open(thread().ref)
  if step == "approve" then
    chat("waiting", "fixture-approval")
    vim.fn.feedkeys("y", "xt")
    chat("waiting", "fixture-color?")
    assert(thread().questions == 1 and thread().approvals == 0)
    vim.fn.feedkeys("y", "xt")
    chat("completed", "stream-end")
    assert(not text():find("fixture-approval", 1, true), "approval leaked into saved chat")
    assert(choices == 1 and thread().unread)
    submit("MimoriSend follow-up")
    chat("completed", "follow-up-ok")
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
    if env.MIMORI_TEST_CLAUDE == "1" then
      change_harness(false)
      assert(vim.b.mimori_header:find("Claude") and text() == "unsent")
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
