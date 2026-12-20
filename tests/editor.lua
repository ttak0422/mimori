-- Exercise the editor against a deterministic transport, without Komado,
-- provider credentials, a daemon or the user's real state directory.
local api = vim.api
vim.opt.runtimepath:prepend(arg[1] or ".")
local mimori = require("mimori")
local status = require("mimori.status")
local client = require("mimori.client")
local root = vim.fn.tempname()
local notices = {}
vim.notify = function(msg)
  table.insert(notices, msg)
end
local choices, calls, fail = {}, {}, {}
local installed = { codex = true, claude = true }
local project = root .. "/project"
local other = root .. "/project-b"
for _, dir in ipairs({ project, other }) do
  vim.fn.mkdir(dir, "p", 448)
  vim.fn.writefile({ "first", "second", "third" }, dir .. "/sample.txt")
end
local rows = {
  codex = {
    ID = "same",
    Native = "private-a",
    Cwd = project,
    Title = "仕事 A",
    Status = "completed",
    Transcript = "private",
  },
  claude = {
    ID = "same",
    Native = "private-b",
    Cwd = other,
    Title = "仕事 B",
    Status = "waiting",
    Run = "current",
    Approvals = 1,
  },
}
client.setup = function() end
client.request = function(p, q, cb)
  table.insert(calls, { p.id, q })
  local r = rows[p.id]
  if fail[p.id] then
    cb({ Error = "gone" })
    return
  end
  if q.Op == "probe" then
    cb(installed[p.id] and {} or { Error = "not installed" })
    return
  end
  if q.Op == "send" then
    cb({ Error = "Ambiguous send" })
    return
  end
  assert(q.Op == "list")
  cb({
    Threads = { vim.deepcopy(r) },
    ID = q.ID,
    Text = q.ID and "content " .. p.id or nil,
    Draft = q.ID and r.Draft or nil,
  })
end
local mappings = vim.fn.maparg("y", "n")
local opts = {
  state_dir = root,
  interval = 100,
}
mimori.setup(opts)
mimori.setup(opts)
assert(not pcall(mimori.setup, { state_dir = root .. "-other" }))
assert(mappings == vim.fn.maparg("y", "n"))
local selection
vim.ui.select = function(items, opts, callback)
  local available, index = {}, nil
  for i, item in ipairs(items) do
    available[item.id] = opts.format_item(item)
    if item.id == selection then
      index = i
    end
  end
  assert(not selection or index, "unavailable harness")
  table.insert(choices, available)
  callback(items[index], index)
