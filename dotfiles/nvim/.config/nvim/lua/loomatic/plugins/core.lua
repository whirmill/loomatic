return {
  {
    -- GitHub Dark Default, the palette of Rex's dark theme, so Neovim matches the
    -- other panes (background #0d1117).
    'projekt0n/github-nvim-theme',
    name = 'github-theme',
    lazy = false,
    priority = 1000,
    config = function()
      require('github-theme').setup {}
      vim.cmd.colorscheme 'github_dark_default'
    end,
  },
  {
    'echasnovski/mini.nvim',
    lazy = false,
    config = function()
      require('mini.ai').setup { n_lines = 500 }
      require('mini.surround').setup()
      require('loomatic.statusline').setup()
    end,
  },
  {
    'stevearc/oil.nvim',
    lazy = false,
    dependencies = { { 'nvim-mini/mini.icons', opts = {} } },
    keys = {
      {
        '<leader>e',
        function()
          require('oil').toggle_float(vim.fs.root(0, '.git') or vim.uv.cwd())
        end,
        desc = 'File explorer',
      },
    },
    opts = function()
      return {
        default_file_explorer = true,
        columns = { 'icon' },
        watch_for_changes = true,
        skip_confirm_for_simple_edits = true,
        use_default_keymaps = false,
        keymaps = {
          ['<CR>'] = function()
            require('loomatic.ide').oil_select()
          end,
          ['v'] = { 'actions.select', opts = { vertical = true } },
          ['s'] = { 'actions.select', opts = { horizontal = true } },
          ['t'] = { 'actions.select', opts = { tab = true } },
          ['<C-p>'] = 'actions.preview',
          ['<C-l>'] = 'actions.refresh',
          ['-'] = 'actions.parent',
          ['_'] = {
            desc = 'Project root',
            callback = function()
              require('oil').open(vim.fs.root(0, '.git') or vim.uv.cwd())
            end,
          },
          ['g.'] = 'actions.toggle_hidden',
          ['q'] = 'actions.close',
          ['g?'] = 'actions.show_help',
        },
        view_options = { show_hidden = false, natural_order = 'fast' },
        float = { padding = 2, max_width = 0.9, max_height = 0.9, border = 'rounded', preview_split = 'right' },
      }
    end,
  },
  { 'NMAC427/guess-indent.nvim', event = { 'BufReadPost', 'BufNewFile' }, opts = {} },
  { 'windwp/nvim-autopairs', event = 'InsertEnter', opts = {} },
  { 'mg979/vim-visual-multi', branch = 'master', lazy = false },
  {
    'folke/which-key.nvim',
    event = 'VeryLazy',
    opts = {
      delay = 250,
      icons = { mappings = vim.g.have_nerd_font },
      spec = {
        { '<leader>b', group = 'Buffers' },
        { '<leader>g', group = 'Git' },
        { '<leader>h', group = 'Git hunks', mode = { 'n', 'v' } },
        { '<leader>m', group = 'Marks' },
        { '<leader>s', group = 'Search' },
        { '<leader>t', group = 'Toggle / IDE' },
        { '<leader>w', group = 'Windows' },
        { '<leader>x', group = 'Diagnostics' },
      },
    },
  },
  {
    'akinsho/bufferline.nvim',
    name = 'bufferline.nvim',
    version = '*',
    lazy = true,
    dependencies = { 'nvim-mini/mini.icons' },
    opts = function()
      return {
        options = {
          mode = 'buffers',
          close_command = function(buf)
            require('loomatic.ide').close_buffer(buf)
          end,
          middle_mouse_command = function(buf)
            require('loomatic.ide').close_buffer(buf)
          end,
          custom_filter = function(buf)
            return require('loomatic.ide').is_file_tab_buffer(buf)
          end,
          diagnostics = 'nvim_lsp',
          show_close_icon = false,
          separator_style = 'thin',
          offsets = { { filetype = 'oil', text = 'Files', text_align = 'left', separator = true } },
        },
      }
    end,
  },
}
