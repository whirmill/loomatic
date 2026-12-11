local M = {}

M.minimum_nvim = { 0, 12, 0 }
M.minimum_tree_sitter_cli = { 0, 26, 1 }

M.parsers = {
  'bash',
  'c',
  'diff',
  'dtd',
  'elixir',
  'html',
  'json',
  'lua',
  'luadoc',
  'markdown',
  'markdown_inline',
  'query',
  'toml',
  'vim',
  'vimdoc',
  'xml',
  'yaml',
}

-- Query-only packages required by parsers in the maintained registry.
M.treesitter_queries = {
  'html_tags',
}

M.parser_for_filetype = {
  bash = 'bash',
  c = 'c',
  diff = 'diff',
  dtd = 'dtd',
  elixir = 'elixir',
  help = 'vimdoc',
  html = 'html',
  json = 'json',
  jsonc = 'json',
  lua = 'lua',
  markdown = 'markdown',
  query = 'query',
  sh = 'bash',
  toml = 'toml',
  vim = 'vim',
  xml = 'xml',
  yaml = 'yaml',
  zsh = 'bash',
}

M.indent_parsers = {
  bash = true,
  c = true,
  diff = true,
  dtd = true,
  elixir = true,
  html = true,
  json = true,
  lua = true,
  query = true,
  toml = true,
  vim = true,
  xml = true,
  yaml = true,
}

M.servers = {
  ts_ls = { executable = 'typescript-language-server' },
  jsonls = { executable = 'vscode-json-language-server' },
  yamlls = { executable = 'yaml-language-server' },
  lemminx = { executable = 'lemminx' },
  taplo = { executable = 'taplo' },
  elixirls = { executable = 'elixir-ls' },
  lua_ls = {
    executable = 'lua-language-server',
    settings = {
      Lua = {
        completion = { callSnippet = 'Replace' },
        diagnostics = { globals = { 'vim' } },
        workspace = { checkThirdParty = false },
      },
    },
  },
  marksman = { executable = 'marksman' },
}

M.formatters_by_ft = {
  lua = { 'stylua' },
  json = { 'prettierd', 'prettier', stop_after_first = true },
  jsonc = { 'prettierd', 'prettier', stop_after_first = true },
}

M.mason = {
  servers = {
    ts_ls = 'typescript-language-server',
    jsonls = 'json-lsp',
    yamlls = 'yaml-language-server',
    lemminx = 'lemminx',
    taplo = 'taplo',
    elixirls = 'elixir-ls',
    lua_ls = 'lua-language-server',
    marksman = 'marksman',
  },
  tools = {
    prettierd = 'prettierd',
    stylua = 'stylua',
  },
}

return M
