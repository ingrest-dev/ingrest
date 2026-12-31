local balancer = require("ngx.balancer")
local cjson = require("cjson.safe")
local conf = require("ingrest.upstreams")
local stats = require("ingrest.stats")

local ngx = ngx
local ipairs = ipairs
local pairs = pairs
local tonumber = tonumber
local fmt = string.format
local crc32 = ngx.crc32_short
local exp = math.exp
local random = math.random

local fail_timeout = 10
local decay = 10

local _M = {}

local subsystem = ngx.config.subsystem
local stream = subsystem == "stream"
local hdict = stream and ngx.shared.ingrest_stats_stream or ngx.shared.ingrest_stats
local relaxed = false
local prune
local file
local raw
local discovered = {}
local peers = {}
local down = {}
local active = {}
local inflight = {}
local ewma = {}

local function parse(addr)
  if addr:sub(1, 5) == "unix:" then
    return addr, nil
  end
  local host, port = addr:match("^%[(.+)%]:(%d+)$")
  if not host then
    host, port = addr:match("^([^:]+):(%d+)$")
  end
  return host, tonumber(port)
end

local function peer(name, u, addr, weight)
  local host, port = parse(addr)
  if not host then
    return nil
  end
  return {
    key = addr,
    host = host,
    port = port,
    weight = weight,
    cw = 0,
    id = fmt("%08x", crc32(addr)),
    hkey = u.health and ("h|" .. name .. "|" .. addr) or nil,
  }
end

