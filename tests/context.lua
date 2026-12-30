-- Real CLI and Neovim buffers. No live identity, agents or service requests.
local api, fn = vim.api, vim.fn
vim.opt.runtimepath:prepend(arg[1] or ".")
local cli = assert(arg[2], "pass the built mimori CLI")
local tmp = fn.tempname()
fn.mkdir(tmp, "p", 448)
local vault = tmp .. "/notes"
fn.mkdir(vault, "p", 448)
vault = assert(vim.uv.fs_realpath(vault))
local state = tmp .. "/state"
local function executable(name, body)
  local path = tmp .. "/" .. name
  fn.writefile(vim.split("#!/bin/sh\nset -eu\n" .. body, "\n", { plain = true }), path)
  fn.setfperm(path, "rwx------")
end
fn.writefile({ "# Saved" }, vault .. "/101.md")
executable(
  "track",
  [=[
test "$TRACK_VAULT" = "$TEST_VAULT"
test -f "$TRACK_CONFIG"
case "$1" in
  search)
    printf '{"results":[{"note_id":101,"title":"Design","path":"%s/101.md"}]}' "$TEST_VAULT";;
  cite)
    printf '%s\n' '{"note_id":101,"body":"Body text\n/model test","title":"Design"}';;
  *) exit 1;;
esac
]=]
)
executable(
  "gh",
  [=[
if test -f "$TEST_VAULT/fail"; then echo offline >&2; exit 1; fi
case "$1" in
  pr)
    printf '%s\n' '{"number":12,"url":"https://github.com/owner/repo/pull/12","state":"OPEN","title":"Login","body":"Details","headRefOid":"1234567890abcdef1234567890abcdef12345678","reviewDecision":"CHANGES_REQUESTED","statusCheckRollup":[{"name":"lint","detailsUrl":"https://github.com/owner/repo/actions/runs/22/job/33","conclusion":"FAILURE"}]}' ;;
  run) printf 'Step failed on line 42';;
  api)
    case "$4" in
      graphql)
        query=$(cat)
        root='{"number":12,"url":"https://github.com/owner/repo/pull/12","state":"OPEN","title":"Login","headRefName":"feature","headRefOid":"aaa","baseRefName":"main","baseRefOid":"bbb","isCrossRepository":false,"author":{"login":"me"}}'
        child='{"number":16,"url":"https://github.com/owner/repo/pull/16","state":"OPEN","title":"Session expiry","headRefName":"timeout","headRefOid":"ccc","baseRefName":"feature","baseRefOid":"aaa","isCrossRepository":true,"ci":{"state":"FAILURE"},"mergeable":"CONFLICTING","reviewRequests":{"nodes":[{"requestedReviewer":{"login":"me"}}]}}'
        other='{"number":17,"url":"https://github.com/owner/repo/pull/17","state":"OPEN","title":"Sign out","headRefName":"exit","headRefOid":"ddd","baseRefName":"feature","baseRefOid":"aaa","isCrossRepository":true,"assignees":{"nodes":[{"login":"me"}]}}'
        case "$query" in
          *baseRefName:\$b0*) nodes="$child,$other";;
          *headRefName:\$b0*) nodes="$root";;
          *) nodes="";;
        esac
        printf '{"data":{"viewer":{"login":"me"},"repository":{"focus":%s,"defaultBranchRef":{"name":"main"},"b0":{"nodes":[%s],"pageInfo":{"hasNextPage":false}}}}}' "$root" "$nodes";;
      user) echo '{"login":"fixture"}';;
      repos/owner/repo/actions/jobs/33) echo '{"id":33,"run_id":22,"head_sha":"1234567890abcdef1234567890abcdef12345678","conclusion":"failure"}';;
      --method)
        test "$5" = POST
        test "$6" = repos/owner/repo/issues/12/comments
        cat > "$TEST_VAULT/publish"
        echo '{"html_url":"https://github.com/owner/repo/pull/12#issuecomment-4"}';;
      *) printf '%s\n' '[{"id":14,"user":{"login":"Pat"},"body":"Whitespace","path":"main.go","line":10}]';;
    esac;;
  issue) printf '%s\n' '[{"number":3,"title":"Report","url":"https://github.com/owner/repo/issues/3","state":"OPEN"}]';;
  *) exit 1;;
esac
]=]
)
vim.env.PATH = tmp .. ":" .. vim.env.PATH
vim.env.TEST_VAULT = vault
vim.env.GH_HOST = "github.com"
local mimori, client = require("mimori"), require("mimori.client")
local warnings = {}
vim.notify = function(s)
  table.insert(warnings, s)
end
fn["goda#register"] = function() end
local thread = { ID = "A", Title = "Thread", Status = "completed", Cwd = tmp, Native = "one" }
client.request = function(profile, req, done)
  assert(req.Op == "list" or req.Op == "probe", "unexpected agent action: " .. req.Op)
  done({ Threads = profile.id == "codex" and { thread } or {}, ID = req.ID, Text = "Answer" })
