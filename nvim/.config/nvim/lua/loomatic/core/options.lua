local M = {}

function M.setup()
  local opt = vim.opt

  opt.number = true
  opt.mouse = 'nvi'
  opt.showmode = false
  opt.breakindent = true
  opt.undofile = true
  opt.ignorecase = true
  opt.smartcase = true
  opt.signcolumn = 'yes'
  opt.updatetime = 250
  opt.timeoutlen = 300
  opt.splitright = true
  opt.splitbelow = true
  opt.list = true
  opt.listchars = { tab = '» ', trail = '·', nbsp = '␣' }
  opt.inccommand = 'split'
  opt.cursorline = true
  opt.scrolloff = 10
  opt.cmdheight = 0
  opt.confirm = true
  opt.completeopt = { 'menu', 'menuone', 'noselect' }

  vim.filetype.add(require('loomatic.config').filetypes)
end

return M
