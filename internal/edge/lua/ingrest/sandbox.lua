os.execute = nil
io.popen = nil

local M = {}

local attr = "/proc/self/attr/apparmor/current"

function M.confine()
    local f = io.open(attr, "r")
    if not f then
        return
    end
    local label = f:read("*l") or ""
    f:close()
    if not label:find("^ingrest%-edge ") then
        return
    end
    f = io.open(attr, "w")
    local ok, err = false, "cannot open " .. attr
    if f then
        ok, err = f:write("stack ingrest-edge-worker")
        local closed, cerr = f:close()
        ok, err = ok and closed, err or cerr
    end
    if not ok then
        ngx.log(ngx.ERR, "worker AppArmor profile: ", err)
    end
end

return M
