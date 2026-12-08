local cjson = require("cjson.safe")
local bit = require("bit")

local ngx = ngx
local io = io
local ipairs = ipairs
local pairs = pairs
local type = type
local tonumber = tonumber
local byte = string.byte
local char = string.char
local format = string.format
local band = bit.band
local lshift = bit.lshift

local _M = {}

local dict = ngx.shared.ingrest_bans
local hold = 60
local mapped = "\0\0\0\0\0\0\0\0\0\0\255\255"
local file
local raw
local last = {}
local swept = false
local keep_raw
local keep = {}

local function hex(s)
  return (s:gsub(".", function(c)
    return format("%02x", byte(c))
  end))
end

local function unhex(s)
  return (s:gsub("%x%x", function(c)
    return char(tonumber(c, 16))
  end))
end

function _M.addr(bin)
  if not bin then
    return nil
  end
  if #bin == 16 and bin:sub(1, 12) == mapped then
    return bin:sub(13)
  end
  if #bin == 4 or #bin == 16 then
    return bin
  end
  return nil
end

function _M.key(scope, bin)
  if #bin == 16 then
    bin = bin:sub(1, 8)
  end
  return scope .. "|" .. hex(bin)
end

local function load_keep()
  local s = dict:get("cfg|keep")
  if s == keep_raw then
    return keep
  end
  local list = {}
  local d = s and cjson.decode(s)
  if type(d) == "table" then
    for _, e in ipairs(d) do
      if type(e) == "table" and type(e.a) == "string" and type(e.b) == "number" then
        local a = unhex(e.a)
        if #a == 4 or #a == 16 then
          list[#list + 1] = { a = a, b = e.b }
        end
      end
    end
  end
  keep_raw = s
  keep = list
  return list
end

function _M.kept(bin, list)
  for _, e in ipairs(list) do
    if #e.a == #bin then
      local n = e.b
      if #bin == 16 and n > 64 then
        n = 64
      end
      local full = (n - n % 8) / 8
      if bin:sub(1, full) == e.a:sub(1, full) then
        local rest = n % 8
        if rest == 0 then
          return true
        end
        local mask = band(lshift(0xff, 8 - rest), 0xff)
        if band(byte(bin, full + 1), mask) == band(byte(e.a, full + 1), mask) then
          return true
        end
      end
    end
  end
  return false
end

function _M.check()
  if not dict then
    return ""
  end
  local scope = ngx.var.ingrest_ban_scope
  if not scope or scope == "" then
    return ""
  end
  local bin = _M.addr(ngx.var.binary_remote_addr)
  if not bin then
    return ""
  end
  local k = _M.key(scope, bin)
  if dict:get(k) then
    ngx.var.shield = "edge:ban"
    return "1"
  end
  local shield = ngx.var.shield
  if shield and shield:sub(-4) == ":ban" and dict:get("cfg|on") and not _M.kept(bin, load_keep()) then
    dict:safe_add(k, "h", hold)
    return "1"
  end
  return ""
end

local function sync(d)
  local now = ngx.now()
  local bans = type(d.bans) == "table" and d.bans or {}
  if d.on then
    local ok, err = dict:set("cfg|on", true)
    if not ok then
      ngx.log(ngx.ERR, "edge bans: autoban flag: ", err)
    end
  else
    dict:delete("cfg|on")
  end
  local list = type(d.keep) == "table" and d.keep or {}
  local s = cjson.encode(list)
  if s then
    local ok, err = dict:set("cfg|keep", s)
    if not ok then
      ngx.log(ngx.ERR, "edge bans: protected addresses: ", err)
    end
  end
  local stale = last
  if not swept then
    stale = {}
    for _, k in ipairs(dict:get_keys(0)) do
      stale[k] = true
    end
    swept = true
  end
  for k in pairs(stale) do
    if not bans[k] and dict:get(k) == "b" then
      dict:delete(k)
    end
  end
  if type(d.clear) == "table" then
    for _, k in ipairs(d.clear) do
      if type(k) == "string" and not bans[k] then
        dict:delete(k)
      end
    end
  end
  local seen = {}
  local full = 0
  for k, exp in pairs(bans) do
    exp = tonumber(exp) or 0
    local ttl = exp - now
    if type(k) == "string" and ttl > 0 then
      if last[k] == exp and dict:get(k) == "b" or dict:safe_set(k, "b", ttl) then
        seen[k] = exp
      else
        full = full + 1
      end
    end
  end
  last = seen
  if full > 0 then
    ngx.log(ngx.ERR, "edge bans: ", full, " entries do not fit")
  end
end

local function refresh(premature)
  if premature then
    return
  end
  local data = ""
  local f, err = io.open(file, "rb")
  if f then
    data = f:read("*a") or ""
    f:close()
  elseif err and not err:find("No such file", 1, true) then
    if raw ~= err then
      ngx.log(ngx.ERR, "edge bans: ", err)
      raw = err
    end
    return
  end
  if data == raw then
    return
  end
  local d = {}
  if data ~= "" then
    d = cjson.decode(data)
    if type(d) ~= "table" then
      return
    end
  end
  raw = data
  sync(d)
end

function _M.init_worker(path)
  if not dict or ngx.worker.id() ~= 0 then
    return
  end
  file = path
  refresh()
  local ok, err = ngx.timer.every(1, refresh)
  if not ok then
    ngx.log(ngx.ERR, "edge bans timer: ", err)
  end
end

return _M
