-- A dedicated tab belongs to the editing tab that opened it. Keep the
-- relationship on the tab so closing it needs no bookkeeping.
local M = {}
local api = vim.api
local function main_view(win)
  local buf = api.nvim_win_get_buf(win)
  local ft = vim.bo[buf].filetype
  return ft == "mimori"
    or ft == "mimori-list"
    or ft == "mimori-board"
    or ft == "mimori-work"
    or ft == "mimori-context"
    or vim.b[buf].mimori_new
end

local function session_view(win)
  local buf = api.nvim_win_get_buf(win)
  return main_view(win) or vim.bo[buf].filetype == "mimori-input" or vim.b[buf].mimori_terminal
end

-- A /btw conversation and its reply form a separate column. The parent
-- may still have an unsent reply open on the left.
local function column(tab, parent)
  local main, draft, anchor, reply
  for _, win in ipairs(api.nvim_tabpage_list_wins(tab)) do
    local buf = api.nvim_win_get_buf(win)
    local vars = vim.b[buf]
    local input = vim.bo[buf].filetype == "mimori-input"
    if vars.mimori_parent == parent then
      if main_view(win) then
        main = win
      elseif input then
        draft = win
      end
    elseif parent and vars.mimori_thread == parent then
      if main_view(win) then
        anchor = win
      elseif input then
        reply = win
      end
    end
  end
  return main, draft, anchor, reply
end

function M.new_key()
  return "new/" .. (vim.t.mimori_origin or api.nvim_get_current_tabpage())
end

local function session()
  local here = api.nvim_get_current_tabpage()
  for _, tab in ipairs(api.nvim_list_tabpages()) do
    local origin = vim.t[tab].mimori_origin
    if origin and (tab == here or origin == here) then
      local main, draft = column(tab)
      if main or draft then
        return tab, main, draft
      end
    end
  end
  return here
end

function M.session_windows()
  local tab = session()
  return api.nvim_tabpage_list_wins(tab)
end

-- Switch focus without re-opening the list or tearing down a reply or /btw.
-- Return false only when the caller needs to open the first view.
local function toggle_split()
  if session_view(0) then
    local editor = vim.t.mimori_editor
    if
      editor
      and api.nvim_win_is_valid(editor)
      and api.nvim_win_get_tabpage(editor) == api.nvim_get_current_tabpage()
      and not session_view(editor)
    then
      api.nvim_set_current_win(editor)
    else
      vim.notify("Mimori: The original editing window was closed", vim.log.levels.WARN)
    end
    return true
  end
  local main, draft = column(0)
  if not main and not draft then
    return false
  end
  vim.t.mimori_editor = api.nvim_get_current_win()
  api.nvim_set_current_win(draft or main)
  return true
end

function M.toggle(split)
  if split ~= "tab" then
    return toggle_split()
  end
  local tab, main, draft = session()
  if not main and not draft then
    return false
  end
  if tab == api.nvim_get_current_tabpage() then
    local origin = vim.t.mimori_origin
    if api.nvim_tabpage_is_valid(origin) then
      api.nvim_set_current_tabpage(origin)
    else
      vim.notify("Mimori: The original editing tab was closed", vim.log.levels.WARN)
    end
  else
    local win = api.nvim_tabpage_get_win(tab)
    api.nvim_set_current_win(session_view(win) and win or draft or main)
  end
  return true
end

-- With 'splitkeep=screen', shrinking a wrapped transcript can move its
-- cursor and stop following new replies.
local function restore_position(win, cursor)
  if vim.bo[api.nvim_win_get_buf(win)].filetype == "mimori" then
    api.nvim_win_call(win, function()
      api.nvim_win_set_cursor(win, cursor)
      if cursor[1] == api.nvim_buf_line_count(0) then
        vim.cmd("normal! zb")
      end
    end)
  end
end

local function input_below(buf)
  local parent = api.nvim_get_current_win()
  local cursor = api.nvim_win_get_cursor(parent)
  local height = math.max(2, math.min(5, math.floor(api.nvim_win_get_height(parent) / 6)))
  local win = api.nvim_open_win(buf, true, { split = "below", height = height })
  vim.wo[win].winfixheight = true
  restore_position(parent, cursor)
  return win
end

local function hide_branch(parent)
  if parent then
    local main, draft = column(0, parent)
    if draft then
      api.nvim_win_hide(draft)
    end
    if main then
      api.nvim_win_hide(main)
    end
  end
end

local function show_column(buf, input, main, draft)
  if input and not draft then
    api.nvim_set_current_win(main)
    return input_below(buf)
  end
  -- A new prompt uses the whole session window until its first send. On a
  -- thread switch, hide an unrelated reply instead of showing it under
  -- the wrong conversation. Its buffer and text remain available.
  local win = input and draft or main or draft
  api.nvim_set_current_win(win)
  if api.nvim_win_get_buf(win) ~= buf then
    if not input and not vim.b.mimori_parent then
      hide_branch(vim.b.mimori_thread)
    end
    if not input and main and draft then
      api.nvim_win_hide(draft)
    end
    api.nvim_win_set_buf(win, buf)
  end
  return win
