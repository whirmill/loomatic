local M = {}

local function parser_installed(language)
  for _, suffix in ipairs { '.so', '.dylib', '.dll' } do
    if #vim.api.nvim_get_runtime_file('parser/' .. language .. suffix, false) > 0 then
      return true
    end
  end
  return false
end

local function install_dir()
  return vim.fs.joinpath(vim.fn.stdpath 'data', 'nvim-treesitter')
end

function M.missing()
  return vim.tbl_filter(function(parser)
    return not parser_installed(parser)
  end, require('loomatic.config').parsers)
end

function M.sync()
  require('lazy').load { plugins = { 'nvim-treesitter' } }
  local config = require 'loomatic.config'
  local targets = vim.list_extend(vim.deepcopy(config.parsers), config.treesitter_queries)
  local task = require('nvim-treesitter').install(targets, { force = true })
  local ok, result = pcall(function()
    return task:wait(300000)
  end)
  if not ok or result == false then
    error('Treesitter synchronization failed: ' .. tostring(result))
  end
  local missing = M.missing()
  if #missing > 0 then
    error('Treesitter synchronization left parsers missing: ' .. table.concat(missing, ', '))
  end
  return true
end

function M.setup()
  require('nvim-treesitter').setup { install_dir = install_dir() }
  vim.treesitter.language.register('bash', { 'sh', 'bash', 'zsh' })
  vim.treesitter.language.register('vimdoc', 'help')

  local config = require 'loomatic.config'
  vim.api.nvim_create_autocmd('FileType', {
    group = vim.api.nvim_create_augroup('loomatic-treesitter', { clear = true }),
    pattern = vim.tbl_keys(config.parser_for_filetype),
    callback = function(event)
      local language = config.parser_for_filetype[vim.bo[event.buf].filetype]
      if not parser_installed(language) then
        vim.schedule(function()
          vim.notify_once(('Treesitter parser %q is missing; run :TSInstall %s, or installer/sync setup-nvim from the Loomatic checkout'):format(language, language), vim.log.levels.WARN)
        end)
        return
      end

      local ok, err = pcall(vim.treesitter.start, event.buf, language)
      if not ok then
        vim.schedule(function()
          vim.notify(('Treesitter failed for %s: %s'):format(language, err), vim.log.levels.WARN)
        end)
        return
      end
      if config.indent_parsers[language] then
        vim.bo[event.buf].indentexpr = "v:lua.require'loomatic.treesitter'.indentexpr()"
      end
    end,
  })
end

function M.indentexpr()
  return require('nvim-treesitter').indentexpr()
end

return M
