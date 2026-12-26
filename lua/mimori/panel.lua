-- The host owns one window. Mimori lends it normal buffers and keeps
-- their mappings, drafts and jobs alive when the window is hidden.
local api = vim.api
local M = {}

function M.new(host, group)
  local panel, active = {}, nil

  local function mounted()
    local win = host.win()
    if win and api.nvim_win_is_valid(win) and active and api.nvim_win_get_buf(win) == active.buf then
      return win
    end
  end

  local function configure(win)
    if active.configure then
      active.configure(win)
    end
    local view = vim.b[active.buf].mimori_view
    if view and view.tick == api.nvim_buf_get_changedtick(active.buf) then
      api.nvim_win_call(win, function()
        -- The draft's padding or history already fits the new panel size.
        if vim.bo[active.buf].filetype == "mimori-input" then
          view.position.topfill = vim.fn.winsaveview().topfill
        end
        vim.fn.winrestview(view.position)
      end)
    end
  end

  -- A sticky host can recreate its window on a tab switch.
  api.nvim_create_autocmd("BufWinLeave", {
    group = group,
    callback = function(event)
      if
        active
        and event.buf == active.buf
        and api.nvim_win_is_valid(active.win)
        and api.nvim_win_get_buf(active.win) == event.buf
      then
        vim.b[event.buf].mimori_view = {
          position = api.nvim_win_call(active.win, vim.fn.winsaveview),
          tick = api.nvim_buf_get_changedtick(event.buf),
        }
      end
    end,
  })
  api.nvim_create_autocmd("TabEnter", {
    group = group,
    callback = function()
      vim.schedule(function()
        local win = mounted()
        if win and win ~= active.win then
          active.win = win
          configure(win)
        end
      end)
    end,
  })

  function panel.current()
    return active and active.buf
  end

  function panel.show(buf, setup)
    local previous = mounted()
    local win = host.open(buf)
    assert(api.nvim_win_is_valid(win) and api.nvim_win_get_buf(win) == buf, "Mimori panel failed to open")
    local same = previous == win and panel.current() == buf
    active = { win = win, buf = buf, configure = setup }
    if same then
      if setup then
        setup(win)
      end
    else
      configure(win)
    end
    return win
  end

  function panel.close()
    if mounted() then
      host.close()
    end
  end

  function panel.toggle()
    if mounted() then
      host.close()
    elseif active and active.resume then
      active.resume()
    elseif active and api.nvim_buf_is_loaded(active.buf) then
      panel.show(active.buf, active.configure)
    else
      return false
    end
    return true
  end

  -- A successful send can arrive after the editor regained focus. Never
  -- resurrect a hidden panel or replace a newer conversation.
  function panel.sent(buf, resume)
    if panel.current() ~= buf then
      return
    end
    local win = mounted()
    if win then
      api.nvim_win_call(win, resume)
    else
      active = { resume = resume }
    end
  end

  function panel.workspace()
    local source = active
    return {
      show = panel.show,
      current = panel.current,
      back = function()
        if not source or not source.buf or not api.nvim_buf_is_loaded(source.buf) then
          panel.close()
          return false
        end
        panel.show(source.buf, source.configure)
        return true
      end,
    }
  end

  return panel
end

return M
