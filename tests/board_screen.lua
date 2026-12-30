-- Check what Neovim actually renders, including screen-cell widths, scrolling
-- and the same buffer when another tab hides the board.
local fn = vim.fn
local root = fn.tempname()
fn.mkdir(root, "p", 448)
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
  vim.rpcrequest(job, "nvim_ui_attach", 140, 25, { rgb = true })
  run(
    [[
    vim.opt.runtimepath:prepend(...)
    local api, fn = vim.api, vim.fn
    fn["goda#register"] = function() end
    local status, mimori = require("mimori.status"), require("mimori")
    local rows, subscribed, reads = {}, 0, 0
    local subscribe = status.subscribe
    status.subscribe = function(cb)
      local off = subscribe(cb)
      subscribed = subscribed + 1
      return function()
        subscribed = subscribed - 1
        off()
      end
    end
    for i = 1, 50 do
      local p, c = "parent" .. i, "child" .. i
      local state = i == 50 and "waiting" or "running"
      table.insert(rows, { ID = p, Title = "親" .. i .. " · 進捗確認 é %{%1} long title", Cwd = "/fixture/repo-" .. i,
        Status = "completed", ReviewChild = c, ReviewState = state, Updated = i, Pinned = i == 3 })
      table.insert(rows, { ID = c, ParentID = p, Title = "Read-only review", ReviewID = "child-" .. i,
        Status = state, Run = "now", ReviewState = state, Updated = i, Questions = i == 50 and 1 or 0,
        Cwd = "/fixture/repo-" .. i, Model = "sample-model", Pinned = i == 2 })
    end
    require("mimori.client").request = function(profile, q, cb)
      assert(q.Op == "list")
      if q.ID then reads = reads + 1 end
      cb({ Threads = profile.id == "codex" and rows or {}, ID = q.ID, Text = "sensitive" })
    end
    mimori.setup({ state_dir = fn.tempname(), interval = 60000, notify = false })
    vim.cmd("MimoriBoard")
    function screen()
      vim.cmd("redraw")
      local width = api.nvim_win_get_width(0)
      local display, longest = {}, 0
      for row = 1, vim.o.lines-1 do
        local line = {}
        for col = 1, width do line[#line+1] = fn.screenstring(row, col) end
        display[row] = vim.trim(table.concat(line))
      end
      for _, line in ipairs(api.nvim_buf_get_lines(0, 0, -1, false)) do
        longest = math.max(longest, fn.strdisplaywidth(line))
      end
      return { width = width, longest = longest, ft = vim.bo.filetype, error = vim.v.errmsg,
        text = table.concat(display, "\n"), active = api.nvim_get_current_line(), reads = reads,
        row = fn.winline(), subscribed = subscribed, color = fn.screenattr(4, 2) }
    end
    function move(keys)
      fn.feedkeys(vim.keycode(keys), "xt")
    end
    function change()
      local child = rows[4]
      child.Questions, child.Status, child.ReviewState = 2, "waiting", "waiting"
      rows[3].ReviewState = "waiting"
      status.refresh()
    end
  ]],
    arg[1] or "."
  )
  local function resize(width)
    vim.rpcrequest(job, "nvim_ui_try_resize", width, 25)
    local s
    assert(
      vim.wait(2000, function()
        s = run("return screen()")
        return s.width == width and s.longest <= width and s.longest >= width - 1
      end, 10),
      vim.inspect(s)
    )
    assert(s.ft == "mimori-board" and s.error == "" and s.subscribed == 1, vim.inspect(s))
    return s
  end
  for _, w in ipairs({ 140, 40, 32, 66, 97, 105, 32 }) do
    local s = resize(w)
    assert(s.text:find("NEEDS YOU  1", 1, true) and s.text:find("WAITING  50", 1, true), s.text)
    assert(s.active:find("1 question", 1, true) and s.text:find("親50", 1, true), s.text)
    assert(s.text:find("Board", 1, true) and s.text:find("49", 1, true), s.text)
    assert(s.reads == 0 and not s.text:find("sensitive"), s.text)
  end
  run([[move("]"); move("]")]])
  local s = run("return screen()")
  assert(s.active:find("親2", 1, true) and s.text:find("WORKING  49", 1, true), s.text)
  run("change()")
  s = run("return screen()")
  assert(s.active:find("2 questions", 1, true) and s.text:find("NEEDS YOU  2", 1, true), s.text)
  run([[move("<CR>")]])
  assert(run("return vim.b.mimori_thread") == "codex/child2")
  run([[move("B")]])
  assert(run("return screen()").active:find("2 questions", 1, true))
  run([[vim.cmd("tabprevious")]])
  assert(vim.wait(1000, function()
    return run("return screen()").subscribed == 0
  end))
  run([[vim.cmd("tabnext")]])
  assert(vim.wait(1000, function()
    return run("return screen()").subscribed == 1
  end))
  run([[vim.o.ambiwidth = "double"]])
  s = resize(40)
  assert(s.active:find("2 questions", 1, true), s.text)
  run([[move("q")]])
  assert(vim.wait(1000, function()
    return run("return screen()").subscribed == 0
  end))
end
local ok, why = xpcall(check, debug.traceback)
fn.jobstop(job)
fn.jobwait({ job }, 2000)
fn.delete(root, "rf")
assert(ok, why)
print("Board on attached UI: 50 parents, 50 reviewers, width 32–140, focus and subscriptions")