local function build(name)
  local u = conf[name]
  if not u then
    return nil
  end
  local list = { primary = {}, backup = {}, all = {} }
  for _, s in ipairs(u.servers) do
    local p = peer(name, u, s[1], s[2])
    if p then
      local dst = s[3] and list.backup or list.primary
      dst[#dst + 1] = p
      list.all[#list.all + 1] = p
    end
  end
  for _, addr in ipairs(discovered[name] or {}) do
    local p = peer(name, u, addr, 1)
    if p then
      list.primary[#list.primary + 1] = p
      list.all[#list.all + 1] = p
    end
  end
  peers[name] = list
  return list
end

local function usable(p, now, tried)
  if tried[p.key] then
    return false
  end
  if relaxed then
    return true
  end
  local t = down[p.key]
  return (not t or t <= now) and not (p.hkey and hdict:get(p.hkey))
end

local function round_robin(list, now, tried, score)
  local total, best = 0, nil
  for _, p in ipairs(list) do
    if usable(p, now, tried) and (not score or (active[p.key] or 0) / p.weight == score) then
      p.cw = p.cw + p.weight
      total = total + p.weight
      if not best or p.cw > best.cw then
        best = p
      end
    end
  end
  if best then
    best.cw = best.cw - total
  end
  return best
end

local function least_conn(list, now, tried)
  local score
  for _, p in ipairs(list) do
    if usable(p, now, tried) then
      local s = (active[p.key] or 0) / p.weight
      if not score or s < score then
        score = s
      end
    end
  end
  return score and round_robin(list, now, tried, score)
end

local function ip_hash(list, now, tried)
  local n = #list
  if n == 0 then
    return nil
  end
  local addr = ngx.var.remote_addr or ""
  local key = addr:match("^(%d+%.%d+%.%d+)%.%d+$") or addr
  local start = crc32(key) % n
  for i = 0, n - 1 do
    local p = list[(start + i) % n + 1]
    if usable(p, now, tried) then
      return p
    end
  end
  return nil
end

local function latency(p, now)
  local e = ewma[p.key]
  if not e then
    return nil
  end
  return e.v * exp(-(now - e.t) / decay)
end

local function score(p, now, seed)
  return (latency(p, now) or seed) * ((active[p.key] or 0) + 1) / p.weight
end

local function p2c(list, now, tried)
  local ok, sum, n = {}, 0, 0
  for _, p in ipairs(list) do
    if usable(p, now, tried) then
      ok[#ok + 1] = p
      local l = latency(p, now)
      if l then
        sum, n = sum + l, n + 1
      end
    end
  end
  local count = #ok
  if count < 2 then
    return ok[1]
  end
  local seed = n > 0 and sum / n or 0
  local i = random(count)
  local j = random(count - 1)
  if j >= i then
    j = j + 1
  end
  local a, b = ok[i], ok[j]
  return score(b, now, seed) < score(a, now, seed) and b or a
end

local function observe(key, t)
  local now = ngx.now()
  local e = ewma[key]
  if not e then
    ewma[key] = { v = t, t = now }
    return
  end
  local w = exp(-(now - e.t) / decay)
  e.v = e.v * w + t * (1 - w)
  e.t = now
end

local function last(s)
  return s and tonumber(s:match("([%d%.]+)%s*$"))
end

local pickers = { round_robin = round_robin, least_conn = least_conn, ip_hash = ip_hash, ewma = p2c }

local function sticky(u, list, now, tried)
  local id = ngx.var["cookie_" .. u.sticky]
  if not id then
    return nil
  end
  for _, p in ipairs(list.all) do
    if p.id == id and usable(p, now, tried) then
      return p
    end
  end
  return nil
end

local function choose(u, list, now, tried)
  local pick = pickers[u.balance] or round_robin
  return pick(list.primary, now, tried) or pick(list.backup, now, tried)
end

function _M.run(name)
  local u = conf[name]
  local list = peers[name] or build(name)
  if not u or not list or #list.all == 0 then
    ngx.log(ngx.ERR, "no servers in upstream ", name)
    return ngx.exit(502)
  end
  local ctx = ngx.ctx
  local now = ngx.now()
  local st = ctx.ingrest_up
  if st then
    if balancer.get_last_failure() then
      down[st.key] = now + fail_timeout
      stats.down(name, st.key, fail_timeout)
    end
    active[st.key] = (active[st.key] or 1) - 1
    stats.peer(name, st.key, "active", -1)
  else
    st = { tried = {}, name = name }
    ctx.ingrest_up = st
    if not stream then
      inflight[ngx.var.request_id] = st
    end
    if #list.all > 1 then
      balancer.set_more_tries(#list.all - 1)
    end
  end
  local p = (u.sticky and sticky(u, list, now, st.tried)) or choose(u, list, now, st.tried)
  if not p then
    relaxed = true
    p = choose(u, list, now, st.tried)
    relaxed = false
  end
  if not p then
    return ngx.exit(502)
  end
  st.tried[p.key] = true
  st.key = p.key
  active[p.key] = (active[p.key] or 0) + 1
  stats.peer(name, p.key, "active", 1)
  if u.sticky and ngx.var["cookie_" .. u.sticky] ~= p.id then
    ctx.ingrest_cookie = u.sticky .. "=" .. p.id .. "; Path=/"
  else
    ctx.ingrest_cookie = nil
  end
  local ok, err = balancer.set_current_peer(p.host, p.port)
  if not ok then
    ngx.log(ngx.ERR, "upstream ", name, " peer ", p.key, ": ", err)
    return ngx.exit(502)
  end
end

function _M.header()
  local c = ngx.ctx.ingrest_cookie
  if not c then
    return
  end
  local cur = ngx.header["Set-Cookie"]
  if not cur then
    ngx.header["Set-Cookie"] = c
  elseif type(cur) == "table" then
    cur[#cur + 1] = c
    ngx.header["Set-Cookie"] = cur
  else
    ngx.header["Set-Cookie"] = { cur, c }
  end
end

function _M.log(name)
  local st = ngx.ctx.ingrest_up
  if not stream and (st or (name and conf[name])) then
    local id = ngx.var.request_id
    st = st or inflight[id]
    inflight[id] = nil
  end
  if st and st.key then
    if conf[st.name] and conf[st.name].balance == "ewma" then
      local t = last(stream and ngx.var.upstream_connect_time or ngx.var.upstream_header_time)
      if t then
        observe(st.key, t)
      end
    end
    active[st.key] = (active[st.key] or 1) - 1
    stats.peer(st.name, st.key, "active", -1)
    st.key = nil
  end
end

local function refresh(premature)
  if premature then
    return
  end
  local f = io.open(file, "rb")
  if not f then
    return
  end
  local data = f:read("*a")
  f:close()
  if data == raw then
    return
  end
  local d = cjson.decode(data)
  if type(d) ~= "table" then
    return
  end
  raw = data
  discovered = type(d[subsystem]) == "table" and d[subsystem] or {}
  peers = {}
  ewma = {}
  if ngx.worker.id() == 0 then
    prune()
  end
end

local function probe(p, h)
  local sock = ngx.socket.tcp()
  sock:settimeout(h.timeout * 1000)
  local ok, err
  if p.port then
    ok, err = sock:connect(p.host, p.port)
  else
    ok, err = sock:connect(p.host)
  end
  if not ok then
    return false, "connect: " .. tostring(err)
  end
  if not h.path then
    sock:close()
    return true
  end
  local _, serr = sock:send("GET " .. h.path .. " HTTP/1.1\r\nHost: " .. h.host .. "\r\nUser-Agent: ingrest-health\r\nConnection: close\r\n\r\n")
  local line, rerr
  if not serr then
    line, rerr = sock:receive(#"HTTP/1.1 200")
  end
  sock:close()
  if not line then
    return false, "read: " .. tostring(serr or rerr)
  end
  local code = tonumber(line:match("^HTTP/%d%.?%d? (%d%d%d)"))
  if code == nil then
    return false, "not an HTTP response"
  end
  if code < 200 or code >= 400 then
    return false, "status " .. code
  end
  return true
end

local counts = {}

local function record(name, p, h, ok, reason)
  local c = counts[p.hkey]
  if not c then
    c = { fails = 0, passes = 0 }
    counts[p.hkey] = c
  end
  if ok then
    c.passes, c.fails = c.passes + 1, 0
  else
    c.fails, c.passes = c.fails + 1, 0
  end
  local bad = hdict:get(p.hkey)
  if not ok and not bad and c.fails >= h.fails then
    hdict:set(p.hkey, 1)
    ngx.log(ngx.WARN, "upstream ", name, " server ", p.key, " failed health checks: ", reason or "unknown")
  elseif ok and bad and c.passes >= h.passes then
    hdict:delete(p.hkey)
    ngx.log(ngx.WARN, "upstream ", name, " server ", p.key, " passed health checks")
  end
end

local running = {}

local function check(premature, name)
  if premature or running[name] then
    return
  end
  local u = conf[name]
  local list = peers[name] or build(name)
  if not u or not list then
    return
  end
  running[name] = true
  local h = u.health
  local threads = {}
  for _, p in ipairs(list.all) do
    threads[#threads + 1] = { p, ngx.thread.spawn(probe, p, h) }
  end
  for _, t in ipairs(threads) do
    local okw, ok, reason = ngx.thread.wait(t[2])
    record(name, t[1], h, okw and ok, okw and reason or ok)
  end
  running[name] = nil
end

prune = function()
  local keep = {}
  for name, u in pairs(conf) do
    if u.health and (u.stream or false) == stream then
      local list = build(name)
      for _, p in ipairs(list and list.all or {}) do
        keep[p.hkey] = true
      end
    end
  end
  for _, k in ipairs(hdict:get_keys(0)) do
    if k:sub(1, 2) == "h|" and not keep[k] then
      hdict:delete(k)
    end
  end
  for k in pairs(counts) do
    if not keep[k] then
      counts[k] = nil
    end
  end
end

function _M.init_worker(path)
  math.randomseed(ngx.now() * 1000 + ngx.worker.pid())
  file = path
  local discovery, health = false, false
  for _, u in pairs(conf) do
    if (u.stream or false) == stream then
      discovery = discovery or u.discovery
      health = health or u.health ~= nil
    end
  end
  if discovery then
    refresh()
    local ok, err = ngx.timer.every(1, refresh)
    if not ok then
      ngx.log(ngx.ERR, "discovery timer: ", err)
    end
  end
  if not health or ngx.worker.id() ~= 0 then
    return
  end
  prune()
  for name, u in pairs(conf) do
    if u.health and (u.stream or false) == stream then
      ngx.timer.at(0, check, name)
      local ok, err = ngx.timer.every(u.health.interval, check, name)
      if not ok then
        ngx.log(ngx.ERR, "health check timer: ", err)
      end
    end
  end
end

return _M
