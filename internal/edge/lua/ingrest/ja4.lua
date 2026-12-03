local ch = require("ngx.ssl.clienthello")
local ssl = require("ngx.ssl")
local sha256 = require("resty.sha256")
local str = require("resty.string")
local lrucache = require("resty.lrucache")
local ffi = require("ffi")

ffi.cdef[[unsigned int SSL_client_hello_get0_legacy_version(void *s);]]

local byte, sub, fmt = string.byte, string.sub, string.format
local concat, sort, min = table.concat, table.sort, math.min
local band, rshift = bit.band, bit.rshift

local _M = {}

local cache = lrucache.new(512)

local codes = { [0x0304] = "13", [0x0303] = "12", [0x0302] = "11", [0x0301] = "10", [0x0300] = "s3", [0x0002] = "s2" }
local named = { ["TLSv1.3"] = 0x0304, ["TLSv1.2"] = 0x0303, ["TLSv1.1"] = 0x0302, ["TLSv1"] = 0x0301, ["SSLv3"] = 0x0300, ["SSLv2"] = 0x0002 }

local function grease(v)
  return band(v, 0x0f0f) == 0x0a0a and band(v, 0xff) == rshift(v, 8)
end

local function hash(s)
  if s == "" then
    return "000000000000"
  end
  local h = sha256:new()
  h:update(s)
  return sub(str.to_hex(h:final()), 1, 12)
end

local function hex4(list)
  local out = {}
  for i = 1, #list do
    out[i] = fmt("%04x", list[i])
  end
  return out
end

local function sigalgs(raw)
  local out = {}
  if not raw then
    return out
  end
  for i = 3, #raw - 1, 2 do
    local v = byte(raw, i) * 256 + byte(raw, i + 1)
    if not grease(v) then
      out[#out + 1] = fmt("%04x", v)
    end
  end
  return out
end

local function alpn(raw)
  if not raw or #raw < 4 then
    return "00"
  end
  local p = sub(raw, 4, 3 + byte(raw, 3))
  if p == "" then
    return "00"
  end
  local a, z = sub(p, 1, 1), sub(p, -1)
  if a:match("^%w$") and z:match("^%w$") then
    return a .. z
  end
  return sub(fmt("%02x", byte(a)), 1, 1) .. sub(fmt("%02x", byte(z)), 2, 2)
end

local function version()
  local best = 0
  for _, v in ipairs(ch.get_supported_versions() or {}) do
    local n = named[v]
    if n and n > best then
      best = n
    end
  end
  if best == 0 then
    local p = ssl.get_req_ssl_pointer()
    if p then
      best = tonumber(ffi.C.SSL_client_hello_get0_legacy_version(p))
    end
  end
  return codes[best] or "00"
end

local function compute()
  local ciphers, exts = {}, {}
  for _, c in ipairs(ch.get_client_hello_ciphers() or {}) do
    if not grease(c) then
      ciphers[#ciphers + 1] = c
    end
  end
  for _, e in ipairs(ch.get_client_hello_ext_present() or {}) do
    if not grease(e) then
      exts[#exts + 1] = e
    end
  end
  sort(ciphers)
  sort(exts)
  local sig = ch.get_client_hello_ext(13) or ""
  local proto = alpn(ch.get_client_hello_ext(16))
  local ver = version()
  local key = concat(ciphers, ",") .. "|" .. concat(exts, ",") .. "|" .. proto .. "|" .. ver .. "|" .. sig
  local fp = cache:get(key)
  if fp then
    return fp
  end
  local quic, sni, rest = false, "i", {}
  for _, e in ipairs(exts) do
    if e == 57 then
      quic = true
    end
    if e == 0 then
      sni = "d"
    elseif e ~= 16 then
      rest[#rest + 1] = e
    end
  end
  local tail = concat(hex4(rest), ",")
  local sa = sigalgs(sig)
  if #sa > 0 then
    tail = tail .. "_" .. concat(sa, ",")
  end
  fp = fmt("%s%s%s%02d%02d%s_%s_%s", quic and "q" or "t", ver, sni, min(#ciphers, 99), min(#exts, 99), proto,
    hash(concat(hex4(ciphers), ",")), hash(tail))
  cache:set(key, fp)
  return fp
end

function _M.hello()
  local ok, fp = pcall(compute)
  if ok then
    ngx.ctx.ja4 = fp
  else
    ngx.log(ngx.INFO, "ja4: ", fp)
  end
end

function _M.request()
  local fp = ngx.ctx.ja4
  if not fp then
    return ""
  end
  local v = ngx.var
  local addr = v.remote_addr
  if v.realip_remote_addr ~= addr and v.proxy_protocol_addr ~= addr then
    return ""
  end
  return fp
end

return _M
