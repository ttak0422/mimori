-- Only the draft owns completion. Never read file contents or change the
-- editor's global completion settings to offer a workspace reference.
local api, fn = vim.api, vim.fn
local voice = require("mimori.voice")
local M = {}
local commands = {
  { "/model", "Choose model and reasoning effort", argument = true },
  { "/name", "Name this session", argument = true },
  { "/rename", "Rename this session", argument = true },
  { "/plan", "Plan the work first", argument = true },
  { "/audit", "Draft a focused project audit", argument = true },
  { "/default", "Return to implementation", argument = true },
  { "/btw", "Ask in a separate conversation", argument = true },
  { "/file", "Insert a project file reference" },
  { "/voice", "Start or stop voice input" },
  { "/diff", "Review local changes" },
  { "/terminal", "Open the workspace terminal" },
  { "/queue", "Manage follow-up messages" },
}

local function available(d)
  local items = {}
  local naming = (d.btw or not d.ref) and "/name" or "/rename"
  for _, item in ipairs(commands) do
    local name = item[1]
    local modern = d.profile and not d.profile.legacy
    if
      name == "/file"
      or name == "/audit"
      or (name == "/voice" and voice.enabled())
      or name == naming
      or name == "/diff"
      or name == "/terminal"
      or (name == "/queue" and d.ref and not d.btw)
      or (modern and (name == "/model" or name == "/plan" or name == "/default"))
      or (modern and name == "/btw" and d.ref and not d.btw and not vim.b[d.buf].mimori_parent)
    then
      table.insert(items, { word = name, menu = item[2], user_data = "mimori-command" })
    end
  end
  return items
end

