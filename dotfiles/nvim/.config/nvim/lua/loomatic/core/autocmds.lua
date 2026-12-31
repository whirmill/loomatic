local M = {}

function M.setup()
  local group = vim.api.nvim_create_augroup('loomatic-core', { clear = true })

  vim.api.nvim_create_autocmd('TextYankPost', {
    group = group,
    desc = 'Highlight yanked text',
    callback = function()
      -- Neovim 0.13 deprecates on_yank for hl_op, which 0.12 does not have.
      local highlight = vim.hl.hl_op or vim.hl.on_yank
      highlight()
    end,
  })

  vim.api.nvim_create_autocmd('UiEnter', {
    group = group,
    once = true,
    desc = 'Enable the system clipboard after UI startup',
    callback = function()
      vim.schedule(function()
        vim.opt.clipboard = 'unnamedplus'
      end)
    end,
  })
end

return M
