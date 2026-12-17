local cjson = require("cjson.safe")

local ngx = ngx
local ipairs = ipairs
local pairs = pairs
local tonumber = tonumber
local floor = math.floor

local _M = {}

local http = ngx.config.subsystem == "http"
local dict = http and ngx.shared.ingrest_stats or ngx.shared.ingrest_stats_stream
local skipped = http and ngx.shared.ingrest_static
local take_rows = 2000

local function add(key, n)
  if n and n ~= 0 then
    dict:incr(key, n, 0)
  end
end

local function split(s)
  local out = {}
  if not s then
    return out
  end
  s = s:gsub(" : ", ", ")
  for item in s:gmatch("[^,]+") do
    out[#out + 1] = item:match("^%s*(.-)%s*$")
  end
  return out
end

local function upstream(name)
  return name and name:find("^[%w-]+_[%w-]+$") ~= nil
end

function _M.peer(name, addr, field, n)
  add("p|" .. name .. "|" .. addr .. "|" .. field, n)
end

function _M.down(name, addr, ttl)
  dict:set("d|" .. name .. "|" .. addr, true, ttl)
end

local function count(name, statuses, times)
  local addrs = split(ngx.var.upstream_addr)
  local sent = split(ngx.var.upstream_bytes_sent)
  local recv = split(ngx.var.upstream_bytes_received)
  for i, addr in ipairs(addrs) do
    if addr:find(":", 1, true) then
      local p = "p|" .. name .. "|" .. addr .. "|"
      add(p .. "req", 1)
      local s = tonumber(statuses[i])
      if s then
        add(p .. floor(s / 100) .. "xx", 1)
      end
      if not s or s == 502 or s == 504 then
        add(p .. "fails", 1)
      end
      local t = tonumber(times[i])
      if t then
        add(p .. "rt", floor(t * 1000 + 0.5))
        add(p .. "rtn", 1)
      end
      add(p .. "sent", tonumber(sent[i]))
      add(p .. "recv", tonumber(recv[i]))
    end
  end
end

local function static()
  local site = ngx.var.ingrest_site
  if not skipped or not site or site == "" or ngx.var.ingrest_log_static ~= "0" then
    return
  end
  local p = "s|" .. site .. "|" .. floor(ngx.time() / 3600) .. "|"
  skipped:incr(p .. "req", 1, 0)
  local bytes = tonumber(ngx.var.body_bytes_sent)
  if bytes and bytes > 0 then
    skipped:incr(p .. "bytes", bytes, 0)
  end
  skipped:incr(p .. (ngx.var.status == "304" and "3xx" or "2xx"), 1, 0)
end

function _M.log(stream_upstream, skip_static)
  if http then
    if skip_static then
      static()
    end
    local name = ngx.var.ingrest_upstream
    if not upstream(name) then
      return
    end
    local b = package.loaded["ingrest.balancer"]
    if b then
      b.log(name)
    end
    count(name, split(ngx.var.upstream_status), split(ngx.var.upstream_response_time))
    local cs = ngx.var.upstream_cache_status
    if cs and cs ~= "" then
      add("c|" .. (ngx.var.ingrest_site or "") .. "|" .. cs, 1)
    end
    return
  end
  if ngx.ctx.ingrest_up then
    require("ingrest.balancer").log()
  end
  local name = stream_upstream or ngx.var.ingrest_upstream
  if not upstream(name) then
    return
  end
  local n = #split(ngx.var.upstream_addr)
  local statuses = {}
  for i = 1, n do
    statuses[i] = i == n and ngx.var.status or "502"
  end
  count(name, statuses, split(ngx.var.upstream_connect_time))
end

local function prune_static(sites)
  if not skipped then
    return
  end
  for _, k in ipairs(skipped:get_keys(0)) do
    local site = k:match("^s|([^|]+)|")
    if not (site and sites[site]) then
      skipped:delete(k)
    end
  end
end

function _M.prune(known)
  local ups = known[http and "http" or "stream"] or {}
  local sites = known.sites or {}
  for _, k in ipairs(dict:get_keys(0)) do
    local kind, a, b = k:match("^(%a)|([^|]+)|([^|]+)")
    local keep = true
    if kind == "p" or kind == "d" or kind == "h" then
      local u = ups[a]
      keep = u == true or (u and u[b]) or false
    elseif kind == "c" then
      keep = sites[a] or false
    end
    if not keep then
      dict:delete(k)
    end
  end
  prune_static(sites)
end

function _M.dump()
  local out = { peers = {}, cache = {}, zones = setmetatable({}, cjson.array_mt) }
  for _, k in ipairs(dict:get_keys(0)) do
    local kind, a, b, f = k:match("^(%a)|([^|]+)|([^|]+)|?([^|]*)$")
    local v = dict:get(k)
    if kind == "p" or kind == "d" or kind == "h" then
      local u = out.peers[a] or {}
      out.peers[a] = u
      local pe = u[b] or {}
      u[b] = pe
      if kind == "d" then
        pe.down = 1
      elseif kind == "h" then
        pe.unhealthy = 1
      elseif v then
        pe[f] = v
      end
    elseif kind == "c" and v then
      local c = out.cache[a] or {}
      out.cache[a] = c
      c[b:lower()] = v
    end
  end
  for name, d in pairs(ngx.shared) do
    out.zones[#out.zones + 1] = { name = name, size = d:capacity(), free = d:free_space() }
  end
  if http then
    ngx.header.content_type = "application/json"
  end
  ngx.print(cjson.encode(out))
end

function _M.take_static()
  if ngx.req.get_method() ~= "POST" then
    return ngx.exit(405)
  end
  local out = setmetatable({}, cjson.array_mt)
  local rows = {}
  local settled = floor(ngx.time() / 3600) - 1
  for _, k in ipairs(skipped and skipped:get_keys(0) or {}) do
    local site, hour, field = k:match("^s|([^|]+)|(%d+)|(%w+)$")
    local id = site and site .. "|" .. hour
    if id and (rows[id] or #out < take_rows) then
      hour = tonumber(hour)
      local v = skipped:get(k) or 0
      local left = v > 0 and skipped:incr(k, -v) or v
      if left == 0 and hour < settled then
        skipped:delete(k)
      end
      if v > 0 then
        local r = rows[id]
        if not r then
          r = { site = site, hour = hour * 3600 }
          rows[id] = r
          out[#out + 1] = r
        end
        r[field] = v
      end
    end
  end
  ngx.header.content_type = "application/json"
  ngx.print(cjson.encode(out))
end

return _M
