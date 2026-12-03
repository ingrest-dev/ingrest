local ssl = require("ngx.ssl")
local lrucache = require("resty.lrucache")
local cjson = require("cjson.safe")

local ngx = ngx
local pairs = pairs
local type = type

local dict = ngx.shared.ingrest_certs
local cache = lrucache.new(512)

local _M = {}

function _M.reset()
  dict:flush_all()
  dict:flush_expired()
end

local function load(id, v)
  local cert, err = ssl.parse_pem_cert(dict:get("c|" .. id) or "")
  if not cert then
    return nil, err
  end
  local key
  key, err = ssl.parse_pem_priv_key(dict:get("k|" .. id) or "")
  if not key then
    return nil, err
  end
  local e = { v = v, cert = cert, key = key }
  cache:set(id, e)
  return e
end

function _M.set(id)
  local v = dict:get("v|" .. id)
  if not v then
    return
  end
  local e = cache:get(id)
  local err
  if not e or e.v ~= v then
    e, err = load(id, v)
    if not e then
      ngx.log(ngx.ERR, "certificate ", id, ": ", err)
      return
    end
  end
  local ok
  ok, err = ssl.clear_certs()
  if ok then
    ok, err = ssl.set_cert(e.cert)
  end
  if ok then
    ok, err = ssl.set_priv_key(e.key)
  end
  if not ok then
    ngx.log(ngx.ERR, "certificate ", id, ": ", err)
    return ngx.exit(ngx.ERROR)
  end
end

function _M.push()
  if ngx.req.get_method() ~= "POST" then
    return ngx.exit(405)
  end
  ngx.req.read_body()
  local d = cjson.decode(ngx.req.get_body_data() or "")
  if type(d) ~= "table" then
    return ngx.exit(400)
  end
  for id, c in pairs(d) do
    if type(id) ~= "string" or type(c) ~= "table" or type(c.chain) ~= "string" or type(c.key) ~= "string" then
      return ngx.exit(400)
    end
    local _, err = ssl.parse_pem_cert(c.chain)
    if not err then
      _, err = ssl.parse_pem_priv_key(c.key)
    end
    if err then
      ngx.status = 422
      ngx.say(id, ": ", err)
      return ngx.exit(422)
    end
  end
  for id, c in pairs(d) do
    local ok, err = dict:safe_set("c|" .. id, c.chain)
    if ok then
      ok, err = dict:safe_set("k|" .. id, c.key)
    end
    if ok then
      ok, err = dict:safe_add("v|" .. id, 0)
      if not ok and err == "exists" then
        ok, err = true, nil
      end
    end
    if ok then
      ok, err = dict:incr("v|" .. id, 1)
    end
    if not ok then
      ngx.status = 507
      ngx.say(id, ": ", err)
      return ngx.exit(507)
    end
  end
  return ngx.exit(204)
end

return _M
