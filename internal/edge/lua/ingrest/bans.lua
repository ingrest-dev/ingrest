local cjson = require("cjson.safe")
local bit = require("bit")

local ngx = ngx
local io = io
local ipairs = ipairs
local pairs = pairs
local type = type
local tonumber = tonumber
local tostring = tostring
local byte = string.byte
local char = string.char
local concat = table.concat
local band = bit.band
local lshift = bit.lshift

local _M = {}

local dict = ngx.shared.ingrest_bans
local holds = ngx.shared.ingrest_ban_holds
local hold = 60
local mapped = "\0\0\0\0\0\0\0\0\0\0\255\255"
local file
local raw
local last = {}
local conv = {}
local swept = false
local last_full = 0
local keep_raw
local keep = {}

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
  return scope .. "|" .. bin
end

local function dict_key(k, cache)
  if type(k) ~= "string" then
    return nil
  end
  local dk = conv[k]
  if not dk then
    local scope, h = k:match("^(%x+)|(%x+)$")
    if not scope or #h ~= 8 and #h ~= 12 and #h ~= 16 then
      return nil
    end
    dk = scope .. "|" .. unhex(h)
  end
  if cache then
    cache[k] = dk
  end
  return dk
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
        if (#a == 4 or #a == 16) and e.b >= 0 and e.b <= #a * 8 and e.b % 1 == 0 then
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

local function excepted(bin)
  if _M.kept(bin, load_keep()) then
    return true
  end
  local cc = dict:get("cfg|cc")
  local c = cc and ngx.var.ingrest_country
  if c and c ~= "" and cc:find("|" .. c .. "|", 1, true) then
    return true
  end
  local asn = dict:get("cfg|asn")
  local a = asn and ngx.var.ingrest_asn
  return a and a ~= "" and asn:find("|" .. a .. "|", 1, true) ~= nil or false
end

local function joined(list, pat)
  local out = {}
  if type(list) == "table" then
    for _, v in ipairs(list) do
      v = tostring(v)
      if v:match(pat) then
        out[#out + 1] = v
      end
    end
  end
  if #out == 0 then
    return nil
  end
  return "|" .. concat(out, "|") .. "|"
end

local function put(key, value)
  if value == nil then
    dict:delete(key)
    return
  end
  local ok, err = dict:safe_set(key, value)
  if not ok then
    ngx.log(ngx.ERR, "edge bans: ", key, ": ", err)
  end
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
  if dict:get(k) or #bin == 16 and dict:get(scope .. "|" .. bin:sub(1, 6)) or holds and holds:get(k) then
    ngx.var.shield = "edge:ban"
    return "1"
  end
  local shield = ngx.var.shield
  if holds and shield and shield:sub(-4) == ":ban" and dict:get("cfg|on") and ngx.var.sh_tbot ~= "1" and not excepted(bin) then
    holds:add(k, "h", hold)
    return "1"
  end
  return ""
end

local function sync(d)
  local now = ngx.now()
  local want = {}
  local cache = {}
  local bad = 0
  if type(d.bans) == "table" then
    for k, exp in pairs(d.bans) do
      local dk = dict_key(k, cache)
      if dk then
        want[dk] = tonumber(exp) or 0
      else
        bad = bad + 1
      end
    end
  end
  conv = cache
  if bad > 0 then
    ngx.log(ngx.ERR, "edge bans: ", bad, " malformed keys")
  end
  put("cfg|on", d.on and true or nil)
  put("cfg|keep", cjson.encode(type(d.keep) == "table" and d.keep or {}))
  put("cfg|cc", joined(d.cc, "^%u%u$"))
  put("cfg|asn", joined(d.asn, "^%d+$"))
  local stale = last
  if not swept then
    stale = {}
    for _, k in ipairs(dict:get_keys(0)) do
      stale[k] = true
    end
    swept = true
  end
  for k in pairs(stale) do
    if not want[k] and dict:get(k) == "b" then
      dict:delete(k)
    end
  end
  if type(d.clear) == "table" then
    for _, k in ipairs(d.clear) do
      local dk = dict_key(k)
      if dk and not want[dk] then
        dict:delete(dk)
        if holds then
          holds:delete(dk)
        end
      end
    end
  end
  local seen = {}
  local full = 0
  for k, exp in pairs(want) do
    local ttl = exp - now
    if ttl > 0 then
      if last[k] == exp and dict:get(k) == "b" or dict:safe_set(k, "b", ttl) then
        seen[k] = exp
      else
        full = full + 1
      end
    end
  end
  last = seen
  if full > 0 and full ~= last_full then
    ngx.log(ngx.ERR, "edge bans: ", full, " entries do not fit")
  end
  last_full = full
  return full == 0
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
  if not sync(d) then
    raw = nil
  end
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
