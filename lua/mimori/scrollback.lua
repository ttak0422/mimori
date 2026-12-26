-- Keep history out of the editable buffer, its undo tree and the outgoing
-- prompt. A single panel needs only one page of virtual lines at a time.
local api, fn = vim.api, vim.fn
local M = {}
local ns = api.nvim_create_namespace("mimori-scrollback")

-- Measure only the editable text, excluding our own header and footer.
local function measure(win)
  local info = fn.getwininfo(win)[1]
  local input = api.nvim_win_text_height(win, {
    start_row = 0,
    start_vcol = 0,
    end_row = -1,
    max_height = info.height,
  })
  return math.max(1, info.width - info.textoff), info.height, input.all - input.fill
end

local function divider(title, width)
  local prefix = "── " .. title .. " "
  return { { prefix .. ("─"):rep(math.max(0, width - fn.strdisplaywidth(prefix))), "MimoriMuted" } }
end

local function above(win, buf, page)
  api.nvim_buf_set_extmark(buf, ns, 0, 0, {
    id = 1,
    right_gravity = false,
    virt_lines_above = true,
    virt_lines = page,
  })
  -- Filler above the first line starts off-screen. Never reposition the
  -- cursor or force the first draft line into view for an oversized paste.
  if #page > 0 then
    api.nvim_win_call(win, function()
      fn.winrestview({ topline = 1, topfill = #page })
    end)
  end
end

-- Keep the first editable row steady as a new prompt grows. Once the
-- draft needs the space, give up padding before scrolling any real text.
function M.center(win, buf, form)
  local width, height, input = measure(win)
  local count = math.max(0, math.min(math.floor((height - 1) / 2), height - input))
  local last = api.nvim_buf_line_count(buf) - 1
  local hints = input + count < height
  if form.count == count and form.last == last and form.hints == hints and form.width == width then
    return
  end
  form.count, form.last, form.hints, form.width = count, last, hints, width
  local page = {}
  if count > 0 then
    for _ = 1, count - 2 do
      page[#page + 1] = { { "" } }
    end
    if count > 1 then
      page[#page + 1] = { { form.summary, "MimoriRole" } }
    end
    page[#page + 1] = divider(form.label, width)
  end
  above(win, buf, page)
  local footer = {}
  if hints then
    local text = ""
    for _, action in ipairs(form.actions) do
      local next_text = vim.trim(text .. action)
      if fn.strdisplaywidth(next_text) <= width then
        text = next_text
      end
    end
    footer[1] = { { text, "MimoriMuted" } }
  end
  api.nvim_buf_set_extmark(buf, ns, last, 0, { id = 2, right_gravity = false, virt_lines = footer })
end

-- Virtual lines truncate on Neovim 0.12. Page in screen rows, including
-- wrapped code and wide characters, independently of the draft cursor.
local function wrap(lines, marks, width)
  local rows = {}
  for i, line in ipairs(lines) do
    local hl = marks[i] or "Normal"
    if fn.strdisplaywidth(line) > width then
      local start, at, col = 1, 1, 0
      for _, char in ipairs(fn.split(line, [[\zs]])) do
        local cells = fn.strdisplaywidth(char, col)
        if col > 0 and col + cells > width then
          rows[#rows + 1] = { { line:sub(start, at - 1), hl } }
          start, col = at, 0
          cells = fn.strdisplaywidth(char)
        end
        at, col = at + #char, col + cells
      end
      line = line:sub(start)
    end
    rows[#rows + 1] = { { line, hl } }
  end
  return rows
end

function M.new(host, group)
  local history = {}
  local buf, lines, marks, label, rows, width, last, capacity

  function history.draw(direction)
    local win = host.win()
    if not win or api.nvim_win_get_buf(win) ~= buf then
      return
    end
    local columns, height, input = measure(win)
    -- Leave a couple of lines for typing before the divider starts moving.
    local count = math.max(0, height - math.max(input, math.min(3, math.floor(height / 4))) - 1)
    if not direction and rows and columns == width and capacity == count then
      return
    end
    if not rows or columns ~= width then
      rows = wrap(lines, marks, columns)
      width = columns
    end
    capacity = count
    if direction then
      last = math.max(count, (last or #rows) + direction * math.max(1, count - 1))
    end
    if last and (last >= #rows or count >= #rows) then
      last = nil
    end

    local page = {}
    if count > 0 then
      local stop = last or #rows
      for i = math.max(1, stop - count + 1), stop do
        page[#page + 1] = rows[i]
      end
      while #page < count do
        page[#page + 1] = { { "" } }
      end
      page[#page + 1] = divider(label .. (last and " · ↓ newer" or ""), width)
    end
    above(win, buf, page)
  end

  function history.show(target, text, highlights, kind)
    if buf ~= target then
      last = nil
    end
    buf, lines, marks, label, rows = target, text, highlights, kind, nil
    history.draw()
  end

  api.nvim_create_autocmd({ "TextChanged", "TextChangedI", "TextChangedP" }, {
    group = group,
    callback = function(event)
      if event.buf == buf then
        history.draw()
      end
    end,
  })
  return history
end

return M
