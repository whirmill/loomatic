local M = {}

local function version_string(parts)
  return table.concat(parts, '.')
end

function M.check()
  local config = require 'loomatic.config'
  vim.health.start 'loomatic.nvim'

  if not vim.version.lt(vim.version(), config.minimum_nvim) then
    vim.health.ok('Neovim ' .. tostring(vim.version()))
  else
    vim.health.error('Neovim ' .. version_string(config.minimum_nvim) .. '+ is required')
  end

  for _, executable in ipairs { 'git', 'make', 'unzip', 'tar', 'curl', 'rg' } do
    if vim.fn.executable(executable) == 1 then
      vim.health.ok(executable .. ' is executable')
    else
      vim.health.warn(executable .. ' is not executable')
    end
  end

  if vim.fn.executable 'cc' == 1 or vim.fn.executable 'clang' == 1 or vim.fn.executable 'gcc' == 1 then
    vim.health.ok 'a C compiler is executable'
  else
    vim.health.error 'a C compiler (cc, clang, or gcc) is required'
  end

  if vim.fn.executable 'tree-sitter' == 1 then
    local output = vim.fn.system { 'tree-sitter', '--version' }
    local major, minor, patch = output:match '(%d+)%.(%d+)%.(%d+)'
    local actual = { tonumber(major) or 0, tonumber(minor) or 0, tonumber(patch) or 0 }
    if not vim.version.lt(actual, config.minimum_tree_sitter_cli) then
      vim.health.ok('tree-sitter CLI ' .. version_string(actual))
    else
      vim.health.error('tree-sitter CLI ' .. version_string(config.minimum_tree_sitter_cli) .. '+ is required')
    end
  else
    vim.health.error 'tree-sitter CLI is not executable'
  end

  local missing = require('loomatic.treesitter').missing()
  if #missing == 0 then
    vim.health.ok 'All curated Treesitter parsers are installed'
  else
    vim.health.warn('Missing Treesitter parsers: ' .. table.concat(missing, ', '))
  end

  local tools = require('loomatic.tooling').missing_packages()
  if #tools == 0 then
    vim.health.ok 'All configured language tools are available'
  else
    vim.health.warn('Tools not found on PATH: ' .. table.concat(tools, ', '))
  end

  local present, absent = require('loomatic.tooling').opt_in_servers()
  if #present > 0 then
    vim.health.ok('Opt-in language servers enabled: ' .. table.concat(present, ', '))
  end
  if #absent > 0 then
    vim.health.info('Opt-in language servers not installed (bootstrap component lsp-extra): ' .. table.concat(absent, ', '))
  end
end

return M
