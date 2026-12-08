local cjson = require("cjson.safe")

local ngx = ngx
local io = io
local ipairs = ipairs
local pairs = pairs
local type = type
local tonumber = tonumber
local byte = string.byte
local format = string.format

local _M = {}

local dict = ngx.shared.ingrest_bans
local hold = 60
local file
local raw

local function hex(s)
  return (s:gsub(".", function(c)
    return format("%02x", byte(c))
  end))
end

function _M.key(scope, bin)
  if #bin == 16 then
    bin = bin:sub(1, 8)
  end
  return scope .. "|" .. hex(bin)
end

function _M.check()
  if not dict then
    return ""
  end
  local scope = ngx.var.ingrest_ban_scope
  local bin = ngx.var.binary_remote_addr
  if not scope or scope == "" or not bin then
    return ""
  end
  local k = _M.key(scope, bin)
  if dict:get(k) then
    ngx.var.shield = "edge:ban"
    return "1"
  end
  local shield = ngx.var.shield
  if shield and shield:sub(-4) == ":ban" and dict:get("cfg|on") then
    dict:safe_add(k, "h", hold)
    return "1"
  end
  return ""
end

local function sync(d)
  local now = ngx.now()
  local bans = type(d.bans) == "table" and d.bans or {}
  if d.on then
    dict:set("cfg|on", true)
  else
    dict:delete("cfg|on")
  end
  for _, k in ipairs(dict:get_keys(0)) do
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
  local full = 0
  for k, exp in pairs(bans) do
    local ttl = (tonumber(exp) or 0) - now
    if type(k) == "string" and ttl > 0 and not dict:safe_set(k, "b", ttl) then
      full = full + 1
    end
  end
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
