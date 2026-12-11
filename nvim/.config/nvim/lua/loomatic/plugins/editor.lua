local function telescope(method, opts)
  return function()
    require('telescope.builtin')[method](opts or {})
  end
end

return {
  {
    'dmtrKovalenko/fff.nvim',
    build = function()
      require('fff.download').download_or_build_binary()
    end,
    opts = { debug = { enabled = false, show_scores = false } },
    keys = {
      {
        '<leader>sf',
        function()
          require('fff').find_files()
        end,
        desc = 'Find files',
      },
      {
        '<leader>sg',
        function()
          require('fff').live_grep()
        end,
        desc = 'Live grep',
      },
      {
        '<leader>sG',
        function()
          require('fff').live_grep { grep = { modes = { 'fuzzy', 'plain' } } }
        end,
        desc = 'Fuzzy grep',
      },
      {
        '<leader>sw',
        function()
          require('fff').live_grep { query = vim.fn.expand '<cword>' }
        end,
        desc = 'Search current word',
      },
    },
  },
  {
    'nvim-telescope/telescope.nvim',
    cmd = 'Telescope',
    dependencies = {
      'nvim-lua/plenary.nvim',
      {
        'nvim-telescope/telescope-fzf-native.nvim',
        build = 'make',
        cond = function()
          return vim.fn.executable 'make' == 1
        end,
      },
      'nvim-telescope/telescope-ui-select.nvim',
      { 'nvim-tree/nvim-web-devicons', enabled = vim.g.have_nerd_font },
    },
    keys = {
      { '<leader>sh', telescope 'help_tags', desc = 'Search help' },
      { '<leader>sk', telescope 'keymaps', desc = 'Search keymaps' },
      { '<leader>sc', telescope 'commands', desc = 'Search commands' },
      { '<leader>s:', telescope 'command_history', desc = 'Command history' },
      { '<leader>ss', telescope 'builtin', desc = 'Telescope pickers' },
      { '<leader>sd', telescope 'diagnostics', desc = 'Search diagnostics' },
      { '<leader>sr', telescope 'resume', desc = 'Resume search' },
      { '<leader>s.', telescope 'oldfiles', desc = 'Recent files' },
      { '<leader><leader>', telescope 'buffers', desc = 'Open buffers' },
      {
        '<leader>/',
        function()
          require('telescope.builtin').current_buffer_fuzzy_find(require('telescope.themes').get_dropdown {
            winblend = 10,
            previewer = false,
          })
        end,
        desc = 'Search current buffer',
      },
      { '<leader>s/', telescope('live_grep', { grep_open_files = true, prompt_title = 'Open buffers' }), desc = 'Grep open buffers' },
      { '<leader>sn', telescope('find_files', { cwd = vim.fn.stdpath 'config' }), desc = 'Search Neovim config' },
    },
    config = function()
      require('telescope').setup {
        defaults = {
          mappings = {
            i = {
              ['<C-t>'] = function(...)
                return require('trouble.sources.telescope').open(...)
              end,
            },
            n = {
              ['<C-t>'] = function(...)
                return require('trouble.sources.telescope').open(...)
              end,
            },
          },
        },
        extensions = { ['ui-select'] = require('telescope.themes').get_dropdown() },
      }
      pcall(require('telescope').load_extension, 'fzf')
      pcall(require('telescope').load_extension, 'ui-select')
    end,
  },
  {
    'folke/trouble.nvim',
    cmd = 'Trouble',
    opts = { focus = false, follow = true, auto_preview = false, modes = { symbols = { win = { position = 'right' } } } },
    keys = {
      { '<leader>xx', '<cmd>Trouble diagnostics toggle focus=true win.position=bottom<cr>', desc = 'Diagnostics' },
      { '<leader>xX', '<cmd>Trouble diagnostics toggle filter.buf=0 focus=true win.position=bottom<cr>', desc = 'Buffer diagnostics' },
      { '<leader>xq', '<cmd>Trouble qflist toggle focus=true<cr>', desc = 'Quickfix' },
      { '<leader>xl', '<cmd>Trouble loclist toggle focus=true<cr>', desc = 'Location list' },
      { '<leader>xs', '<cmd>Trouble symbols toggle focus=false win.position=right<cr>', desc = 'Symbols' },
      { '<leader>xr', '<cmd>Trouble lsp toggle focus=false win.position=right<cr>', desc = 'LSP locations' },
    },
  },
  { 'folke/todo-comments.nvim', event = { 'BufReadPost', 'BufNewFile' }, dependencies = 'nvim-lua/plenary.nvim', opts = { signs = false } },
  {
    'cbochs/grapple.nvim',
    event = { 'BufReadPost', 'BufNewFile' },
    cmd = 'Grapple',
    opts = { scope = 'git', icons = vim.g.have_nerd_font, status = true },
    keys = {
      { '<leader>ma', '<cmd>Grapple toggle<cr>', desc = 'Toggle mark' },
      { '<leader>mm', '<cmd>Grapple toggle_tags<cr>', desc = 'Marks menu' },
      { '<leader>mn', '<cmd>Grapple cycle_tags next<cr>', desc = 'Next mark' },
      { '<leader>mp', '<cmd>Grapple cycle_tags prev<cr>', desc = 'Previous mark' },
      { '<leader>m1', '<cmd>Grapple select index=1<cr>', desc = 'Mark 1' },
      { '<leader>m2', '<cmd>Grapple select index=2<cr>', desc = 'Mark 2' },
      { '<leader>m3', '<cmd>Grapple select index=3<cr>', desc = 'Mark 3' },
      { '<leader>m4', '<cmd>Grapple select index=4<cr>', desc = 'Mark 4' },
    },
  },
}
