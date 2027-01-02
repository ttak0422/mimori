-- Nagi auto-attaches only to regular Markdown files. A conversation stays a
-- nofile Mimori buffer, including when another split is editing its reply.
local api, fn = vim.api, vim.fn
local M = {}

function M.inline()
  return vim.g.nagi and type(_G.nagi) == "table" and type(_G.nagi.render) == "function"
end

function M.available()
  return M.inline() or vim.g.nagi and fn.exists(":NagiMarkdown") == 2
end

-- Older Nagi versions resolve Markdown images against the filesystem.
-- Inline regions in newer versions never load these references.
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
    "%f[%w]file:",
    "includegraphics",
    "<%s*script",
    "data:image",
  }) do
    if lower:find(pattern) then
      return false
    end
  end
  if lower:find("mermaid", 1, true) then
    -- A normal Markdown link elsewhere in the conversation is harmless.
    local fence
    for line in lower:gmatch("[^\n]+") do
      if fence then
        if line:find("://", 1, true) or line:find("img%s*:") or line:find("%%{init") then
          return false
        end
        if line:match("^" .. fence .. fence:sub(1, 1) .. "*%s*$") then
          fence = nil
        end
      else
        fence = line:match("^(```+)%s*mermaid") or line:match("^(~~~+)%s*mermaid")
      end
    end
  end
  return true
end

local function attached(buf)
  return fn.exists("#NagiMarkdown" .. buf) == 1
end

function M.on_show(buf, group, redraw)
  if not M.available() then
    return
  end
  -- :buffer can restore a hidden chat without Mimori opening the panel.
  -- Native regions survive hiding, but the attached figure snapshots do not.
  api.nvim_create_autocmd("BufWinEnter", {
    group = group,
    buffer = buf,
    callback = vim.schedule_wrap(function()
      if api.nvim_buf_is_loaded(buf) and fn.bufwinid(buf) ~= -1 and (M.inline() or not attached(buf)) then
        redraw()
      end
    end),
  })
end

function M.prepare(buf, lines, blocked)
  if M.inline() then
    if blocked then
      pcall(_G.nagi.render, buf, {})
      vim.b[buf].mimori_inline_tick = nil
    end
    return not blocked
  end
  if not M.available() then
    return false
  end
  if not blocked and M.safe(table.concat(lines, "\n")) then
    return true
  end
  if attached(buf) then
    api.nvim_buf_call(buf, function()
      vim.cmd("NagiMarkdown")
    end)
    -- This was a temporary suspension, not a manual toggle.
    vim.b[buf].nagi_markdown_disabled = nil
  end
  return false
end

function M.refresh(buf, changed, first, stop)
  if M.inline() then
    -- The host owns these lines. Refresh the range after a streamed edit,
    -- but leave a manual :NagiInline toggle alone during status polls.
    local tick = api.nvim_buf_get_changedtick(buf)
    if vim.b[buf].mimori_inline_tick == tick then
      return true
    end
    local ok = pcall(_G.nagi.render, buf, { start_row = first, end_row = stop, filetype = "markdown" })
    if ok then
      vim.b[buf].mimori_inline_tick = tick
    else
      pcall(_G.nagi.render, buf, {})
    end
    return ok
  end
  if not attached(buf) then
    if vim.b[buf].nagi_markdown_disabled then
      return
    end
    local win = fn.win_findbuf(buf)[1]
    if not win then
      return
    end
    api.nvim_win_call(win, function()
      -- :NagiMarkdown checks the filetype when toggled. Avoid running
      -- Markdown ftplugins or replacing the session's commands and maps.
      local mimori = vim.bo.filetype == "mimori"
      if mimori then
        vim.cmd("noautocmd setlocal filetype=markdown")
      end
      local ok = pcall(vim.cmd, "NagiMarkdown")
      if mimori then
        vim.cmd("noautocmd setlocal filetype=mimori")
      end
      if not ok then
        vim.b[buf].nagi_markdown_disabled = true
      end
    end)
  elseif changed then
    -- TextChanged is normally delivered only to the current buffer.
    api.nvim_exec_autocmds("TextChanged", { buffer = buf, group = "NagiMarkdown" .. buf, modeline = false })
  end
  return attached(buf)
end

return M
