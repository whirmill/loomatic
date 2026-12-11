local M = {}

local function executable_available(executable)
  if vim.fn.executable(executable) == 1 then
    return true
  end
  local mason_bin = vim.fs.joinpath(vim.fn.stdpath 'data', 'mason', 'bin', executable)
  return vim.uv.fs_stat(mason_bin) ~= nil or vim.uv.fs_stat(mason_bin .. '.cmd') ~= nil or vim.uv.fs_stat(mason_bin .. '.exe') ~= nil
end

function M.enabled_servers()
  return require('loomatic.config').servers
end

function M.missing_servers()
  local servers = {}
  for name, server in pairs(M.enabled_servers()) do
    if not executable_available(server.executable) then
      servers[#servers + 1] = name
    end
  end
  table.sort(servers)
  return servers
end

function M.missing_packages()
  local packages = {}
  local config = require 'loomatic.config'

  for name, server in pairs(config.servers) do
    if not executable_available(server.executable) then
      packages[#packages + 1] = assert(config.mason.servers[name], 'Missing Mason mapping for ' .. name)
    end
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
