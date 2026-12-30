local M = {}

M.labels = {
  ["github-pr"] = "GitHub PR",
  ["github-issue"] = "GitHub Issue",
  bitbucket = "Bitbucket",
  linear = "Linear",
  jira = "Jira",
  track = "Track",
  confluence = "Confluence",
  worktree = "Worktree",
  delegation = "Delegation",
}

function M.clean(s)
  return ((s or ""):gsub("[%c]", " "))
end

local function identify(item)
  if item.source == "track" then
    return item.vault .. " · " .. item.target
  end
  return item.target
end

function M.label(item)
  return M.labels[item.source] .. " " .. (item.key or "") .. "  " .. M.clean(item.title or item.target)
end

local failed =
  { FAILURE = true, ERROR = true, CANCELLED = true, TIMED_OUT = true, ACTION_REQUIRED = true, STARTUP_FAILURE = true }
local passed = { SUCCESS = true, SKIPPED = true, NEUTRAL = true }

function M.checks(item, compact)
  local n, bad, pending = 0, 0, 0
  for _, check in ipairs(item.checks or {}) do
    n = n + 1
    if failed[check.status] then
      bad = bad + 1
    elseif not passed[check.status] then
      pending = pending + 1
    end
  end
  if n == 0 then
    return
  end
  if bad > 0 then
    if compact then
      return ("CI %d failed"):format(bad), "MimoriError"
    end
    return ("CI  %d of %d failed"):format(bad, n), "MimoriError"
  end
  if pending > 0 then
    if compact then
      return ("CI %d pending"):format(pending), "MimoriWaiting"
    end
    return ("CI  %d of %d pending"):format(pending, n), "MimoriWaiting"
  end
  if compact then
    return ("CI %d/%d"):format(n, n), "MimoriDone"
  end
  return ("CI  %d complete"):format(n), "MimoriDone"
end

