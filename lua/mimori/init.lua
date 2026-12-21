local M = {}
local configured
local api = vim.api
local client = require("mimori.client")
local profiles = require("mimori.profiles")
local status = require("mimori.status")
local ui = require("mimori.ui")
M.open, M.new, M.reply, M.profile, M.stop, M.refresh =
  ui.open, ui.new, ui.reply, ui.profile, ui.stop, status.refresh
M.list_work = ui.list_work
local function highlights()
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
    split = "below",
    interval = 600,
    notify = true,
    history = false,
    keys = {},
  }, config or {})
  assert(vim.tbl_contains({ "below", "above", "left", "right" }, opts.split), "invalid mimori split")
  assert(type(opts.interval) == "number" and opts.interval >= 100, "mimori interval must be at least 100 ms")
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
  command("All", function()
    ui.open(nil, true)
  end)
  command("Work", ui.work, { nargs = "?" })
  command("New", M.new, { nargs = "*", range = true })
  command("Send", function(text, c)
    if c.range > 0 then
      ui.reply_selection(text, c.line1, c.line2)
    else
      M.reply(text)
    end
  end, { nargs = "*", range = true })
  command("Profile", M.profile)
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
