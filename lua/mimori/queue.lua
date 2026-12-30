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

local function edit(ref, item, version)
  local buf = api.nvim_create_buf(false, true)
  local bo = vim.bo[buf]
  bo.bufhidden, bo.swapfile, bo.buftype, bo.modeline = "wipe", false, "nofile", false
  bo.filetype, bo.undofile = "mimori-queue", false
  api.nvim_buf_set_lines(buf, 0, -1, false, vim.split(item.Prompt, "\n", { plain = true }))
  local win =
    api.nvim_open_win(buf, true, { split = "below", height = math.min(14, math.max(4, math.floor(vim.o.lines / 3))) })
  vim.b[buf].mimori_header = "Edit queued message" .. (item.Plan and " · Plan" or "") .. " · Ctrl-S save · q cancel"
  vim.wo[win].winbar = " " .. vim.b[buf].mimori_header .. (item.Payload and " · attachments kept" or "")
  local function close()
    if api.nvim_win_is_valid(win) and api.nvim_win_get_buf(win) == buf then
      api.nvim_win_close(win, true)
    end
  end
  vim.keymap.set("n", "q", close, { buffer = buf, nowait = true })
  local function save()
    if not bo.modifiable then
      return
    end
    local value = table.concat(api.nvim_buf_get_lines(buf, 0, -1, false), "\n")
    if vim.trim(value) == "" then
      return warn("Message required")
    end
    bo.modifiable = false
    status.control(ref, "queue-edit", { Decision = item.ID, Prompt = value, Expected = version }, function(_, err)
      if not api.nvim_buf_is_valid(buf) then
        return
      end
      if err then
        bo.modifiable = true
      else
        close()
      end
    end, true)
  end
  vim.keymap.set({ "n", "i" }, "<C-s>", save, { buffer = buf })
  vim.keymap.set("n", "<CR>", save, { buffer = buf })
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
      table.insert(actions, {
        label = "Resume queue",
        op = "resume-queue",
        id = first.ID,
        version = res.QueueVersions and res.QueueVersions[first.ID],
      })
    end
    for i, item in ipairs(res.Queue) do
      local title = ("%d · %s%s"):format(
        i,
        item.Plan and "Plan · " or "",
        vim.fn.strcharpart(item.Prompt:gsub("%c", " "), 0, 100)
      )
      local version = res.QueueVersions and res.QueueVersions[item.ID]
      if M.steerable(row, item) then
        table.insert(
          actions,
          { label = "Steer " .. title, op = "steer-queued", id = item.ID, run = row.run, version = version }
        )
      end
      if version then
        table.insert(actions, { label = "Edit " .. title, op = "queue-edit", item = item, version = version })
        if i > 1 then
          table.insert(actions, {
            label = "Move up " .. title,
            op = "queue-move",
            id = item.ID,
            before = res.Queue[i - 1].ID,
            version = version,
          })
        end
        if i < #res.Queue then
          table.insert(actions, {
            label = "Move down " .. title,
            op = "queue-move",
            id = item.ID,
            before = res.Queue[i + 2] and res.Queue[i + 2].ID or "",
            version = version,
          })
        end
      elseif not item.Payload and not item.Expires then
        table.insert(actions, { label = "Edit " .. title, op = "unqueue", id = item.ID, edit = true })
      end
      table.insert(actions, { label = "Remove " .. title, op = "unqueue", id = item.ID, version = version })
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
      if action.op == "queue-edit" then
        return edit(ref, action.item, action.version)
      end
      if action.version then
        return status.control(
          ref,
          action.op,
          { Decision = action.id, Expected = action.version, Before = action.before, Run = action.run },
          nil,
          true
        )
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
