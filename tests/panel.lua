-- An ordinary split stands in for the panel host. Keep the real buffers,
-- normal-mode keys and delayed transport callbacks.
local api, fn = vim.api, vim.fn
vim.opt.runtimepath:prepend(arg[1] or ".")
local mimori, client = require("mimori"), require("mimori.client")
local root = fn.tempname()
fn.mkdir(root, "p", 448)
fn.writefile({ "codex:codex" }, root .. "/default-profile")
fn.writefile({ "on disk" }, root .. "/sample.txt")
fn["goda#register"] = function() end
local rows = {
  { ID = "A", Title = "First", Model = "small", Effort = "high", Status = "completed", Cwd = root, Native = "first" },
  { ID = "B", Title = "Second", ActualModel = "resolved", Status = "completed", Cwd = root, Native = "second" },
  { ID = "old", ParentID = "B", Title = "Earlier BTW", Status = "completed", Cwd = root, Native = "old" },
}
local pending, probe, transcript
client.request = function(profile, req, done)
  if req.Op == "probe" then
    probe = done
    return
  end
  if req.Op == "list" then
    done({
      Threads = profile.id == "codex" and rows or {},
      ID = req.ID,
      Text = transcript or "Answer " .. (req.ID or ""),
    })
    return
  end
  assert(not pending and profile.id == "codex" and req.ID == "A")
  pending = { request = req, done = done }
end
local function acknowledge(op, prompt, id)
  local call = assert(pending, "missing request")
  pending = nil
  assert(call.request.Op == op and call.request.Prompt == prompt)
  call.done({ ID = id, Threads = rows })
end

vim.cmd.edit(root .. "/sample.txt")
local editor, file = api.nvim_get_current_win(), api.nvim_get_current_buf()
api.nvim_buf_set_lines(file, 0, -1, false, { "unsaved work" })
api.nvim_win_set_cursor(editor, { 1, 4 })
local right
local host = {}
function host.win()
  return right
end
function host.open(buf)
  if right then
    api.nvim_set_current_win(right)
    api.nvim_win_set_buf(right, buf)
  else
    right = api.nvim_open_win(buf, true, { split = "right", width = 38 })
  end
  return right
end
function host.close()
  api.nvim_win_hide(right)
  right = nil
