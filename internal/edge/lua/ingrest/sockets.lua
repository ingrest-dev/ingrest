local ffi = require("ffi")
local C = ffi.C

for _, decl in ipairs({
    "typedef struct ingrest_dir ingrest_dir;",
    "struct ingrest_dirent { uint64_t ino; int64_t off; unsigned short reclen; unsigned char type; char name[256]; };",
    "struct ingrest_sockaddr_un { unsigned short family; char path[108]; };",
    "ingrest_dir *opendir(const char *name);",
    "struct ingrest_dirent *readdir(ingrest_dir *dir);",
    "int closedir(ingrest_dir *dir);",
    "int socket(int domain, int type, int protocol);",
    "int connect(int fd, const void *addr, unsigned int len);",
    "int close(int fd);",
}) do
    pcall(ffi.cdef, decl)
end

local AF_UNIX = 1
local SOCK_STREAM_NONBLOCK_CLOEXEC = 1 + 0x800 + 0x80000
local ECONNREFUSED = 111

local M = {}

local function stale(path)
    if #path >= 108 then
        return false
    end
    local fd = C.socket(AF_UNIX, SOCK_STREAM_NONBLOCK_CLOEXEC, 0)
    if fd < 0 then
        return false
    end
    local addr = ffi.new("struct ingrest_sockaddr_un")
    addr.family = AF_UNIX
    ffi.copy(addr.path, path)
    local rc = C.connect(fd, ffi.cast("void *", addr), ffi.sizeof(addr))
    local errno = ffi.errno()
    C.close(fd)
    return rc ~= 0 and errno == ECONNREFUSED
end

local function socks(dir)
    local out = {}
    local d = C.opendir(dir)
    if d == nil then
        return out
    end
    while true do
        local e = C.readdir(d)
        if e == nil then
            break
        end
        local name = ffi.string(e.name)
        if name:sub(-5) == ".sock" then
            out[#out + 1] = dir .. "/" .. name
        end
    end
    C.closedir(d)
    return out
end

local function clean(dirs)
    for _, dir in ipairs(dirs) do
        for _, path in ipairs(socks(dir)) do
            if stale(path) then
                local ok, err = os.remove(path)
                if not ok then
                    ngx.log(ngx.WARN, "remove stale socket: ", err)
                end
            end
        end
    end
end

function M.clean(...)
    local ok, err = pcall(clean, {...})
    if not ok then
        ngx.log(ngx.WARN, "stale sockets: ", err)
    end
end

return M
