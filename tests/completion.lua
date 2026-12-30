-- A separate event loop lets TextChangedI and completion callbacks run
-- between keystrokes, including while the popup menu owns Enter.
local fn = vim.fn
local plugin = fn.fnamemodify(arg[1] or ".", ":p")
local root = fn.tempname()
local cwd = root .. "/project"
fn.mkdir(cwd, "p", 448)
fn.writefile({ "local file" }, cwd .. "/a file.lua")
for i = 1, 110 do
  fn.writefile({}, cwd .. "/fake-" .. i .. ".lua")
end
fn.writefile({}, cwd .. "/zz-test.lua")
local env = { HOME = root, PATH = vim.env.PATH, TMPDIR = root }
assert(vim.system({ "git", "init", "-q" }, { cwd = cwd, clear_env = true, env = env }):wait().code == 0)
local job = fn.jobstart({ vim.v.progpath, "--embed", "--headless", "-u", "NONE", "-i", "NONE", "-n" }, {
  rpc = true,
  cwd = cwd,
  clear_env = true,
  env = env,
})
assert(job > 0)

local function check()
  vim.rpcrequest(
    job,
    "nvim_exec_lua",
    [[
    vim.opt.runtimepath:prepend(...)
    vim.fn["goda#register"] = function() end
    require("mimori.client").request = function(profile, q, cb)
      assert(q.Op == "probe")
      cb(profile.id == "codex" and {} or { Error = "unavailable" })
    end
    vim.ui.select = function(items, _, cb) cb(items[1]) end
    require("mimori").setup({ state_dir = vim.env.HOME .. "/state", notify = false })
    vim.cmd("MimoriNew")
  ]],
    { plugin }
  )

  local function step(keys, text, popup, plan, selected)
    if keys then
      vim.rpcrequest(job, "nvim_input", keys)
    end
    local state
    local ok = vim.wait(3000, function()
      state = vim.rpcrequest(
        job,
        "nvim_exec_lua",
        [[
        return {
          mode = vim.fn.mode(), popup = vim.fn.pumvisible() == 1,
          choice = (vim.fn.complete_info({"completed"}).completed or {}).word or "",
          text = table.concat(vim.api.nvim_buf_get_lines(0, 0, -1, false), "\n"),
          plan = vim.b.mimori_header:find("Plan", 1, true) ~= nil,
          error = vim.v.errmsg,
        }
      ]],
        {}
      )
      return state.mode == "i"
        and state.text == text
        and state.popup == popup
        and state.plan == plan
        and (not selected or state.choice == selected)
    end, 10)
    assert(ok and state.error == "", tostring(keys) .. " " .. vim.inspect(state))
  end

  step(nil, "", false, false)
  step("/", "/", true, false)
  step("na", "/na", true, false)
  step("<Down>", "/na", true, false, "/name")
  step("<C-e>me 続きの作業", "/name 続きの作業", false, false)
  step("<CR>", "", false, false)
  assert(vim.rpcrequest(job, "nvim_exec_lua", "return vim.wo.winbar", {}):find("続きの作業", 1, true))
  step("/", "/", true, false)
  step("pl", "/pl", true, false)
  step("<Down>", "/pl", true, false, "/plan")
  step("<CR>", "", false, true)
  step("review ", "review ", false, true)
  step("@", "review @", true, true)
  step("<Down>", "review @", true, true, '@"a file.lua"')
  local review = 'review @"a file.lua" '
  step("<CR>", review, false, true)
  step("<CR>", review .. "\n", false, true)
  step("/default", review .. "\n/default", true, true)
  step("<CR>", review, false, false)
  step("<CR>", review .. "\n", false, false)
  step("/plan", review .. "\n/plan", true, false)
  step("<CR>", review, false, true)
  step("<CR>", review .. "\n", false, true)
  -- An unselected popup must not swallow a literal newline.
  step("/p", review .. "\n/p", true, true)
  step("<CR>", review .. "\n/p\n", false, true)
  step("/default execute", review .. "\n/p\n/default execute", false, true)
  step("<CR>", review .. "\n/p\nexecute", false, false)
  step(" it", review .. "\n/p\nexecute it", false, false)
  local base = review .. "\n/p\nexecute it "
  step(" @", base .. "@", true, false)
  step("zz", base .. "@zz", true, false)
  step("<Down>", base .. "@zz", true, false, "@zz-test.lua")
  step("<CR>", base .. "@zz-test.lua ", false, false)
  step("<CR>", base .. "@zz-test.lua \n", false, false)
  step("/au", base .. "@zz-test.lua \n/au", true, false)
  step("<Down>", base .. "@zz-test.lua \n/au", true, false, "/audit")
  local audit = vim.rpcrequest(
    job,
    "nvim_exec_lua",
    [[
    local a = require("mimori.audit")
    return table.concat(a.draft(a.topics[1], ""), "\n")
  ]],
    {}
  )
  step("<CR>", base .. "@zz-test.lua \n" .. audit, false, false)
end
local ok, why = pcall(check)
fn.jobstop(job)
fn.jobwait({ job }, 2000)
fn.delete(root, "rf")
assert(ok, why)
print("Interactive command and file completion passed")
