local M = {}

function M.setup()
  local group = vim.api.nvim_create_augroup('loomatic-core', { clear = true })

  vim.api.nvim_create_autocmd('TextYankPost', {
    group = group,
    desc = 'Highlight yanked text',
    callback = function()
      vim.hl.on_yank()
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