local spaces = " \t　"
function M.command(line)
  if not line:find("/", 1, true) then
    return
  end
  line = fn.trim(line, spaces)
  if line == "/" then
    return "/"
  end
  for _, item in ipairs(commands) do
    local name = item[1]
    if line == name and (name ~= "/voice" or voice.enabled()) then
      return name, ""
    end
    if item.argument and vim.startswith(line, name) then
      local tail = line:sub(#name + 1)
      if tail:match("^%s") or vim.startswith(tail, "　") then
        return name, fn.trim(tail, spaces)
      end
    end
  end
end

-- Keep examples in fenced code and attached terminal/diff excerpts literal.
function M.commands(buf, last)
  local fence, found = nil, {}
  for i, line in ipairs(api.nvim_buf_get_lines(buf, 0, last or -1, false)) do
    local marker = line:match("^%s*(```+)") or line:match("^%s*(~~~+)")
    if fence then
      if marker and vim.startswith(marker, fence) and line:match("^[%s`~]+$") then
        fence = nil
      end
    elseif marker then
      fence = marker
    else
      local name, arg = M.command(line)
      if name then
        found[i] = { name, arg }
      end
    end
  end
  return found, fence
end

local function current(d, tick)
  return api.nvim_get_current_buf() == d.buf
    and not d.busy
    and not d.picker
    and api.nvim_buf_get_changedtick(d.buf) == tick
end

function M.menu(d, choose)
  local tick = api.nvim_buf_get_changedtick(d.buf)
  vim.ui.select(available(d), {
    prompt = "Mimori · Commands",
    format_item = function(item)
      return ("%-11s %s"):format(item.word, item.menu)
    end,
  }, function(item)
    if item and current(d, tick) then
      choose(item.word)
    end
  end)
end

-- Templates are editable draft text. A cancelled picker keeps the command
-- and any scope that was typed after it, just like any other unsent edit.
function M.audit(d, scope, keep_line, resume)
  local tick = api.nvim_buf_get_changedtick(d.buf)
  local row = api.nvim_win_get_cursor(0)[1]
  local audit = require("mimori.audit")
  vim.ui.select(audit.topics, {
    prompt = "Mimori · Draft an audit",
    format_item = function(topic)
      return topic[1]
    end,
  }, function(topic)
    if not topic or not current(d, tick) or d.voice or not vim.bo[d.buf].modifiable then
      return
    end
    local lines = audit.draft(topic, scope)
    local first = row - 1
    if keep_line and api.nvim_buf_get_lines(d.buf, first, row, false)[1] ~= "" then
      first = row
      table.insert(lines, 1, "")
    end
    api.nvim_buf_set_lines(d.buf, first, row, false, lines)
    api.nvim_win_set_cursor(0, { first + #lines, #lines[#lines] })
    resume(d)
  end)
end

local function paths(cwd, done)
  local env = fn.environ()
  env.GIT_DIR, env.GIT_WORK_TREE, env.GIT_INDEX_FILE, env.GIT_COMMON_DIR = nil, nil, nil, nil
  local function read(result)
    if result.code ~= 0 then
      return done(nil, "Cannot list project files. Check the directory and Git or ripgrep.")
    end
    local files = {}
    for path in result.stdout:gmatch("[^%z]+") do
      if not path:find("[%c]") and not path:match("^%.%./") then
        table.insert(files, path)
      end
    end
    table.sort(files)
    done(files)
  end
  local function run(args, cb)
    local chunks, bytes, job, ok = {}, 0
    local function read_chunk(err, data)
      if err or not data then
        return
      end
      bytes = bytes + #data
      if bytes > 4 * 1024 * 1024 then
        job:kill(9)
      else
        chunks[#chunks + 1] = data
      end
    end
    ok, job = pcall(
      vim.system,
      args,
      { cwd = cwd, env = env, clear_env = true, timeout = 5000, stderr = false, stdout = read_chunk },
      vim.schedule_wrap(function(result)
        if bytes > 4 * 1024 * 1024 then
          return done(nil, "Project file list exceeds 4 MiB. Type a relative path instead.")
        end
        result.stdout = table.concat(chunks)
        cb(result)
      end)
    )
    if not ok then
      cb({ code = -1 })
    end
  end
  run({
    "git",
    "--no-optional-locks",
    "-c",
    "core.fsmonitor=false",
    "ls-files",
    "-z",
    "--cached",
    "--others",
    "--exclude-standard",
    "--",
    ".",
  }, function(result)
    if result.code == 0 then
      return read(result)
    end
    run({ "rg", "--files", "--no-config", "--hidden", "-g", "!.git", "-0" }, read)
  end)
end

local function reference(path)
  return "@" .. (path:find('[%s"\\]') and vim.json.encode(path) or path)
end

function M.file(d)
  local tick = api.nvim_buf_get_changedtick(d.buf)
  local cursor = api.nvim_win_get_cursor(0)
  paths(d.cwd, function(files, err)
    if not current(d, tick) then
      return
    end
    if err or #files == 0 then
      return vim.notify("Mimori: " .. (err or "No files in this project"), vim.log.levels.WARN)
    end
    vim.ui.select(files, { prompt = "Mimori · Reference a file" }, function(path)
      if not path or not current(d, tick) then
        return
      end
      local line = api.nvim_buf_get_lines(d.buf, cursor[1] - 1, cursor[1], false)[1]
      local token = reference(path) .. " "
      local col = #line
      if col > 0 and not line:match("%s$") then
        token = " " .. token
      end
      api.nvim_buf_set_text(d.buf, cursor[1] - 1, col, cursor[1] - 1, col, { token })
      api.nvim_win_set_cursor(0, { cursor[1], col + #token })
      vim.cmd("startinsert!")
    end)
  end)
end

-- Start completion only after a command or mention prefix. A late file list
-- may complete a longer query, but never pop up in a different draft.
local function prefix()
  local col = api.nvim_win_get_cursor(0)[2]
  local line = api.nvim_get_current_line()
  local before = line:sub(1, col)
  local at, query = before:match("()@([^%s@]*)$")
  if at and (at == 1 or before:sub(1, at - 1):match("%s$") or vim.endswith(before:sub(1, at - 1), "　")) then
    return nil, at, query
  end
  -- A command consumes one complete line. Never replace existing text
  -- to the right of the cursor with a completion.
  if col == #line then
    return before:match("^%s*()/[a-z]*$")
  end
end

function M.attach(d, group)
  vim.bo[d.buf].completeopt = "menuone,noselect,noinsert,fuzzy"
  local files, previous
  local function reset()
    files, previous = nil, nil
  end
  local function complete_files()
    if
      not files
      or api.nvim_get_current_buf() ~= d.buf
      or api.nvim_get_mode().mode:sub(1, 1) ~= "i"
      or d.busy
      or d.picker
      or fn.complete_info({ "selected" }).selected >= 0
    then
      return
    end
    local _, start, query = prefix()
    if not start then
      return reset()
    end
    if query == previous then
      return
    end
    previous = query
    local found = query == "" and vim.list_slice(files, 1, 100) or fn.matchfuzzy(files, query, { limit = 100 })
    if #found > 0 then
      fn.complete(
        start,
        vim.tbl_map(function(path)
          return { word = reference(path), user_data = "mimori-file" }
        end, found)
      )
    end
  end
  api.nvim_create_autocmd("InsertLeave", { group = group, buffer = d.buf, callback = reset })
  api.nvim_create_autocmd({ "TextChangedI", "TextChangedP" }, {
    group = group,
    buffer = d.buf,
    callback = function()
      if d.busy or d.picker or fn.reg_executing() ~= "" then
        return
      end
      local slash, at = prefix()
      if not at then
        reset()
      end
      if at and files then
        -- Search the entire index as the prefix changes, including names
        -- beyond the first page in the native completion popup.
        vim.schedule(complete_files)
      elseif fn.pumvisible() == 0 then
        if slash then
          local _, fence = M.commands(d.buf, api.nvim_win_get_cursor(0)[1])
          if not fence then
            -- A pasted or rapidly typed prefix may arrive in one event.
            -- Native fuzzy filtering starts only on the next keystroke.
            local items = available(d)
            local query = api.nvim_get_current_line():sub(slash)
            if #query > 1 then
              items = fn.matchfuzzy(items, query, { key = "word" })
            end
            if #items > 0 then
              fn.complete(slash, items)
            end
          end
        elseif at and not d.listing then
          d.listing = true
          paths(d.cwd, function(result)
            d.listing = nil
            if fn.pumvisible() == 0 and api.nvim_get_current_buf() == d.buf and api.nvim_get_mode().mode == "i" then
              files = result
              complete_files()
            end
          end)
        end
      end
    end,
  })
end
return M
