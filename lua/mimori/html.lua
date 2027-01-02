-- Use Mimori's isolated snapshot until a live figure is ready.
-- Never hand the image decoder a filename or URL from the conversation.
local api, uv = vim.api, vim.uv
local client = require("mimori.context.client")
local nagi = require("mimori.nagi")
local ns = api.nvim_create_namespace("mimori.html")
local M, views = {}, {}
local query

-- Use Markdown block boundaries so incomplete streamed fences and examples
-- nested in another code block stay source. Rows are zero-based and inclusive.
local function collect(buf, blocks, first, stop)
  local active = vim.treesitter.highlighter.active[buf]
  if not active or active.tree:lang() ~= "markdown" then
    return
  end
  local root = active.tree:parse(false)[1]:root()
  -- Nagi's inline renderer owns labeled fences, including their fallback
  -- to source on failure. Never draw a second image over the same lines.
  query = query
    or vim.treesitter.query.parse(
      "markdown",
      nagi.inline() and "(html_block) @block" or "[(fenced_code_block) (html_block)] @block"
    )
  for _, node in query:iter_captures(root, buf, first, stop) do
    local row, col, last, end_col = node:range()
    if end_col == 0 then
      last = last - 1
    end
    if row >= first and col == 0 and last < stop then
      local source
      if node:type() == "fenced_code_block" then
        local close = node:named_child(node:named_child_count() - 1)
        local lang = api.nvim_buf_get_lines(buf, row, row + 1, false)[1]:match("^[~`]+%s*(%S+)")
        if lang and lang:lower() == "html" and close:type() == "fenced_code_block_delimiter" and last > row + 1 then
          source = table.concat(api.nvim_buf_get_lines(buf, row + 1, last, false), "\n")
        end
      else
        local text = vim.trim(vim.treesitter.get_node_text(node, buf))
        local lower = text:lower():gsub("^<!doctype%s+html%s*>%s*", "")
        local tag = lower:match("^<(%a[%w]*)[%s>]")
        if tag and lower:match("</" .. tag .. "%s*>$") then
          source = text
          last = row + select(2, text:gsub("\n", ""))
        end
      end
      if source and #source <= 96 * 1024 and source:find("<", 1, true) and nagi.safe(source) then
        blocks[#blocks + 1] = { first = row, last = last, source = source }
      end
    end
  end
end

local function unlink(item)
  if item.source then
    uv.fs_unlink(item.source)
    item.source = nil
  end
end

local function release(item)
  if item.proc then
    pcall(item.proc.kill, item.proc, "sigterm")
  end
  if item.id then
    require("nagi.preview").release(item)
  end
  unlink(item)
end

function M.clear(buf)
  local view = views[buf]
  if view then
    views[buf] = nil
    for _, item in pairs(view.items) do
      release(item)
    end
    if api.nvim_buf_is_loaded(buf) then
      api.nvim_buf_clear_namespace(buf, ns, 0, -1)
    end
  end
end

local function paint(view)
  local buf = view.buf
  if not api.nvim_buf_is_loaded(buf) or api.nvim_buf_get_changedtick(buf) ~= view.tick then
    return
  end
  local win = vim.fn.bufwinid(buf)
  if win == -1 then
    return
  end
  -- Use Nagi's own slice layout in a separate namespace. A refresh of its
  -- Markdown tables or Mermaid overlays must not erase the HTML previews.
  local info = vim.fn.getwininfo(win)[1]
  local width = math.max(1, info.width - info.textoff)
  local layout = { buf = buf, width = width, media = ns, blocks = {} }
  local visual = api.nvim_get_current_buf() == buf and api.nvim_get_mode().mode:match("^[vV\22]")
  local editing = visual and api.nvim_win_get_cursor(0)[1] - 1
  api.nvim_buf_clear_namespace(buf, ns, 0, -1)
  for _, block in ipairs(view.blocks) do
    local item = view.items[block.key]
    -- Only standalone HTML has source to reveal. Attached figures occupy
    -- a synthetic blank line even when a mouse drag enters Visual mode.
    local reveal = not block.figure and editing and editing >= block.first and editing <= block.last
    if item.width and not reveal then
      -- Anchor all slices to one row. Nagi pads the body of code fences,
      -- which would otherwise shift just those slices two columns right.
      if block.last > block.first then
        api.nvim_buf_set_extmark(buf, ns, block.first + 1, 0, { end_row = block.last, conceal_lines = "" })
      end
      table.insert(layout.blocks, {
        view = layout,
        kind = "image",
        id = item.id,
        width = item.width,
        height = item.height,
        columns = width,
        first = block.first,
        last = block.first,
      })
    end
  end
  require("nagi.markdown.media").display(layout)
end

local function store(data)
  if type(data) ~= "string" or #data > 1400000 then
    return
  end
  local ok, png = pcall(vim.base64.decode, data)
  if not ok or #png > 1024 * 1024 or png:sub(1, 8) ~= "\137PNG\r\n\26\n" then
    return
  end
  -- Nagi reads local files asynchronously. mkstemp creates a private file,
  -- which can be unlinked as soon as Nagi has decoded it.
  local fd, path = uv.fs_mkstemp(vim.fn.tempname() .. ".XXXXXX")
  if not fd then
    return
  end
  local written = uv.fs_write(fd, png, 0)
  local closed = uv.fs_close(fd)
  if closed and written == #png then
    return path
  end
  uv.fs_unlink(path)
end

-- The snapshot remains in place if the document has expired or the host
-- only supports bitmaps. Its token owns the optional WebKit view too.
local function attach(view, block, item, preview)
  if not block.figure or type(preview.attach_html) ~= "function" then
    return
  end
  item.proc = client.figure_document(view.ref, block.figure, function(html)
    item.proc = nil
    if html and views[view.buf] == view and view.items[block.key] == item then
      -- Match the CSS viewport used to produce the PNG.
      preview.attach_html(item, html, 920)
    end
  end)
end

-- Serialize WebKit work. Reuse the image when only its row changes during
-- streaming, and ignore a late result after a replacement or panel close.
local function pump(view)
  if view.active then
    return
  end
  for _, block in ipairs(view.blocks) do
    local item = view.items[block.key]
    if not item.started then
      view.active, item.started = item, true
      item.proc = client.preview(view.ref, block, function(data)
        if views[view.buf] ~= view or view.active ~= item then
          return
        end
        item.proc, view.active = nil, nil
        item.source = store(data)
        if item.source then
          local preview = require("nagi.preview")
          item.failed = function()
            unlink(item)
          end
          preview.enqueue(item, function()
            unlink(item)
            paint(view)
            attach(view, block, item, preview)
          end)
          preview.pump()
        end
        pump(view)
      end)
      return
    end
  end
end

function M.display(buf, ref, blocks, first, stop, text)
  if not vim.g.nagi or not package.loaded["nagi.preview"] or not package.loaded["nagi.markdown.media"] then
    return
  end
  if text and text:find("<", 1, true) then
    pcall(collect, buf, blocks, first, stop)
  end
  if #blocks == 0 or vim.b[buf].nagi_markdown_disabled then
    return M.clear(buf)
  end
  -- Keep recent replies in the bounded native preview queue.
  if #blocks > 16 then
    table.sort(blocks, function(a, b)
      return a.first > b.first
    end)
    blocks = vim.list_slice(blocks, 1, 16)
  end
  local view = views[buf] or { buf = buf, ref = ref, items = {} }
  views[buf] = view
  local old = view.items
  view.items, view.blocks, view.tick = {}, blocks, api.nvim_buf_get_changedtick(buf)
  for _, block in ipairs(blocks) do
    local f = block.figure
    local key = f and ("figure/" .. f.Run .. "/" .. f.ID) or block.source
    block.key = key
    view.items[key] = view.items[key] or old[key] or { kind = "image", dark = false, bg = 0 }
    old[key] = nil
  end
  for _, item in pairs(old) do
    if view.active == item then
      view.active = nil
    end
    release(item)
  end
  paint(view)
  pump(view)
end

function M.setup(group)
  api.nvim_create_autocmd({ "BufWinLeave", "BufUnload" }, {
    group = group,
    callback = function(ev)
      M.clear(ev.buf)
    end,
  })
  api.nvim_create_autocmd({ "WinResized", "VimResized", "TabEnter" }, {
    group = group,
    callback = function()
      for _, view in pairs(views) do
        paint(view)
      end
    end,
  })
  api.nvim_create_autocmd({ "ModeChanged", "CursorMoved" }, {
    group = group,
    callback = function(ev)
      if views[ev.buf] and (ev.event == "ModeChanged" or api.nvim_get_mode().mode:match("^[vV\22]")) then
        paint(views[ev.buf])
      end
    end,
  })
  api.nvim_create_autocmd("VimLeavePre", {
    group = group,
    callback = function()
      for buf in pairs(views) do
        M.clear(buf)
      end
    end,
  })
end

return M
