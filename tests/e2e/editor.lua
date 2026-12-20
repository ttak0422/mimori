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
  if step == "approve" then
    assert(items[2] == "blue")
    choose(items[2], 2)
  else
    choose(items[1], 1)
  end
end
vim.fn.confirm = function(_, options)
  confirmations = confirmations + 1
  assert(options:find(step == "approve" and "Allow" or "Stop"), options)
  return 1
end
mimori.setup({
  binary = env.MIMORI_TEST_HOST,
  state_dir = env.HOME .. "/state",
  profiles = { { id = "codex", provider = "codex", label = "Codex" } },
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

local saved = env.HOME .. "/thread-id"
if step == "start" then
  submit("MimoriNew first")
  chat("waiting", "fixture-approval")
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
    assert(choices == 1 and thread().unread)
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
  else
    -- The runner stopped the daemon. Verify saved history before a new turn.
    chat("completed", "stream-end")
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
  end
  assert(confirmations == 1)
end
assert(not package.loaded.komado)
