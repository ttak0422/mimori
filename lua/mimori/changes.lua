-- Read the checkout, including edits made outside Mimori. The only output
-- of a review is the text the user explicitly adds to the original draft.
local api, fn, uv = vim.api, vim.fn, vim.uv
local M = {}
local limit = 512 * 1024
local panel_review

local function warn(text)
  vim.notify("Mimori: " .. text, vim.log.levels.WARN)
end

local function scratch(ft, panel)
  local buf = api.nvim_create_buf(false, true)
  local bo = vim.bo[buf]
  bo.bufhidden, bo.undolevels = panel and "hide" or "wipe", -1
  bo.swapfile, bo.undofile, bo.modeline = false, false, false
  bo.modifiable = false
  bo.filetype = ft
  return buf
end

local function owns(win, buf)
  return win and api.nvim_win_is_valid(win) and api.nvim_win_get_buf(win) == buf
end

local function active(v)
  if v.panel then
    local buf = v.panel.current()
    return (buf == v.files or buf == v.patch) and api.nvim_buf_is_loaded(v.files) and api.nvim_buf_is_loaded(v.patch)
  end
  return owns(v.left, v.files) and owns(v.right, v.patch)
end

-- Git can finish while the panel is hidden, or after its window was reused.
local function position(v, buf, row)
  local win = buf == v.files and v.left or v.right
  if owns(win, buf) then
    api.nvim_win_set_cursor(win, { row, 0 })
  else
    v.pending[buf] = row
  end
end

local function show(buf, lines)
  vim.bo[buf].modifiable = true
  api.nvim_buf_set_lines(buf, 0, -1, false, lines)
  vim.bo[buf].modifiable = false
end

local function cancel(v)
  if v.job then
    v.job:kill(9)
    v.job = nil
  end
end

-- One outstanding job per review. The cursor can change again before Git
-- exits, or between exit and the scheduled UI update.
local function git(v, args, done)
  cancel(v)
  local cmd = { "git", "--no-pager", "--no-optional-locks", "--literal-pathspecs", "-c", "core.fsmonitor=false" }
  vim.list_extend(cmd, args)
  local chunks, size, failure = {}, 0, nil
  local job
  local function read(err, data)
    failure = failure or err
    if data and size <= limit then
      size = size + #data
      if size > limit then
        job:kill(9)
      else
        table.insert(chunks, data)
      end
    end
  end
  local ok
  ok, job = pcall(
    vim.system,
    cmd,
    { cwd = v.cwd, timeout = 10000, stdout = read, env = v.env, clear_env = true },
    vim.schedule_wrap(function(r)
      if v.job ~= job then
        return
      end
      v.job = nil
      if not active(v) then
        return
      end
      if failure then
        done(nil, failure)
      elseif size > limit then
        done(nil, "Output exceeds 512 KiB")
      elseif r.code == 0 or (r.code == 1 and size > 0 and vim.tbl_contains(args, "--no-index")) then
        done(table.concat(chunks))
      else
        done(nil, (r.stderr or ""):match("[^\r\n]+") or "Git command failed or timed out")
      end
    end)
  )
  if ok then
    v.job = job
  else
    done(nil, "Cannot run git in this directory")
  end
end

