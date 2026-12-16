local sha256 = require("resty.sha256")
local random = require("resty.random")
local cjson = require("cjson.safe")
local bit = require("bit")
local stubs = require("ingrest.stubs")

local ngx = ngx
local byte = string.byte
local char = string.char
local concat = table.concat
local tonumber = tonumber
local tostring = tostring

local COOKIE = "ingrest_pow"
local SECURE_COOKIE = "__Host-ingrest_pow"
local WINDOW = 300

local _M = {}

local function digest(s)
  local h = sha256:new()
  h:update(s)
  return h:final()
end

local pads = {}

local function keypads(key)
  local p = pads[key]
  if p then
    return p
  end
  if #key > 64 then
    key = digest(key)
  end
  local ipad, opad = {}, {}
  for i = 1, 64 do
    local b = byte(key, i) or 0
    ipad[i] = char(bit.bxor(b, 0x36))
    opad[i] = char(bit.bxor(b, 0x5c))
  end
  p = { concat(ipad), concat(opad) }
  pads[key] = p
  return p
end

local function b64url(s)
  return (ngx.encode_base64(s, true):gsub("[+/]", { ["+"] = "-", ["/"] = "_" }))
end

local function sign(data)
  local p = keypads(ngx.var.sh_pow_key or "")
  return b64url(digest(p[2] .. digest(p[1] .. data)))
end

local function bits()
  return tonumber(ngx.var.sh_pow_bits) or 16
end

local function zeros(raw)
  local n = 0
  for i = 1, #raw do
    local v = byte(raw, i)
    if v ~= 0 then
      while v < 128 do
        n = n + 1
        v = v * 2
      end
      return n
    end
    n = n + 8
  end
  return n
end

local function stack()
  return ngx.var.sh_tls_lib or ""
end

local function valid(c)
  if not c then
    return false
  end
  local exp, mac = c:match("^(%d+)%.([%w_-]+)$")
  if not exp or tonumber(exp) <= ngx.time() then
    return false
  end
  return sign("f|" .. ngx.var.remote_addr .. "|" .. stack() .. "|" .. exp) == mac
end

function _M.pass()
  local name = ngx.var.scheme == "https" and SECURE_COOKIE or COOKIE
  return valid(ngx.var["cookie_" .. name])
end

local function manifest()
  if ngx.var.sh_manifest ~= "1" or ngx.var.request_method ~= "GET" or ngx.var.http_sec_fetch_dest ~= "manifest" then
    return false
  end
  local f = io.open(ngx.var.request_filename, "rb")
  if not f then
    return false
  end
  local ok = f:read(0) ~= nil
  f:close()
  return ok
end

function _M.need()
  if ngx.var.sh_challenge ~= "1" or _M.pass() or manifest() then
    return "0"
  end
  return "1"
end

function _M.verify()
  local sol = ngx.var.http_x_ingrest_pow or ""
  local ts, rnd, mac, n = sol:match("^([^.]*)%.([^.]*)%.([^.]*)%.([^.]*)$")
  if ngx.req.get_method() ~= "POST" or not ts or #n > 12 then
    return ngx.exit(400)
  end
  local t = ngx.time()
  local tn = tonumber(ts)
  local b = bits()
  local lib = stack()
  if not tn or tn > t or t - tn > WINDOW or sign("c|" .. ngx.var.remote_addr .. "|" .. lib .. "|" .. ts .. "|" .. rnd .. "|" .. b) ~= mac then
    return ngx.exit(403)
  end
  if zeros(digest(sol)) < b then
    return ngx.exit(403)
  end
  local ttl = tonumber(ngx.var.sh_pow_ttl) or 86400
  local exp = tostring(t + ttl)
  local secure = ngx.var.scheme == "https"
  local set = (secure and SECURE_COOKIE or COOKIE) .. "=" .. exp .. "." .. sign("f|" .. ngx.var.remote_addr .. "|" .. lib .. "|" .. exp) .. "; Path=/; Max-Age=" .. ttl .. "; HttpOnly; SameSite=Lax"
  if secure then
    set = set .. "; Secure"
  end
  ngx.header["Set-Cookie"] = set
  ngx.header["Cache-Control"] = "no-store"
  return ngx.exit(204)
end

