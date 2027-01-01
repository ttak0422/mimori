-- Exercise the editor against a deterministic transport, without Komado,
-- provider credentials, a daemon or the user's real state directory.
local api = vim.api
vim.opt.runtimepath:prepend(arg[1] or ".")
local mimori = require("mimori")
local status = require("mimori.status")
local client = require("mimori.client")
local transport_request = client.request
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
    Text = q.ID and (r.Text or "content " .. p.id) or nil,
    Draft = q.ID and r.Draft or nil,
  })
end
local mappings = vim.fn.maparg("y", "n")
local opts = {
  state_dir = root,
  interval = 100,
}
assert(not pcall(mimori.setup, { history = "false" }))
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
do
  local t = snap.threads[1]
  t.unread, t.pinned, t.plan, t.queued = true, true, true, 2
  local label = "● ★ Plan · 仕事 B  +2 queued"
  local full = status.rows(snap)[1]
  local compact = status.rows(snap, { show_status = false, limit = 1 })
  assert(full.text == "Approval  " .. label and compact[1].text == label)
  assert(compact[1].hl == "MimoriWaiting" and vim.deep_equal(compact[1].ref, t.ref))
  assert(#compact == 2 and compact[2].text == "+1 more" and not compact[2].ref)
  assert(status.rows(snap, { show_status = false, width = 5 })[1].text == "● ★ …")
end
for width = 1, 22 do
  for _, row in ipairs(status.rows(snap, { width = width, limit = 1 })) do
    assert(vim.fn.strdisplaywidth(row.text) <= width)
  end
end
do
  assert(status.truncate("仕事と編集", 5) == "仕事…")
  assert(status.truncate("仕事と編集", 6) == "仕事…")
  assert(status.truncate("仕事", 4) == "仕事")
  assert(status.truncate("仕事", 0) == "")
  assert(status.truncate("仕事", 1) == "…")
  local accented = "e" .. vim.fn.nr2char(0x301)
  assert(status.truncate(accented .. "dit", 2) == accented .. "…")
  local gear = "⚙" .. vim.fn.nr2char(0xfe0f)
  assert(status.truncate("a" .. gear .. "abc", 3) == "a…")
  local tabbed = "a\tlong"
  assert(status.truncate(tabbed, vim.fn.strdisplaywidth("a\t") + 1) == "a\t…")
  local old = vim.o.ambiwidth
  vim.o.ambiwidth = "double"
  assert(status.truncate("仕事", 1) == "")
  assert(status.truncate("仕事", 2) == "…")
  vim.o.ambiwidth = old
end
off()
local count = updates
rows["claude-code"].Status, rows["claude-code"].Run, rows["claude-code"].Approvals = "completed", "", 0
mimori.refresh()
assert(count == updates and #notices == 0, "a completed turn should be silent")
do
  local t = rows["claude-code"]
  local function transition(state, run, approvals, questions)
    t.Status, t.Run, t.Approvals, t.Questions = state, run, approvals, questions
    mimori.refresh()
  end
  transition("stopping", "stop")
  transition("interrupted", "")
  assert(#notices == 0, "a stopped turn should be silent")
  transition("running", "ask")
  transition("waiting", "ask", 1)
  transition("waiting", "ask", 0, 1)
  mimori.refresh()
  assert(#notices == 2 and notices[1]:find("Approval") and notices[2]:find("Question"))
  transition("failed", "")
  transition("running", "disconnect")
  transition("disconnected", "")
  assert(#notices == 4 and notices[3]:find("Failed") and notices[4]:find("Disconnected"))
  transition("completed", "", 0)
end
fail["claude-code"] = true
mimori.refresh()
snap = status.snapshot()
assert(#snap.threads == 2 and snap.errors["claude-code"] == "gone" and snap.threads[1].stale)
fail["claude-code"] = nil
mimori.refresh()
assert(not next(status.snapshot().errors))
do
  local original = client.request
  local title = "保存時の親"
  client.request = function(p, q, cb)
    if p.id ~= "codex" then
      return original(p, q, cb)
    end
    cb({
      Threads = {
        { ID = "review", Title = "Read-only review", ReviewID = "receipt", ParentID = "same", Status = "completed" },
        { ID = "same", Title = title, ReviewChild = "review", Status = "completed" },
      },
    })
  end
  mimori.refresh()
  local saved = status.snapshot()
  title = "変更後の親"
  mimori.refresh()
  local function review_title(snapshot)
    for _, row in ipairs(status.rows(snapshot, { show_status = false })) do
      if row.ref.id == "review" then
        return row.text
      end
    end
  end
  assert(review_title(saved) == "↳ Review · 保存時の親")
  assert(review_title(status.snapshot()) == "↳ Review · 変更後の親")
  client.request = original
  mimori.refresh()
end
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

-- Older daemons ignore extra fields. Never retry a named send as a
-- regular send, which would expose the first line as the session title.
do
  local sent = {}
  vim.fn["goda#notify"] = function(_, method, ticket, encoded)
    assert(method == "request")
    table.insert(sent, vim.json.decode(encoded))
    client.result(ticket, { Error = "unknown operation" })
    return 1
  end
  for _, op in ipairs({ "send", "btw", "rename" }) do
    local err
    transport_request(
      { id = "codex", provider = "codex", dir = root },
      { Op = op, Title = "UI", Model = "small", Plan = true },
      function(r)
        err = r.Error
      end
    )
    assert(err:find("No message sent", 1, true))
    local q = sent[#sent]
    assert(q.Op == (op == "rename" and op or op .. "-named") and q.Title == "UI" and q.Plan and q.Model == "small")
  end
  for _, enabled in ipairs({ false, true }) do
    local err
    transport_request(
      { id = "codex", provider = "codex", dir = root },
      { Op = "send", Reviews = enabled, Title = "Review", Model = "small", Plan = true },
      function(r)
        err = r.Error
      end
    )
    assert(err:find("review settings", 1, true) and err:find("No message sent", 1, true))
    local q = sent[#sent]
    assert(q.Op == "send-reviews" and q.Reviews == enabled and q.Title == "Review" and q.Plan and q.Model == "small")
  end
  assert(#sent == 5)
end

-- A full-screen session keeps unsaved edits, the window layout and cursor
-- intact, even when the next tab to its right is not the originating tab.
local origin = api.nvim_get_current_tabpage()
vim.cmd("tabnew")
api.nvim_set_current_tabpage(origin)
vim.cmd("vnew")
api.nvim_buf_set_lines(0, 0, -1, false, { "unsaved text" })
api.nvim_win_set_cursor(0, { 1, 3 })
local editor, layout = api.nvim_get_current_win(), vim.fn.winlayout()
local listed = vim.fn.getbufinfo({ buflisted = 1 })
local function back_in_editor()
  assert(api.nvim_get_current_tabpage() == origin and api.nvim_get_current_win() == editor)
  assert(lines() == "unsaved text" and vim.bo.modified and api.nvim_win_get_cursor(0)[2] == 3)
  assert(vim.deep_equal(layout, vim.fn.winlayout()) and #api.nvim_list_tabpages() == 2)
  assert(#vim.fn.getbufinfo({ buflisted = 1 }) == #listed, "session left an empty buffer")
end
-- Toggle changes focus only, even with a draft and another editing window.
do
  local original = api.nvim_get_current_buf()
  local function check_editor()
    assert(api.nvim_get_current_tabpage() == origin and api.nvim_get_current_win() == editor)
    assert(api.nvim_win_get_buf(editor) == original and lines() == "unsaved text" and vim.bo.modified)
    assert(api.nvim_win_get_cursor(editor)[2] == 3 and vim.deep_equal(layout, vim.fn.winlayout()))
  end
  vim.cmd("MimoriToggle")
  assert(vim.bo.filetype == "mimori-list")
  local tab = api.nvim_get_current_tabpage()
  local main = api.nvim_get_current_win()
  mimori.open({ profile = "codex", id = "same" })
  local chat = api.nvim_get_current_buf()
  key("i")
  vim.cmd.stopinsert()
  local input = api.nvim_get_current_win()
  api.nvim_buf_set_lines(0, 0, -1, false, { "unsent" })
  api.nvim_win_set_cursor(input, { 1, 2 })
  local view = vim.fn.winlayout()
  for _ = 1, 2 do
    vim.cmd("MimoriToggle")
    check_editor()
    mimori.toggle()
    assert(api.nvim_get_current_tabpage() == tab and api.nvim_get_current_win() == input)
    assert(lines() == "unsent" and api.nvim_win_get_cursor(input)[2] == 2)
    assert(api.nvim_win_get_buf(main) == chat and vim.deep_equal(view, vim.fn.winlayout()))
    assert(#api.nvim_list_tabpages() == 3)
  end
  vim.cmd("bwipeout!")
  key("q")
  back_in_editor()
end
-- Split mode leaves both windows in place. Keep a direct :Mimori as a
-- valid entry point, even when the first toggle comes from its list.
do
  local layout_api = require("mimori.layout")
  local buf = api.nvim_create_buf(false, true)
  vim.bo[buf].filetype = "mimori-list"
  local win = layout_api.show(buf, false, "right")
  local split_layout = vim.fn.winlayout()
  assert(layout_api.toggle("right") and api.nvim_get_current_win() == editor)
  assert(layout_api.toggle("right") and api.nvim_get_current_win() == win)
  assert(vim.deep_equal(split_layout, vim.fn.winlayout()))
  assert(layout_api.toggle("right") and api.nvim_get_current_win() == editor)
  api.nvim_win_close(win, false)
  back_in_editor()
end
rows.codex.Text = ("a line\n"):rep(100) .. "latest answer"
vim.o.splitkeep = "screen"
vim.cmd("Mimori")
local session, main = api.nvim_get_current_tabpage(), api.nvim_get_current_win()
local height = api.nvim_win_get_height(main)
assert(session ~= origin and #api.nvim_tabpage_list_wins(session) == 1)
assert(api.nvim_win_get_width(main) == vim.o.columns and height >= vim.o.lines - 3)
api.nvim_set_current_win(editor)
vim.cmd("Mimori")
assert(api.nvim_get_current_win() == main)
vim.fn.search("仕事 A", "cw")
key("<CR>")
assert(api.nvim_get_current_win() == main and lines():find("latest answer"))
key("G")
vim.cmd.redraw()
local last = api.nvim_buf_line_count(0)
key("i")
vim.cmd.redraw()
local input = api.nvim_get_current_win()
assert(vim.bo.filetype == "mimori-input" and api.nvim_win_get_height(input) <= 5)
assert(vim.fn.getwininfo(main)[1].botline == last, "reply hid the latest answer")
assert(#api.nvim_tabpage_list_wins(session) == 2 and api.nvim_win_get_height(main) >= height * 0.75)
vim.cmd("wincmd =")
assert(api.nvim_win_get_height(input) <= 5, "equalizing windows expanded the reply")
key("<Esc>q")
assert(api.nvim_get_current_win() == main and api.nvim_win_get_height(main) == height)
key("20G")
key("i")
vim.cmd("bwipeout!")
assert(api.nvim_win_get_cursor(main)[1] == 20, "reply scrolled away from earlier messages")
key("<BS>")
assert(vim.bo.filetype == "mimori-list" and api.nvim_get_current_win() == main)
-- A sticky panel and floating notifications may both be present in Nagi.
local sidebar = api.nvim_open_win(api.nvim_create_buf(false, true), false, { split = "right", width = 20 })
vim.wo[sidebar].winfixwidth = true
api.nvim_open_win(api.nvim_create_buf(false, true), false, {
  relative = "editor",
  row = 0,
  col = 0,
  height = 1,
  width = 10,
  focusable = false,
})
key("q")
back_in_editor()
-- Keep a real split that was opened alongside the session.
vim.cmd("Mimori")
local view = api.nvim_get_current_win()
local extra = api.nvim_open_win(api.nvim_win_get_buf(editor), false, { split = "right" })
key("q")
assert(not api.nvim_win_is_valid(view) and api.nvim_get_current_win() == extra)
vim.cmd("tabclose")
api.nvim_set_current_tabpage(origin)
back_in_editor()
rows.codex.Text = nil

vim.cmd("MimoriNew unpublished")
header_contains("Choose harness")
assert(api.nvim_get_current_tabpage() ~= origin and #api.nvim_tabpage_list_wins(0) == 1)
assert(vim.fn.filereadable(root .. "/default-profile") == 0)
assert(vim.deep_equal(choices, { { codex = "Codex", ["claude-code"] = "Claude Code" } }))
selection = "codex"
vim.cmd("MimoriProfile")
header_contains("Codex")
assert(lines() == "unpublished")
key("<Esc>q")
back_in_editor()
vim.cmd("Mimori")
local list_window = api.nvim_get_current_win()
key("n")
header_contains("Codex")
assert(lines() == "unpublished" and #api.nvim_tabpage_list_wins(0) == 1)
assert(api.nvim_get_current_win() == list_window)
key("<Esc>q")
assert(api.nvim_get_current_win() == list_window and vim.bo.filetype == "mimori-list")
key("q")
back_in_editor()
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
back_in_editor()
vim.cmd("bwipeout!")
vim.cmd("tabonly")

-- A delayed harness probe must not reopen a closed tab or lose the draft.
do
  vim.cmd("tabnew")
  local source = api.nvim_get_current_win()
  vim.cmd("Mimori")
  local request, pending = client.request
  client.request = function(p, q, cb)
    if q.Op == "probe" then
      pending = cb
    else
      request(p, q, cb)
    end
  end
  vim.cmd("MimoriNew delayed")
  key("q")
  client.request = request
  pending({})
  assert(api.nvim_get_current_win() == source)
  vim.cmd("MimoriNew")
  assert(lines() == "delayed")
  key("<Esc>q")
  vim.cmd("tabclose")
end
-- A stale origin must not redirect a toggle to an unrelated tab.
do
  local unrelated = api.nvim_get_current_tabpage()
  vim.cmd("tabnew")
  local source = api.nvim_get_current_tabpage()
  mimori.toggle()
  local view = api.nvim_get_current_win()
  api.nvim_set_current_tabpage(source)
  vim.cmd("tabclose")
  api.nvim_set_current_win(view)
  mimori.toggle()
  assert(api.nvim_get_current_win() == view and notices[#notices]:find("closed"))
  key("q")
  assert(api.nvim_get_current_tabpage() == unrelated)
end
mimori.open({ profile = "codex", id = "same" })
local first_tab = api.nvim_get_current_tabpage()
assert(lines():find("content codex", 1, true))
vim.cmd("MimoriSend draft")
header_contains("Codex")
key("<Esc>q")
vim.cmd("tabnew")
local file_win = api.nvim_get_current_win()
vim.cmd.edit(other .. "/sample.txt")
mimori.open({ profile = "claude-code", id = "same" })
local second_tab = api.nvim_get_current_tabpage()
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
assert(api.nvim_get_current_tabpage() == first_tab and lines():find("content codex", 1, true))
api.nvim_set_current_tabpage(second_tab)
assert(api.nvim_get_current_win() == draft_win and lines() == "newer" and api.nvim_win_get_cursor(0)[2] == 2)
key("q")
api.nvim_set_current_tabpage(first_tab)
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
-- A late or canceled picker must never change another draft or its default.
local models = require("mimori.models")
local answered, choice, opened
client.request = function(profile, q, cb)
  if q.Op == "models" then
    answered = cb
    return
  end
  request(profile, q, cb)
end
vim.ui.select = function(items, options, choose)
  if options.prompt:find("harness") then
    choose(items[1])
    return
  end
  opened = items
  choose(choice)
end
installed = { codex = true, ["claude-code"] = true }
vim.cmd("tabnew")
vim.cmd("MimoriNew retain this text")
header_contains("Harness default")
key("M")
header_contains("Loading models")
choice = "sonnet"
answered({ Models = { "sonnet", "opus", "sonnet" } })
assert(vim.deep_equal(opened, { "", "sonnet", "opus", "Enter model ID…" }))
header_contains("sonnet")
choice = nil
key("M")
answered({ Models = { "opus" } })
header_contains("sonnet")
assert(lines() == "retain this text")
key("M")
choice = "opus"
vim.cmd("tabnew")
opened = nil
answered({ Models = { "opus" } })
assert(not opened)
vim.cmd("MimoriNew another")
header_contains("sonnet")
key("M")
local late = answered
vim.cmd("MimoriProfile")
late({ Models = { "opus" } })
header_contains("Codex")
header_contains("Harness default")
assert(models.preferred(profiles.by_id["claude-code"]) == "sonnet")
vim.ui.input = function(_, done)
  done("custom/id")
end
choice = "Enter model ID…"
key("M")
answered({ Error = "offline" })
header_contains("custom/id")
assert(lines() == "another")
vim.cmd("MimoriModel --invalid")
header_contains("custom/id")
vim.cmd("MimoriModel default")
header_contains("Harness default")
assert(models.preferred(profiles.by_id.codex) == "")
vim.cmd("MimoriModel model-b")
header_contains("model-b")
key("q")
rows.codex = {
  ID = "old",
  Cwd = project,
  Model = "model-a",
  ActualModel = "resolved-a",
  Native = "old-native",
  Title = "Old",
  Status = "completed",
  Run = "",
}
mimori.refresh()
mimori.open({ profile = "codex", id = "old" })
assert(vim.wo.winbar:find("resolved-a", 1, true) and lines():find("model-a", 1, true))
vim.cmd("MimoriModel model-c")
header_contains("model-c")
assert(rows.codex.Model == "model-a")
rows.codex.Model = "other-editor"
mimori.refresh()
local before = #calls
key("ihello<Esc><CR>")
assert(#calls == before and lines() == "hello" and notices[#notices]:find("model or effort changed"))
vim.cmd("MimoriModel model-c")
key("<CR>")
assert(calls[before + 1][2].Model == "model-c" and calls[before + 1][2].PreviousModel == "other-editor")
assert(lines() == "hello")
vim.cmd("bwipeout!")
rows.codex.Model, rows.codex.Status, rows.codex.Native, rows.codex.Draft = "model-a", "failed", "", "retry"
mimori.refresh()
mimori.open({ profile = "codex", id = "old" })
vim.cmd("MimoriSend")
header_contains("model-a")
assert(lines() == "retry" and models.preferred(profiles.by_id.codex) == "model-c")
-- /model consumes one line and never sends a prompt. Both choices are
-- committed together, with effort remembered independently for each ID.
vim.cmd("tabnew")
vim.cmd("MimoriNew keep this")
local levels, select_level
local catalog = {
  Models = { "small", "large", "fixed" },
  Efforts = { small = { "low", "medium" }, large = { "medium", "high", "ultra" } },
}
vim.ui.select = function(items, options, choose)
  if options.prompt:find("Effort") then
    levels, select_level = items, choose
  else
    assert(vim.tbl_contains(items, choice))
    choose(choice)
  end
end
choice = "large"
local start = #calls
key("o/model<CR>")
header_contains("Loading models")
assert(lines() == "keep this", lines())
answered(catalog)
assert(vim.deep_equal(levels, { "", "medium", "high", "ultra" }))
select_level(nil)
header_contains("model-c")
assert(models.preferred(profiles.by_id.codex) == "model-c")
key("o/model<C-s>")
answered(catalog)
select_level("ultra")
header_contains("large · ultra")
assert(#calls == start and lines() == "keep this")
choice = "small"
key("M")
answered(catalog)
assert(vim.deep_equal(levels, { "", "low", "medium" }))
select_level("low")
header_contains("small · low")
choice = "large"
key("o/model<Esc><CR>")
answered(catalog)
assert(levels[1] == "ultra")
select_level("high")
header_contains("large · high")
choice = "fixed"
key("M")
levels = nil
answered(catalog)
assert(not levels)
header_contains("fixed")
assert(not vim.b.mimori_header:find("high"))
choice = "small"
key("M")
answered(catalog)
assert(levels[1] == "low")
select_level("medium")
vim.cmd("tabnew")
vim.cmd("MimoriNew")
header_contains("small · medium")
choice = "large"
key("i/model<CR>")
answered(catalog)
assert(levels[1] == "high" and lines() == "")
local late_level = select_level
vim.cmd("tabnew")
late_level("ultra")
vim.cmd("MimoriNew")
header_contains("small · medium")
key("idiscuss /model<CR>next line<Esc>")
assert(lines() == "discuss /model\nnext line")
assert(#calls == start + 2) -- two new draft probes
key("<CR>")
local sent_prompt = calls[start + 3][2]
assert(sent_prompt.Op == "send" and sent_prompt.Model == "small" and sent_prompt.Effort == "medium")
assert(sent_prompt.Prompt == "discuss /model\nnext line")

-- The existing thread's effort wins over the new-draft preference. An
-- external effort-only change invalidates the picker and prevents sending.
rows.codex = {
  ID = "effort",
  Cwd = project,
  Model = "small",
  Effort = "low",
  Native = "native",
  Title = "Effort",
  Status = "completed",
}
mimori.refresh()
mimori.open({ profile = "codex", id = "effort" })
assert(vim.wo.winbar:find("small · low"))
vim.cmd("MimoriSend draft")
header_contains("small · low")
choice = "small"
key("M")
answered(catalog)
assert(vim.deep_equal(levels, { "low", "medium" }))
rows.codex.Effort = "medium"
mimori.refresh()
select_level("low")
header_contains("small · low")
start = #calls
key("<CR>")
assert(#calls == start and lines() == "draft")
key("M")
answered(catalog)
select_level("low")
key("<CR>")
assert(calls[start + 1][2].Effort == "low" and calls[start + 1][2].PreviousEffort == "medium")

-- A side question uses the live parent, independently of its staged reply.
-- Keep concurrent drafts, approvals and focus separate across the two panes.
do
  local parent = { profile = "codex", id = "effort" }
  local row = rows.codex
  row.Run, row.Status, row.Approvals = "working", "waiting", 1
  mimori.refresh()
  local left = api.nvim_get_current_win()
  local original = api.nvim_get_current_buf()
  local sent, ack, child
  client.request = function(p, q, cb)
    if p.id ~= "codex" or q.Op == "probe" then
      return request(p, q, cb)
    end
    if q.Op ~= "list" then
      assert(q.Op == "btw" and q.ID == row.ID)
      sent, ack = q, cb
      return
    end
    cb({
      Threads = { row, child },
      ID = q.ID,
      Text = q.ID == row.ID and "main" or "separate",
      Draft = child and q.ID == child.ID and child.Draft or nil,
    })
  end
  key("o/btw<CR>")
  header_contains("BTW")
  header_contains("small · medium")
  assert(not sent and lines() == "" and #api.nvim_tabpage_list_wins(0) == 3)
  assert(api.nvim_win_get_position(left)[2] < api.nvim_win_get_position(0)[2])
  local branch_win, branch_layout = api.nvim_get_current_win(), vim.fn.winlayout()
  vim.cmd.stopinsert()
  mimori.toggle()
  assert(not vim.t.mimori_origin)
  mimori.toggle()
  assert(api.nvim_get_current_win() == branch_win and vim.deep_equal(branch_layout, vim.fn.winlayout()))
  assert(api.nvim_win_get_buf(left) == original and api.nvim_buf_get_lines(original, 0, -1, false)[1] == "draft")
  key("iquestion<CR>details<Esc>q")
  assert(vim.bo.filetype == "mimori" and vim.b.mimori_thread == status.key(parent))
  key("i")
  header_contains("small · low")
  key("o/btw<C-s>")
  assert(lines() == "question\ndetails" and not sent)
  key("<C-s>")
  assert(sent.Prompt == "question\ndetails" and sent.Model == "small" and sent.Effort == "medium")
  ack({ Error = "fork unavailable" })
  assert(vim.bo.modifiable and lines() == sent.Prompt)
  vim.cmd("bwipeout!")
  api.nvim_set_current_win(left)
  api.nvim_buf_set_lines(original, -1, -1, false, { "/btw　追加の質問" })
  key("GA<CR>")
  assert(sent.Prompt == "追加の質問" and not vim.bo.modifiable)
  child =
    { ID = "branch", ParentID = row.ID, Title = sent.Prompt, Status = "completed", Cwd = project, Native = "child-id" }
  api.nvim_set_current_win(left)
  ack({ Threads = { row, child }, ID = child.ID })
  assert(api.nvim_get_current_win() == left and lines() == "draft")
  assert(status.find(parent).approvals == 1 and not vim.inspect(status.snapshot()):find("child-id"))
  mimori.open()
  assert(lines():find("BTW · 追加の質問", 1, true))
  vim.fn.search("追加の質問", "cw")
  key("<CR>")
  assert(lines():find("separate") and vim.b.mimori_parent == status.key(parent))
  assert(#api.nvim_tabpage_list_wins(0) == 2)
  sent = nil
  key("i")
  key("i/btw nested<CR>")
  assert(not sent and lines() == "/btw nested" and notices[#notices]:find("main thread"))
  key("q")
  assert(vim.b.mimori_thread == "codex/branch")
  key("q")
  assert(lines():find("main") and #api.nvim_tabpage_list_wins(0) == 1)
  child.Native, child.Run, child.Status, child.Draft = "", "", "disconnected", "retry question"
  mimori.open({ profile = "codex", id = child.ID })
  assert(lines():find("retry /btw", 1, true))
  key("i")
  assert(not sent and lines() == child.Draft)
  key("<C-s>")
  assert(sent.ID == row.ID and sent.Op == "btw" and sent.Prompt == child.Draft)
  ack({ Error = "no connection" })
  key("q")
  sent = nil
  key("i")
  assert(lines() == "draft")
  key("o/side literal<CR>discuss /btw<CR>/btwmore<Esc>")
  assert(not sent and lines() == "draft\n/side literal\ndiscuss /btw\n/btwmore")
  key("o/btw private<Esc>gg<C-s>")
  assert(not sent and notices[#notices]:find("cursor"))
  vim.cmd("tabnew")
  vim.cmd("MimoriNew /btw no parent")
  key("<CR>")
  assert(not sent and lines() == "/btw no parent" and notices[#notices]:find("main thread"))
end
vim.fn.delete(root, "rf")
print("Profiles, draft ownership, buffer recovery, status, ambiguous send and private answers passed")
