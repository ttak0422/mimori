-- A disposable reader has its own filetype, selection and scroll position.
-- Keep the live conversation, draft and pending decisions untouched.
local api = vim.api
local M = {}

local function warn(msg)
  vim.notify("Mimori · " .. msg, vim.log.levels.WARN)
end

function M.origin()
  local win, buf = api.nvim_get_current_win(), api.nvim_get_current_buf()
  return function()
    return api.nvim_get_current_win() == win and api.nvim_get_current_buf() == buf
  end
end

-- Nagi resolves Markdown image references against the current directory,
-- including shortcut references. Never pass a document containing resource
-- syntax to a renderer without a per-buffer no-external-resources contract.
function M.safe(text)
  local lower = text:lower()
  for _, pattern in ipairs({
    "!%s*%[",
    "<%s*img",
    "<%s*image",
    "<%s*object",
    "<%s*source",
    "<%s*iframe",
    "url%s*%(",
    "file:",
    "includegraphics",
    "<%s*script",
    "data:image",
    "%[%[",
  }) do
    if lower:find(pattern) then
      return false
    end
  end
  return not (
    lower:find("mermaid", 1, true) and (lower:find("://", 1, true) or lower:find("img%s*:") or lower:find("%%{init"))
  )
end

function M.show(text, title, markdown)
  if not text or text == "" then
    return warn("No saved text is available")
  end
  local from, buf = api.nvim_get_current_win(), api.nvim_get_current_buf()
  local position = vim.fn.winsaveview()
  local target = api.nvim_create_buf(false, true)
  local bo = vim.bo[target]
  bo.bufhidden, bo.buftype, bo.swapfile, bo.undolevels, bo.modeline = "wipe", "nofile", false, -1, false
  bo.undofile = false
  vim.b[target].nagi_markdown_disabled = true
  api.nvim_buf_set_lines(target, 0, -1, false, vim.split(text, "\n", { plain = true }))
  bo.modified, bo.modifiable, bo.readonly = false, false, true
  local win = api.nvim_open_win(target, true, { split = vim.o.columns > 110 and "right" or "below", win = from })
  vim.wo[win].winbar = (" " .. title .. "  ·  q return"):gsub("%%", "%%%%")
  vim.wo[win].wrap = true
  vim.wo[win].foldenable = false
  if markdown then
    vim.cmd("noautocmd setlocal filetype=markdown")
    pcall(vim.treesitter.start, target, "markdown")
    if vim.fn.exists(":NagiMarkdown") == 2 and M.safe(text) then
      local ok = pcall(vim.cmd, "NagiMarkdown")
      if not ok then
        vim.b[target].nagi_markdown_disabled = true
      end
    end
  end
  local function close()
    if api.nvim_win_is_valid(win) and api.nvim_win_get_buf(win) == target then
      api.nvim_win_close(win, true)
    end
    if api.nvim_win_is_valid(from) and api.nvim_win_get_buf(from) == buf then
      api.nvim_set_current_win(from)
      vim.fn.winrestview(position)
    end
  end
  vim.keymap.set("n", "q", close, { buffer = target, silent = true, nowait = true, desc = "Return to Mimori" })
  return target
end

function M.selection(first, last)
  if vim.bo.filetype ~= "mimori" then
    return warn("Select conversation lines first")
  end
  return M.show(table.concat(api.nvim_buf_get_lines(0, first - 1, last, false), "\n"), "Selected Markdown", true)
end

function M.complete(rec)
  -- v2 daemons predating message metadata only expose finalized Answer.
  if
    not rec
    or rec.Status ~= "completed"
    or not rec.MessageID
    or rec.MessageID == ""
    or rec.Partial
    or not rec.Answer
    or rec.Answer == ""
  then
    return false
  end
  if rec.MessageRole == nil and rec.ContentType == nil and rec.Final == nil then
    return true
  end
  return rec.MessageRole == "assistant" and rec.ContentType == "text/markdown" and rec.Final == true
end

function M.answer(ref, run)
  if not ref or not run or run == "" then
    return warn("Select a finished answer")
  end
  local here = M.origin()
  require("mimori.status").control(ref, "result", { Run = run }, function(res, err)
    if err or not here() then
      return
    end
    local rec = res.Records and res.Records[1]
    if not M.complete(rec) or rec.ID ~= run then
      return warn("No complete answer available. Select the visible text with :MimoriMarkdown.")
    end
    M.show(rec.Answer, "Answer · " .. run:sub(1, 8), true)
  end)
end

return M
