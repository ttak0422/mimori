-- Exercise a live conversation with Nagi's installed Markdown runtime.
-- Substitute the daemon, CLI and native image decoder.
vim.opt.runtimepath:prepend(assert(arg[1]))
vim.opt.runtimepath:prepend(assert(arg[2]))
vim.g.nagi = true
_G.nagi = { g = { markdown_auto = true } }
local api, fn = vim.api, vim.fn
local paths, mermaids, released, native_html = {}, {}, {}, {}
local attached = {}
local delayed
local notify = vim.rpcnotify
vim.rpcnotify = function(channel, method, ...)
  if channel ~= 1 or not method:match("^nagi_") then
    return notify(channel, method, ...)
  end
  local id, source, _, _, kind, width = ...
  if method == "nagi_preview" then
    if kind == "image" then
      assert(vim.uv.fs_stat(source).mode % 512 == 384)
      assert(fn.readblob(source, 0, 8) == "\137PNG\r\n\26\n")
      table.insert(paths, source)
    elseif kind == "html" then
      assert(width > 0)
      table.insert(native_html, source)
      if source == "<div>delayed</div>" then
        delayed = function()
          nagi._preview_ready(id, 640, 210)
        end
        return true
      end
      if source:match("^<form") or source:match("^<script") then
        vim.schedule(function()
          nagi._preview_ready(id, 0, 0)
        end)
        return true
      end
    else
      assert(kind == "mermaid", kind)
      table.insert(mermaids, source)
    end
    vim.schedule(function()
      nagi._preview_ready(id, 640, 210)
    end)
  elseif method == "nagi_preview_html" then
    assert(not released[id])
    table.insert(attached, { ... })
  elseif method == "nagi_preview_release" then
    released[id] = true
  elseif method == "nagi_preview_cache" then
    vim.schedule(function()
      nagi._preview_cached({})
    end)
  end
  return true
