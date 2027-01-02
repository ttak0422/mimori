-- External reads have their own process and cancellation. A slow search must
-- not hold up an approval, a reply, or a stop on the ordered Goda transport.
local M = {}
local config, cli, state

function M.setup(opts)
  config = opts.context or {}
  state = vim.fs.normalize(opts.state_dir)
  local dir = vim.fs.dirname(opts.binary)
  cli = config.cli or (dir and dir ~= "." and vim.fs.joinpath(dir, "mimori") or "mimori")
end

-- Showing a selected figure can outlive an editor request. Pass only
-- opaque references to the local CLI. HTML never becomes a command or path.
local function artifact(ref, figure)
  return {
    "thread",
    "artifact",
    "--state-dir",
    state,
    "--provider",
    ref.profile,
    "--id",
    ref.id,
    "--run",
    figure.Run,
    "--decision",
    figure.ID,
  }
end

function M.figure(ref, figure, failed)
  local argv = artifact(ref, figure)
  table.insert(argv, 1, cli)
  table.insert(argv, "--show")
  local ok = pcall(
    vim.system,
    argv,
    { text = true },
    vim.schedule_wrap(function(r)
      if r.code ~= 0 then
        failed(vim.trim(r.stderr or "Figure unavailable"))
      end
    end)
  )
  if not ok then
    failed("Unable to start the Mimori viewer")
  end
end

-- Both the bitmap and the live document must match the selected attachment.
local function checked_figure(result, f)
  local figures = result and result.Figures
  local item = type(figures) == "table" and #figures == 1 and figures[1]
  if type(item) == "table" and item.ID == f.ID and item.Run == f.Run and item.Attached == true then
    return item
  end
end

-- Keep bitmaps off the ordered Goda connection and out of periodic polls.
function M.preview(ref, block, done)
  local f = block.figure
  if not f then
    return M.run({ "preview-html" }, nil, function(result)
      done(result and result.png)
    end, block.source, 13000)
  end
  local args = artifact(ref, f)
  vim.list_extend(args, { "--field", "preview" })
  return M.run(args, nil, function(result)
    local image = checked_figure(result, f)
    done(image and image.PNG)
  end)
end

-- Fetch the same normalized document as --show, without opening a window.
function M.figure_document(ref, f, done)
  return M.run(artifact(ref, f), nil, function(result)
    local item = checked_figure(result, f)
    local html = item and type(item.Document) == "table" and item.Document.html
    if type(html) ~= "string" or #html == 0 or #html > 160 * 1024 or html:find("%z") then
      return done(nil)
    end
    done(html)
  end)
end

function M.run(args, cwd, done, input, timeout)
  local argv = { cli }
  vim.list_extend(argv, args)
  local ok, proc = pcall(
    vim.system,
    argv,
    {
      cwd = cwd,
      env = config.env,
      stdin = input,
      timeout = timeout or 23000,
      text = true,
    },
    vim.schedule_wrap(function(r)
      if r.code ~= 0 or (r.signal or 0) ~= 0 then
        local msg = vim.trim(r.stderr or "")
        if r.code == 124 then
          msg = "Request timed out"
        end
        return done(nil, msg ~= "" and msg or "Mimori CLI exited with code " .. r.code)
      end
      local parsed, result = pcall(vim.json.decode, r.stdout or "", { luanil = { object = true, array = true } })
      if not parsed or type(result) ~= "table" then
        return done(nil, "Invalid Mimori CLI response")
      end
      done(result)
    end)
  )
  if ok then
    return proc
  end
  vim.schedule(function()
    done(nil, tostring(proc))
  end)
end

function M.lookup(query, done)
  local argv = { "context", query.source }
  if query.list then
    table.insert(argv, "--list")
  end
  if query.summary then
    table.insert(argv, "--summary")
  end
  if query.graph then
    table.insert(argv, "--graph")
  end
  for _, key in ipairs({ "query", "target", "limit" }) do
    if query[key] then
      table.insert(argv, "--" .. key .. "=" .. query[key])
    end
  end
  if query.source == "track" then
    if config.track_vault == false then
      vim.schedule(function()
        done(nil, "Set context.track_vault to enable Track for this profile")
      end)
      return
    end
    if config.track_vault then
      table.insert(argv, "--vault=" .. config.track_vault)
    end
    if query.vault then
      table.insert(argv, "--expect-vault=" .. query.vault)
    end
  end
  return M.run(argv, query.cwd, function(result, err)
    if err then
      return done(nil, err)
    end
    if not vim.islist(result.items) then
      return done(nil, "Invalid context result")
    end
    for _, item in ipairs(result.items) do
      if
        type(item) ~= "table"
        or item.source ~= query.source
        or type(item.target) ~= "string"
        or type(item.title) ~= "string"
      then
        return done(nil, "Invalid context item")
      end
    end
    done(result)
  end)
end

function M.work(action, fields, done)
  local args = { "work", action, "--state-dir", state }
  for key, value in pairs(fields) do
    table.insert(args, "--" .. key .. "=" .. value)
  end
  return M.run(args, nil, done)
end

return M