end
local updates = 0
local off = status.subscribe(function(s)
  updates = updates + 1
  s.threads = {} -- caller mutation must not affect the cache
end)
local snap = status.snapshot()
assert(#snap.threads == 2 and snap.threads[1].ref.profile == "claude")
assert(not vim.inspect(snap):find("private", 1, true))
for width = 1, 22 do
  for _, row in ipairs(status.rows(snap, { width = width, limit = 1 })) do
    assert(vim.fn.strdisplaywidth(row.text) <= width)
  end
end
off()
local count = updates
rows.claude.Status, rows.claude.Run, rows.claude.Approvals = "completed", "", 0
mimori.refresh()
assert(count == updates and notices[1]:find("Done"))
fail.claude = true
mimori.refresh()
snap = status.snapshot()
assert(#snap.threads == 2 and snap.errors.claude == "gone" and snap.threads[1].stale)
fail.claude = nil
mimori.refresh()
assert(not next(status.snapshot().errors))
local function lines()
  return table.concat(api.nvim_buf_get_lines(0, 0, -1, false), "\n")
end
local function key(keys)
  vim.cmd("stopinsert")
  vim.fn.feedkeys(vim.keycode(keys), "xt")
end
local function header_contains(label)
  assert(
    vim.bo.filetype == "mimori-input" and vim.b.mimori_header:find(label, 1, true),
    vim.inspect(vim.b.mimori_header)
  )
end
vim.cmd("MimoriNew unpublished")
header_contains("Choose harness")
assert(vim.fn.filereadable(root .. "/default-profile") == 0)
assert(#choices == 1 and choices[1].codex and choices[1].claude and not choices[1].bedrock)
selection = "codex"
vim.cmd("MimoriProfile")
header_contains("Codex")
assert(lines() == "unpublished")
key("<Esc>q")
vim.cmd("MimoriNew")
header_contains("Codex")
assert(lines() == "unpublished")
selection = "claude"
vim.cmd("MimoriProfile")
header_contains("Claude")
local first_send = #calls + 1
key("<Esc><CR>")
assert(calls[first_send][1] == "claude" and calls[first_send][2].Op == "send")
assert(lines() == "unpublished" and vim.bo.modifiable)
key("q")
mimori.open({ profile = "codex", id = "same" })
assert(lines():find("content codex", 1, true))
vim.cmd("MimoriSend draft")
header_contains("Codex")
key("<Esc>q")
vim.cmd("tabnew")
local second_tab = api.nvim_get_current_tabpage()
local file_win = api.nvim_get_current_win()
vim.cmd.edit(other .. "/sample.txt")
mimori.open({ profile = "claude", id = "same" })
assert(lines():find("content claude", 1, true))
api.nvim_set_current_win(file_win)
vim.cmd.edit(project .. "/sample.txt")
vim.cmd("1,2MimoriSend review")
assert(api.nvim_get_current_win() == file_win and notices[#notices]:find("outside"))
vim.cmd.edit(other .. "/sample.txt")
vim.cmd("2,3MimoriSend review")
header_contains("仕事 B")
assert(lines() == "sample.txt:2-3\nreview\n\nsecond\nthird", lines())
key("<Esc>q")
vim.cmd("MimoriNew newer")
header_contains("Claude")
assert(#choices == 3)
key("<Esc>")
local draft_win = api.nvim_get_current_win()
api.nvim_win_set_cursor(draft_win, { 1, 2 })
mimori.open({ profile = "codex", id = "same" })
assert(api.nvim_get_current_tabpage() ~= second_tab and lines():find("content codex", 1, true))
api.nvim_set_current_tabpage(second_tab)
assert(api.nvim_get_current_win() == draft_win and lines() == "newer" and api.nvim_win_get_cursor(0)[2] == 2)
key("q")
vim.cmd("tabprevious")
vim.cmd("MimoriSend")
header_contains("Codex")
assert(lines() == "draft")
local from = #calls
key("<Esc><CR>")
assert(calls[from + 1][1] == "codex" and calls[from + 1][2].ID == "same")
assert(lines() == "draft" and vim.bo.modifiable)
vim.cmd("tabnew")
fail.claude = true
vim.cmd("MimoriNew unavailable")
header_contains("Choose harness")
assert(#choices == 3 and vim.fn.readfile(root .. "/default-profile")[1] == "claude:claude")
assert(lines() == "unavailable")
key("<Esc>q")
fail.claude = nil
rows.claude.Status, rows.claude.Draft, rows.claude.Native, rows.claude.Result =
  "failed", "retry my input", "", "outcome"
mimori.open({ profile = "claude", id = "same" })
assert(lines():find("edit your draft", 1, true))
vim.cmd("MimoriSend")
header_contains("Claude")
assert(lines() == "retry my input")
assert(not vim.inspect(status.snapshot()):find("retry my input", 1, true))
-- With no state and no installed CLI, keep the text without a fallback.
vim.cmd("tabnew")
local file = root .. "/default-profile"
vim.fn.delete(file)
installed = {}
selection = nil
vim.cmd("MimoriNew needs-harness")
header_contains("Choose harness")
assert(lines() == "needs-harness" and #choices == 3 and vim.fn.filereadable(file) == 0)
-- A single non-CLI option must still be confirmed. Cancel leaves no default.
installed.bedrock = true
vim.cmd("MimoriProfile")
assert(choices[4].bedrock and not choices[4].codex and not choices[4].claude)
assert(vim.fn.filereadable(file) == 0)
selection = "bedrock"
vim.cmd("MimoriProfile")
header_contains("Bedrock")
assert(lines() == "needs-harness" and vim.fn.readfile(file)[1] == "bedrock:bedrock")
-- Simulate a different editor changing the same environment's choice.
installed.claude = true
vim.fn.writefile({ "claude:claude" }, file)
vim.cmd("tabnew")
vim.cmd("MimoriNew shared")
header_contains("Claude")
assert(#choices == 5 and lines() == "shared")
local sent = 0
for _, call in ipairs(calls) do
  if call[2].Op == "send" then
    sent = sent + 1
  end
end
assert(sent == 2, "retried an ambiguous send")
vim.fn.delete(root, "rf")
print("Profiles, cross-tab drafts, retained state, unsubscribe and ambiguous send passed")