end
local function check(ft, win)
  assert(#api.nvim_list_tabpages() == 1 and #api.nvim_list_wins() == (ft and 2 or 1))
  assert(api.nvim_win_get_buf(editor) == file and vim.bo[file].modified)
  assert(api.nvim_buf_get_lines(file, 0, -1, false)[1] == "unsaved work")
  assert(api.nvim_win_get_cursor(editor)[2] == 4)
  assert(api.nvim_get_current_win() == (win or editor))
  if ft then
    local buf = api.nvim_win_get_buf(right)
    assert(vim.bo[buf].filetype == ft, "expected " .. ft)
    return buf
  end
end
local function key(keys)
  vim.cmd.stopinsert()
  fn.feedkeys(vim.keycode(keys), "xt")
end
local function history(group)
  local ns = api.nvim_get_namespaces()["mimori-scrollback"]
  local marks = api.nvim_buf_get_extmarks(0, ns, 0, -1, { details = true })
  local lines = {}
  for _, row in ipairs(marks[1][4].virt_lines) do
    local parts = {}
    for _, chunk in ipairs(row) do
      if not group or chunk[2] == group then
        parts[#parts + 1] = chunk[1]
      end
    end
    lines[#lines + 1] = table.concat(parts)
  end
  return table.concat(lines, group and "" or "\n")
end

mimori.setup({ state_dir = root, panel = host, interval = 60000 })
vim.cmd("MimoriToggle")
local first = right
local list = check("mimori-list", first)
assert(vim.wo.winbar == "Sessions")
key("B")
local board = check("mimori-board", first)
assert(not vim.wo.wrap and vim.wo.cursorline)
key("j")
assert(api.nvim_get_current_line():find("Second", 1, true))
key("<CR>")
check("mimori", first)
assert(vim.b.mimori_thread == "codex/B" and vim.wo.wrap)
key("B")
assert(check("mimori-board", first) == board and api.nvim_get_current_line():find("Second", 1, true))
key("q")
check()
vim.cmd("MimoriToggle")
first = right
assert(check("mimori-board", first) == board and api.nvim_get_current_line():find("Second", 1, true))
key("<BS>")
assert(check("mimori-list", first) == list and vim.wo.wrap and vim.wo.winbar == "Sessions")
local input, finish = vim.ui.input
vim.ui.input = function(opts, cb)
  assert(opts.default == "First")
  finish = cb
end
vim.cmd("MimoriRename")
finish(nil)
vim.cmd("MimoriRename")
key("j")
finish("stale")
key("k")
vim.ui.input = input
assert(not pending)
-- Starting a reply without opening the conversation still fetches its history.
local bold = "**" .. ("日本語"):rep(8) .. "**"
transcript = "Answer A\n\ncodex\n## 確認\n\n" .. bold .. "\n\n~~~lua\nlocal count = 42\n~~~"
vim.cmd("MimoriSend")
check("mimori-input", first)
assert(history():find("Answer A", 1, true) and api.nvim_get_current_line() == "")
assert(history("MimoriRole") == "codex")
assert(history("@markup.heading.2.markdown"):find("確認", 1, true))
assert(history("@markup.strong.markdown_inline") == bold)
assert(history("@keyword.lua") == "local" and history("@number.lua") == "42")
transcript = nil
key("q")
key("<BS>")
assert(check("mimori-list", first) == list)
-- The window ID alone cannot distinguish a delayed probe from a later selection.
vim.cmd("MimoriNew delayed")
assert(check("mimori-list", first) == list)
key("<CR>")
local chat = check("mimori", first)
probe({})
assert(check("mimori", first) == chat)
assert(vim.b.mimori_thread == "codex/A")
assert(vim.wo.winbar == "First  ·  small · high")
assert(api.nvim_buf_get_lines(chat, 0, 1, false)[1] == "Answer A")
vim.cmd("MimoriRename 移行 100%")
assert(pending.request.PreviousTitle == "First" and pending.request.Title == "移行 100%")
rows[1].Title = pending.request.Title
acknowledge("rename", nil, "A")
assert(
  api.nvim_eval_statusline(vim.wo.winbar, { winid = first, use_winbar = true }).str == "移行 100%  ·  small · high"
)
key("i")
local draft = check("mimori-input", first)
-- Reopening a draft must also pick up changes made while viewing the
-- conversation. A visible fragment can start in the middle of a fence.
assert(not history():find("count", 1, true))
local function stream(text)
  transcript = text
  mimori.refresh()
  assert(check("mimori-input", first) == draft and api.nvim_get_current_line() == "")
end
local code = ("local item = 19\n"):rep(100)
stream("~~~lua\n" .. code .. "local last = 23\n~~~")
assert(history("@number.lua"):find("23", 1, true))
stream("~~~lua\n" .. code .. "local last = 24\n~~~")
assert(history("@number.lua"):find("24", 1, true))
stream("~~~unavailable\n" .. code .. "local last = 25\n~~~")
assert(history("@number.lua") == "" and history():find("last = 25", 1, true))
stream("~~~lua\n" .. code:rep(24) .. "local last = 26\n~~~")
assert(history("Normal"):find("last = 26", 1, true))
vim.treesitter.stop(chat)
stream("~~~lua\nlocal last = 27\n~~~")
assert(history("Normal"):find("last = 27", 1, true))
vim.treesitter.start(chat, "markdown")
stream("~~~lua\nlocal last = 28\n~~~")
assert(history("@number.lua") == "28")
stream(nil)
assert(vim.wo.winbar == "移行 100%%  ·  small · high")
vim.cmd("MimoriMode plan")
assert(history():find("Reply · Plan", 1, true))
vim.cmd("MimoriMode default")
assert(not history():find("Reply · Plan", 1, true))
key("iunsent<Esc>q")
assert(check("mimori", first) == chat)
key("i")
assert(check("mimori-input", first) == draft and api.nvim_get_current_line() == "unsent")
key("o/btw<CR>")
api.nvim_set_current_line("/name　別件")
key("<CR>")
assert(not pending and vim.wo.winbar == "別件  ·  small · high")
key("iaside<C-s>")
assert(pending.request.Title == "別件" and rows[1].Title == "移行 100%")
check("mimori-input", first)
assert(history():find("Answer A", 1, true))
rows[4] = { ID = "fork", ParentID = "A", Title = "別件", Cwd = root, Status = "completed", Native = "fork" }
acknowledge("btw", "aside", "fork")
check("mimori", first)
assert(vim.b.mimori_thread == "codex/fork")
key("q")
assert(check("mimori", first) == chat)
key("i")
assert(check("mimori-input", first) == draft and api.nvim_get_current_line() == "unsent")
vim.cmd.stopinsert()
api.nvim_win_set_cursor(first, { 1, 2 })
mimori.toggle()
check()
mimori.toggle()
local second = right
assert(check("mimori-input", second) == draft and api.nvim_win_get_cursor(second)[2] == 2)

-- Late sends must not steal focus, reopen the panel or displace another chat.
key("<C-s>")
api.nvim_set_current_win(editor)
acknowledge("send", "unsent", "A")
assert(check("mimori") == chat and right == second)
api.nvim_set_current_win(right)
key("i")
key("ihidden<C-s>")
mimori.toggle()
acknowledge("send", "hidden", "A")
check()
mimori.toggle()
local third = right
assert(check("mimori", third) == chat)
key("i")
key("iswitched<C-s>")
-- Selecting a saved branch can be the first visit to its parent in this editor.
mimori.open({ profile = "codex", id = "old" })
key("q")
local other = check("mimori", third)
assert(vim.b.mimori_thread == "codex/B")
assert(vim.wo.winbar == "Second  ·  resolved")
acknowledge("send", "switched", "A")
assert(check("mimori", third) == other and vim.b.mimori_thread == "codex/B")
-- The mounted reply is the only visible target for a selection from the editor.
key("i")
key("iBefore<Esc>")
local reply = check("mimori-input", third)
assert(history():find("Answer B", 1, true) and not history():find("Answer A", 1, true))
api.nvim_set_current_win(editor)
vim.cmd("1MimoriSend Review")
assert(check("mimori-input", third) == reply and vim.b.mimori_thread == "codex/B")
assert(
  table.concat(api.nvim_buf_get_lines(reply, 0, -1, false), "\n") == "Before\n\nsample.txt:1-1\nReview\n\nunsaved work"
)
key("q")
assert(check("mimori", third) == other)
key("<BS>")
assert(check("mimori-list", third) == list)
vim.cmd("MimoriNew")
check("mimori-input", third)
assert(api.nvim_get_current_line() == "delayed" and not pending)
assert(vim.wo.winbar:find("New session", 1, true))
key("o/name " .. ("長"):rep(72) .. "<CR>")
local bar = vim.wo.winbar
assert(
  bar:find("長", 1, true) and bar:find("…  ·  ", 1, true) and fn.strdisplaywidth(bar) <= api.nvim_win_get_width(0)
)
key("o/name " .. ("長"):rep(73) .. "<CR>")
assert(vim.wo.winbar == bar and api.nvim_get_current_line() == "delayed" and not pending)
key("q")
assert(check("mimori-list", third) == list)
key("q")
check()
api.nvim_buf_delete(list, { force = true })
mimori.toggle()
assert(check("mimori-list", right) ~= list)
mimori.toggle()
check()
local finish_work
client.list_work = function(_, _, done)
  finish_work = done
end
vim.cmd("MimoriWork")
local work = check("mimori-work", right)
mimori.toggle()
finish_work({})
check()
mimori.toggle()
assert(check("mimori-work", right) == work and api.nvim_buf_get_lines(work, 1, 2, false)[1] == "No work")
key("q")
check()
fn.delete(root, "rf")
print("Single-window panel, draft recovery, /btw and late sends passed")
