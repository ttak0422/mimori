local M = {}
local configured
local api = vim.api
local client = require("mimori.client")
local profiles = require("mimori.profiles")
local models = require("mimori.models")
local status = require("mimori.status")
local ui = require("mimori.ui")
M.open, M.new, M.reply, M.profile, M.stop, M.refresh = ui.open, ui.new, ui.reply, ui.profile, ui.stop, status.refresh
M.toggle = ui.toggle
M.board = ui.board
M.dashboard = { open = ui.board, mount = ui.mount_board }
M.list_work = ui.list_work
M.context = ui.context
M.lookup = require("mimori.context").lookup
M.model = ui.model
M.rename = ui.rename
M.review = ui.review
M.figures = ui.figures
M.goal = ui.goal
M.remote, M.transfer = ui.remote, ui.transfer
M.agents, M.jobs, M.runs, M.organize, M.answer = ui.agents, ui.jobs, ui.runs, ui.organize, ui.answer
M.steer = ui.steer
M.voice = ui.voice
M.commands, M.file, M.mode, M.queue, M.diff, M.terminal = ui.commands, ui.file, ui.mode, ui.queue, ui.diff, ui.terminal
local function highlights()
  require("mimori.board").highlights()
  for name, link in pairs({
    Running = "DiagnosticInfo",
    Waiting = "DiagnosticWarn",
    Done = "DiagnosticOk",
    Muted = "Comment",
    Error = "DiagnosticError",
    Role = "Title",
  }) do
    api.nvim_set_hl(0, "Mimori" .. name, { default = true, link = link })
  end
end
local function close()
  ui.close()
  status.close()
  client.close()
