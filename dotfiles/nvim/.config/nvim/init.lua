local minimum = { 0, 12, 0 }
if vim.version.lt(vim.version(), minimum) then
  error(('loomatic.nvim requires Neovim %d.%d.%d or newer'):format(unpack(minimum)))
end

local lazypath = vim.fs.joinpath(vim.fn.stdpath 'data', 'lazy', 'lazy.nvim')
if not vim.uv.fs_stat(lazypath) then
  local output = vim.fn.system {
    'git',
    'clone',
    '--filter=blob:none',
    '--branch=stable',
    'https://github.com/folke/lazy.nvim.git',
    lazypath,
  }
  if vim.v.shell_error ~= 0 then
    error('Unable to install lazy.nvim:\n' .. output)
  end
end
vim.opt.runtimepath:prepend(lazypath)

require('loomatic').setup()
