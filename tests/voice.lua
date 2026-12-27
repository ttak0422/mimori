-- Exercise the real input mappings and subprocess pipes without opening a
-- microphone or contacting a harness.
local fn = vim.fn
local plugin = fn.fnamemodify(arg[1] or ".", ":p")
local root = fn.tempname()
fn.mkdir(root, "p", 448)
fn.writefile({ "codex:codex" }, root .. "/default-profile")
local recorder = root .. "/fake recorder.py"
fn.writefile(
  vim.split(
    [[
import os, sys
case = os.environ.get("VOICE_TEST", "")
if case == "denied":
    print("Microphone denied", file=sys.stderr)
    print("incomplete")
    sys.exit(1)
print("recording", file=sys.stderr, flush=True)
assert input() == "stop"
print("transcribing", file=sys.stderr, flush=True)
if case == "wait":
    input()
print({"silent": "", "large": "x" * 65536}.get(case, "音声入力"))
]],
    "\n"
  ),
  recorder
)
local job = fn.jobstart({ vim.v.progpath, "--embed", "--headless", "-u", "NONE", "-i", "NONE", "-n" }, {
  rpc = true,
  cwd = root,
  clear_env = true,
  env = { HOME = root, PATH = vim.env.PATH, TMPDIR = root },
})
assert(job > 0)

local function lua(code, ...)
  return vim.rpcrequest(job, "nvim_exec_lua", code, { ... })
end
local function key(keys)
  vim.rpcrequest(job, "nvim_input", keys)
end
local function expect(text, label)
  local state
  local ready = vim.wait(5000, function()
    state = lua([[
      return {
        text = table.concat(vim.api.nvim_buf_get_lines(0, 0, -1, false), "\n"),
        bar = vim.wo.winbar, notice = notice, sent = sent, error = vim.v.errmsg,
      }
    ]])
    return state.text == text and (state.bar .. state.notice):find(label, 1, true)
  end, 10)
  assert(ready and not state.sent and state.error == "", vim.inspect(state))
end

local function run()
  lua(
    [[
    local plugin, recorder = ...
    vim.opt.runtimepath:prepend(plugin)
    vim.fn["goda#register"] = function() end
    notice = ""
    vim.notify = function(msg) notice = msg end
    local row = { ID = "A", Cwd = vim.env.HOME, Status = "running", Run = "turn", CanSteer = true, Title = "Thread" }
    require("mimori.client").request = function(profile, req, cb)
      if req.Op == "probe" then
        cb({})
      elseif req.Op == "list" then
        cb({ Threads = profile.id == "codex" and {row} or {} })
      else
        sent = req
      end
    end
    require("mimori").setup({
      state_dir = vim.env.HOME, notify = false,
      voice = { command = { "python3", recorder } },
    })
    assert(vim.fn.maparg("<F8>", "i") == "" and vim.fn.maparg("<F8>", "n") == "")
    vim.cmd("MimoriNew")
  ]],
    plugin,
    recorder
  )
  expect("", "Mimori")
  key("前後<Left><F8>")
  expect("前後", "Recording")
  key("追記<C-s>")
  expect("前追記後", "before sending")
  key("<F8>")
  expect("前音声入力追記後", "Mimori")
  key("。")
  expect("前音声入力追記。後", "Mimori")
  key("<End><CR>/")
  assert(vim.wait(2000, function()
    return lua([[return vim.fn.pumvisible() == 1]])
  end))
  key("voi")
  expect("前音声入力追記。後\n/voi", "Mimori")
  key("<Down>")
  assert(vim.wait(2000, function()
    return lua([[return (vim.fn.complete_info({"completed"}).completed or {}).word == "/voice"]])
  end))
  key("<CR>")
  expect("前音声入力追記。後\n", "Recording")
  key("<F8>")
  local draft = "前音声入力追記。後\n音声入力"
  expect(draft, "Mimori")
  key("。<Esc>")
  draft = draft .. "。"
  expect(draft, "Mimori")

  -- Errors, unexpected stdout on failure and oversized results leave edits intact.
  local function start(case)
    lua([[notice = ""; vim.env.VOICE_TEST = ...; vim.cmd("MimoriVoice")]], case)
  end
  start("denied")
  expect(draft, "Microphone denied")
  for case, warning in pairs({ silent = "No speech", large = "65536" }) do
    start(case)
    expect(draft, "Recording")
    key("<F8>")
    expect(draft, warning)
  end

  start("wait")
  expect(draft, "Recording")
  key("<F8><C-s>")
  expect(draft, "Transcribing")
  lua([[vim.cmd("MimoriVoice!")]])
  expect(draft, "Mimori")
  start("")
  expect(draft, "Recording")
  key("q")
  assert(vim.wait(2000, function()
    return lua([[return vim.bo.filetype == ""]])
  end))
  lua([[vim.cmd("MimoriNew")]])
  expect(draft, "Mimori")

  -- Replies use the same recorder, including during a turn. A slash
  -- command must not launch a branch while the recording is pending.
  lua([[
    local m = require("mimori")
    m.refresh()
    m.open({profile = "codex", id = "A"})
    vim.cmd("MimoriVoice")
  ]])
  expect("", "Recording")
  key("追加")
  lua([[vim.cmd("MimoriSteer")]])
  expect("追加", "before sending")
  key("<CR>/btw question<CR>")
  expect("追加\n/btw question", "before running")
  lua([[vim.cmd("MimoriVoice!")]])
  key("<Esc>dd0<F8>")
  expect("追加", "Recording")
  key("<F8>")
  expect("音声入力追加", "Queue")
  key("<C-s>")
  assert(vim.wait(2000, function()
    return lua([[return sent ~= nil]])
  end))
  local sent = lua([[return sent]])
  assert(sent.Op == "queue" and sent.Prompt == "音声入力追加", vim.inspect(sent))
end

local ok, why = pcall(run)
fn.jobstop(job)
fn.jobwait({ job }, 2000)
fn.delete(root, "rf")
assert(ok, why)
print("Voice input, cursor tracking, cancellation and send guards passed")
