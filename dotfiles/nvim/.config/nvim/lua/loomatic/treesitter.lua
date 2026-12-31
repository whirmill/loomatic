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
  return vim.fs.joinpath(vim.fn.stdpath 'data', 'nvim-treesitter-upstream')
end

-- The file nvim-treesitter's install writes for a parser: <install_dir>/parser/<language>.so on every platform.
local function parser_file(language)
  return vim.fs.joinpath(install_dir(), 'parser', language .. '.so')
end

-- The parsers and queries the archived fork left in its own install directory (#665). They keep working together, but
-- upstream cannot take the directory over: its installs fail on the fork's copied query directories (EEXIST), its
-- :TSUpdate on the revision files the fork did not write, and its queries do not fit the older parsers. So upstream
-- installs beside it, and the fork's directory is read only while upstream's has no parser yet: a configuration-only
-- sync keeps highlighting until setup-nvim.
local function use_fork_parsers_until_the_first_install()
  local fork = vim.fs.joinpath(vim.fn.stdpath 'data', 'nvim-treesitter')
  if vim.uv.fs_stat(fork) and #vim.fn.glob(vim.fs.joinpath(install_dir(), 'parser', '*.so'), true, true) == 0 then
    vim.opt.runtimepath:prepend(fork)
  end
end

function M.missing()
  return vim.tbl_filter(function(parser)
    return not parser_installed(parser)
  end, require('loomatic.config').parsers)
end

function M.sync()
  require('lazy').load { plugins = { 'nvim-treesitter-upstream' } }
  local config = require 'loomatic.config'
  local targets = vim.list_extend(vim.deepcopy(config.parsers), config.treesitter_queries)
  local task = require('nvim-treesitter').install(targets, { force = true })
  local ok, result = pcall(function()
    return task:wait(300000)
  end)
  if not ok or result == false then
    error('Treesitter synchronization failed: ' .. tostring(result))
  end
  -- The installs' own files, not a runtime lookup: a parser elsewhere on 'runtimepath' (an older
  -- ~/.local/share/nvim/site/parser) is no proof that this install produced it.
  local missing = vim.tbl_filter(function(parser)
    return vim.uv.fs_stat(parser_file(parser)) == nil
  end, config.parsers)
  if #missing > 0 then
    error('Treesitter synchronization left parsers missing: ' .. table.concat(missing, ', '))
  end
  missing = M.missing()
  if #missing > 0 then
    error(('Treesitter synchronization installed parsers the runtime path does not find (%s): %s'):format(install_dir(), table.concat(missing, ', ')))
  end
  return true
end

-- Whether the plugin's own setup has run in this session: each run prepends to 'runtimepath' again.
local plugin_ready = false

-- nvim-treesitter's own part: the installs and the indentation. Nothing to do while the plugin is not installed; any
-- other failure to load it is reported.
local function setup_plugin()
  local ok, plugin = pcall(require, 'nvim-treesitter')
  if ok then
    plugin.setup { install_dir = install_dir() }
    plugin_ready = true
  elseif not tostring(plugin):find("module 'nvim-treesitter' not found", 1, true) then
    vim.notify_once('nvim-treesitter failed to load: ' .. tostring(plugin), vim.log.levels.ERROR)
  end
end

-- Highlighting, which is Neovim's own: it works with the parsers already there when the plugin is not. Running it again
-- changes nothing.
local function setup_core()
  -- Neovim caches 'runtimepath''s search directories and drops an entry that does not exist, until the option
  -- changes again: an install directory created later (by the first install) stays invisible to
  -- nvim_get_runtime_file and the parser loader for the rest of the session (#391). Create it first; a read-only data
  -- directory only costs the installs (sync reports them), never the setup of the parsers already there.
  pcall(vim.fn.mkdir, install_dir(), 'p')
  use_fork_parsers_until_the_first_install()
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
          vim.notify_once(
            ('Treesitter parser %q is missing; run :TSInstall %s, or installer/sync setup-nvim from the Loomatic checkout'):format(language, language),
            vim.log.levels.WARN
          )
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
      if plugin_ready and config.indent_parsers[language] then
        vim.bo[event.buf].indentexpr = "v:lua.require'loomatic.treesitter'.indentexpr()"
      end
    end,
  })
end

-- Called by the plugin's config callback and after lazy.nvim's setup; the plugin may also arrive later in the session.
function M.setup()
  setup_core()
  if not plugin_ready then
    setup_plugin()
  end
end

function M.indentexpr()
  return require('nvim-treesitter').indentexpr()
end

return M
