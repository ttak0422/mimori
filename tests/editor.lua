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
local installed = { codex = true, ["claude-code"] = true }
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
  ["claude-code"] = {
    ID = "same",
    Native = "private-b",
    Cwd = other,
    Title = "仕事 B",
    Status = "waiting",
    Run = "current",
    Approvals = 1,
  },
}
vim.fn["goda#register"] = function() end
client.request = function(p, q, cb)
  table.insert(calls, { p.id, q })
  local r = rows[p.id]
  if fail[p.id] then
    cb({ Error = "gone" })
    return
  end
  if q.Op == "probe" then
    assert(p.id == "codex" or p.id == "claude-code", "probed a legacy route")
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
  assert(not available.claude and not available.bedrock, "offered a legacy route")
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
assert(#snap.threads == 2 and snap.threads[1].ref.profile == "claude-code")
assert(not vim.inspect(snap):find("private", 1, true))
for width = 1, 22 do
  for _, row in ipairs(status.rows(snap, { width = width, limit = 1 })) do
    assert(vim.fn.strdisplaywidth(row.text) <= width)
  end
end
off()
local count = updates
rows["claude-code"].Status, rows["claude-code"].Run, rows["claude-code"].Approvals = "completed", "", 0
mimori.refresh()
assert(count == updates and notices[1]:find("Done"))
fail["claude-code"] = true
mimori.refresh()
snap = status.snapshot()
assert(#snap.threads == 2 and snap.errors["claude-code"] == "gone" and snap.threads[1].stale)
fail["claude-code"] = nil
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

-- Exercise the work queue and real Vimscript callback without a harness.
local requests, before_work = {}, #calls
vim.fn["goda#notify"] = function(name, method, dir, project_name, ticket)
  assert(name == "mimori" and method == "list" and dir == root)
  table.insert(requests, { project = project_name, ticket = ticket })
  return 1
end
local work = {
  id = "work-id",
  project = "editor",
  title = "進捗",
  status = "blocked",
  tasks = { { id = "1", title = "tests", done = true }, { id = "2", title = "review", done = false } },
  sessions = { { provider = "codex", id = "session-id" } },
  recent = { { kind = "report", text = "Tested" } },
}
vim.cmd("MimoriWork")
vim.cmd("MimoriWork editor")
assert(#requests == 1 and requests[1].project == "")
vim.fn.MimoriWorkResult(requests[1].ticket, {}, "")
assert(requests[2].project == "editor" and lines():find("Loading"))
vim.fn.MimoriWorkResult(requests[2].ticket, { work }, "")
assert(vim.bo.filetype == "mimori-work" and not vim.bo.modifiable and not vim.bo.swapfile)
for _, word in ipairs({ "blocked", "editor", "進捗", "work-id", "[x] 1", "[ ] 2", "session-id", "Tested" }) do
  assert(lines():find(word, 1, true), lines())
end
key("r")
vim.fn.MimoriWorkResult(requests[3].ticket, {}, "database locked")
assert(lines():find("database locked") and lines():find("進捗"))
vim.cmd("MimoriRefresh")
assert(requests[4].project == "editor")
key("q")
vim.cmd("MimoriWork other")
vim.fn.MimoriWorkResult(requests[4].ticket, { work }, "")
assert(not lines():find("進捗"))
vim.fn.MimoriWorkResult(requests[5].ticket, {}, "")
assert(lines():find("No work"))
key("q")
local failure
mimori.list_work(nil, function(items, err)
  assert(not items)
  failure = err
end)
vim.fn.MimoriWorkResult(requests[6].ticket, {}, "unavailable")
assert(failure == "unavailable" and #calls == before_work and #choices == 0)

vim.cmd("MimoriNew unpublished")
header_contains("Choose harness")
assert(vim.fn.filereadable(root .. "/default-profile") == 0)
assert(vim.deep_equal(choices, { { codex = "Codex", ["claude-code"] = "Claude Code" } }))
selection = "codex"
vim.cmd("MimoriProfile")
header_contains("Codex")
assert(lines() == "unpublished")
key("<Esc>q")
vim.cmd("MimoriNew")
header_contains("Codex")
assert(lines() == "unpublished")
selection = "claude-code"
vim.cmd("MimoriProfile")
header_contains("Claude Code")
local first_send = #calls + 1
key("<Esc><CR>")
assert(calls[first_send][1] == "claude-code" and calls[first_send][2].Op == "send")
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
mimori.open({ profile = "claude-code", id = "same" })
assert(lines():find("content claude-code", 1, true))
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
header_contains("Claude Code")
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
fail["claude-code"] = true
vim.cmd("MimoriNew unavailable")
header_contains("Choose harness")
assert(#choices == 3 and vim.fn.readfile(root .. "/default-profile")[1] == "claude-code:claude-code")
assert(lines() == "unavailable")
key("<Esc>q")
fail["claude-code"] = nil
rows["claude-code"].Status, rows["claude-code"].Draft, rows["claude-code"].Native, rows["claude-code"].Result =
  "failed", "retry my input", "", "outcome"
mimori.open({ profile = "claude-code", id = "same" })
assert(lines():find("edit your draft", 1, true))
vim.cmd("MimoriSend")
header_contains("Claude Code")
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
-- A single CLI still needs explicit confirmation. Cancel leaves no default.
installed.codex = true
vim.cmd("MimoriProfile")
assert(vim.deep_equal(choices[4], { codex = "Codex" }))
assert(vim.fn.filereadable(file) == 0)
selection = "codex"
vim.cmd("MimoriProfile")
header_contains("Codex")
assert(lines() == "needs-harness" and vim.fn.readfile(file)[1] == "codex:codex")
vim.cmd("tabnew")
vim.cmd("MimoriNew reused")
header_contains("Codex")
assert(#choices == 5)
-- Simulate a different editor changing the same environment's choice.
installed["claude-code"] = true
vim.fn.writefile({ "claude-code:claude-code" }, file)
vim.cmd("tabnew")
vim.cmd("MimoriNew shared")
header_contains("Claude Code")
assert(#choices == 5 and lines() == "shared")
local sent = 0
for _, call in ipairs(calls) do
  if call[2].Op == "send" then
    sent = sent + 1
  end
end
assert(sent == 2, "retried an ambiguous send")

-- A previous account choice cannot silently opt in to the CLI's current login.
-- Existing replies stay on the original route, even with matching thread IDs.
installed = { ["claude-code"] = true }
for _, id in ipairs({ "claude", "bedrock" }) do
  vim.cmd("tabnew")
  local previous = id .. ":" .. id
  vim.fn.writefile({ previous }, file)
  selection = nil
  local before = #choices
  vim.cmd("MimoriNew keep")
  header_contains("Choose harness")
  assert(#choices == before + 1 and vim.deep_equal(choices[#choices], { ["claude-code"] = "Claude Code" }))
  assert(vim.fn.readfile(file)[1] == previous and lines() == "keep")
  selection = "claude-code"
  vim.cmd("MimoriProfile")
  header_contains("Claude Code")
  assert(vim.fn.readfile(file)[1] == "claude-code:claude-code" and lines() == "keep")
  key("<Esc>q")

  local ref = { profile = id, id = "same" }
  rows[id] = { ID = ref.id, Native = "legacy", Cwd = project, Title = id, Status = "completed", Run = "" }
  mimori.refresh()
  assert(status.find(ref))
  mimori.open(ref)
  vim.cmd("MimoriSend reply")
  header_contains("(legacy)")
  local next_call = #calls + 1
  key("<Esc><CR>")
  local call = calls[next_call]
  assert(call[1] == id and call[2].Op == "send" and call[2].ID == ref.id)
  assert(vim.fn.readfile(file)[1] == "claude-code:claude-code")
  vim.cmd("bwipeout!")
  -- Retrying a failed launch creates a new thread. Require an explicit choice.
  rows[id].Native, rows[id].Status, rows[id].Draft, rows[id].Result = "", "failed", "retry", "outcome"
  mimori.open(ref)
  vim.cmd("MimoriSend")
  header_contains("Choose harness")
  assert(lines() == "retry")
  key("<Esc>q")
end
local profiles = require("mimori.profiles")
for _, entries in ipairs({ { "future:future" }, { "claude:bedrock" }, { "codex:codex", "unexpected" } }) do
  vim.fn.writefile(entries, file)
  local profile, err = profiles.preferred()
  assert(not profile and err and vim.deep_equal(vim.fn.readfile(file), entries))
end
vim.fn.writefile({ "claude-code:claude-code" }, file)

-- :bdelete leaves a valid but unloaded handle. Opening it as a normal buffer
-- would enable swap and modelines and drop the buffer-local mappings.
local function scratch(ft, action)
  assert(vim.bo.filetype == ft and vim.bo.buftype == "nofile", vim.bo.filetype)
  assert(not vim.bo.swapfile and not vim.bo.undofile and not vim.bo.modeline)
  assert(vim.fn.maparg(action, "n", false, true).buffer == 1, action)
end
vim.cmd("tabnew")
local ref = { profile = "bedrock", id = "test" }
rows.bedrock = { ID = ref.id, Native = "native", Cwd = project, Title = "Test", Status = "completed" }
vim.cmd("Mimori")
vim.cmd("bdelete!")
vim.cmd("Mimori")
scratch("mimori-list", "<CR>")
mimori.open(ref)
vim.cmd("bdelete!")
mimori.open(ref)
scratch("mimori", "y")
assert(lines():find("content bedrock", 1, true))
vim.cmd("MimoriSend discarded")
vim.cmd("bdelete!")
vim.cmd("MimoriSend first")
scratch("mimori-input", "<CR>")
assert(lines() == "first")

-- Wipe a sending draft and create a replacement before the response arrives.
local request, acknowledge = client.request
client.request = function(p, q, cb)
  if q.Op == "send" then
    acknowledge = cb
    return
  end
  request(p, q, cb)
end
key("<Esc><CR>")
assert(acknowledge and not vim.bo.modifiable)
vim.cmd("bwipeout!")
vim.cmd("MimoriSend replacement")
local replacement = api.nvim_get_current_buf()
client.request = request
acknowledge({ ID = ref.id, Threads = { rows.bedrock } })
key("<Esc>q")
vim.cmd("MimoriSend")
assert(api.nvim_get_current_buf() == replacement and lines() == "replacement" and vim.bo.modifiable)

-- Both ordinary free text and Other should stay out of Neovim's persisted
-- input history. Keep an unrelated entry to catch global history clearing.
local question = require("mimori.questions")
local prompt = { Questions = { { ID = "q", Text = "Which option?" } } }
local answers
local function ask()
  vim.cmd.stopinsert()
  question.answer(prompt, function(reply)
    answers = reply
  end)
  local buf = api.nvim_get_current_buf()
  assert(buf ~= replacement and vim.bo.buftype == "nofile" and vim.bo.bufhidden == "wipe")
  assert(not vim.bo.swapfile and not vim.bo.undofile and not vim.bo.modeline)
  return buf
end
vim.fn.histadd("input", "unrelated")
local history = vim.fn.histnr("input")
local answer_buf = ask()
key("icancelled-marker<Esc>")
assert(not answers and not api.nvim_buf_is_valid(answer_buf) and api.nvim_get_current_buf() == replacement)
answer_buf = ask()
key("ianswer-marker<CR>")
assert(answers.q[1] == "answer-marker" and not api.nvim_buf_is_valid(answer_buf))
answers = nil
prompt.Questions[1].Options, prompt.Questions[1].AllowOther = { "Red" }, true
vim.ui.select = function(items, _, choose)
  assert(items[2] == "Other…")
  choose(items[2], 2)
end
answer_buf = ask()
key("iother-marker<CR>")
assert(answers.q[1] == "other-marker" and not api.nvim_buf_is_valid(answer_buf))
answers = nil
prompt.Questions[1].Secret = true
vim.fn.feedkeys(vim.keycode("secret-marker<CR>"), "nt")
question.answer(prompt, function(reply)
  answers = reply
end)
assert(answers.q[1] == "secret-marker" and api.nvim_get_current_buf() == replacement)
assert(vim.fn.histnr("input") == history and vim.fn.histget("input", -1) == "unrelated")
local shada = root .. "/test.shada"
vim.cmd("wshada! " .. vim.fn.fnameescape(shada))
local saved = table.concat(vim.fn.readfile(shada, "b"), "\n")
assert(saved:find("unrelated", 1, true))
for _, marker in ipairs({ "cancelled-marker", "answer-marker", "other-marker", "secret-marker" }) do
  assert(not saved:find(marker, 1, true))
end
vim.fn.delete(root, "rf")
print("Profiles, draft ownership, buffer recovery, status, ambiguous send and private answers passed")