end
function M.setup(config)
  local opts = vim.tbl_extend("force", {
    binary = "mimori-goda",
    state_dir = vim.env.MIMORI_STATE_DIR or (vim.fn.stdpath("state") .. "/mimori-v2"),
    split = "tab",
    interval = 600,
    notify = true,
    history = true,
    keys = {},
  }, config or {})
  assert(vim.tbl_contains({ "tab", "below", "above", "left", "right" }, opts.split), "invalid mimori split")
  if opts.panel then
    for _, method in ipairs({ "open", "win", "close" }) do
      assert(type(opts.panel[method]) == "function", "missing mimori panel." .. method)
    end
  end
  assert(type(opts.interval) == "number" and opts.interval >= 100, "mimori interval must be at least 100 ms")
  assert(type(opts.history) == "boolean", "expected a boolean history option")
  assert(opts.reviews == nil or type(opts.reviews) == "boolean", "expected a boolean reviews option")
  local ctx = opts.context or {}
  assert(type(ctx) == "table", "expected Mimori context options")
  assert(ctx.watch_interval == nil or type(ctx.watch_interval) == "number", "expected watch_interval in milliseconds")
  assert(not ctx.track_vault or (type(ctx.track_vault) == "string" and ctx.track_vault ~= ""), "invalid Track vault")
  -- A live UI may contain outstanding decisions and unsent drafts. Never
  -- bind their handles to another profile root on a configuration reload.
  if configured then
    assert(
      vim.deep_equal(configured, opts),
      "Mimori configuration changed. Restart the editor to change setup options."
    )
    return
  end
  profiles.setup(opts.state_dir)
  client.setup(opts)
  status.setup(opts, ui.detail)
  ui.setup(opts)
  configured = vim.deepcopy(opts)
  highlights()
  local group = api.nvim_create_augroup("Mimori", { clear = true })
  api.nvim_create_autocmd("ColorScheme", { group = group, callback = highlights })
  api.nvim_create_autocmd("VimLeavePre", { group = group, callback = close })
  local function command(name, cb, options)
    api.nvim_create_user_command("Mimori" .. name, function(c)
      local text = c.args
      if c.range > 0 then
        local selected = table.concat(api.nvim_buf_get_lines(0, c.line1 - 1, c.line2, false), "\n")
        text = (text == "" and "" or text .. "\n\n") .. selected
      end
      cb(text, c)
    end, options or {})
  end
  command("", function()
    ui.open()
  end)
  command("Toggle", M.toggle)
  command("Board", M.board)
  command("Dashboard", function(_, c)
    if c.bang then
      ui.mount_board(0)
    else
      ui.board()
    end
  end, { bang = true })
  command("All", function()
    ui.open(nil, true)
  end)
  command("Work", ui.work, { nargs = "?" })
  command("Context", function(_, c)
    local source, target = c.fargs[1], table.concat(c.fargs, " ", 2)
    if not source then
      return M.context()
    end
    if target ~= "" then
      return M.context({ source = source, target = target })
    end
    if source == "track" then
      return M.context({ source = source, prompt = true })
    end
    M.context({ source = source, list = true })
  end, {
    nargs = "*",
    complete = function(_, line, pos)
      if line:sub(1, pos):match("MimoriContext%s+%S+%s") then
        return {}
      end
      return { "github-pr", "github-issue", "worktree", "linear", "jira", "bitbucket", "track", "confluence" }
    end,
  })
  command("PR", function(target)
    M.context({ source = "github-pr", target = target ~= "" and target or nil })
  end, { nargs = "?" })
  command("PRGraph", function(target)
    M.context({ source = "github-pr", target = target, graph = true })
  end, { nargs = 1 })
  command("Issue", function(target)
    M.context({ source = "github-issue", target = target ~= "" and target or nil })
  end, { nargs = "?" })
  command("Track", function(query)
    if query == "" then
      return M.context({ source = "track", prompt = true })
    end
    M.context({ source = "track", query = query })
  end, { nargs = "*" })
  command("New", M.new, { nargs = "*", range = true })
  command("Send", function(text, c)
    if c.range > 0 then
      ui.reply_selection(text, c.line1, c.line2)
    else
      M.reply(text)
    end
  end, { nargs = "*", range = true })
  command("Profile", M.profile)
  command("Commands", M.commands)
  command("File", M.file)
  command("Mode", M.mode, {
    nargs = "?",
    complete = function()
      return { "plan", "default" }
    end,
  })
  command("Queue", M.queue)
  command("Review", M.review)
  command("Figures", M.figures)
  command("Agents", M.agents)
  command("Runs", M.runs)
  command("Goal", M.goal)
  command("Remote", M.remote)
  command("Transfer", M.transfer)
  command("Jobs", M.jobs)
  command("Organize", M.organize)
  command("Answer", M.answer)
  command("Markdown", function(_, c)
    require("mimori.reader").selection(c.line1, c.line2)
  end, { range = true })
  command("Steer", M.steer)
  command("Voice", function(_, c)
    M.voice(c.bang)
  end, { bang = true })
  command("Diff", M.diff)
  command("Terminal", M.terminal)
  command("Model", M.model, { nargs = "?" })
  command("Rename", M.rename, { nargs = "*" })
  command("Refresh", ui.refresh)
  command("Stop", M.stop)
  command("Status", function()
    local remaining = #profiles.all
    local function ready()
      remaining = remaining - 1
      if remaining > 0 then
        return
      end
      local s = status.snapshot()
      local pref, err = profiles.preferred()
      local lines = {
        "Mimori · " .. #s.threads .. " threads",
        "New threads: " .. (pref and pref.label or err or "Choose on first use"),
      }
      if pref then
        local model, why, effort = models.preferred(pref)
        table.insert(lines, "Model: " .. (why or (model == "" and "Harness default" or model)))
        if effort ~= "" then
          table.insert(lines, "Effort: " .. effort)
        end
      end
      for id, msg in pairs(s.errors) do
        table.insert(lines, id .. " · " .. msg)
      end
      for id, msg in pairs(s.warnings) do
        table.insert(lines, id .. " · " .. msg)
      end
      vim.notify(table.concat(lines, "\n"))
    end
    for _, profile in ipairs(profiles.all) do
      status.request({ profile = profile.id }, { Op = "list" }, ready, true)
    end
  end)
end
return M
