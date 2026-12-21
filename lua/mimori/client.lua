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
  local ok, sent = pcall(fn["goda#notify"], "mimori", "request", job.ticket, vim.json.encode(job.request))
  if not ok or sent == 0 then
    M.result(job.ticket, { Error = ok and "Goda unavailable" or tostring(sent) })
    return
  end
  if s.active == job then
    s.timeout:start(
      7500,
      0,
      vim.schedule_wrap(function()
        M.result(job.ticket, { Error = "Request timed out. Refresh and check the thread before retrying." })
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
  for _, done in ipairs(job.callbacks) do
    local ok, err = pcall(done, response)
    if not ok then
      vim.notify("Mimori: " .. tostring(err), vim.log.levels.ERROR)
    end
  end
  pump(s)
end

function M.request(profile, req, done, join)
  local s = assert(state, "Mimori is not configured")
  req.Provider, req.Dir = profile.provider, profile.dir
  local key = req.Op == "list" and (profile.id .. "/" .. (req.ID or "")) or nil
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
  ]])
  fn["goda#register"]("mimori", opts.binary)
  state = { queue = {}, reads = {}, timeout = assert(vim.uv.new_timer()) }
end
return M
