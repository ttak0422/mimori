-- Dictation belongs to the editor with the microphone. One recorder owns
-- one insertion point, even if the same draft is reopened before it exits.
local api = vim.api
local ns = api.nvim_create_namespace("mimori-voice")
local M = {}
local command, active, redraw
local labels = {
  starting = "Starting voice…",
  downloading = "Downloading speech model…",
  recording = "● Recording",
  transcribing = "Transcribing…",
}

local function warn(message)
  vim.notify("Mimori: " .. message, vim.log.levels.WARN)
end

local function recorder(config)
  if config == false then
    return
  end
  config = type(config) == "table" and config or {}
  if config.command then
    return config.command
  end
  local host = vim.uv.os_uname()
  -- SpeechTranscriber first shipped with macOS 26 (Darwin 25).
  if host.sysname ~= "Darwin" or tonumber(host.release:match("^%d+")) < 25 then
    return
  end
  local binary = api.nvim_get_runtime_file("libexec/mimori-voice", false)[1]
  if binary then
    return { binary, config.locale }
  end
end

function M.enabled()
  return command ~= nil
end

function M.label(stage, key)
  local stop = key == false and ":MimoriVoice" or key or "<F8>"
  return labels[stage] .. (stage == "recording" and "  " .. stop .. " stop" or "") .. "  :MimoriVoice! cancel"
end

local function progress(session, stage)
  if session.draft.voice == stage then
    return
  end
  session.draft.voice = stage
  redraw(session.draft)
end

local function clear(session)
  local d = session.draft
  active, d.voice = nil, nil
  if api.nvim_buf_is_loaded(d.buf) then
    api.nvim_buf_del_extmark(d.buf, ns, session.mark)
    redraw(d)
  end
end

function M.cancel()
  if active then
    local job = active.job
    if not job:is_closing() then
      job:kill(9)
    end
    clear(active)
  end
end

local function finish(session, result)
  if active ~= session then
    return
  end
  local d = session.draft
  local buf = d.buf
  local position = api.nvim_buf_is_loaded(buf) and api.nvim_buf_get_extmark_by_id(buf, ns, session.mark, {})
  clear(session)
  if
    not position
    or not position[1]
    or api.nvim_get_current_win() ~= session.win
    or api.nvim_get_current_buf() ~= buf
  then
    return
  end
  if result.code ~= 0 or result.signal ~= 0 then
    return warn(session.error or "Voice input failed. Check the microphone and try again.")
  end
  local text = vim.trim(result.stdout or "")
  if text == "" then
    return warn("No speech detected. Draft retained.")
  end
  if d.busy or d.picker or not vim.bo[buf].modifiable or position[1] >= api.nvim_buf_line_count(buf) then
    return warn("Draft unavailable. Voice input discarded.")
  end
  if #text + #table.concat(api.nvim_buf_get_lines(buf, 0, -1, false), "\n") > 65536 then
    return warn("Voice input would exceed 65536 bytes. Draft retained.")
  end
  local row, col = unpack(position)
  local cursor = api.nvim_win_get_cursor(session.win)
  local lines = vim.split(text, "\n", { plain = true })
  api.nvim_buf_set_text(buf, row, col, row, col, lines)
  if cursor[1] == row + 1 and cursor[2] == col then
    api.nvim_win_set_cursor(session.win, { row + #lines, (#lines == 1 and col or 0) + #lines[#lines] })
  end
end

function M.toggle(d, append)
  if active then
    if active.draft ~= d then
      return warn("Voice input is active in another draft")
    end
    if d.voice == "recording" then
      if not active.job:is_closing() then
        active.job:write("stop\n")
        progress(active, "transcribing")
      end
    elseif d.voice ~= "transcribing" then
      M.cancel()
    end
    return
  end
  local session = { draft = d, win = api.nvim_get_current_win() }
  local pending = ""
  local function stderr(_, data)
    if active ~= session then
      return
    end
    pending = pending .. (data or "\n")
    while pending:find("\n", 1, true) do
      local line
      line, pending = pending:match("^([^\n]*)\n(.*)$")
      if labels[line] then
        progress(session, line)
      elseif line ~= "" then
        session.error = line:gsub("%c", " "):sub(1, 512)
      end
    end
  end
  local ok, job = pcall(
    vim.system,
    command,
    { stdin = true, text = true, stderr = vim.schedule_wrap(stderr), timeout = 600000 },
    vim.schedule_wrap(function(result)
      finish(session, result)
    end)
  )
  if not ok then
    return warn("Could not start voice input. Check the recorder executable.")
  end
  local cursor = api.nvim_win_get_cursor(0)
  local col = append and #api.nvim_get_current_line() or cursor[2]
  session.mark = api.nvim_buf_set_extmark(d.buf, ns, cursor[1] - 1, col, { right_gravity = false })
  session.job, active = job, session
  progress(session, "starting")
end

function M.setup(config, group, header)
  command, redraw = recorder(config), header
  if command then
    api.nvim_create_autocmd({ "BufLeave", "WinLeave", "BufUnload", "VimSuspend" }, {
      group = group,
      callback = function(event)
        if active and (event.buf == active.draft.buf or event.event == "VimSuspend") then
          M.cancel()
        end
      end,
    })
  end
end
return M