-- A render builds the row map and the buffer together. Only rows from a
-- successful, current response can be used as action targets.
function M.draw(v)
  local lines, marks, rows = {}, {}, {}
  local function line(s, hl, target)
    table.insert(lines, M.clean(s))
    marks[#lines] = hl
    rows[#lines] = target
  end
  local function text(s)
    if s and s ~= "" then
      for _, l in ipairs(vim.split(s, "\n", { plain = true })) do
        line(l)
      end
    end
  end
  local function section(s)
    if #lines > 0 then
      line("")
    end
    line(s, "MimoriRole")
  end
  local function option(label, source, extra)
    line("  " .. label, nil, { query = vim.tbl_extend("force", { source = source }, extra or {}) })
  end
  local page = v.page
  local item = page.item
  if page.error then
    line(page.error, "MimoriError")
  end
  if v.loading then
    line(page.result and "Refreshing…" or "Loading…", "MimoriMuted")
  end
  if page.kind == "home" then
    section("Work")
    line("  Projects and references", nil, { work = true })
    option("Git worktrees", "worktree", { list = true })
    section("Pull requests")
    option("GitHub · Current branch", "github-pr")
    option("GitHub · Open PRs", "github-pr", { list = true })
    option("Bitbucket · Open PRs", "bitbucket", { list = true })
    section("Issues")
    option("GitHub", "github-issue", { list = true })
    option("Linear", "linear", { list = true })
    option("Jira · Assigned to me", "jira", { list = true })
    section("Knowledge")
    option("Track", "track", { prompt = true })
    option("Confluence", "confluence", { prompt = true })
  elseif page.kind == "work" then
    section(page.session and "Linked work  ·  " .. page.session.profile .. "  ·  " .. page.session.id or "Work")
    if page.result and #page.result.items == 0 then
      line(page.session and "No unfinished work linked" or "No work yet", "MimoriMuted")
    end
    for _, w in ipairs(page.result and page.result.items or {}) do
      line("")
      line(w.project .. "  ·  " .. w.title, "MimoriRole", { work = w })
      line("  " .. w.status .. "  ·  " .. w.id, "MimoriMuted", { work = w })
      require("mimori.verification").lines(w, line)
      for _, link in ipairs(w.sessions or {}) do
        line("  " .. link.provider .. "  " .. link.id, "MimoriMuted", {
          work = w,
          session = { profile = link.provider, id = link.id },
        })
      end
      for _, ref in ipairs(w.references or {}) do
        line("  " .. M.label(ref), nil, { ref = ref, work = w })
        line("    " .. identify(ref), "MimoriMuted", { ref = ref, work = w })
      end
    end
  elseif page.kind == "evidence" then
    section("Verification history  ·  " .. page.task.title)
    require("mimori.verification").history(page, line)
  elseif page.kind == "log" then
    section(page.check.name .. " · " .. page.check.status)
    line(page.check.url, "MimoriMuted")
    if page.result then
      text(page.result.log)
    end
  elseif page.result then
    for _, warning in ipairs(page.result.warnings or {}) do
      line(warning, "MimoriWaiting")
    end
    if page.query.graph then
      require("mimori.context.graph").draw(page.result, line)
    elseif item then
      section(M.label(item))
      line(identify(item), "MimoriMuted")
      if item.state then
        line(item.state .. (item.branch and "  ·  " .. item.branch or ""), "MimoriRole")
      end
      if item.head then
        line("Head  " .. item.head, "MimoriMuted")
      end
      if item.review then
        line("Review  " .. item.review, item.review == "CHANGES_REQUESTED" and "MimoriWaiting" or "MimoriRole")
      end
      if item.path then
        line(item.path, "MimoriMuted")
      end
      local summary, color = M.checks(item)
      if summary then
        line("")
        line(summary, color)
        for _, c in ipairs(item.checks) do
          line(
            "  " .. c.status .. "  " .. c.name,
            failed[c.status] and "MimoriError" or passed[c.status] and "MimoriDone" or "MimoriWaiting",
            { check = c }
          )
        end
      end
      if item.body then
        line("")
        text(item.body)
      end
      if item.comments then
        section("Discussion")
        for _, c in ipairs(item.comments) do
          line("")
          local author = c.author ~= "" and c.author or "Unknown"
          line(author .. (c.state and "  ·  " .. c.state or ""), "MimoriRole", { comment = c })
          if c.path then
            line(c.path .. (c.line and ":" .. c.line or ""), "MimoriMuted", { comment = c })
          end
          local from = #lines
          text(c.body)
          for i = from + 1, #lines do
            rows[i] = { comment = c }
          end
        end
      end
    else
      section(M.labels[page.query.source] .. (page.query.query and "  ·  " .. page.query.query or ""))
      if #page.result.items == 0 then
        line(#(page.result.warnings or {}) > 0 and "No verified results" or "No results", "MimoriMuted")
      end
      for _, i in ipairs(page.result.items) do
        line("  " .. (i.key and i.key .. "  " or "") .. i.title, nil, { ref = i })
        if i.state then
          line("    " .. i.state .. (i.review and "  ·  " .. i.review or ""), "MimoriMuted", { ref = i })
        elseif i.body then
          line("    " .. i.body, "MimoriMuted", { ref = i })
        end
      end
      if page.result.more then
        line("More matches · narrow your search", "MimoriWaiting")
      end
    end
  end
  if v.watching then
    line("", "MimoriMuted")
    line("Watching this PR", "MimoriRunning")
  end
  line("")
  line(v.hints(), "MimoriMuted")
  v.rows = rows
  v.host.render(v.buf, lines, marks)
end

function M.quote(item, excerpt)
  local body = excerpt or item.body or ""
  if not excerpt then
    if item.state then
      body = item.state .. "\n" .. body
    end
    if item.review then
      body = "Review: " .. item.review .. "\n" .. body
    end
    for _, check in ipairs(item.checks or {}) do
      body = body .. "\n" .. check.name .. " · " .. check.status
    end
  end
  -- Quoting prevents slash commands in external text from becoming local
  -- composer actions. The original draft stays editable until manual send.
  return M.label(item) .. "\n" .. identify(item) .. "\n\n> " .. vim.trim(body):gsub("\n", "\n> ")
end

return M
