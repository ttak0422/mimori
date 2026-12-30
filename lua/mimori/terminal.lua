-- A local shell belongs to its thread. Hiding the panel keeps
-- its job and scrollback. No command text is sent when the panel opens.
local api = vim.api
local M = {}
local shells = {}

-- Only count live shells opened by this editor, including hidden ones.
function M.active()
  local by_thread = {}
  for _, buf in pairs(shells) do
    if api.nvim_buf_is_loaded(buf) then
      local key = vim.b[buf].mimori_shell_owner
      if key then
        by_thread[key] = (by_thread[key] or 0) + 1
      end
    end
  end
  return by_thread
end

function M.open(opts)
  local cwd = vim.uv.fs_realpath(opts.cwd)
  if not cwd or vim.fn.isdirectory(cwd) == 0 then
    return vim.notify("Mimori: Working directory unavailable", vim.log.levels.WARN)
  end
  local key = (opts.key or "") .. "\n" .. cwd
  local buf = shells[key]
  local fresh = not buf or not api.nvim_buf_is_loaded(buf)
  if fresh then
    buf = api.nvim_create_buf(false, true)
    vim.bo[buf].bufhidden = "hide"
    vim.bo[buf].modeline = false
    vim.b[buf].mimori_terminal = true
    vim.b[buf].mimori_shell_owner = opts.key
    shells[key] = buf
  end
  local source = api.nvim_get_current_win()
  local win = vim.fn.win_findbuf(buf)[1] or -1
  local function configure(target)
    win = target
    local wo = vim.wo[win]
    wo.number, wo.relativenumber = false, false
    if not opts.panel then
      wo.winfixheight = true
    end
    wo.winbar = ("Terminal · " .. cwd .. "  ·  <C-\\><C-n> normal mode"):gsub("%%", "%%%%")
  end
  if opts.panel then
    opts.panel.show(buf, configure)
    if api.nvim_get_current_buf() ~= buf then
      return
    end
  elseif win ~= -1 and api.nvim_win_get_tabpage(win) ~= api.nvim_get_current_tabpage() then
    api.nvim_set_current_win(win)
    return
  elseif win == -1 then
    win = api.nvim_open_win(buf, true, { split = "below", height = math.max(4, math.floor(vim.o.lines * 0.3)) })
  else
    api.nvim_set_current_win(win)
  end
  local function hide()
    if opts.panel then
      return opts.panel.back()
    end
    if api.nvim_win_is_valid(win) and api.nvim_win_get_buf(win) == buf and #api.nvim_list_wins() > 1 then
      api.nvim_win_hide(win)
    end
    if api.nvim_win_is_valid(source) then
      api.nvim_set_current_win(source)
      return true
    end
  end
  if fresh then
    local ok, job = pcall(vim.fn.jobstart, { vim.o.shell }, {
      term = true,
      cwd = cwd,
      on_exit = function()
        if shells[key] == buf then
          shells[key] = nil
        end
        if api.nvim_buf_is_valid(buf) then
          vim.bo[buf].bufhidden = "wipe"
        end
      end,
    })
    if not ok or job <= 0 then
      hide()
      api.nvim_buf_delete(buf, { force = true })
      return vim.notify("Mimori: Cannot start shell", vim.log.levels.ERROR)
    end
  end
  local close = opts.keys.close
  if close ~= false then
    vim.keymap.set("n", close or "q", function()
      if api.nvim_get_current_win() == win then
        hide()
      end
    end, { buffer = buf, desc = "Hide workspace terminal" })
  end
  local quote = opts.keys.quote
  if quote ~= false then
    vim.keymap.set("x", quote or "<CR>", function()
      if api.nvim_get_current_win() ~= win then
        return
      end
      local lines = vim.fn.getregion(vim.fn.getpos("v"), vim.fn.getpos("."), { type = vim.fn.mode() })
      vim.cmd("normal! " .. vim.keycode("<Esc>"))
      if hide() then
        opts.add("Terminal output\n```\n" .. table.concat(lines, "\n") .. "\n```")
      end
    end, { buffer = buf, desc = "Quote terminal output in Mimori" })
  end
  if not opts.panel then
    configure(win)
  end
  vim.cmd("startinsert")
end

return M