end

function M.show(buf, input, split)
  if split ~= "tab" and not session_view(0) then
    vim.t.mimori_editor = api.nvim_get_current_win()
  end
  local parent = vim.b[buf].mimori_parent
  if parent then
    local tab = split == "tab" and session() or 0
    local main, draft, anchor, reply = column(tab, parent)
    -- A new /btw draft replaces the previous branch, whereas a reply
    -- belongs below its own transcript.
    if main and input and vim.b[api.nvim_win_get_buf(main)].mimori_thread ~= vim.b[buf].mimori_thread then
      input = false
    end
    if main or draft then
      return show_column(buf, input, main, draft)
    end
    if anchor then
      api.nvim_set_current_win(anchor)
      local cursor = api.nvim_win_get_cursor(anchor)
      local win = api.nvim_open_win(buf, true, { split = "right" })
      -- Move the parent's already-open input under just the left pane.
      if reply then
        api.nvim_win_set_config(reply, { split = "below", win = anchor, height = api.nvim_win_get_height(reply) })
      end
      restore_position(anchor, cursor)
      return win
    end
  end
  if split == "tab" then
    local origin, main, draft = session()
    if main or draft then
      return show_column(buf, input, main, draft)
    end
    -- :tabnew would leave a listed [No Name] buffer on every visit.
    vim.cmd("tab split")
    vim.t.mimori_origin = origin
    api.nvim_win_set_buf(0, buf)
    return api.nvim_get_current_win()
  end
  if vim.b.mimori_parent then
    local _, _, anchor = column(0, vim.b.mimori_parent)
    if anchor then
      api.nvim_set_current_win(anchor)
    end
  end
  if not input and main_view(0) and api.nvim_get_current_buf() ~= buf then
    hide_branch(vim.b.mimori_thread)
  end
  for _, win in ipairs(api.nvim_tabpage_list_wins(0)) do
    if api.nvim_win_get_buf(win) == buf then
      api.nvim_set_current_win(win)
      return win
    end
  end
  if input then
    return input_below(buf)
  end
  if main_view(0) then
    api.nvim_win_set_buf(0, buf)
    return api.nvim_get_current_win()
  end
  local config = { split = split }
  if split == "below" or split == "above" then
    config.height = math.max(8, math.floor(vim.o.lines * 0.42))
  else
    config.width = math.max(28, math.floor(vim.o.columns * 0.45))
  end
  return api.nvim_open_win(buf, true, config)
end

-- Closing the session also hides its reply. Fixed sidebars (e.g. Komado)
-- can follow us back, but never close another editing window with the tab.
local function can_close_tab(wins)
  local current = api.nvim_get_current_win()
  for _, win in ipairs(wins) do
    if win ~= current then
      local bo, wo = vim.bo[api.nvim_win_get_buf(win)], vim.wo[win]
      local sidebar = bo.buftype == "nofile" and bo.bufhidden == "hide" and (wo.winfixwidth or wo.winfixheight)
      if
        main_view(win)
        or (bo.filetype ~= "mimori-input" and not sidebar and not vim.b[api.nvim_win_get_buf(win)].mimori_terminal)
      then
        return false
      end
    end
  end
  return true
end

function M.hide()
  local parent = vim.b.mimori_parent
  if vim.bo.filetype == "mimori-input" then
    -- Neovim may otherwise select an editor below an "above" split.
    local _, _, anchor = column(0, vim.b.mimori_thread or parent)
    if anchor then
      api.nvim_win_hide(0)
      api.nvim_set_current_win(anchor)
      return
    end
  elseif parent then
    local _, _, anchor = column(0, parent)
    if anchor then
      api.nvim_set_current_win(anchor)
      hide_branch(parent)
      return
    end
  elseif main_view(0) then
    hide_branch(vim.b.mimori_thread)
  end
  local origin = vim.t.mimori_origin
  -- Floating notifications and command lines do not keep a session tab alive.
  local wins = vim.tbl_filter(function(win)
    return api.nvim_win_get_config(win).relative == "" or vim.bo[api.nvim_win_get_buf(win)].buftype ~= "nofile"
  end, api.nvim_tabpage_list_wins(0))
  if origin and #api.nvim_list_tabpages() > 1 and can_close_tab(wins) then
    vim.cmd.tabclose()
    if api.nvim_tabpage_is_valid(origin) then
      api.nvim_set_current_tabpage(origin)
    end
  elseif #wins > 1 then
    api.nvim_win_hide(0)
  else
    vim.t.mimori_origin = nil
    vim.cmd("enew")
  end
end

return M
