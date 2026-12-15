local M = {}

local function map(mode, lhs, rhs, desc)
  vim.keymap.set(mode, lhs, rhs, { desc = desc, silent = true })
end

function M.setup()
  vim.api.nvim_create_user_command('Cheatsheet', function()
    vim.cmd.edit(vim.fn.fnameescape(vim.fn.stdpath 'config' .. '/CHEATSHEET.md'))
  end, { desc = 'Open the Loomatic Neovim cheatsheet' })

  map('n', '<Esc>', '<cmd>nohlsearch<cr>', 'Clear search highlight')
  map('t', '<Esc><Esc>', '<C-\\><C-n>', 'Exit terminal mode')

  map('n', '<C-h>', '<C-w>h', 'Focus left window')
  map('n', '<C-j>', '<C-w>j', 'Focus lower window')
  map('n', '<C-k>', '<C-w>k', 'Focus upper window')
  map('n', '<C-l>', '<C-w>l', 'Focus right window')
  map('n', '<leader>wh', '<C-w>h', 'Focus left window')
  map('n', '<leader>wj', '<C-w>j', 'Focus lower window')
  map('n', '<leader>wk', '<C-w>k', 'Focus upper window')
  map('n', '<leader>wl', '<C-w>l', 'Focus right window')
  map('n', '<leader>ws', '<C-w>s', 'Split below')
  map('n', '<leader>wv', '<C-w>v', 'Split right')
  map('n', '<leader>wc', '<C-w>c', 'Close window')
  map('n', '<leader>wo', '<C-w>o', 'Keep only this window')
  map('n', '<leader>w=', '<C-w>=', 'Balance windows')
  map('n', '<leader>wH', '<cmd>vertical resize -5<cr>', 'Shrink window width')
  map('n', '<leader>wL', '<cmd>vertical resize +5<cr>', 'Grow window width')
  map('n', '<leader>wJ', '<cmd>resize +3<cr>', 'Grow window height')
  map('n', '<leader>wK', '<cmd>resize -3<cr>', 'Shrink window height')

  map('n', '<leader>bn', '<cmd>bnext<cr>', 'Next buffer')
  map('n', '<leader>bp', '<cmd>bprevious<cr>', 'Previous buffer')
  map('n', '<leader>bd', '<cmd>bdelete<cr>', 'Close buffer')

  map('n', '<leader>s?', '<cmd>Cheatsheet<cr>', 'Open cheatsheet')

  map('n', '<leader>xd', vim.diagnostic.open_float, 'Diagnostic float')
  map('n', '<leader>xL', '<cmd>lopen<cr>', 'Location list')
  map('n', '<leader>xQ', '<cmd>copen<cr>', 'Quickfix list')
  map('n', '<leader>xc', '<cmd>lclose | cclose<cr>', 'Close list windows')
end

return M
