-- Virtual lines have no syntax of their own. Reuse the conversation's
-- Markdown block boundaries, then run injection queries only on this page.
local api, ts = vim.api, vim.treesitter
local max_bytes = 32 * 1024

local function block_start(parser, first, cache)
  if first == 0 then
    return 0
  end
  if cache.first == first then
    return cache.origin
  end
  -- A fence can begin well above the first visible line. Asking only for
  -- the host tree avoids parsing every embedded language in the history.
  local root = parser:parse(false)[1]:root()
  local item = root:named_descendant_for_range(first, 0, first, 1)
  local row = first
  while item and item:type() ~= "document" and item:type() ~= "section" do
    row = item:start()
    item = item:parent()
  end
  cache.first, cache.origin = first, row
  return row
end

local function captures(source, first, stop, cache)
  local active = ts.highlighter.active[source]
  if not active or active.tree:lang() ~= "markdown" then
    return
  end
  local origin = block_start(active.tree, first, cache)
  local ending = math.min(stop + 1, api.nvim_buf_line_count(source))
  if api.nvim_buf_get_offset(source, ending) - api.nvim_buf_get_offset(source, origin) > max_bytes then
    return
  end
  local text = table.concat(api.nvim_buf_get_lines(source, origin, ending, false), "\n") .. "\n"
  local parser = ts.get_string_parser(text, "markdown")
  parser:parse(true)
  local spans = {}
  parser:for_each_tree(function(tree, language)
    local lang = language:lang()
    local query = ts.query.get(lang, "highlights")
    if not query then
      return
    end
    for id, node, metadata in query:iter_captures(tree:root(), text, first - origin, stop - origin) do
      local name = query.captures[id]
      if name and name:sub(1, 1) ~= "_" and name ~= "conceal" and name ~= "spell" and name ~= "nospell" then
        local priority = tonumber(metadata.priority or (metadata[id] or {}).priority) or vim.hl.priorities.treesitter
        local group = "@" .. name .. "." .. lang
        local sr, sc, er, ec = node:range()
        sr, er = sr + origin, er + origin
        for i = math.max(first, sr), math.min(stop - 1, er) do
          local list = spans[i] or {}
          list[#list + 1] =
            { left = i == sr and sc or 0, right = i == er and ec or math.huge, group = group, priority = priority }
          spans[i] = list
        end
      end
    end
  end)
  return spans
end

-- Both Tree-sitter columns and row offsets are bytes. Resolve overlaps
-- only inside the visible fragment and keep the original UTF-8 text.
local function chunks(row, spans)
  local styles = {}
  for _, span in ipairs(spans) do
    local from = math.max(0, span.left - row.offset)
    local to = math.min(#row.text, span.right - row.offset)
    for col = from + 1, to do
      if not styles[col] or span.priority >= styles[col].priority then
        styles[col] = span
      end
    end
  end
  local parts, start = {}, 1
  for i = 2, #row.text + 1 do
    if styles[i] ~= styles[start] or i > #row.text then
      parts[#parts + 1] = { row.text:sub(start, i - 1), styles[start] and styles[start].group or "Normal" }
      start = i
    end
  end
  return parts
end

return function(source, rows, first, last, marks, page, cache)
  -- Missing parsers, incomplete queries and very large blocks all leave
  -- the plain page intact. Mimori's role, decision and error colors win.
  if not source or first > last or not api.nvim_buf_is_loaded(source) then
    return
  end
  local ok, spans = pcall(captures, source, rows[first].line, rows[last].line + 1, cache)
  if not ok or not spans then
    return
  end
  for i = first, last do
    local row = rows[i]
    if not marks[row.line + 1] and #row.text > 0 and spans[row.line] then
      page[i - first + 1] = chunks(row, spans[row.line])
    end
  end
end
