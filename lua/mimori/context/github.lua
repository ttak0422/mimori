-- Only this module in the editor can request a GitHub mutation. Preview
-- and recheck the account, destination and head before each submission.
local client = require("mimori.context.client")
local M = {}
local function warn(s)
  vim.notify("Mimori: " .. s, vim.log.levels.WARN)
end

local actions = {
  ["create-pr"] = "Create a draft PR",
  ["comment"] = "Post comment",
  ["reply"] = "Reply to review comment",
  ["review"] = "Submit review with comments",
  ["request-changes"] = "Request changes",
  ["approve"] = "Approve PR",
  ["close-issue"] = "Close issue",
  ["reopen-issue"] = "Reopen issue",
}

local function choices(item, comment)
  if item.source == "worktree" then
    return { "create-pr" }
  end
  local list = { "comment" }
  if item.source == "github-issue" then
    table.insert(list, item.state == "OPEN" and "close-issue" or "reopen-issue")
  elseif item.state == "OPEN" or item.state == "DRAFT" then
    if comment and comment.id then
      table.insert(list, 1, "reply")
    end
    vim.list_extend(list, { "review", "request-changes", "approve" })
  end
  return list
end

local function confirmation(req)
  local p = req.plan
  local lines = { actions[req.action] .. " as @" .. p.actor .. "?", p.target }
  if p.branch then
    table.insert(lines, p.branch .. " → " .. p.base)
  end
  table.insert(lines, p.version)
  if req.reply_to then
    table.insert(lines, "Reply to comment " .. req.reply_to)
  end
  if req.title then
    table.insert(lines, req.title)
  end
  if req.body then
    table.insert(lines, req.body)
  end
  return vim.fn.confirm(table.concat(lines, "\n"), "&Publish\n&Cancel", 2) == 1
end

function M.start(v, comment, current, finish)
  local item = v.page.item
  local branch = item.source == "worktree"
  local cwd = branch and item.target or v.host.cwd
  if branch and item.state ~= "branch" then
    return warn("Select a checked out branch")
  end
  local args = { "github", "prepare" }
  if not branch then
    table.insert(args, item.target)
  end
  v.preparing = true
  client.run(args, cwd, function(plan, err)
    v.preparing = false
    if not current() then
      return
    end
    if err then
      return warn(err)
    end
    local expected = item.source == "github-issue" and item.updated or item.head
    if
      not expected
      or plan.source ~= item.source
      or plan.version ~= expected
      or (branch and plan.branch ~= item.branch)
      or (not branch and plan.target ~= item.target)
      or (not branch and plan.state ~= (item.state == "DRAFT" and "OPEN" or item.state))
    then
      return warn("The selected item changed. Refresh before publishing.")
    end
    vim.ui.select(choices(item, comment), {
      prompt = "GitHub · @" .. plan.actor .. " · " .. plan.target,
      format_item = function(a)
        return actions[a]
      end,
    }, function(action)
      if not action or not current() then
        return
      end
      local req = { action = action, plan = plan, reply_to = action == "reply" and comment.id or nil }
      local function submit()
        if not current() or not confirmation(req) or not current() then
          return
        end
        v.writing = true
        client.run({ "github", "publish", "--confirm" }, cwd, function(result, failure)
          v.writing = nil
          finish(failure)
          if failure then
            -- There is no retry button. Inspect the remote state first.
            return warn(failure .. ". Check " .. plan.target .. " before retrying.")
          end
          vim.notify("Mimori: " .. result.url)
        end, vim.json.encode(req))
      end
      if action == "close-issue" or action == "reopen-issue" or action == "approve" then
        return submit()
      end
      local function body()
        vim.ui.input({ prompt = action == "create-pr" and "Description (optional): " or "Comment: " }, function(s)
          if s == nil or not current() then
            return
          end
          if action ~= "create-pr" and vim.trim(s) == "" then
            return warn("Empty comment")
          end
          req.body = s
          submit()
        end)
      end
      if action == "create-pr" then
        vim.ui.input({ prompt = "Draft PR title: " }, function(s)
          if not s or vim.trim(s) == "" or not current() then
            return
          end
          req.title = vim.trim(s)
          body()
        end)
      else
        body()
      end
    end)
  end)
end
return M
