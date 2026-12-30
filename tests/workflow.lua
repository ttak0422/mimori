-- Use a temporary project and a real Neovim terminal without a live harness.
local api, fn = vim.api, vim.fn
vim.opt.runtimepath:prepend(arg[1] or ".")
local root = fn.tempname()
local project = root .. "/project"
fn.mkdir(project, "p", 448)
vim.env.HOME, vim.env.ENV, vim.env.BASH_ENV = root, nil, nil
vim.env.GIT_CONFIG_GLOBAL, vim.env.GIT_CONFIG_NOSYSTEM = "/dev/null", "1"
vim.env.GIT_DIR, vim.env.GIT_WORK_TREE, vim.env.GIT_INDEX_FILE, vim.env.GIT_COMMON_DIR = nil, nil, nil, nil
vim.o.shell = fn.exepath("sh")
assert(vim.system({ "git", "init", "-q", project }):wait().code == 0)
fn.writefile({ "line one", "/plan", "line three" }, project .. "/some file.lua")
fn.writefile({ "ignored" }, project .. "/.gitignore")
fn.writefile({ "never offered" }, project .. "/ignored")
fn.writefile({ "unrelated" }, root .. "/other.txt")
assert(vim.system({ "git", "-C", project, "add", "some file.lua" }):wait().code == 0)
local notices = {}
vim.notify = function(msg)
  table.insert(notices, msg)
end
local function text(buf)
  return table.concat(api.nvim_buf_get_lines(buf or 0, 0, -1, false), "\n")
end
local function key(keys)
  vim.cmd.stopinsert()
  fn.feedkeys(vim.keycode(keys), "xt")
end
local function wait(pred)
  assert(vim.wait(5000, pred, 10), vim.inspect({ text(), notices }))
end

local mimori, client = require("mimori"), require("mimori.client")
fn["goda#register"] = function() end
local row =
  { ID = "A", Cwd = project, Status = "completed", Run = "", Title = "Review", Native = "test", Model = "fixture" }
local target = { profile = "codex", id = "A" }
local sent, pending, removing, steered
client.request = function(p, q, done)
  if q.Op == "send" then
    assert(p.id == "codex" and q.ID == row.ID)
    sent, pending = q, done
  elseif q.Op == "unqueue" then
    removing = done
  elseif q.Op == "steer" or q.Op == "steer-queued" then
    assert(p.id == "codex" and q.ID == row.ID)
    steered, pending = q, done
  else
    assert(q.Op == "list", q.Op)
    done({
      ID = q.ID,
      Threads = p.id == "codex" and { row } or {},
      Text = "Previous answer",
      Queue = row.Queued == 1 and { { ID = "pending", Prompt = "recover me", Model = row.Model } } or nil,
    })
  end
