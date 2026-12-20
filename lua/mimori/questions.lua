-- Dismissing the picker leaves the original prompt pending. A denial is
-- always explicit. Answers stay out of command history and transcript buffers.
local M = {}
local function input(q, callback)
  if q.Secret then
    local ok, value = pcall(vim.fn.inputsecret, "Mimori · private answer: ")
    if ok and value ~= "" then
      callback(value)
    end
  else
    vim.ui.input({ prompt = q.Text .. ": " }, function(value)
      if value and vim.trim(value) ~= "" then
        callback(value)
      end
    end)
  end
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