local SOLVER = 'var K=[],H=[];(function(){var n=2,c=0;function f(x){return(x-Math.floor(x))*4294967296|0}while(c<64){var p=1;for(var d=2;d*d<=n;d++)if(n%d==0){p=0;break}if(p){if(c<8)H[c]=f(Math.pow(n,1/2));K[c]=f(Math.pow(n,1/3));c++}n++}})();'
  .. 'function h0(s){var l=s.length,m=[],i,j,nw=(((l+8)>>6)+1)*16;for(i=0;i<nw;i++)m[i]=0;for(i=0;i<l;i++)m[i>>2]|=s.charCodeAt(i)<<((3-(i&3))*8);m[l>>2]|=128<<((3-(l&3))*8);m[nw-1]=l*8;'
  .. 'var h=H.slice(),w=[];for(j=0;j<nw;j+=16){var a=h[0],b=h[1],c=h[2],d=h[3],e=h[4],f=h[5],g=h[6],k=h[7];for(i=0;i<64;i++){if(i<16)w[i]=m[j+i];else{var x=w[i-15],y=w[i-2];'
  .. 'w[i]=(((x>>>7|x<<25)^(x>>>18|x<<14)^(x>>>3))+w[i-16]+((y>>>17|y<<15)^(y>>>19|y<<13)^(y>>>10))+w[i-7])|0}'
  .. 'var t1=(k+((e>>>6|e<<26)^(e>>>11|e<<21)^(e>>>25|e<<7))+((e&f)^(~e&g))+K[i]+w[i])|0,t2=(((a>>>2|a<<30)^(a>>>13|a<<19)^(a>>>22|a<<10))+((a&b)^(a&c)^(b&c)))|0;'
  .. 'k=g;g=f;f=e;e=(d+t1)|0;d=c;c=b;b=a;a=(t1+t2)|0}h[0]=(h[0]+a)|0;h[1]=(h[1]+b)|0;h[2]=(h[2]+c)|0;h[3]=(h[3]+d)|0;h[4]=(h[4]+e)|0;h[5]=(h[5]+f)|0;h[6]=(h[6]+g)|0;h[7]=(h[7]+k)|0}return h[0]}'
  .. 'function z(v){return v===0?32:Math.clz32(v)}'
  .. 'var n=0;function run(){for(var i=0;i<20000;i++,n++){if(z(h0(C+"."+n))>=B){send();return}}setTimeout(run,0)}'
  .. 'function send(){fetch("/.ingrest/pow",{method:"POST",headers:{"X-Ingrest-Pow":C+"."+n},credentials:"same-origin"}).then(function(r){if(r.status===204)location.reload();else fail()},fail)}'
  .. 'function fail(){document.getElementById("m").textContent=F}run();'

local ESC = { ["&"] = "&amp;", ["<"] = "&lt;", [">"] = "&gt;", ['"'] = "&quot;" }

local function esc(s)
  return (s:gsub('[&<>"]', ESC))
end

local function json(s)
  return (cjson.encode(s):gsub("<", "\\u003c"))
end

function _M.challenge()
  local t = stubs.pow()
  local b = bits()
  local ts = tostring(ngx.time())
  local rnd = b64url(random.bytes(12)):sub(1, 16)
  local c = ts .. "." .. rnd .. "." .. sign("c|" .. ngx.var.remote_addr .. "|" .. stack() .. "|" .. ts .. "|" .. rnd .. "|" .. b)
  local nonce = b64url(random.bytes(16))
  local html = '<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex">'
    .. "<title>" .. esc(t.title) .. "</title><style nonce=\"" .. nonce .. "\">:root{color-scheme:light dark;--bg:#fff;--fg:#0a0a0a;--muted:#737373;--faint:#a3a3a3}"
    .. "@media(prefers-color-scheme:dark){:root{--bg:#0a0a0a;--fg:#fafafa;--muted:#a1a1a1;--faint:#525252}}"
    .. 'body{margin:0;min-height:100vh;display:flex;flex-direction:column;background:var(--bg);color:var(--fg);font:15px/1.55 system-ui,-apple-system,"Segoe UI",sans-serif}'
    .. "main{flex:1;display:flex;flex-direction:column;justify-content:center;max-width:460px;width:100%;margin:0 auto;padding:32px 24px;box-sizing:border-box}"
    .. ".s{width:22px;height:22px;margin-bottom:16px;border:2px solid var(--faint);border-top-color:transparent;border-radius:50%;animation:r 1s linear infinite}@keyframes r{to{transform:rotate(360deg)}}"
    .. ".c{display:inline-flex;align-items:center;gap:8px;font:12px/1 ui-monospace,SFMono-Regular,Menlo,monospace;color:var(--muted);margin-bottom:16px}.c i{width:8px;height:8px;border-radius:50%;background:#fe9a00}"
    .. "h1{font-size:22px;line-height:1.3;margin:0 0 8px;font-weight:600}p{margin:0;color:var(--muted);white-space:pre-line}</style></head>"
    .. '<body><main><div class="s"></div><div class="c"><i></i>Shield</div><h1>' .. esc(t.title) .. '</h1><p id="m">' .. esc(t.wait) .. "</p>"
    .. "<noscript><p>" .. esc(t.js) .. "</p></noscript></main><script nonce=\"" .. nonce .. "\">var C=" .. json(c) .. ",B=" .. b .. ",F=" .. json(t.fail) .. ";" .. SOLVER .. "</script></body></html>"
  ngx.status = 403
  ngx.header["Content-Type"] = "text/html; charset=utf-8"
  ngx.header["Cache-Control"] = "no-store"
  ngx.header["Content-Security-Policy"] = "default-src 'none'; style-src 'nonce-" .. nonce .. "'; script-src 'nonce-" .. nonce .. "'; connect-src 'self'; base-uri 'none'; form-action 'none'"
  ngx.print(html)
  return ngx.exit(ngx.HTTP_OK)
end

return _M
