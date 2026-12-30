-- Correspondence between branches is verified by the CLI. Draw only those
-- edges. A missing base, a second parent and a cycle are not a linear stack.
local M = {}

function M.valid(result, target)
  local g = result.graph
  if
    type(g) ~= "table"
    or type(g.repository) ~= "string"
    or type(g.default) ~= "string"
    or type(g.focus) ~= "string"
    or g.focus:lower() ~= target:lower()
  then
    return false
  end
  local keys, found = {}, false
  for _, item in ipairs(result.items) do
    if
      type(item.key) ~= "string"
      or not item.key:match("^#%d+$")
      or keys[item.key]
      or type(item.state) ~= "string"
      or type(item.target) ~= "string"
      or item.target:lower() ~= (g.focus:gsub("/%d+$", "/" .. item.key:sub(2))):lower()
      or (item.review and type(item.review) ~= "string")
      or type(item.pull) ~= "table"
      or (item.pull.author and type(item.pull.author) ~= "string")
      or (item.pull.ci and type(item.pull.ci) ~= "string")
      or type(item.pull.base) ~= "string"
      or type(item.branch) ~= "string"
      or not vim.islist(item.pull.parents or {})
    then
      return false
    end
    keys[item.key] = true
    found = found or item.target == g.focus
  end
  for _, item in ipairs(result.items) do
    for _, parent in ipairs(item.pull.parents or {}) do
      if not keys[parent] then
        return false
      end
    end
  end
  return found
end

local function role(p)
  if p.requested then
    return p.reviewed and "re-review" or "review requested", "MimoriBoardDone"
  elseif p.authored then
    return "authored", "MimoriBoardWorking"
  elseif p.assigned then
    return "assigned", "DiagnosticHint"
  end
  return "related", "MimoriMuted"
end

local function details(item)
  local p = item.pull
  local tags = {}
  if p.pending then
    table.insert(tags, "pending review")
  end
  if p.conflict then
    table.insert(tags, "conflict")
  end
  if item.state ~= "OPEN" then
    table.insert(tags, item.state:lower())
  end
  if p.ci then
    table.insert(tags, "CI " .. p.ci:lower())
  end
  if item.review then
    table.insert(tags, (item.review:lower():gsub("_", " ")))
  end
  if p.author then
    table.insert(tags, "@" .. p.author)
  end
  table.insert(tags, (p.fork and "fork · " or "") .. item.branch)
  local failed = p.conflict or p.ci == "FAILURE" or p.ci == "ERROR" or item.review == "CHANGES_REQUESTED"
  return table.concat(tags, " · "), failed and "MimoriError" or p.pending and "MimoriWaiting" or "MimoriMuted"
end

function M.draw(result, line)
  local g, roots, children, drawn = result.graph, {}, {}, {}
  line("PR graph  ·  " .. g.repository, "MimoriRole")
  if result.more then
    line("Partial graph · open a PR to continue", "MimoriWaiting")
  end
  for _, item in ipairs(result.items) do
    local parents = item.pull.parents or {}
    local index, k = roots, item.pull.base
    if #parents == 1 then
      index, k = children, parents[1]
    elseif #parents > 1 then
      k = k .. "  ← " .. table.concat(parents, ", ")
    end
    index[k] = index[k] or {}
    table.insert(index[k], item)
  end
  local function visit(nodes, indent)
    table.sort(nodes, function(a, b)
      return tonumber(a.key:sub(2)) < tonumber(b.key:sub(2))
    end)
    for i, item in ipairs(nodes) do
      local last = i == #nodes
      local edge = indent .. (last and "└─ " or "├─ ")
      local next_indent = indent .. (last and "   " or "│  ")
      if drawn[item.key] then
        line(edge .. "↩ " .. item.key, "MimoriWaiting", { ref = item })
      else
        drawn[item.key] = true
        local prefix = item.target == g.focus and "● " or ""
        local label, hl = role(item.pull)
        local meta, color = details(item)
        line(edge .. prefix .. item.key .. "  " .. label .. "  ·  " .. item.title, hl, { ref = item })
        line(next_indent .. meta, color, { ref = item })
        if children[item.key] then
          visit(children[item.key], next_indent)
        end
      end
    end
  end
  for _, base in ipairs(vim.fn.sort(vim.tbl_keys(roots))) do
    line(base .. (base == g.default and "  ·  default" or ""), "MimoriRole")
    visit(roots[base], "")
  end
  for _, item in ipairs(result.items) do
    if not drawn[item.key] then
      line("Cycle · " .. item.pull.base, "MimoriWaiting")
      visit({ item }, "")
    end
  end
end

return M
