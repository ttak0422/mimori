-- Optional compatibility check with Nagi's real Markdown runtime. Intercept
-- native preview requests so this test never opens a GUI or fetches media.
vim.opt.runtimepath:prepend(assert(arg[1], "pass the Mimori source directory"))
vim.opt.runtimepath:prepend(assert(arg[2], "pass Nagi's Runtime directory"))
vim.g.nagi = true
_G.nagi = { g = { markdown_auto = true } }
local api = vim.api
local preview = {}
local completed = 0
local notify, request = vim.rpcnotify, vim.rpcrequest
vim.rpcnotify = function(channel, method, ...)
  if channel == 1 and method:match("^nagi_") then
    if method == "nagi_preview" then
      local id, source, _, _, kind = ...
      assert(kind == "mermaid", "unexpected " .. tostring(kind) .. " request")
      table.insert(preview, source)
      vim.schedule(function()
        nagi._preview_ready(id, 640, 210)
        completed = completed + 1
      end)
    end
    return true
  end
  return notify(channel, method, ...)
end
vim.rpcrequest = function(channel, method, ...)
  assert(not (channel == 1 and method:match("^nagi_")), "unexpected native call " .. method)
  return request(channel, method, ...)
end
require("nagi.markdown").setup(nil, nagi.g)
local reader = require("mimori.reader")
local win, chat = api.nvim_get_current_win(), api.nvim_get_current_buf()
vim.o.lines, vim.o.columns = 46, 142
local original = {
  "You",
  "command outside the answer",
  "## 手順",
  "",
  "| 項目 | 結果 |",
  "|---|---|",
  "| 試験 | 成功 |",
  "",
  "~~~mermaid",
  "flowchart LR",
  "A --> B",
  "~~~",
  "",
  "~~~lua",
  "print(true)",
  "~~~",
  "An approval request",
}
vim.bo[chat].buftype = "nofile"
vim.bo[chat].filetype = "mimori"
api.nvim_buf_set_lines(chat, 0, -1, false, original)
vim.bo[chat].modifiable = false
api.nvim_win_set_cursor(win, { 5, 2 })
local target = reader.selection(3, 16)
assert(target ~= nil and vim.bo[target].readonly and not vim.bo[target].modifiable)
assert(
  vim.bo[target].filetype == "markdown"
    and not vim.bo[target].modeline
    and not vim.bo[target].undofile
    and vim.bo[target].buftype == "nofile"
)
assert(
  vim.wait(3000, function()
    return completed == 1
  end, 5),
  "Mermaid never reached the native request boundary"
)
assert(preview[1]:find("A --> B", 1, true))
local ns = assert(api.nvim_get_namespaces()["nagi.markdown"])
assert(#api.nvim_buf_get_extmarks(target, ns, 0, -1, {}) > 0)
assert(vim.deep_equal(api.nvim_buf_get_lines(target, 0, -1, false), vim.list_slice(original, 3, 16)))
local function close(buf)
  api.nvim_feedkeys(vim.keycode("q"), "xt", false)
  assert(not api.nvim_buf_is_valid(buf))
  assert(api.nvim_get_current_win() == win and api.nvim_get_current_buf() == chat)
  assert(vim.deep_equal(original, api.nvim_buf_get_lines(chat, 0, -1, false)))
  assert(vim.deep_equal(api.nvim_win_get_cursor(win), { 5, 2 }))
end
close(target)
for _, text in ipairs({
  "![local](a.png)",
  "![remote](https://example.invalid/p.png)",
  "![one][]\n\n[one]: ./notes.svg",
  "<img src='a.png'>",
  "![local]",
  '~~~mermaid\nflowchart LR\nA@{img: "x.svg"}\n~~~',
}) do
  local b = reader.show(text, "Source", true)
  if nagi.render then
    -- Inline mode ignores image references but can still draw diagrams.
    local ranges = api.nvim_get_namespaces()["nagi.inline.ranges"]
    assert(#api.nvim_buf_get_extmarks(b, ranges, 0, -1, {}) == 1)
    if text:find("mermaid", 1, true) then
      assert(vim.wait(1000, function()
        return completed == 2
      end))
    end
  else
    assert(vim.b[b].nagi_markdown_disabled and vim.fn.exists("#NagiMarkdown" .. b) == 0)
  end
  assert(vim.deep_equal(api.nvim_buf_get_lines(b, 0, -1, false), vim.split(text, "\n", { plain = true })))
  close(b)
end
assert(#preview == (nagi.render and 2 or 1))
vim.rpcnotify, vim.rpcrequest = notify, request
print("Nagi Markdown · exact selected answer, table, Mermaid, no image loads, return to chat")
