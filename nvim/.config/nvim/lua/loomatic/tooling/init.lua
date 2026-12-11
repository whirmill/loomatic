local M = {}

local function executable_available(executable)
  if vim.fn.executable(executable) == 1 then
    return true
  end
  local mason_bin = vim.fs.joinpath(vim.fn.stdpath 'data', 'mason', 'bin', executable)
  return vim.uv.fs_stat(mason_bin) ~= nil or vim.uv.fs_stat(mason_bin .. '.cmd') ~= nil or vim.uv.fs_stat(mason_bin .. '.exe') ~= nil
end

-- Whether Mason provides a package for the server: the defaults only.
function M.is_default(name)
  return require('loomatic.config').mason.servers[name] ~= nil
end

-- The servers to enable: every one whose executable is available, and every default one Mason is about
-- to install. An opt-in server without its executable stays off.
function M.enabled_servers()
  local enabled = {}
  for name, server in pairs(require('loomatic.config').servers) do
    if executable_available(server.executable) or M.is_default(name) then
      enabled[name] = server
    end
  end
  return enabled
end

-- The opt-in servers (no Mason package) that are installed, and those that are not.
function M.opt_in_servers()
  local present, absent = {}, {}
  for name, server in pairs(require('loomatic.config').servers) do
    if not M.is_default(name) then
      local list = executable_available(server.executable) and present or absent
      list[#list + 1] = name
    end
  end
  table.sort(present)
  table.sort(absent)
  return present, absent
end

function M.missing_servers()
  local servers = {}
  for name, server in pairs(require('loomatic.config').servers) do
    if M.is_default(name) and not executable_available(server.executable) then
      servers[#servers + 1] = name
    end
  end
  table.sort(servers)
  return servers
end

function M.missing_packages()
  local packages = {}
  local config = require 'loomatic.config'

  for _, name in ipairs(M.missing_servers()) do
    packages[#packages + 1] = config.mason.servers[name]
  end

  for executable, package in pairs(config.mason.tools) do
    if not executable_available(executable) then
      packages[#packages + 1] = package
    end
  end

  table.sort(packages)
  return packages
end

function M.sync()
  require('lazy').load { plugins = { 'mason.nvim', 'mason-tool-installer.nvim' } }

  local missing = M.missing_packages()
  if #missing == 0 then
    return true
  end

  require('mason-tool-installer').setup { ensure_installed = missing }
  local ok, err = pcall(vim.cmd, 'MasonToolsInstallSync')
  if not ok then
    error('Mason tool synchronization failed: ' .. tostring(err))
  end

  local unavailable = M.missing_packages()

  if #unavailable > 0 then
    error('Mason finished without exposing: ' .. table.concat(unavailable, ', '))
  end

  return true
end

return M
