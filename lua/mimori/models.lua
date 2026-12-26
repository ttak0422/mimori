-- Only an explicit selection changes the next draft's model. Reading a draft
-- or returning to a conversation must not start a harness or update a default.
local client = require("mimori.client")
local profiles = require("mimori.profiles")
local M = {}

local function valid(id)
  return type(id) == "string" and #id > 0 and #id <= 256 and not id:find("^-") and not id:find("[%s%c]")
end

local function valid_level(level)
  return type(level) == "string" and #level <= 32 and level:match("^[a-z][a-z0-9_-]*$")
end

-- Existing preferences contain just the model ID. Store per-model efforts
-- alongside it so a cancelled second picker cannot commit half a choice.
local function preferences(profile)
  if profile.legacy then
    return "", {}
  end
  local saved, err = profiles.read_preference(profile)
  if err then
    return nil, {}, err
  end
  local id, json = (saved or "default"):match("^([^\t]+)\t?(.*)$")
  local ok, efforts = pcall(vim.json.decode, json == "" and "{}" or json)
  local invalid = "Invalid saved model. Use :MimoriModel to choose another."
  if not valid(id) or not ok or type(efforts) ~= "table" then
    return nil, {}, invalid
  end
  for model, effort in pairs(efforts) do
    if not valid(model) or not valid_level(effort) then
      return nil, {}, invalid
    end
  end
  return id == "default" and "" or id, efforts
end

function M.preferred(profile)
  local id, efforts, err = preferences(profile)
  return id, err, efforts[id] or ""
end

local function label(value, current, previous)
  local name = value == "" and "Harness default" or value
  return name .. (value == current and " (current)" or value == previous and " (last selected)" or "")
end

function M.choose(draft, thread, direct, alive, done)
  local profile, current = draft.profile, draft.model
  local allow_default = not thread or thread.model == ""
  local require_level = thread and profile.id == "codex" and thread.effort ~= ""

  local function apply(id, level)
    if not alive() then
      return
    end
    if not level then
      return done(nil)
    end
    if require_level and level == "" then
      return done(nil, "Choose a model with explicit effort or start a new thread for the Codex default")
    end
    local _, efforts = preferences(profile)
    efforts[id] = level ~= "" and level or nil
    local value = id == "" and "default" or id
    if next(efforts) then
      value = value .. "\t" .. vim.json.encode(efforts)
    end
    local ok, why = profiles.save_preference(value, profile)
    if not ok then
      return done(nil, why)
    end
    done(id, nil, level)
  end

  local function select_model(id, catalog)
    if not alive() then
      return
    end
    if not id then
      return done(nil)
    end
    if id == "" or id == "default" then
      if not allow_default then
        return done(nil, "Choose an explicit model for this thread")
      end
      return apply("", "")
    elseif not valid(id) then
      return done(nil, "Expected a model ID of 1–256 bytes without spaces, controls or a leading dash")
    end
    local _, efforts = preferences(profile)
    local selected = id == current and draft.effort or nil
    local remembered = efforts[id]
    local levels = catalog and catalog.Efforts and catalog.Efforts[id]
    if not vim.islist(levels) or #levels == 0 then
      -- A direct ID has no catalog. Never carry another model's level over.
      return apply(id, selected or (not catalog and remembered) or "")
    end
    local options = {}
    local function add(level)
      if
        (level == "" and not require_level or valid_level(level) and vim.tbl_contains(levels, level))
        and not vim.tbl_contains(options, level)
      then
        table.insert(options, level)
      end
    end
    add(selected or remembered)
    add("")
    for _, level in ipairs(levels) do
      add(level)
    end
    if #options == 0 then
      return done(nil, "No compatible effort levels for this model")
    end
    vim.ui.select(options, {
      prompt = "Mimori · " .. id .. " · Effort",
      format_item = function(level)
        return label(level, selected, remembered)
      end,
    }, function(level)
      if level and not vim.tbl_contains(options, level) then
        level = nil
      end
      apply(id, level)
    end)
  end
  if direct and direct ~= "" then
    return select_model(direct)
  end
  client.request(profile, { Op = "models", Cwd = draft.cwd }, function(r)
    if not alive() then
      return
    end
    local previous, err = M.preferred(profile)
    if err then
      vim.notify("Mimori: " .. err, vim.log.levels.WARN)
    end
    local items, seen = {}, {}
    local function add(id)
      if (valid(id) or (allow_default and id == "")) and id ~= "default" and not seen[id] then
        seen[id] = true
        table.insert(items, id)
      end
    end
    add(current)
    add(previous)
    add("")
    if (r.Error or "") ~= "" or not vim.islist(r.Models) or #r.Models == 0 then
      local why = (r.Error or "") ~= "" and r.Error or "No models reported"
      vim.notify("Mimori: " .. why .. ". You can still enter a model ID.", vim.log.levels.WARN)
    else
      for _, id in ipairs(r.Models) do
        add(id)
      end
    end
    local custom = "Enter model ID…"
    table.insert(items, custom)
    vim.ui.select(items, {
      prompt = "Mimori · " .. profile.label .. " model",
      format_item = function(id)
        return label(id, current, previous)
      end,
    }, function(choice)
      if not alive() then
        return
      end
      if choice == custom then
        vim.ui.input({ prompt = "Mimori · Model ID: " }, function(value)
          select_model(value ~= "" and value or nil, r)
        end)
      else
        select_model(choice, r)
      end
    end)
  end)
end

return M
