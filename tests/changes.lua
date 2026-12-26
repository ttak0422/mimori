-- Exercise an actual nested checkout without running the user's Git hooks.
local api, fn = vim.api, vim.fn
vim.opt.runtimepath:prepend(arg[1] or ".")
local changes = require("mimori.changes")
local dir = fn.tempname()
local cwd = dir .. "/app"
fn.mkdir(cwd, "p", 448)
vim.env.GIT_CONFIG_GLOBAL = "/dev/null"
vim.env.GIT_CONFIG_NOSYSTEM = "1"
vim.env.GIT_DIR, vim.env.GIT_WORK_TREE, vim.env.GIT_INDEX_FILE, vim.env.GIT_COMMON_DIR = nil, nil, nil, nil
vim.env.GIT_AUTHOR_NAME, vim.env.GIT_AUTHOR_EMAIL = "Test", "test@example.invalid"
vim.env.GIT_COMMITTER_NAME, vim.env.GIT_COMMITTER_EMAIL = "Test", "test@example.invalid"
local function git(...)
  local r = vim.system({ "git", "-C", dir, ... }):wait()
  assert(r.code == 0, r.stderr)
  return r.stdout
end
local function key(keys)
  fn.feedkeys(vim.keycode(keys), "xt")
end
local function text(buf)
  return table.concat(api.nvim_buf_get_lines(buf or 0, 0, -1, false), "\n")
end
local function expect(buf, match)
  assert(
    vim.wait(4000, function()
      return text(buf):find(match, 1, true)
    end, 10),
    match .. "\n" .. text(buf)
  )
end
local notices = {}
vim.notify = function(message)
  table.insert(notices, message)
end
local path = "a [file] % #.lua"
local lines = {}
for i = 1, 30 do
  lines[i] = "line " .. i