local function preview(v)
  if not active(v) or not owns(v.left, v.files) then
    return
  end
  local entry = v.rows[api.nvim_win_get_cursor(v.left)[1]]
  if not entry or entry == v.entry then
    return
  end
  v.entry, v.ready = entry, nil
  v.pending[v.patch] = nil
  show(v.patch, { "Loading…" })
  local args = { "diff", "--relative", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--unified=3" }
  if entry.group == "Staged" then
    table.insert(args, "--cached")
  elseif entry.group == "Untracked" then
    local st = uv.fs_lstat(entry.absolute)
    local real = st and uv.fs_realpath(entry.absolute)
    if not real or not vim.fs.relpath(v.cwd, real) or st.type ~= "file" or st.size > limit then
      cancel(v)
      show(v.patch, { "No preview · missing, non-regular or larger than 512 KiB" })
      return
    end
    vim.list_extend(args, { "--no-index", "--", "/dev/null" })
  end
  if entry.group ~= "Untracked" then
    table.insert(args, "--")
  end
  table.insert(args, "./" .. entry.path)
  git(v, args, function(text, err)
    if err or text == "" then
      show(v.patch, { err or "No changes left · refresh the list" })
      return
    end
    if text:find("%z") then
      show(v.patch, { "Binary content" })
      return
    end
    local lines = vim.split(text:gsub("\n$", ""), "\n", { plain = true })
    show(v.patch, lines)
    local first = vim.iter(ipairs(lines)):find(function(_, line)
      return line:find("^@@ ")
    end)
    position(v, v.patch, first or 1)
    v.ready = true
  end)
end

local function render_files(v, prefix, text, previous)
  local groups = { Conflicts = {}, ["Working tree"] = {}, Staged = {}, Untracked = {} }
  for item in text:gmatch("[^%z]+") do
    local path = item:sub(4 + #prefix)
    if item:sub(4, 3 + #prefix) == prefix and path ~= "" then
      local function add(group, code)
        if code ~= " " then
          table.insert(
            groups[group],
            { group = group, code = code, path = path, absolute = vim.fs.joinpath(v.cwd, path) }
          )
        end
      end
      local code = item:sub(1, 2)
      if code == "??" then
        add("Untracked", "?")
      elseif code:find("U") or code == "AA" or code == "DD" then
        add("Conflicts", code)
      else
        add("Working tree", item:sub(2, 2))
        add("Staged", item:sub(1, 1))
      end
    end
  end
  local lines, selected = {}, 2
  for _, name in ipairs({ "Conflicts", "Working tree", "Staged", "Untracked" }) do
    local entries = groups[name]
    if #entries > 0 then
      table.insert(lines, ("%s · %d"):format(name, #entries))
      for _, entry in ipairs(entries) do
        table.insert(lines, "  " .. entry.code .. " " .. fn.strtrans(entry.path))
        v.rows[#lines] = entry
        if previous and previous.group == name and previous.path == entry.path then
          selected = #lines
        end
      end
    end
  end
  if #lines == 0 then
    show(v.files, { "No changes" })
  else
    show(v.files, lines)
    position(v, v.files, selected)
    if not v.panel then
      preview(v)
    end
  end
end

local function refresh(v)
  if not active(v) then
    return warn("Close and reopen the review")
  end
  if v.panel and not owns(v.left, v.files) then
    v.panel.show(v.files, v.configure[v.files])
  end
  local previous = v.entry
  v.entry, v.rows, v.ready = nil, {}, nil
  show(v.files, { "Reading changes…" })
  show(v.patch, { "" })
  git(v, { "rev-parse", "--show-prefix" }, function(prefix, err)
    if err then
      show(v.files, { "Git unavailable" })
      show(v.patch, { err })
      return
    end
    -- Porcelain paths are relative to the repo root even with '-- .'.
    local args = { "status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all", "--", "." }
    git(v, args, function(text, failure)
      if failure then
        show(v.files, { "Cannot list changes" })
        show(v.patch, { failure })
        return
      end
      render_files(v, prefix:gsub("\n$", ""), text, previous)
    end)
  end)
end

-- Find the working line (a deletion points to the following line) and the
-- complete hunk. Don't include adjacent hunks in a review comment.
local function location(v, row)
  local lines = api.nvim_buf_get_lines(v.patch, 0, -1, false)
  local first, last, line = nil, #lines, 1
  for i, text in ipairs(lines) do
    local start = text:match("^@@ %-%d+,?%d* %+(%d+)")
    if start then
      if i > row then
        last = i - 1
        break
      end
      first, line = i, tonumber(start)
    elseif first and i < row and text:find("^[+ ]") then
      line = line + 1
    end
  end
  return math.max(1, line), first, last
end

local function open_file(v)
  if not v.entry then
    return
  end
  local file = uv.fs_realpath(v.entry.absolute)
  local st = file and uv.fs_stat(file)
  if not st or st.type ~= "file" or not vim.fs.relpath(v.cwd, file) then
    warn("Working file unavailable or outside the session")
    return
  end
  local line = location(v, api.nvim_win_get_cursor(v.right)[1])
  -- Avoid duplicating a hosted buffer into the new editing tab. :sbuffer
  -- can also jump to a user's existing editor when 'switchbuf' has useopen.
  vim.cmd.tabedit({ args = { file }, magic = { file = false } })
  api.nvim_win_set_cursor(0, { math.min(line, api.nvim_buf_line_count(0)), 0 })
end

local function dispose(v)
  cancel(v)
  for _, buf in ipairs({ v.files, v.patch }) do
    if api.nvim_buf_is_valid(buf) and #fn.win_findbuf(buf) == 0 then
      api.nvim_buf_delete(buf, { force = true })
    end
  end
end

local function close(v)
  if v.panel then
    if panel_review ~= v or not active(v) or not v.panel.back() then
      return false
    end
    dispose(v)
    panel_review = nil
    return api.nvim_get_current_buf() == v.original
  end
  cancel(v)
  for _, pair in ipairs({ { v.right, v.patch }, { v.left, v.files } }) do
    if owns(pair[1], pair[2]) then
      if #api.nvim_list_wins() == 1 then
        vim.cmd("enew")
      else
        api.nvim_win_close(pair[1], false)
      end
    end
  end
  if api.nvim_win_is_valid(v.source) then
    api.nvim_set_current_win(v.source)
    return true
  end
end

local function add(v, visual)
  if not v.ready or (not v.panel and not owns(v.source, v.original)) then
    warn("Review or original conversation unavailable")
    return
  end
  local row = api.nvim_win_get_cursor(v.right)[1]
  local _, first, last = location(v, row)
  if visual then
    local start = fn.line("v")
    first, last = math.min(start, row), math.max(start, row)
    vim.cmd("normal! " .. vim.keycode("<Esc>"))
  end
  if not first then
    warn("Move to a hunk or select lines first")
    return
  end
  local text = table.concat(api.nvim_buf_get_lines(v.patch, first - 1, last, false), "\n")
  local label = ("%s diff · %s:%d"):format(v.entry.group, fn.strtrans(v.entry.path), location(v, first))
  local quote = label .. "\n```diff\n" .. text .. "\n```"
  if #quote > 65536 then
    warn("Select a smaller part of the diff")
    return
  end
  if close(v) then
    v.add(quote)
  end
end

function M.open(opts)
  local cwd = uv.fs_realpath(opts.cwd)
  if not cwd then
    return warn("Session directory unavailable")
  end
  -- A Neovim launched by a Git hook can otherwise review a different repo.
  local env = fn.environ()
  env.GIT_DIR, env.GIT_WORK_TREE, env.GIT_INDEX_FILE, env.GIT_COMMON_DIR = nil, nil, nil, nil
  local v = {
    source = api.nvim_get_current_win(),
    original = api.nvim_get_current_buf(),
    cwd = cwd,
    add = opts.add,
    env = env,
    panel = opts.panel,
    configure = {},
    pending = {},
    files = scratch("mimori-changes", opts.panel),
    patch = scratch("diff", opts.panel),
  }
  if not v.panel then
    vim.cmd("tab split")
    v.left = api.nvim_get_current_win()
    api.nvim_win_set_buf(v.left, v.files)
    v.right =
      api.nvim_open_win(v.patch, false, { split = "right", width = math.floor(api.nvim_win_get_width(v.left) * 0.66) })
  end
  vim.bo[v.patch].syntax = "diff"
  local keys = opts.keys or {}
  local function map(buf, action, default, run, mode)
    if keys[action] == false then
      return ""
    end
    local key = keys[action] or default
    vim.keymap.set(mode or "n", key, run, { buffer = buf, silent = true, nowait = true, desc = "Mimori " .. action })
    return "  " .. key
  end
  for _, buf in ipairs({ v.files, v.patch }) do
    local files = buf == v.files
    local title = files and "Changes" or "Diff"
    local function bind(action, key, label, run)
      local hint = map(buf, action, key, run)
      if hint ~= "" then
        title = title .. hint .. " " .. label
      end
    end
    if files then
      bind("open", "<CR>", "diff", function()
        if active(v) and owns(v.left, v.files) and v.rows[api.nvim_win_get_cursor(v.left)[1]] then
          preview(v)
          if v.panel then
            v.panel.show(v.patch, v.configure[v.patch])
          else
            api.nvim_set_current_win(v.right)
          end
          if api.nvim_get_current_win() == v.right and owns(v.right, v.patch) then
            fn.search("^@@ ", "cw")
          end
        end
      end)
    else
      bind("open", "<CR>", "file", function()
        open_file(v)
      end)
      bind("list", "<BS>", "files", function()
        if v.panel then
          v.panel.show(v.files, v.configure[v.files])
        elseif owns(v.left, v.files) then
          api.nvim_set_current_win(v.left)
        end
      end)
      bind("changes_prev", "[c", "prev", function()
        fn.search("^@@ ", "bW")
      end)
      bind("changes_next", "]c", "next", function()
        fn.search("^@@ ", "W")
      end)
      if opts.add then
        bind("changes_add", "a", "add", function()
          add(v, false)
        end)
        map(buf, "changes_add", "a", function()
          add(v, true)
        end, "x")
      end
    end
    bind("refresh", "r", "refresh", function()
      refresh(v)
    end)
    bind("close", "q", "close", function()
      close(v)
    end)
    v.configure[buf] = function(win)
      v[files and "left" or "right"] = win
      local wo = vim.wo[win]
      wo.wrap, wo.number, wo.relativenumber, wo.signcolumn = false, false, false, "no"
      wo.cursorline = files
      wo.winbar = title:gsub("%%", "%%%%")
      if v.pending[buf] then
        api.nvim_win_set_cursor(win, { v.pending[buf], 0 })
        v.pending[buf] = nil
      end
    end
    api.nvim_create_autocmd("BufWipeout", {
      buffer = buf,
      callback = function()
        cancel(v)
      end,
    })
  end
  if v.panel then
    v.panel.show(v.files, v.configure[v.files])
    if panel_review then
      dispose(panel_review)
    end
    panel_review = v
  else
    v.configure[v.files](v.left)
    v.configure[v.patch](v.right)
    api.nvim_create_autocmd("CursorMoved", {
      buffer = v.files,
      callback = function()
        preview(v)
      end,
    })
  end
  refresh(v)
end

return M
