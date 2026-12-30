-- One ordered Goda transport per editor. Reads may be coalesced. Writes
-- are never replayed, including after an ambiguous timeout.
local M = {}
local serial, state = 0, nil
local fn = vim.fn

local function pump(s)
  if state ~= s or s.active or #s.queue == 0 then
    return
  end
  local job = table.remove(s.queue, 1)
  s.active = job
  local req, ok, sent = job.request
  if req.Op == "work" then
    ok, sent = pcall(fn["goda#notify"], "mimori", "list", req.Dir, req.Project, job.ticket)
  else
    ok, sent = pcall(fn["goda#notify"], "mimori", "request", job.ticket, vim.json.encode(req))
  end
  if not ok or sent == 0 then
    M.result(job.ticket, { Error = ok and "Goda unavailable" or tostring(sent) })
    return
  end
  if s.active == job then
    s.timeout:start(
      7500,
      0,
      vim.schedule_wrap(function()
        local msg = req.Op == "work" and "Work list timed out."
          or "Request timed out. Refresh and check the thread before retrying."
        M.result(job.ticket, { Error = msg })
      end)
    )
  end
end

function M.result(ticket, response)
  local s = state
  if not s or not s.active or s.active.ticket ~= ticket then
    return
  end
  local job = s.active
  s.active = nil
  s.timeout:stop()
  if job.key then
    s.reads[job.key] = nil
  end
  if job.request.Op == "send-reviews" and response.Error == "unknown operation" then
    response.Error = "This daemon cannot apply review settings. Retry with an updated daemon. No message sent."
  elseif job.request.Title and response.Error == "unknown operation" then
    response.Error = "This daemon does not support session names. Retry with an updated daemon. No message sent."
  end
  for _, done in ipairs(job.callbacks) do
    local ok, err = pcall(done, response)
    if not ok then
      vim.notify("Mimori: " .. tostring(err), vim.log.levels.ERROR)
    end
  end
  pump(s)
end

local function enqueue(req, done, key, join)
  local s = assert(state, "Mimori is not configured")
  if key and s.reads[key] then
    if join then
      table.insert(s.reads[key].callbacks, done)
    end
    return
  end
  serial = serial + 1
  local job = { ticket = tostring(serial), key = key, request = req, callbacks = { done } }
  if key then
    s.reads[key] = job
  end
  table.insert(s.queue, job)
  pump(s)
end

function M.request(profile, req, done, join)
  req.Provider, req.Dir = profile.provider, profile.dir
  -- Older hosts and daemons silently ignore unknown JSON fields. Require a
  -- distinct operation to avoid silently dropping a title or model selection.
  if req.Op == "send" and req.Reviews ~= nil then
    req.Op = "send-reviews"
  elseif req.Title and (req.Op == "send" or req.Op == "btw") then
    req.Op = req.Op .. "-named"
  elseif req.Op == "btw" and (req.Plan or req.PreviousPlan) then
    req.Op = "btw-mode"
  elseif req.Op == "send" and (req.Plan or req.PreviousPlan) then
    req.Op = "send-mode"
  elseif req.Op == "send" and (req.Model or "") ~= "" then
    local effort = (req.Effort or "") ~= "" or (req.PreviousEffort or "") ~= ""
    req.Op = effort and "send-effort" or "send-model"
  end
  local key = req.Op == "list" and (profile.id .. "/" .. (req.ID or "")) or nil
  enqueue(req, done, key, join)
end

function M.list_work(dir, project, done)
  enqueue({ Op = "work", Dir = dir, Project = project }, function(r)
    if (r.Error or "") ~= "" then
      done(nil, r.Error)
    elseif not vim.islist(r.Items) then
      done(nil, "Invalid work list")
    else
      done(r.Items)
    end
  end)
end

function M.close()
  if not state then
    return
  end
  state.timeout:close()
  state = nil
end

function M.setup(opts)
  M.close()
  vim.cmd([[
    function! MimoriResult(ticket, json) abort
      call luaeval("require('mimori.client').result(_A[1],vim.json.decode(_A[2],{luanil={object=true,array=true}}))", [a:ticket, a:json])
    endfunction
    function! MimoriWorkResult(ticket, items, error) abort
      call luaeval("require('mimori.client').result(_A[1],{Items=_A[2],Error=_A[3]})", [a:ticket, a:items, a:error])
    endfunction
  ]])
  fn["goda#register"]("mimori", opts.binary)
  state = { queue = {}, reads = {}, timeout = assert(vim.uv.new_timer()) }
end
return M