end
git("init", "-q")
fn.writefile(lines, cwd .. "/" .. path)
fn.writefile({ "removed" }, cwd .. "/deleted")
git("add", ".")
git("commit", "-qm", "base")
fn.writefile({ "ignore" }, dir .. "/outside")
lines[15] = "in index"
fn.writefile(lines, cwd .. "/" .. path)
git("add", ".")
lines[3], lines[24] = "first edit", "last edit"
fn.writefile(lines, cwd .. "/" .. path)
fn.delete(cwd .. "/deleted")
fn.writefile({ "untracked content" }, cwd .. "/-new")
fn.writefile({ "not\nbinary" }, cwd .. "/binary")
fn.writefile({ ("z"):rep(530000) }, cwd .. "/large")
local initial = git("status", "--porcelain")
vim.env.GIT_EXTERNAL_DIFF = "/does/not/exist"
local origin = api.nvim_get_current_win()
api.nvim_buf_set_lines(0, 0, -1, false, { "unsaved reply" })
local added, files, patch
local function start(target, keys)
  changes.open({
    cwd = target or cwd,
    keys = keys,
    add = function(quote)
      assert(api.nvim_get_current_win() == origin)
      added = quote
    end,
  })
  assert(#api.nvim_list_tabpages() == 2 and vim.bo.filetype == "mimori-changes")
  files = api.nvim_get_current_buf()
  patch = api.nvim_win_get_buf(api.nvim_tabpage_list_wins(0)[2])
  for _, buf in ipairs({ files, patch }) do
    local bo = vim.bo[buf]
    assert(not bo.modifiable and not bo.swapfile and not bo.undofile and not bo.modeline)
  end
end
local function returned()
  assert(api.nvim_get_current_win() == origin and #api.nvim_list_tabpages() == 1)
  assert(text() == "unsaved reply" and vim.bo.modified)
end
start()
expect(patch, "+first edit")
assert(not text(files):find("outside", 1, true))
assert(text(files):find("Working tree · 2") and text(files):find("Staged · 1") and text(files):find("Untracked · 3"))
key("<CR>")
assert(api.nvim_get_current_buf() == patch and fn.getline("."):find("^@@ "))
key("]c")
assert(fn.getline("."):find("^@@ %-21"))
key("[c")
assert(fn.getline("."):find("^@@ %-1,"))
fn.search("^+first edit")
key("<CR>")
assert(#api.nvim_list_tabpages() == 3 and fn.line(".") == 3 and fn.getline(".") == "first edit")
assert(vim.fs.basename(api.nvim_buf_get_name(0)) == path)
vim.cmd("tabclose")
key("a")
returned()
assert(added:find(path, 1, true) and added:find("+first edit") and not added:find("last edit"))
added = nil
start()
expect(patch, "+first edit")
key("5G<CR>")
expect(patch, "+in index")
assert(fn.getline("."):find("^@@ "))
assert(not text(patch):find("first edit"))
fn.search("^+in index")
key("Va")
returned()
assert(added:find("Staged diff", 1, true) and added:find(":15", 1, true))
assert(added:find("+in index") and not added:find("line 14"))
added = nil
start()
expect(patch, "+first edit")
key("3G<CR>")
expect(patch, "-removed")
key("<CR>")
assert(notices[#notices]:find("unavailable") and api.nvim_get_current_buf() == patch)
key("<BS>7G<CR>")
expect(patch, "+untracked content")
key("<BS>8G<CR>")
expect(patch, "Binary files")
key("<BS>9G<CR>")
expect(patch, "No preview")
assert(initial == git("status", "--porcelain"))
fn.delete(cwd .. "/large")
key("r")
expect(files, "Untracked · 2")
key("q")
returned()
assert(not added)
-- A close during refresh never reopens the tab or steals focus.
start(nil, { close = "Q" })
key("Q")
vim.wait(100)
returned()

-- A panel swaps native buffers in one window. It may be hidden while
-- Git runs and come back in a new window alongside the same editor.
do
  local draft = api.nvim_create_buf(false, true)
  api.nvim_buf_set_lines(draft, 0, -1, false, { "panel draft" })
  local win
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
  }, api.nvim_create_augroup("TestReview", {}))
  panel.show(draft)
  local function review()
    changes.open({
      cwd = cwd,
      panel = panel.workspace(),
      add = function(quote)
        assert(api.nvim_get_current_buf() == draft and text() == "panel draft")
        added = quote
      end,
    })
    assert(api.nvim_get_current_win() == win and #api.nvim_tabpage_list_wins(0) == 2)
    assert(#api.nvim_list_tabpages() == 1 and vim.bo.filetype == "mimori-changes")
    return panel.current()
  end
  local list = review()
  panel.toggle()
  expect(list, "Working tree")
  returned()
  panel.toggle()
  assert(fn.line(".") == 2 and vim.wo.winbar:find("Changes"))
  local layout = fn.winlayout()
  key("<CR>")
  local diff = panel.current()
  assert(diff ~= list and vim.bo.filetype == "diff" and vim.wo.winbar:find("Diff"))
  key("<BS>")
  assert(panel.current() == list and fn.line(".") == 2)
  expect(diff, "+first edit")
  key("5G<CR>")
  expect(diff, "+in index")
  assert(fn.getline("."):find("^@@ ") and vim.deep_equal(layout, fn.winlayout()))
  key("<BS>")
  assert(panel.current() == list and fn.line(".") == 5)
  key("<CR>a")
  assert(added:find("Staged diff", 1, true) and added:find("+in index"))
  assert(not api.nvim_buf_is_valid(list) and not api.nvim_buf_is_valid(diff))
  assert(panel.current() == draft and vim.deep_equal(layout, fn.winlayout()))
  added = nil
  local closing = review()
  key("q")
  vim.wait(50)
  assert(not api.nvim_buf_is_valid(closing) and panel.current() == draft and not added)
  panel.close()
  returned()
end
-- A runaway patch must not be offered as a complete, attachable hunk.
fn.writefile({ ("t"):rep(540000) }, cwd .. "/" .. path)
vim.env.GIT_DIR = dir .. "/not-the-selected-repo"
start()
expect(patch, "Output exceeds 512 KiB")
key("<CR>a")
assert(not added and api.nvim_get_current_buf() == patch)
key("q")
returned()
vim.env.GIT_DIR = nil
local empty = fn.tempname()
fn.mkdir(empty, "p", 448)
start(empty)
expect(files, "Git unavailable")
key("q")
returned()
fn.delete(empty, "rf")
fn.delete(dir, "rf")
print("Mimori Git changes, source navigation and review drafts passed")
