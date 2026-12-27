local api = vim.api
local M = {}
local function warn(s)
  vim.notify("Mimori: " .. s, vim.log.levels.WARN)
end

local function edit(root, path, line)
  local target = vim.uv.fs_realpath(path)
  local st = target and vim.uv.fs_stat(target)
  if not target or not vim.fs.relpath(root, target) or not st or st.type ~= "file" then
    return warn("File missing or outside the selected root")
  end
  -- Keep spaces, %, # and bars in a file name literal.
  api.nvim_cmd({ cmd = "tabedit", args = { target }, magic = { file = false, bar = false } }, {})
  if line and line > 0 then
    api.nvim_win_set_cursor(0, { math.min(line, api.nvim_buf_line_count(0)), 0 })
  end
end

function M.target(item, row, cwd, current)
  if item.source == "track" then
    return edit(item.vault, item.path, item.line)
  end
  local c = row.comment
  if item.source == "worktree" or (c and c.path) then
    local query = { source = "worktree", cwd = cwd, target = item.source == "worktree" and item.target or nil }
    require("mimori.context.client").lookup(query, function(result, err)
      if not current() then
        return
      end
      local tree = result and result.items[1]
      if err or not tree or tree.state == "prunable" or tree.state == "bare" then
        return warn(err or "Worktree unavailable")
      end
      if not tree.head or not item.head or tree.head ~= item.head then
        return warn("Checkout does not match the selected revision. Refresh or switch branches.")
      end
      if c then
        if not c.line then
          return warn("Comment has no current line on the right side of the diff")
        end
        return edit(tree.target, vim.fs.joinpath(tree.target, c.path), c.line)
      end
      vim.cmd.tabnew()
      api.nvim_cmd({ cmd = "tcd", args = { tree.target }, magic = { file = false, bar = false } }, {})
    end)
    return
  end
  local url = item.target
  if row.check then
    url = row.check.url
  end
  if not url or not url:match("^https://[%w.-]+/") or url:find("[%c%s]") then
    return warn("No HTTPS link available")
  end
  local _, err = vim.ui.open(url)
  if err then
    warn(err)
  end
end

return M
