-- Retain the original routes for existing conversations. New conversations
-- choose a local CLI, which owns its own authentication and account selection.
local M = {}
local client = require("mimori.client")
local uv = vim.uv
local adapters = {
  { id = "codex", label = "Codex" },
  { id = "claude-code", label = "Claude Code" },
  { id = "claude", label = "Claude Code · Personal (legacy)", legacy = true },
  { id = "bedrock", label = "Claude Code · Bedrock (legacy)", legacy = true },
}

function M.setup(state_dir)
  M.root = vim.fs.normalize(state_dir)
  assert(M.root:sub(1, 1) == "/", "Mimori needs an absolute state_dir")
  M.all, M.by_id = {}, {}
  for _, adapter in ipairs(adapters) do
    local profile = vim.tbl_extend("force", adapter, { provider = adapter.id, dir = M.root })
    table.insert(M.all, profile)
    M.by_id[profile.id] = profile
  end
end

local function preference()
  return vim.fs.joinpath(M.root, "default-profile")
end

function M.preferred()
  -- Another editor in this environment may have changed the selection.
  local f = preference()
  local st, err, code = uv.fs_lstat(f)
  if not st and code == "ENOENT" then
    return
  end
  if not st or st.type ~= "file" or st.size > 1024 then
    return nil, err or "invalid profile preference"
  end
  local ok, lines = pcall(vim.fn.readfile, f, "", 2)
  if not ok then
    return nil, lines
  end
  local id, provider = (lines[1] or ""):match("^([%w_-]+):([%w_-]+)$")
  local p = M.by_id[id]
  if #lines ~= 1 or not p or p.provider ~= provider then
    return nil, "Saved profile unavailable. Use :MimoriProfile to choose another."
  end
  -- A previous account-specific choice cannot authorize the CLI's current
  -- account. Leave it on disk until the user explicitly chooses a harness.
  if p.legacy then
    return
  end
  return p
end

local function save(p)
  vim.fn.mkdir(M.root, "p", 448)
  local f = preference()
  local fd, tmp = uv.fs_mkstemp(f .. ".XXXXXX")
  if not fd then
    return nil, tmp
  end
  local data = p.id .. ":" .. p.provider .. "\n"
  local count, err = uv.fs_write(fd, data, 0)
  local closed, ce = uv.fs_close(fd)
  if closed and count == #data then
    local ok, why = uv.fs_rename(tmp, f)
    if ok then
      return true
    end
    err = why
  end
  uv.fs_unlink(tmp)
  return nil, err or ce or "Cannot save profile"
end

function M.choose(force, done)
  local pref, err = M.preferred()
  if not force and err then
    done(nil, err)
    return
  end
  if pref and not force then
    client.request(pref, { Op = "probe" }, function(r)
      if (r.Error or "") ~= "" then
        done(nil, pref.label .. ": " .. r.Error .. " · :MimoriProfile")
      else
        done(pref)
      end
    end)
    return
  end
  local available, issues = {}, {}
  local function next_profile(i)
    local p = M.all[i]
    if p and p.legacy then
      return next_profile(i + 1)
    end
    if p then
      client.request(p, { Op = "probe" }, function(r)
        if (r.Error or "") == "" then
          table.insert(available, p)
        else
          table.insert(issues, p.label .. ": " .. r.Error)
        end
        next_profile(i + 1)
      end)
      return
    end
    if #available == 0 then
      done(nil, table.concat(issues, "\n"))
      return
    end
    vim.ui.select(available, {
      prompt = "Mimori · Choose a harness for new threads",
      format_item = function(item)
        return item.label .. (item == pref and " (current)" or "")
      end,
    }, function(selected)
      if not selected then
        done(nil)
        return
      end
      local called, ok, why = pcall(save, selected)
      if called and ok then
        done(selected)
      else
        done(nil, called and why or ok)
      end
    end)
  end
  next_profile(1)
end

return M
