-- Check the attached UI. Extmarks can exist above line one without actually
-- being visible, and a headless buffer check would miss that regression.
local fn = vim.fn
local root = fn.tempname()
fn.mkdir(root, "p", 448)
fn.writefile({ "codex:codex" }, root .. "/default-profile")
local job = fn.jobstart({ vim.v.progpath, "--embed", "-u", "NONE", "-i", "NONE", "-n" }, {
  rpc = true,
  clear_env = true,
  env = { HOME = root, PATH = vim.env.PATH, TMPDIR = root },
})
assert(job > 0)
local function run(code, ...)
  return vim.rpcrequest(job, "nvim_exec_lua", code, { ... })
end

local function check()
  vim.rpcrequest(job, "nvim_ui_attach", 84, 18, { rgb = true })
  run(
    [[
    vim.opt.runtimepath:prepend(...)
    local api, fn = vim.api, vim.fn
    fn["goda#register"] = function() end
    local row = { ID = "one", Title = "Example", Status = "running", Run = "run", Cwd = vim.env.HOME,
      Model = "small", Effort = "high" }
    local text = "You\nquestion\n\ncodex\nfirst answer"
    require("mimori.client").request = function(profile, q, cb)
      if q.Op == "probe" then return cb({}) end
      if q.Op == "send" and q.ID then
        assert(q.ID == row.ID and q.Prompt == "draft")
        text = text .. "\nYou\n" .. q.Prompt .. "\n\ncodex\nreply accepted"
        return vim.schedule(function() cb({ ID = row.ID, Threads = {row}, Text = text }) end)
      end
      if q.Op == "send" then
        assert(not q.ID and q.Prompt == "first prompt")
        row = { ID = "two", Title = "Second", Status = "completed", Cwd = vim.env.HOME }
        text = "You\nfirst prompt\n\ncodex\nsecond answer"
        return cb({ ID = row.ID, Threads = {row}, Text = text })
      end
      assert(q.Op == "list")
      cb({ ID = q.ID, Threads = profile.id == "codex" and {row} or {}, Text = text })
    end
    local win
    local panel = {
      open = function(buf)
        if win then api.nvim_win_set_buf(win, buf)
        else win = api.nvim_open_win(buf, true, { split = "right", width = 38 }) end
        return win
      end,
      win = function() return win end,
      close = function() api.nvim_win_hide(win); win = nil end,
    }
    local mimori = require("mimori")
    mimori.setup({ state_dir = vim.env.HOME, panel = panel, interval = 60000 })
    mimori.open({ profile = "codex", id = "one" })
    function stream(answer)
      text = text .. answer
      mimori.refresh()
    end
    function screen()
      vim.cmd("redraw")
      assert(#api.nvim_list_wins() == 2 and api.nvim_get_current_win() == win)
      local rows = {}
      local left = api.nvim_win_get_position(win)[2] + 1
      for i = 1, api.nvim_win_get_height(win) do
        local line = {}
        for j = left, vim.o.columns do line[#line+1] = fn.screenstring(i, j) end
        rows[i] = vim.trim(table.concat(line))
      end
      return {
        ft = vim.bo.filetype, mode = fn.mode(), cursor = api.nvim_win_get_cursor(win), error = vim.v.errmsg,
        first = fn.screenpos(win, 1, 1).row, height = #rows,
        draft = table.concat(api.nvim_buf_get_lines(0, 0, -1, false), "\n"),
        display = table.concat(rows, "\n"),
      }
    end
    function code_colors()
      -- Check the actual cells in the attached UI as well as virt_lines.
      vim.cmd("redraw!")
      local left = api.nvim_win_get_position(win)[2] + 1
      for i = 1, api.nvim_win_get_height(win) do
        if fn.screenstring(i, left) == "l" and fn.screenstring(i, left + 14) == "4" then
          return fn.screenattr(i, left) ~= fn.screenattr(i, left + 14)
        end
      end
      return false
    end
  ]],
    fn.fnamemodify(arg[1] or ".", ":p")
  )

  local function expect(keys, needle, absent)
    if keys then
      vim.rpcrequest(job, "nvim_input", keys)
    end
    local s
    local ready = vim.wait(2000, function()
      s = run("return screen()")
      return s.mode == "i"
        and s.display:find(needle, 1, true)
        and s.display:find("draft", 1, true)
        and not (absent and s.display:find(absent, 1, true))
    end, 10)
    assert(
      ready and s.error == "" and s.draft == "draft" and vim.deep_equal(s.cursor, { 1, 3 }),
      needle .. " " .. vim.inspect(s)
    )
    assert(s.first >= s.height * 0.7, s.display)
    return s.display
  end

  local first = expect("idraft<Left><Left>", "first answer")
  assert(first:find("small · high", 1, true), first)
  run("stream(...)", "\n\n~~~lua\nlocal count = 42\n~~~")
  expect(nil, "local count = 42")
  assert(run("return code_colors()"), "missing Lua highlights in reply history")
  run("stream(...)", "\n\n**追記**")
  expect(nil, "**追記**")
  assert(run("return code_colors()"), "streaming lost Lua highlights")
  run("stream(...)", ("\nearlier line"):rep(48) .. "\n" .. ("日本語"):rep(10) .. "末尾")
  expect(nil, "末尾")
  run("vim.api.nvim_win_set_width(0, 24)")
  local wrapped = expect(nil, "末尾")
  assert(wrapped:gsub("\n", ""):find(("日本語"):rep(10) .. "末尾", 1, true), wrapped)
  local earlier = expect("<PageUp>", "earlier line", "末尾")
  run("stream(...)", "\nnew answer")
  assert(expect(nil, "earlier line", "new answer") == earlier)
  expect("<PageDown><PageDown>", "new answer")
  -- Remount at a different height. A saved filler count from the old
  -- window must not displace the history or the draft cursor.
  run('vim.cmd.stopinsert(); require("mimori").toggle()')
  vim.rpcrequest(job, "nvim_ui_try_resize", 84, 14)
  run('require("mimori").toggle()')
  expect("i", "new answer")

  -- New threads start midway down the same panel. Measure the first
  -- editable row, including while it is empty, independently of any labels.
  local function centered(keys, text)
    if keys then
      vim.rpcrequest(job, "nvim_input", keys)
    end
    local s
    local ready = vim.wait(2000, function()
      s = run("return screen()")
      return s.mode == "i" and s.draft == text and math.abs(s.first - (s.height + 1) / 2) <= 1
    end, 10)
    assert(ready and s.error == "", vim.inspect(s))
    return s.first
  end
  local original = run("return vim.api.nvim_get_current_win()")
  local start = centered("<Esc>qn", "")
  assert(run("return vim.api.nvim_get_current_win()") == original)
  local text = "first line\nsecond line"
  assert(centered("first line<CR>second line", text) == start)
  vim.rpcrequest(job, "nvim_ui_try_resize", 84, 26)
  local taller = centered(nil, text)
  assert(taller > start)
  run('vim.cmd.stopinsert(); require("mimori").toggle()')
  vim.rpcrequest(job, "nvim_ui_try_resize", 84, 18)
  run('require("mimori").toggle()')
  assert(centered("i", text) < taller)

  -- A long prompt can use the whole window. Deleting it gives the space
  -- back to the form, and the next send only contains the entered text.
  vim.rpcrequest(job, "nvim_input", "<Esc>ggdGi" .. ("line<CR>"):rep(24) .. "last line")
  assert(vim.wait(2000, function()
    local s = run("return screen()")
    return s.first == 0 and s.display:find("last line", 1, true)
  end, 10))
  centered("<Esc>ggdGifirst prompt", "first prompt")
  vim.rpcrequest(job, "nvim_input", "<C-s>")
  assert(vim.wait(2000, function()
    return run('return vim.bo.filetype == "mimori" and vim.fn.mode() == "n"')
  end, 10))
  expect("idraft<Left><Left>", "second answer")

  local function chat(needle)
    local s
    local ready = vim.wait(2000, function()
      s = run("return screen()")
      return s.ft == "mimori" and s.mode == "n" and s.display:find(needle, 1, true)
    end, 10)
    assert(ready and s.error == "", needle .. " missing from:\n" .. s.display .. s.error)
    return s.cursor
  end
  -- Replying from history resumes following even if the panel saved an
  -- earlier position. Merely reading older messages leaves it alone.
  run("stream(...)", ("\nolder messages"):rep(48))
  vim.rpcrequest(job, "nvim_input", "<Esc>qgg")
  assert(chat("second answer")[1] == 1)
  vim.rpcrequest(job, "nvim_input", "i<C-s>")
  chat("reply accepted")
  run("stream(...)", "\n" .. ("日本語"):rep(180))
  run("stream(...)", "最終文字")
  chat("最終文字")
  vim.rpcrequest(job, "nvim_input", "gg")
  assert(chat("second answer")[1] == 1)
  run("stream(...)", "\nnew output")
  assert(chat("second answer")[1] == 1)
end

local ok, why = pcall(check)
fn.jobstop(job)
fn.jobwait({ job }, 2000)
fn.delete(root, "rf")
assert(ok, why)
print("New drafts start centered and replies keep history visible in the panel")
