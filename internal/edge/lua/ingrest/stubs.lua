local cjson = require("cjson.safe")

local ngx = ngx
local concat = table.concat
local find = string.find
local sub = string.sub
local type = type
local pairs = pairs
local ipairs = ipairs
local tonumber = tonumber
local error = error
local open = io.open

local VARS = { request_id = true, time_iso8601 = true }
local TYPE = "text/html; charset=utf-8"

local pages = {}
local powtexts = {}
local default = "en"
local buf = {}

local _M = {}

local function read(path)
  local f, err = open(path, "rb")
  if not f then
    error("stubs: " .. err)
  end
  local data = f:read("*a")
  f:close()
  if not data then
    error("stubs: cannot read " .. path)
  end
  return data
end

local function decode(path)
  local v = cjson.decode(read(path))
  if type(v) ~= "table" then
    error("stubs: broken file " .. path)
  end
  return v
end

local function split(text)
  local parts, n, from, pos = {}, 0, 1, 1
  while true do
    local s, e, name = find(text, "%$([%w_]+)", pos)
    if not s then
      break
    end
    if VARS[name] then
      parts[n + 1] = sub(text, from, s - 1)
      parts[n + 2] = name
      n = n + 2
      from = e + 1
    end
    pos = e + 1
  end
  if n == 0 then
    return text
  end
  parts[n + 1] = sub(text, from)
  return parts
end

local function fill(page)
  if type(page) == "string" then
    return page
  end
  local var = ngx.var
  local n = #page
  for i = 1, n do
    if i % 2 == 0 then
      buf[i] = var[page[i]] or ""
    else
      buf[i] = page[i]
    end
  end
  return concat(buf, "", 1, n)
end

function _M.load(dir)
  local manifest = decode(dir .. "/manifest.json")
  local nested = manifest.layout == 2
  local statuses = manifest.statuses or manifest.pages or {}
  local locales = manifest.locales or manifest.langs or {}
  local loaded, texts = {}, {}
  for status, langs in pairs(statuses) do
    local set = {}
    for lang, csp in pairs(langs) do
      local path = nested and (dir .. "/" .. lang .. "/" .. status .. ".html") or (dir .. "/pages/" .. status .. "." .. lang .. ".html")
      set[lang] = { body = split(read(path)), csp = csp ~= "" and csp or nil }
    end
    loaded[tonumber(status)] = set
  end
  for _, lang in ipairs(locales) do
    local t = decode(nested and (dir .. "/" .. lang .. "/pow.json") or (dir .. "/pow." .. lang .. ".json"))
    texts[lang] = { title = split(t.title), wait = split(t.text), fail = split(t.fail), js = split(t.js) }
  end
  pages, powtexts, default = loaded, texts, manifest.default
end

function _M.serve(status)
  local set = pages[status]
  local page = set and (set[ngx.var.ingrest_lang] or set[default])
  if not page then
    return ngx.exit(status)
  end
  local method = ngx.req.get_method()
  if method ~= "GET" and method ~= "HEAD" then
    ngx.req.discard_body()
  end
  local body = fill(page.body)
  local h = ngx.header
  ngx.status = status
  h["Content-Type"] = TYPE
  h["Content-Length"] = #body
  h["Vary"] = "Accept-Language"
  if page.csp then
    h["Content-Security-Policy"] = page.csp
  end
  ngx.print(body)
  return ngx.exit(ngx.HTTP_OK)
end

function _M.pow()
  local t = powtexts[ngx.var.ingrest_lang] or powtexts[default]
  if not t then
    return { title = "", wait = "", fail = "", js = "" }
  end
  return { title = fill(t.title), wait = fill(t.wait), fail = fill(t.fail), js = fill(t.js) }
end

return _M