end
mimori.setup({ state_dir = root .. "/state", interval = 60000 })
mimori.refresh()
mimori.open(target)
local chat = api.nvim_get_current_buf()
key("GV<CR>")
assert(vim.bo.filetype == "mimori-input" and text():find("> Previous answer", 1, true))
local draft = api.nvim_get_current_buf()
-- Only replace an audit command on selection. Edits during a delayed
-- picker, cancellation, a quoted command and a fence must all survive.
local pick_audit
vim.ui.select = function(items, opts, choose)
  assert(#items == 10 and opts.format_item(items[10]) == "CI critical path")
  pick_audit = choose
end
api.nvim_buf_set_lines(0, 0, -1, false, { "/audit ビルド", "keep", "~~~", "/audit", "~~~", "> /audit" })
api.nvim_win_set_cursor(0, { 1, 0 })
key("<CR>")
pick_audit(nil)
assert(text():find("/audit ビルド", 1, true) and not sent)
key("<CR>")
api.nvim_buf_set_lines(0, 1, 2, false, { "edited" })
local topics = require("mimori.audit").topics
pick_audit(topics[1])
assert(text():find("edited", 1, true) and not text():find("read%-only audit"))
for _, topic in ipairs(topics) do
  api.nvim_buf_set_lines(0, 0, 1, false, { "/audit ビルド" })
  api.nvim_win_set_cursor(0, { 1, 0 })
  key("<CR>")
  pick_audit(topic)
  assert(text():find("ビルド", 1, true) and text():find(topic[2], 1, true) and not sent)
  assert(text():find("edited\n~~~\n/audit\n~~~\n> /audit", 1, true), text())
  assert(not next(require("mimori.composer").commands(0)))
  api.nvim_buf_set_lines(0, 0, 5, false, { "" })
end
api.nvim_buf_set_lines(0, 0, -1, false, { "/plan review this" })
key("<CR>")
assert(not sent and text() == "review this" and vim.b.mimori_header:find("Plan"))
vim.ui.select = function(items, _, choose)
  local names = vim.tbl_map(function(i)
    return i.word
  end, items)
  assert(vim.tbl_contains(names, "/btw") and not vim.tbl_contains(names, "/side"))
  choose(items[assert(vim.fn.index(names, "/default") + 1)])
end
key("?")
assert(not sent and text() == "review this" and not vim.b.mimori_header:find("Plan"))

local pick
vim.ui.select = function(items, _, choose)
  assert(
    vim.tbl_contains(items, "some file.lua")
      and not vim.tbl_contains(items, "ignored")
      and not vim.tbl_contains(items, "other.txt")
  )
  pick = choose
end
key("o/file<CR>")
wait(function()
  return pick
end)
pick("some file.lua")
assert(text():find('review this @"some file.lua"', 1, true), text())
local previous = text()
pick = nil
vim.cmd("MimoriFile")
wait(function()
  return pick
end)
key("q")
pick("some file.lua")
assert(api.nvim_get_current_buf() == chat and text(draft) == previous)

key("D")
assert(vim.bo.filetype == "mimori-changes")
local patch = api.nvim_win_get_buf(api.nvim_tabpage_list_wins(0)[2])
wait(function()
  return text(patch):find("+line one", 1, true)
end)
key("<CR>a")
assert(api.nvim_get_current_buf() == draft and vim.startswith(text(), previous))
assert(text():find("Staged diff", 1, true) and text():find("+line three", 1, true) and not sent)

-- The terminal starts in the thread's directory, even if Neovim didn't.
key("T")
local shell, channel = api.nvim_get_current_buf(), vim.b.terminal_job_id
assert(vim.bo.buftype == "terminal" and channel)
api.nvim_chan_send(channel, "test -f 'some file.lua' && printf '\\n%s\\n' '/plan'\n")
wait(function()
  return text(shell):find("\n/plan\n", 1, true)
end)
-- Two sessions in the same checkout must never share a quote target.
local first = api.nvim_get_current_win()
vim.cmd("tabnew")
require("mimori.terminal").open({
  cwd = project,
  key = "codex/B",
  keys = {},
  add = function()
    error("wrong terminal target")
  end,
})
local second = api.nvim_get_current_win()
local other_channel = vim.b.terminal_job_id
assert(api.nvim_get_current_buf() ~= shell)
api.nvim_set_current_win(first)
fn.search("^/plan$", "cw")
key("V<CR>")
assert(api.nvim_get_current_buf() == draft and text():find("Terminal output", 1, true))
assert(api.nvim_win_is_valid(second))
api.nvim_chan_send(other_channel, "exit\n")
fn.jobwait({ other_channel }, 1000)
assert(text():find("\n/plan\n", 1, true))
key("T")
assert(api.nvim_get_current_buf() == shell)
key("q")
assert(api.nvim_get_current_buf() == draft)
key("<C-s>")
assert(sent and sent.Prompt == text(draft) and sent.Plan == false and not vim.bo.modifiable)
pending({ Error = "offline" })
assert(vim.bo.modifiable and text() == sent.Prompt)

-- A simultaneous send must not lose or silently include an edited queue item.
api.nvim_buf_set_lines(0, 0, -1, false, { "" })
row.Queued = 1
vim.ui.select = function(items, _, choose)
  choose(items[2])
end
key("Q")
assert(removing)
row.Queued = 0
mimori.refresh()
key("iother input<Esc><C-s>")
assert(not vim.bo.modifiable and sent.Prompt == "other input")
removing({ ID = row.ID, Threads = { row }, Removed = { ID = "pending", Prompt = "recover me" } })
local recovered = tonumber(notices[#notices]:match("sbuffer (%d+)"))
assert(recovered and text(recovered) == "recover me" and text() == "other input")
pending({ Error = "offline" })
-- A direct correction must be tied to the turn the draft was opened on.
-- A running task may finish and start a queued task while we're typing.
key("q")
row.Status, row.Run, row.CanSteer, row.Queued = "running", "active", true, 1
mimori.refresh()
assert(text():find("steer first", 1, true))
key("<C-CR>")
assert(steered.Op == "steer-queued" and steered.Decision == "pending" and steered.Run == "active")
pending({ Error = "rejected" })
steered = nil
key("i")
assert(text() == "other input" and vim.b.mimori_header:find("steer"))
key("<C-CR>")
assert(steered.Op == "steer" and steered.Run == "active" and steered.Prompt == "other input")
pending({ Error = "not confirmed" })
assert(vim.bo.modifiable and text() == "other input")
steered = nil
key("P<C-CR>")
assert(not steered and not vim.b.mimori_header:find("steer"))
key("P")
row.Run = "later"
mimori.refresh()
key("<C-CR>")
assert(not steered and text() == "other input")
key("qi")
api.nvim_buf_set_lines(0, 0, -1, false, { "/btw ignored" })
key("<C-CR>")
assert(not steered and text() == "/btw ignored")
api.nvim_buf_set_lines(0, 0, -1, false, { "new direction" })
key("A!<C-CR>")
assert(steered.Run == "later" and steered.Prompt == "new direction!")
pending({ Error = "rejected" })
steered = nil
row.Status, row.CanSteer = "waiting", false
mimori.refresh()
vim.cmd("MimoriSteer")
assert(not steered and vim.bo.modifiable and text() == "new direction!")
api.nvim_chan_send(channel, "exit\n")
fn.jobwait({ channel }, 1000)

-- Hiding an embedded terminal must keep the job, its quote target and
-- the central editor even when the panel gets another window on reopen.
do
  vim.cmd("tabnew")
  local editor = api.nvim_get_current_win()
  local source = api.nvim_create_buf(false, true)
  local win, quoted
  local panel = require("mimori.panel").new({
    win = function()
      return win
    end,
    open = function(buf)
      if win and api.nvim_win_is_valid(win) then
        api.nvim_win_set_buf(win, buf)
      else
        win = api.nvim_open_win(buf, true, { split = "right" })
      end
      return win
    end,
    close = function()
      api.nvim_win_close(win, false)
    end,
  }, api.nvim_create_augroup("TestTerminal", {}))
  panel.show(source)
  local opts = {
    cwd = project,
    key = "panel",
    keys = {},
    panel = panel.workspace(),
    add = function(quote)
      assert(api.nvim_get_current_buf() == source)
      quoted = quote
    end,
  }
  local terminal = require("mimori.terminal")
  terminal.open(opts)
  local buf, job = api.nvim_get_current_buf(), vim.b.terminal_job_id
  assert(job and api.nvim_get_current_win() == win and #api.nvim_tabpage_list_wins(0) == 2)
  api.nvim_chan_send(job, "printf '\\n%s\\n' 'panel output'\n")
  wait(function()
    return text(buf):find("\npanel output\n", 1, true)
  end)
  vim.cmd.stopinsert()
  panel.toggle()
  assert(api.nvim_get_current_win() == editor)
  panel.toggle()
  key("q")
  assert(api.nvim_get_current_win() == win and api.nvim_get_current_buf() == source)
  terminal.open(opts)
  assert(vim.b.terminal_job_id == job and vim.wo.winbar:find("Terminal"))
  fn.search("^panel output$", "cw")
  key("V<CR>")
  assert(quoted:find("panel output", 1, true))
  assert(api.nvim_get_current_win() == win and #api.nvim_tabpage_list_wins(0) == 2)
  api.nvim_chan_send(job, "exit\n")
  fn.jobwait({ job }, 1000)
end
fn.delete(root, "rf")
print("Mimori plan, commands, file references, diff review, terminal, quoting and queue recovery passed")
