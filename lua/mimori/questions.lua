-- Dismissing the picker leaves the original prompt pending. A denial is
-- always explicit. Answers stay out of command history and transcript buffers.
local M = {}
local api = vim.api
local function input(q, callback)
  if q.Secret then
    local ok, value = pcall(vim.fn.inputsecret, "Mimori · private answer: ")
    if ok and value ~= "" then
      callback(value)
    end
    return
  end

  -- The default vim.ui.input saves the response in input history and ShaDa.
  -- A disposable scratch buffer keeps the answer visible only while editing.
  local buf = api.nvim_create_buf(false, true)
  local bo = vim.bo[buf]
  bo.bufhidden, bo.swapfile, bo.undofile, bo.modeline = "wipe", false, false, false
  local win = api.nvim_open_win(buf, true, {
    relative = "win",
    anchor = "SW",
    row = api.nvim_win_get_height(0),
    col = 0,
    width = math.max(1, api.nvim_win_get_width(0) - 2),
    height = 1,
    style = "minimal",
    border = "single",
    title = " " .. q.Text:match("^[^\n]*"):gsub("%c", " ") .. " ",
    footer = " Enter to answer · Esc to cancel ",
  })
  vim.wo[win].wrap = false
  local function close()
    vim.cmd.stopinsert()
    api.nvim_win_close(win, true)
  end
  local opts = { buffer = buf, nowait = true, silent = true }
  vim.keymap.set({ "i", "n" }, "<Esc>", close, opts)
  vim.keymap.set({ "i", "n" }, "<C-c>", close, opts)
  vim.keymap.set({ "i", "n" }, "<CR>", function()
    local value = table.concat(api.nvim_buf_get_lines(buf, 0, -1, false), "\n")
    close()
    if vim.trim(value) ~= "" then
      callback(value)
    end
  end, opts)
  vim.cmd.startinsert()
end

local function ask(q, done)
  if q.Secret or not q.Options or #q.Options == 0 then
    input(q, function(v)
      done({ v })
    end)
    return
  end
  local chosen = {}
  local function pick()
    local options = {}
    for _, label in ipairs(q.Options) do
      if not vim.tbl_contains(chosen, label) then
        table.insert(options, label)
      end
    end
    local other, finish
    if q.AllowOther then
      table.insert(options, "Other…")
      other = #options
    end
    if #chosen > 0 then
      table.insert(options, "Finish (" .. #chosen .. " selected)")
      finish = #options
    end
    local function add(v)
      if not vim.tbl_contains(chosen, v) then
        table.insert(chosen, v)
      end
      if q.Multi and (#chosen < #q.Options or q.AllowOther) then
        pick()
      else
        done(chosen)
      end
    end
    vim.ui.select(options, { prompt = q.Text:match("^[^\n]*") }, function(value, index)
      if not value then
        return
      end
      if finish and index == finish then
        done(chosen)
      elseif other and index == other then
        input(q, add)
      else
        add(value)
      end
    end)
  end
  pick()
end

function M.answer(prompt, done)
  local answers = {}
  local function next_question(i)
    local q = prompt.Questions[i]
    if not q then
      done(answers)
      return
    end
    ask(q, function(values)
      answers[q.ID] = values
      next_question(i + 1)
    end)
  end
  next_question(1)
end
return M
