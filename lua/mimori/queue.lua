-- Fetch pending text only for an explicit thread. The daemon uses opaque
-- item IDs so a late choice cannot remove or resume the next message.
local api = vim.api
local status = require("mimori.status")
local M = {}

local function warn(msg)
  vim.notify("Mimori: " .. msg, vim.log.levels.WARN)
end

function M.steerable(row, item)
  return row
    and row.can_steer
    and not row.stale
    and item
    and row.model == (item.Model or "")
    and row.effort == (item.Effort or "")
    and row.plan == (item.Plan or false)
end

function M.open(ref, can_edit, restore)
  local win, buf = api.nvim_get_current_win(), api.nvim_get_current_buf()
  local function here()
    return api.nvim_get_current_win() == win and api.nvim_get_current_buf() == buf
  end
  status.request(ref, { Op = "list" }, function(res, err)
    if not here() then
      return
    end
    if err then
      return warn(err)
    end
    local first = res.Queue and res.Queue[1]
    local row = status.find(ref)
    if not row or not first then
      return warn("No queued messages")
    end
    local actions = {}
    if row.run == "" then
      table.insert(actions, { label = "Resume queue", op = "resume-queue", id = first.ID })
    end
    for i, item in ipairs(res.Queue) do
      local title = ("%d · %s%s"):format(
        i,
        item.Plan and "Plan · " or "",
        vim.fn.strcharpart(item.Prompt:gsub("%c", " "), 0, 100)
      )
      if M.steerable(row, item) then
        table.insert(actions, { label = "Steer " .. title, op = "steer-queued", id = item.ID, run = row.run })
      end
      table.insert(actions, { label = "Edit " .. title, op = "unqueue", id = item.ID, edit = true })
      table.insert(actions, { label = "Remove " .. title, op = "unqueue", id = item.ID })
    end
    vim.ui.select(actions, {
      prompt = "Mimori · Queue · " .. row.title,
      format_item = function(action)
        return action.label
      end,
    }, function(action)
      if not action or not here() then
        return
      end
      if action.edit and not can_edit() then
        return warn("Finish the existing draft before editing a queued message")
      end
      status.request(ref, { Op = action.op, Decision = action.id, Run = action.run }, function(result, failure)
        if not failure and action.edit and result.Removed then
          restore(result.Removed, here())
        end
      end)
    end)
  end, true)
end
return M