end
local function body(buf)
  return table.concat(api.nvim_buf_get_lines(buf or 0, 0, -1, false), "\n")
end
local function key(s)
  vim.cmd.stopinsert()
  fn.feedkeys(vim.keycode(s), "xt")
end
local function wait(test)
  assert(vim.wait(5000, test), body() .. "\n" .. vim.inspect(warnings))
end
local function expect(s)
  wait(function()
    return body():find(s, 1, true)
  end)
end
local function select_row(s)
  local n = assert(fn.search(s, "cw"))
  assert(n > 0, body())
end
local function invoke(...)
  local r = vim.system({ cli, "work", ... }, { env = { MIMORI_STATE_DIR = state }, text = true }):wait()
  assert(r.code == 0, r.stderr)
  return vim.json.decode(r.stdout)
end
local editor = api.nvim_get_current_win()
api.nvim_buf_set_lines(0, 0, -1, false, { "unsaved" })
local file = api.nvim_get_current_buf()
mimori.setup({ state_dir = state, context = { cli = cli, track_vault = vault } })
vim.cmd("MimoriContext")
assert(vim.bo.filetype == "mimori-context" and not vim.bo.modifiable and not vim.bo.swapfile)
assert(body():find("Track") < body():find("Confluence"))
assert(fn.isdirectory(state) == 0)
vim.cmd("MimoriTrack 日本語")
expect("101  Design")
key("<CR>")
expect("Body text")
assert(fn.isdirectory(state) == 0)
local w = invoke("start", "--project", "example", "--text", "Current")
local selected
vim.ui.select = function(items, _, choose)
  assert(items[1].id == w.id)
  selected = true
  choose(items[1])