end
require("nagi.markdown").setup(nil, nagi.g)
local inline = type(nagi.render) == "function"
local interactive = type(require("nagi.preview").attach_html) == "function"
local root = fn.tempname()
fn.mkdir(root, "p", 448)
fn["goda#register"] = function() end
local ref = { profile = "codex", id = "one" }
local row = { ID = "one", Title = "表示テスト", Cwd = root, Status = "completed", Result = "run" }
local text = [[You
描画テスト [参考](https://example.invalid)

codex
## Mermaid

```mermaid
flowchart LR
A[開始] --> B[処理] --> C[完了]
```

| ステップ | 状態 |
|---|---|
| 開始 | 成功 |

```html
<div style="color:blue">開始 → 処理 → 完了</div>
```]]
local figure = { ID = "fig", Run = "run", Line = 18, Title = "HTML 表示テスト", Attached = true }
local figures, pending, warning = { figure }, {}, nil
require("mimori.client").request = function(profile, req, done)
  assert(req.Op == "list")
  done({
    ID = req.ID,
    Threads = profile.id == "codex" and { row } or {},
    Text = text,
    Warning = warning,
    Figures = figures,
    Pending = pending,
  })
end
local cli = require("mimori.context.client")
local counts = { figure = 0, html = 0, document = 0 }
local document_ready
local document =
  '<!doctype html><html><head></head><body><input type="range" id="x"><output for="x"></output></body></html>'
local png = vim.base64.encode("\137PNG\r\n\26\n")
cli.run = function(args, _, done, input)
  if args[1] == "thread" then
    local request = {
      "thread",
      "artifact",
      "--state-dir",
      root,
      "--provider",
      "codex",
      "--id",
      "one",
      "--run",
      "run",
      "--decision",
      "fig",
    }
    if vim.deep_equal(args, request) then
      counts.document = counts.document + 1
      document_ready = done
      return
    end
    assert(vim.deep_equal(args, vim.list_extend(request, { "--field", "preview" })))
    counts.figure = counts.figure + 1
    vim.schedule(function()
      done({ Figures = { { Run = "run", ID = "fig", Attached = true, PNG = png } } })
    end)
  else
    assert(vim.deep_equal(args, { "preview-html" }))
    counts.html = counts.html + 1
    if input == "<div>delayed</div>" then
      delayed = done
      return
    end
    if input == "<div>standalone</div>" then
      vim.schedule(function()
        done({ png = png })
      end)
      return
    end
    if input == "<form>unsupported</form>" then
      vim.schedule(function()
        done(nil, "unsupported HTML element")
      end)
      return
    end
    assert(input == '<div style="color:blue">開始 → 処理 → 完了</div>')
    vim.schedule(function()
      done({ png = png })
    end)
  end
end
local panel, win = {}
function panel.win()
  return win
end
function panel.open(buf)
  if win then
    api.nvim_set_current_win(win)
    api.nvim_win_set_buf(win, buf)
  else
    win = api.nvim_open_win(buf, true, { split = "right", width = 64 })
  end
  return win
end
function panel.close()
  api.nvim_win_hide(win)
  win = nil
end

vim.o.lines, vim.o.columns = 55, 148
local home = api.nvim_get_current_win()
local mimori = require("mimori")
mimori.setup({ panel = panel, interval = 60000, state_dir = root })
mimori.open(ref)
local chat = api.nvim_get_current_buf()
local function marks(ns)
  return api.nvim_buf_get_extmarks(chat, assert(api.nvim_get_namespaces()[ns]), 0, -1, { details = true })
end
local function drawn()
  if inline then
    return #marks("nagi.preview") == 7 and #marks("mimori.html") == 1
  end
  return #marks("nagi.preview") == 4 and #marks("mimori.html") == 3
end
assert(vim.wait(2500, drawn), vim.inspect({ counts, mermaids, paths, marks("mimori.html"), vim.v.errmsg }))
assert(vim.bo[chat].filetype == "mimori" and vim.bo[chat].buftype == "nofile" and not vim.bo[chat].modifiable)
assert(vim.wo[win].conceallevel == 2 and #marks("nagi.markdown") > 0)
assert(#mermaids == 1 and mermaids[1]:find("開始", 1, true) and #paths == (inline and 1 or 2))
assert(vim.deep_equal(api.nvim_buf_get_lines(chat, 0, 18, false), vim.split(text, "\n", { plain = true })))
assert(api.nvim_buf_get_lines(chat, 19, 20, false)[1]:find(figure.Title, 1, true))
local figure_mark = vim.iter(marks("mimori.html")):find(function(m)
  return m[2] == 20 and m[4].virt_text
end)
local figure_token = tonumber(figure_mark[4].virt_text[1][1]:match("^%d+"))
assert(figure_token)
-- The figure is anchored on a synthetic blank row. A selection must not
-- reveal an empty line while waiting for WebKit or using an older Nagi.
vim.cmd("normal! 21GV")
vim.cmd("redraw!")
local pos = fn.screenpos(win, 21, 1)
assert(api.nvim_get_mode().mode == "V")
assert(fn.screenstring(pos.row, pos.col) == tostring(figure_token):sub(1, 1), "selection removed the figure")
vim.cmd("normal! \27")
if interactive then
  assert(counts.document == 1 and #attached == 0)
  document_ready({ Figures = { { Run = "run", ID = "fig", Attached = true, Document = { html = document } } } })
  assert(vim.deep_equal(attached, { { figure_token, document, 920 } }))
else
  assert(counts.document == 0)
end
local host = vim.treesitter.highlighter.active[chat]
local overlay = marks("mimori.html")[1][4]
local anchor = 16
if inline then
  assert(counts.html == 0 and #native_html == 1 and native_html[1]:find("完了", 1, true))
  assert(#marks("nagi.inline.ranges") == 1)
  anchor = 17 -- Nagi hides the two fence rows and anchors the preview to the body.
  overlay = vim.iter(marks("nagi.preview")):find(function(m)
    return m[2] == anchor - 1 and m[4].virt_text
  end)[4]
end
assert(overlay.virt_text[1][2] == "NagiPreview" and #overlay.virt_lines > 0)
vim.cmd("normal! " .. anchor .. "Gzt")
vim.cmd("redraw!")
local top = fn.screenpos(win, anchor, 1).row
local left = fn.win_screenpos(win)[2]
for i = 0, #overlay.virt_lines do
  assert(fn.screenstring(top + i, left):match("%d"), "shifted image row " .. i)
end
assert(fn.screenpos(win, 19, 1).row == top + #overlay.virt_lines + 1, "concealed text after fence")
for _, path in ipairs(paths) do
  assert(not vim.uv.fs_stat(path))
end

-- A background refresh must leave the editor focused, keep the diagram
-- with its turn and reuse both snapshots across incremental updates.
api.nvim_set_current_win(home)
text = text .. "\n\nYou\n次\n\ncodex\n~~~html\n<div>delayed</div>"
mimori.refresh()
assert(api.nvim_get_current_win() == home and drawn())
assert(counts.figure == 1 and counts.html + #native_html == 1 and #mermaids == 1)
assert(counts.document == (interactive and 1 or 0))
assert(api.nvim_buf_get_lines(chat, 19, 20, false)[1]:find(figure.Title, 1, true))
text = text .. "\n~~~"
mimori.refresh()
assert(delayed and api.nvim_get_current_win() == home)
text, figures = "![never load](private.png)", {}
mimori.refresh()
delayed({ png = png })
assert(#paths == (inline and 1 or 2) and #marks("mimori.html") == 0 and #marks("nagi.preview") == 0)
assert(vim.tbl_count(released) == (inline and 4 or 3))
if interactive then
  -- Keep the PNG if the CLI returns another turn's document. A request
  -- that finishes after the figure disappears must not attach to a new item.
  text, figures = "codex\nAnswer", { vim.tbl_extend("force", figure, { Line = 2 }) }
  mimori.refresh()
  assert(vim.wait(1000, function()
    return counts.document == 2
  end))
  document_ready({ Figures = { { Run = "other", ID = "fig", Attached = true, Document = { html = document } } } })
  assert(#attached == 1 and #marks("mimori.html") == 1)
  figures = {}
  mimori.refresh()
  figures = { vim.tbl_extend("force", figure, { Line = 2 }) }
  mimori.refresh()
  assert(vim.wait(1000, function()
    return counts.document == 3
  end))
  figures = {}
  mimori.refresh()
  document_ready({ Figures = { { Run = "run", ID = "fig", Attached = true, Document = { html = document } } } })
  assert(#attached == 1 and #marks("mimori.html") == 0)
end
if inline then
  assert(vim.treesitter.highlighter.active[chat] == host)
  assert(#marks("nagi.inline.ranges") == 1 and #native_html == 2 and counts.html == 0)
else
  assert(fn.exists("#NagiMarkdown" .. chat) == 0)
end
text = "## New\n\n~~~mermaid\nflowchart LR\nD --> E[[処理]]\n~~~"
pending = { { Text = "Keep **this** literal", ID = "approval" } }
mimori.refresh()
assert(fn.exists("#NagiMarkdown" .. chat) == 0)
pending = {}
if inline then
  text = "![ignored](private.png)\n\n" .. text
end
mimori.refresh()
assert(vim.wait(1000, function()
  return #marks("nagi.preview") == 4
end))
assert(api.nvim_get_current_win() == home and mermaids[2]:find("D --> E", 1, true))
api.nvim_set_current_win(win)
vim.cmd("MimoriToggle")
vim.cmd("MimoriToggle")
assert(vim.wait(1000, function()
  return #marks("nagi.preview") == 4
end))
assert(api.nvim_get_current_buf() == chat and vim.bo.filetype == "mimori")
vim.cmd("enew")
vim.cmd("buffer " .. chat)
assert(
  vim.wait(1000, function()
    return #marks("nagi.preview") == 4
  end),
  "lost preview on :buffer"
)
text = "codex\n<div>standalone</div>\n\n~~~html\n<form>unsupported</form>\n~~~\nnext line"
mimori.refresh()
assert(vim.wait(1000, function()
  return #marks("mimori.html") == 1 and counts.html + #native_html == 4
end))
assert(marks("mimori.html")[1][2] == 1)
assert(api.nvim_buf_get_lines(chat, 4, 5, false)[1] == "<form>unsupported</form>")
text = "codex\n~~~html\n<script>never()</script>\n~~~"
mimori.refresh()
assert(#marks("mimori.html") == 0 and counts.html == (inline and 1 or 4))
if inline then
  -- Keep the UI around the transcript out of the Markdown region.
  warning = "## Warning"
  row.Activity = "**status**"
  text = "# Answer\n\n**ready**"
  mimori.refresh()
  local range = marks("nagi.inline.ranges")[1]
  assert(range[2] == 2 and range[4].end_row == 5)
  for _, mark in ipairs(marks("nagi.markdown")) do
    assert(mark[2] >= 2 and mark[2] < 5)
  end
  vim.cmd.NagiInline()
  row.Title = "updated"
  mimori.refresh()
  assert(#marks("nagi.inline.ranges") == 0)
  text = ""
  mimori.refresh()
  assert(#marks("nagi.inline.ranges") == 0 and #marks("nagi.preview") == 0)
end
assert(vim.v.errmsg == "", vim.v.errmsg)
fn.delete(root, "rf")
print("Nagi session · inline Markdown, Mermaid, safe HTML blocks and attached figures, reopen and streaming")
