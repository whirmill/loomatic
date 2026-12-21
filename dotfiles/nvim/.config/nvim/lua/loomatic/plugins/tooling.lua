return {
  {
    'folke/lazydev.nvim',
    ft = 'lua',
    opts = { library = { { path = '${3rd}/luv/library', words = { 'vim%.uv' } } } },
  },
  {
    'neovim/nvim-lspconfig',
    event = { 'BufReadPre', 'BufNewFile' },
    dependencies = {
      { 'mason-org/mason.nvim', opts = { PATH = 'append' } },
      'mason-org/mason-lspconfig.nvim',
      'WhoIsSethDaniel/mason-tool-installer.nvim',
      { 'j-hui/fidget.nvim', opts = {} },
    },
    config = function()
      require('loomatic.tooling.lsp').setup()
    end,
  },
  {
    'saghen/blink.cmp',
    version = '1.*',
    event = 'InsertEnter',
    dependencies = { 'folke/lazydev.nvim' },
    opts = {
      enabled = function()
        return vim.bo.buftype == '' and vim.bo.filetype ~= 'oil'
      end,
      keymap = { preset = 'default' },
      appearance = { nerd_font_variant = 'mono' },
      completion = { documentation = { auto_show = false, auto_show_delay_ms = 500 } },
      snippets = { preset = 'default' },
      sources = {
        default = { 'lsp', 'path', 'snippets', 'lazydev' },
        providers = { lazydev = { module = 'lazydev.integrations.blink', score_offset = 100 } },
      },
      fuzzy = { implementation = 'prefer_rust' },
      signature = { enabled = true },
    },
  },
  {
    'stevearc/conform.nvim',
    event = 'BufWritePre',
    cmd = 'ConformInfo',
    keys = {
      {
        '<leader>bf',
        function()
          require('conform').format { async = true, lsp_format = 'fallback' }
        end,
        mode = { 'n', 'x' },
        desc = 'Format buffer',
      },
    },
    opts = function()
      return {
        notify_on_error = false,
        formatters_by_ft = require('loomatic.config').formatters_by_ft,
        format_on_save = function(buf)
          if vim.tbl_contains({ 'c', 'cpp' }, vim.bo[buf].filetype) then
            return nil
          end
          if vim.bo[buf].filetype == 'go' then
            require('loomatic.tooling.lsp').organize_imports(buf)
          end
          return { timeout_ms = 500, lsp_format = 'fallback' }
        end,
      }
    end,
  },
}