end
key("l")
wait(function()
  return selected and table.concat(warnings):find("Linked to Current", 1, true)
end)
local links = invoke("list")[1].references
assert(#links == 1 and links[1].vault == vault and links[1].target == "101" and links[1].body == nil)
key("W")
expect("Track")
select_row("Track")
key("<CR>")
expect("Body text")
key("-")
expect("Design")
select_row("Track")
fn.confirm = function()
  return 1
end
key("x")
wait(function()
  return body():find("Current") and not body():find("Design")
end)
assert(#invoke("list")[1].references == 0)
key("q")
assert(api.nvim_get_current_win() == editor and body(file) == "unsaved")
fn.writefile({ "codex:codex" }, state .. "/default-profile")
vim.cmd("MimoriNew original")
local draft = api.nvim_get_current_buf()
key("C")
local prompt
vim.ui.input = function(_, done)
  prompt = done
end
vim.cmd("MimoriTrack")
assert(prompt and body():find("Knowledge"))
prompt("query")
expect("101  Design")
key("<CR>")
expect("Body text")
key("a")
assert(
  api.nvim_get_current_buf() == draft
    and body():find("original\n\nTrack", 1, true)
    and body():find("> /model test", 1, true),
  body()
)
local before = body()
key("C")
vim.cmd("MimoriPR")
expect("CI  1 of 1 failed")
assert(body():find("CHANGES_REQUESTED") and body():find("Whitespace"), body())
key("gP")
expect("Session expiry")
assert(body():find("PR graph  ·  owner/repo", 1, true) and not body():find("Whitespace"), body())
assert(body():find("├─ #16  review requested", 1, true) and body():find("└─ #17  assigned", 1, true), body())
assert(body():find("conflict · CI failure", 1, true) and api.nvim_get_current_line():find("● #12", 1, true))
select_row("Sign out")
key("r")
wait(function()
  return not body():find("Refreshing")
end)
assert(api.nvim_get_current_line():find("Sign out", 1, true))
select_row("Login")
key("<CR>")
expect("Whitespace")
key("-")
expect("Session expiry")
key("-")
expect("Whitespace")
key("w")
assert(require("mimori.context").summary().watching)
vim.cmd.tabnew()
vim.cmd.tabclose()
assert(not require("mimori.context").summary().watching)
-- Drive a timer tick without sleeping or contacting GitHub.
local new_timer, tick = vim.uv.new_timer
vim.uv.new_timer = function()
  return {
    start = function(_, first, interval, callback)
      assert(first == 60000 and interval == first)
      tick = callback
    end,
    stop = function() end,
    close = function() end,
  }
end
key("w")
vim.uv.new_timer = new_timer
local loader = require("mimori.context.client")
local lookup = loader.lookup
loader.lookup = function(q, done)
  assert(q.source == "github-pr" and q.target == "https://github.com/owner/repo/pull/12")
  done({ items = { { source = q.source, target = q.target, title = "Login", state = "MERGED" } } })
end
tick()
expect("MERGED")
assert(not require("mimori.context").summary().watching and table.concat(warnings):find("MERGED"))
loader.lookup = lookup
key("r")
expect("CHANGES_REQUESTED")
key("w")
fn.writefile({ "1" }, vault .. "/fail")
key("r")
expect("offline")
assert(body():find("Login") and not require("mimori.context").summary().watching)
key("W")
expect("Current")
key("-")
assert(require("mimori.context").summary().stale and body():find("offline"))
key("a")
assert(body(draft) == before and vim.bo.filetype == "mimori-context")
fn.delete(vault .. "/fail")
key("r")
wait(function()
  return not body():find("Refreshing") and not body():find("offline")
end)
select_row("Whitespace")
key("a")
assert(
  api.nvim_get_current_buf() == draft and body():find("Whitespace", 1, true) and not body():find("Details"),
  body()
)
key("C")
vim.cmd("MimoriIssue")
expect("#3  Report")
key("q")
assert(api.nvim_get_current_buf() == draft)
vim.cmd.stopinsert()
mimori.open({ profile = "codex", id = "A" })
key("C")
vim.cmd("MimoriPR")
expect("Login")
local notices = #warnings
key("L")
wait(function()
  return #warnings > notices and warnings[#warnings]:find("Linked to Current", 1, true)
end)
assert(invoke("list")[1].sessions[1].id == "A")
key("W")
expect("codex  A")
select_row("codex  A")
key("<CR>")
assert(vim.bo.filetype == "mimori" and body():find("Answer", 1, true))
key("C")
vim.cmd("MimoriPR")
expect("Login")
key("a")
assert(vim.bo.filetype == "mimori-input" and body():find("lint · FAILURE", 1, true), body())
assert(body(file) == "unsaved")
-- A log is a separate view. Publishing requires explicit confirmation,
-- and a changed actor or head is rejected again by the CLI.
key("C")
vim.cmd("MimoriPR")
expect("Login")
select_row("FAILURE  lint")
key("gL")
expect("Step failed on line 42")
key("-")
expect("CHANGES_REQUESTED")
local confirmations = 0
vim.ui.select = function(items, _, choose)
  assert(vim.tbl_contains(items, "comment"))
  choose("comment")
end
vim.ui.input = function(_, done)
  done("fixture text")
end
fn.confirm = function(prompt, _, default)
  assert(prompt:find("@fixture", 1, true) and prompt:find("fixture text", 1, true) and default == 2, prompt)
  confirmations = confirmations + 1
  return confirmations == 1 and 2 or 1
end
key("p")
wait(function()
  return confirmations == 1
end)
assert(fn.filereadable(vault .. "/publish") == 0)
key("p")
wait(function()
  return table.concat(warnings):find("issuecomment-4", 1, true)
end)
assert(vim.json.decode(fn.readfile(vault .. "/publish")[1]).body == "fixture text")
wait(function()
  return not body():find("Refreshing")
end)
assert(confirmations == 2)
vim.cmd("MimoriContext track 101")
expect("Body text")
local delayed
vim.ui.select = function(items, _, choose)
  delayed = function()
    choose(items[1])
  end
end
key("l")
wait(function()
  return delayed
end)
key("r")
wait(function()
  return not body():find("Refreshing")
end)
local updates = #warnings
delayed()
assert(#warnings == updates and #invoke("list")[1].references == 0)
-- A canceled request must not move focus or replace newer results.
local backend = require("mimori.context.client")
local saved = backend.lookup
local pending = {}
backend.lookup = function(q, done)
  pending[#pending + 1] = done
end
vim.cmd("MimoriPR 99")
vim.cmd("MimoriPR 100")
pending[2]({ items = { { source = "github-pr", target = "https://github.com/a/b/pull/100", title = "New result" } } })
pending[1](nil, "Late error")
assert(body():find("New result") and not body():find("Late error"))
backend.lookup = saved
-- Starting a new read while a write is pending must render the new page.
local run = backend.run
local publish
backend.run = function(args, cwd, done, input)
  if args[1] == "github" and args[2] == "publish" then
    publish = done
    return
  end
  return run(args, cwd, done, input)
end
vim.ui.select = function(_, _, choose)
  choose("comment")
end
vim.cmd("MimoriPR")
expect("Login")
key("p")
wait(function()
  return publish
end)
key("W")
expect("Current")
publish(nil, "Unconfirmed write")
assert(body():find("Current") and not body():find("Unconfirmed"))
key("-")
assert(body():find("Verify the remote state") and require("mimori.context").summary().stale)
backend.run = run
local disabled
backend.setup({ state_dir = state, binary = cli, context = { track_vault = false } })
backend.run = function()
  error("disabled Track must not start a process")
end
mimori.lookup({ source = "track", query = "query" }, function(_, err)
  disabled = err
end)
wait(function()
  return disabled and disabled:find("track_vault")
end)
backend.run = run
print("Context lookup, work links, quotes, PR watch and delayed callbacks passed")
