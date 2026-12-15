local M = {}

function M.setup()
  vim.g.mapleader = ' '
  vim.g.maplocalleader = ' '
  vim.g.have_nerd_font = true

  require('loomatic.core.options').setup()
  require('loomatic.core.diagnostics').setup()
  require('loomatic.core.keymaps').setup()
  require('loomatic.core.autocmds').setup()
  require('loomatic.ide').setup()

  require('lazy').setup({ { import = 'loomatic.plugins' } }, {
    change_detection = { notify = false },
    rocks = { enabled = false },
    ui = {
      border = 'rounded',
      icons = vim.g.have_nerd_font and {} or {
        cmd = '⌘',
        config = '⚙',
        event = '◉',
        ft = '▣',
        keys = '⌨',
        plugin = '◈',
        runtime = '◆',
        source = '◇',
        start = '▶',
        task = '✓',
        lazy = '○ ',
      },
    },
  })
end

return M
