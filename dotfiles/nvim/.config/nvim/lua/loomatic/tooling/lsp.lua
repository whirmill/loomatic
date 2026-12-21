local M = {}

local function capabilities()
  local result = vim.lsp.protocol.make_client_capabilities()
  result.textDocument.completion.completionItem = vim.tbl_deep_extend('force', result.textDocument.completion.completionItem or {}, {
    snippetSupport = true,
    preselectSupport = true,
    insertReplaceSupport = true,
    labelDetailsSupport = true,
    deprecatedSupport = true,
    commitCharactersSupport = true,
    tagSupport = { valueSet = { 1 } },
    resolveSupport = {
      properties = { 'documentation', 'detail', 'additionalTextEdits', 'command', 'data' },
    },
  })
  return result
end

local function telescope(method)
  return function()
    require('telescope.builtin')[method]()
  end
end

local function setup_attach_handlers()
  local highlight_group = vim.api.nvim_create_augroup('loomatic-lsp-highlight', { clear = true })
  local attach_group = vim.api.nvim_create_augroup('loomatic-lsp-attach', { clear = true })

  vim.api.nvim_create_autocmd('LspAttach', {
    group = attach_group,
    callback = function(event)
      local client = vim.lsp.get_client_by_id(event.data.client_id)
      if not client then
        return
      end

      local function map(mode, lhs, rhs, desc)
        vim.keymap.set(mode, lhs, rhs, { buffer = event.buf, desc = 'LSP: ' .. desc })
      end

      map('n', 'grn', vim.lsp.buf.rename, 'Rename')
      map({ 'n', 'x' }, 'gra', vim.lsp.buf.code_action, 'Code action')
      map('n', 'grr', telescope 'lsp_references', 'References')
      map('n', 'gri', telescope 'lsp_implementations', 'Implementations')
      map('n', 'grd', telescope 'lsp_definitions', 'Definitions')
      map('n', 'grD', vim.lsp.buf.declaration, 'Declaration')
      map('n', 'grt', telescope 'lsp_type_definitions', 'Type definition')
      map('n', 'gO', telescope 'lsp_document_symbols', 'Document symbols')
      map('n', 'gW', telescope 'lsp_dynamic_workspace_symbols', 'Workspace symbols')

      if client:supports_method(vim.lsp.protocol.Methods.textDocument_documentHighlight, event.buf) then
        vim.api.nvim_create_autocmd({ 'CursorHold', 'CursorHoldI' }, {
          group = highlight_group,
          buffer = event.buf,
          callback = vim.lsp.buf.document_highlight,
        })
        vim.api.nvim_create_autocmd({ 'CursorMoved', 'CursorMovedI' }, {
          group = highlight_group,
          buffer = event.buf,
          callback = vim.lsp.buf.clear_references,
        })
      end

      if client:supports_method(vim.lsp.protocol.Methods.textDocument_inlayHint, event.buf) then
        map('n', '<leader>th', function()
          local enabled = vim.lsp.inlay_hint.is_enabled { bufnr = event.buf }
          vim.lsp.inlay_hint.enable(not enabled, { bufnr = event.buf })
        end, 'Toggle inlay hints')
      end
    end,
  })

  vim.api.nvim_create_autocmd('LspDetach', {
    group = attach_group,
    callback = function(event)
      if not vim.api.nvim_buf_is_valid(event.buf) then
        return
      end
      local still_supported = vim.iter(vim.lsp.get_clients { bufnr = event.buf }):any(function(client)
        return client.id ~= event.data.client_id and client:supports_method(vim.lsp.protocol.Methods.textDocument_documentHighlight, event.buf)
      end)
      if not still_supported then
        vim.api.nvim_buf_call(event.buf, vim.lsp.buf.clear_references)
        vim.api.nvim_clear_autocmds { group = highlight_group, buffer = event.buf }
      end
    end,
  })
end

function M.setup()
  setup_attach_handlers()

  local enabled = require('loomatic.tooling').enabled_servers()
  local server_capabilities = capabilities()
  for name, server in pairs(enabled) do
    local settings = vim.deepcopy(server)
    settings.executable = nil -- ours, not an LSP config field
    settings.capabilities = vim.tbl_deep_extend('force', {}, server_capabilities, settings.capabilities or {})
    vim.lsp.config(name, settings)
    vim.lsp.enable(name)
  end

  local tooling = require 'loomatic.tooling'
  local missing_packages = tooling.missing_packages()
  require('mason').setup { PATH = 'append' }
  require('mason-lspconfig').setup {
    ensure_installed = tooling.missing_servers(),
    automatic_enable = false,
  }
  require('mason-tool-installer').setup { ensure_installed = missing_packages }
end

-- Organize a Go buffer's imports (gopls's source.organizeImports, what goimports does) before it is formatted on
-- save: synchronous, so the edit lands before the write; a missing gopls, a read-only buffer or a slow answer
-- (2 s: gopls's first answer waits for its package load) leaves the buffer as it is.
function M.organize_imports(buf, timeout_ms)
  timeout_ms = timeout_ms or 2000
  local client = vim.lsp.get_clients({ bufnr = buf, name = 'gopls', method = 'textDocument/codeAction' })[1]
  if not client or not vim.bo[buf].modifiable then
    return false
  end
  local params = {
    textDocument = vim.lsp.util.make_text_document_params(buf),
    range = { start = { line = 0, character = 0 }, ['end'] = { line = vim.api.nvim_buf_line_count(buf), character = 0 } },
    context = { only = { 'source.organizeImports' }, diagnostics = {} },
  }
  local response = client:request_sync('textDocument/codeAction', params, timeout_ms, buf)
  local applied = false
  for _, action in ipairs(response and response.result or {}) do
    if not action.edit and action.data and client:supports_method('codeAction/resolve', buf) then
      local resolved = client:request_sync('codeAction/resolve', action, timeout_ms, buf)
      action = resolved and resolved.result or action
    end
    if action.edit then
      vim.lsp.util.apply_workspace_edit(action.edit, client.offset_encoding)
      applied = true
    end
  end
  return applied
end

return M
