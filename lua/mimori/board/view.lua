-- Rows use display cells for layout and byte offsets for highlights.
local status = require("mimori.status")
local items = require("mimori.board.items")
local context = require("mimori.context.view")
local M = {}
local size, fit = vim.fn.strdisplaywidth, status.truncate
local muted, link = "MimoriMuted", "MimoriBoardLink"
local recent_settled = 5

local function age(updated, now)
  if updated == 0 then
    return ""
  end
  local seconds = now - math.floor(updated / 1000)
  if seconds < 60 then
    return "now"
  elseif seconds < 3600 then
    return math.floor(seconds / 60) .. "m"
  elseif seconds < 86400 then
    return math.floor(seconds / 3600) .. "h"
  end
  return math.floor(seconds / 86400) .. "d"
end

-- Never interpolate thread or work data into a statusline expression.
function M.bar(groups, width, now, keys)
  local function summary(style)
    local bar, cells = {}, 0
    local function add(text, hl)
      cells = cells + size(text)
      table.insert(bar, "%#" .. hl .. "#" .. text:gsub("%%", "%%%%"))
    end
    add(style == "title" and " Mimori / Board " or " Board ", "MimoriBoardTitle")
    for _, section in ipairs(groups) do
      local kind, n = section.kind, #section.rows
      if kind.id ~= "settled" and (kind.id ~= "offline" or n > 0) then
        local word = kind[style]
        if style == "icon" then
          add(" " .. word .. n, kind.hl)
        else
          add("  " .. n .. " " .. word:lower(), kind.hl)
        end
      end
    end
    return table.concat(bar), cells
  end
  local bar, used
  for _, style in ipairs({ "title", "short", "icon" }) do
    bar, used = summary(style)
    if used < width then
      break
    end
  end
  if used >= width then
    return "%#MimoriBoardNeeds#" .. fit(" " .. #groups[1].rows .. " needs you", width)
  end
  local right = ""
  local function guide(text)
    if size(text) + size(right) + used + 2 < width then
      right = text .. "  " .. right
    end
  end
  if keys.board_help ~= false then
    guide((keys.board_help or "?") .. " keys")
  end
  if keys.open ~= false then
    guide((keys.open or "Enter") .. " open")
  end
  if keys.board_up == nil and keys.board_down == nil then
    guide("↑↓ select")
  end
  if keys.terminal ~= false then
    guide((keys.terminal or "T") .. " shell")
  end
  guide(os.date("%H:%M", now))
  return bar .. "%=%#" .. muted .. "#" .. right:gsub("%%", "%%%%")
end

function M.checks(item)
  local ci, hl = context.checks(item, true)
  local review = ({
    APPROVED = "approved",
    CHANGES_REQUESTED = "changes requested",
    REVIEW_REQUIRED = "review required",
  })[item.review]
  local state = ({ DRAFT = "draft", MERGED = "merged", CLOSED = "closed" })[item.state]
  local verdict = state or review
  local color = verdict == "changes requested" and "MimoriError" or verdict == "approved" and "MimoriDone" or muted
  return { text = ci or verdict or "open", hl = hl or color, verdict = ci and verdict, color = color }
end

local function badges(row, shells)
  local t, labels = row.thread, {}
  local function add(s)
    table.insert(labels, s)
  end
  local counts = status.counts(t)
  if counts ~= "" then
    add(counts)
  end
  if t.goal_state and t.goal_state ~= "" and row.group ~= "needs" then
    add("goal " .. t.goal_state .. " · " .. t.goal_turns)
  end
  if (t.group or "") ~= "" then
    add(t.group)
  end
  if (t.organize_after or "") ~= "" then
    add(t.organize_after == "archive" and "archive on success" or "settle on success")
  end
  if (t.background or 0) > 0 then
    add("bg " .. t.background)
  end
  if t.unread and row.group ~= "done" and not t.review_active then
    add("unread")
  end
  if t.review_child and t.review_active and row.group ~= "waiting" and counts == "" then
    add(t.review_state == "waiting" and "review asks" or "reviewing")
  elseif t.review_delivery == "held" then
    add("review held")
  elseif t.review_delivery == "unconfirmed" and not t.reviewer then
    add("delivery uncertain")
  end
  if row.blocked and row.reason ~= row.blocked then
    add("blocked")
  end
  if t.queued > 0 and row.group ~= "needs" then
    add("+" .. t.queued .. " queued")
  end
  if shells then
    add(shells .. (shells == 1 and " shell" or " shells"))
  end
  return #labels > 0 and "[" .. table.concat(labels, " · ") .. "]" or ""
end

local function resources(row, checks)
  local refs = row.work and row.work.links or {}
  if #refs == 0 then
    return "", "", nil
  end
  local first, latest = refs[1], -1
  for _, ref in ipairs(refs) do
    if ref.source == "github-pr" then
      local summary = checks[items.target(ref)]
      local order = summary and summary.order or 0
      if order > latest then
        first, latest = ref, order
      end
    end
  end
  local other, multiple = {}, false
  for _, ref in ipairs(refs) do
    if ref ~= first then
      multiple = multiple or ref.source == "github-pr"
      table.insert(other, items.label(ref))
    end
  end
  return items.label(first), table.concat(other, "  "), checks[items.target(first)], multiple
end

function M.draw(v, width, now, shells)
  local lines, marks, rows, positions, order, heads = {}, {}, {}, {}, {}, {}
  local used, line
  local function start(row)
    table.insert(lines, "")
    line, used = #lines, 0
    rows[line] = row
  end
  local function item(row)
    start(row)
    positions[row.key] = line
    table.insert(order, line)
  end
  local function add(text, hl, limit)
    local room = math.min(width - used, limit or width)
    if text == "" or room <= 0 then
      return
    end
    text = fit(text, room)
    if text == "" then
      return
    end
    local col = #lines[line]
    lines[line] = lines[line] .. text
    used = used + size(text)
    if hl then
      table.insert(marks, { line, col, col + #text, hl })
    end
  end
  local function pad(col)
    if used < col then
      add((" "):rep(col - used))
    end
  end
  local function note(text, hl)
    start()
    add(" " .. text, hl or muted)
  end
  local function resource(label, check, room)
    local stop = used + room
    local space = check and math.max(math.min(10, room), room - size(check.text) - 1) or room
    local repo, number = label:match("^(.-)(#%d+)$")
    if repo then
      label = fit(repo, space - size(number)) .. number
    end
    add(label, link, space)
    if check then
      add(" " .. check.text, check.hl, stop - used)
    end
  end
  local compact = width < 66
  local project_width = math.min(25, math.floor(width * 0.19))
  local model_width = width >= 98 and math.min(25, math.floor(width * 0.18)) or 13
  local ref_width = width >= 105 and math.min(37, math.floor(width * 0.23)) or 0
  local function activity(row, kind)
    local e = row.entry
    item(row)
    add(" ● ", kind.hl)
    local left = used
    local stamp = age(row.thread.updated, now)
    local right = width - size(stamp) - 1
    local label = context.clean(e.Name)
    local phase = context.clean(e.Kind) .. " · " .. context.clean(e.Status)
    if compact then
      add(label, "MimoriBoardTitle", right - used - 1)
      pad(right)
      add(stamp, muted)
      start(row)
      pad(left)
      add(phase, kind.hl)
      if row.reason ~= "" then
        start(row)
        pad(left)
        add(row.reason, muted)
      end
    else
      add(phase, kind.hl, project_width + 5)
      pad(left + project_width + 7)
      add(label, "MimoriBoardTitle", right - used - 1)
      pad(right)
      add(stamp, muted)
      if row.reason ~= "" then
        start(row)
        pad(left + project_width + 7)
        add(row.reason, muted)
      end
    end
  end
  local function thread(row, kind)
    local t = row.thread
    local label = row.work and row.work.project
      or t.group and t.group ~= "" and t.group
      or t.project and t.project ~= "" and t.project
      or context.clean(vim.fs.basename(t.cwd))
    if label == "" then
      label = t.ref.profile
    end
    local title = t.review_parent_title or t.title
    title = status.relation(t) .. (t.plan and "Plan · " or "") .. title
    local elapsed = age(row.settled_at or t.updated, now)
    local actual = t.actual_model ~= "" and t.actual_model or t.model
    local profile = (t.driver or t.ref.profile) .. (actual ~= "" and " · " .. actual or "")
    local primary, other, check, multiple = resources(row, v.checks)
    if check and (v.stale or check.stale or check.at and now - check.at >= 300) then
      check = { text = "stale " .. check.text, hl = "MimoriWaiting" }
    end
    local verdict = check and check.verdict
    if multiple and verdict then
      verdict = (primary:match("#%d+$") or primary) .. " " .. verdict
    end
    local more = other ~= "" or verdict
    local function secondary()
      if verdict then
        add(verdict, check.color)
        if other ~= "" then
          add(" · ", muted)
        end
      end
      add(other, link)
    end
    local tag = badges(row, shells[row.key])
    local reason = row.reason
    item(row)
    add(t.pinned and " ★ " or " ● ", kind.hl)
    local left = used
    local right = width - size(elapsed) - 1
    if compact then
      add(reason or title, reason and kind.hl or nil, right - used - 1)
      if elapsed ~= "" then
        pad(right)
        add(elapsed, muted)
      end
      start(row)
      pad(left)
      if reason then
        add(title, muted)
      else
        add(label, "MimoriBoardTitle", math.floor(width * 0.51))
        add("  " .. t.ref.profile, muted)
      end
      if tag ~= "" then
        if used + size(tag) + 1 > width then
          start(row)
          pad(left)
        end
        add(" " .. tag, link)
      end
    else
      add(label, "MimoriBoardTitle", project_width)
      local text_col = left + project_width + 2
      local model_col = width - 7 - model_width
      local ref_col = model_col - ref_width
      local stop = (primary ~= "" and ref_col or model_col) - 2
      pad(text_col)
      local badge_width = tag ~= "" and math.min(size(tag) + 1, math.floor((stop - used) / 2)) or 0
      add(reason or title, reason and kind.hl or nil, stop - used - badge_width)
      if tag ~= "" then
        add(" " .. tag, link, stop - used)
      end
      if ref_width > 0 and primary ~= "" then
        pad(ref_col)
        resource(primary, check, ref_width - 2)
      end
      pad(model_col)
      add(width >= 98 and profile or t.ref.profile, muted, model_width - 1)
      if elapsed ~= "" then
        pad(right)
        add(elapsed, muted)
      end
      if reason or more and ref_width > 0 then
        start(row)
        if reason then
          pad(text_col)
          add(title, muted, (more and ref_width > 0 and ref_col or width) - used - 2)
        end
        if more and ref_width > 0 then
          pad(ref_col)
          secondary()
        end
      end
    end
    if primary ~= "" and ref_width == 0 then
      start(row)
      pad(compact and left or left + project_width + 2)
      resource(primary, check, width - used)
      if more then
        if used + size(other) + size(verdict or "") + (verdict and other ~= "" and size(" · ") or 0) + 2 > width then
          start(row)
          pad(compact and left or left + project_width + 2)
        else
          add("  ")
        end
        secondary()
      end
    end
    local progress = row.work and row.work.verification
    if progress and not v.stale then
      start(row)
      pad(compact and left or left + project_width + 2)
      local narrow = width - used < 36
      local sep = narrow and "  " or " · "
      local color = progress.failed > 0 and "MimoriError"
        or progress.passed == progress.total and "MimoriDone"
        or "MimoriWaiting"
      add(("Work %d/%d"):format(progress.passed, progress.total), color)
      if progress.failed > 0 then
        add(sep .. progress.failed .. (narrow and " fail" or " failed"), "MimoriError")
        if progress.repeated > 0 then
          add(sep .. progress.repeated .. " repeat", "MimoriWaiting")
        end
      elseif progress.passed == progress.total then
        add(sep .. "passed", color)
      end
      local remaining = progress.total - progress.passed - progress.failed
      if remaining > 0 then
        local pending = sep .. remaining .. " unchecked"
        if progress.failed == 0 or used + size(pending) <= width then
          add(pending, muted)
        end
      end
    end
  end
  local function help()
    for _, text in ipairs(v.help) do
      note(text, link)
    end
  end
  if v.help and not v.help.key then
    help()
  end
  for _, field in ipairs({ "errors", "warnings" }) do
    for _, id in ipairs(vim.fn.sort(vim.tbl_keys(v.snapshot[field] or {}))) do
      note(id .. (field == "errors" and " · unavailable" or " · save warning"), "MimoriError")
    end
  end
  if v.stale then
    note("Work unavailable · stale links", "MimoriError")
  end
  if v.activityError then
    note("Coordinator unavailable · stale", "MimoriError")
  end
  if v.mode == "activity" then
    note("Workflows and schedules", link)
  end
  if v.mode == "sessions" then
    note("Conversations", link)
  end
  local groups = items.group(v.snapshot, v.links, v.stale, v.activity, v.mode)
  for _, section in ipairs(groups) do
    if #section.rows > 0 then
      local kind = section.kind
      if #lines > 0 then
        start()
      end
      start()
      add(" " .. kind.title:upper() .. "  " .. #section.rows .. "  ", kind.hl)
      add(("─"):rep(math.floor((width - used) / size("─"))), "MimoriBoardRule")
      table.insert(heads, line + 1)
      local extra = kind.id == "settled" and section.rows[recent_settled + 1]
      local limit = extra and not v.settled_expanded and recent_settled or #section.rows
      for i = 1, limit do
        local row = section.rows[i]
        if row.entry then
          activity(row, kind)
        else
          thread(row, kind)
        end
        if v.help and v.help.key == row.key then
          help()
        end
      end
      if extra then
        local toggle = { key = "@settled", group = kind.id, first_extra = extra.key }
        item(toggle)
        local label = v.settled_expanded and "Show less" or ("Show %d more"):format(#section.rows - limit)
        add("   ")
        add(label, link)
        if v.open_hint and v.open_hint ~= "" then
          add("  " .. v.open_hint, muted)
        end
        if v.help and v.help.key == toggle.key then
          help()
        end
      end
    end
  end
  if #order == 0 then
    note(status.ready() and "No active sessions" or "Loading sessions…")
  end
  return {
    lines = lines,
    marks = marks,
    rows = rows,
    order = order,
    heads = heads,
    positions = positions,
    groups = groups,
  }
end

return M
