local M = {}

M.minimum_nvim = { 0, 12, 0 }
M.minimum_tree_sitter_cli = { 0, 26, 1 }

M.parsers = {
  'bash',
  'c',
  'diff',
  'dtd',
  'go',
  'gomod',
  'gosum',
  'gotmpl',
  'gowork',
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

-- Query-only languages the HTML queries inherit; upstream has no parser for them.
M.treesitter_queries = {
  'html_tags',
}

M.parser_for_filetype = {
  bash = 'bash',
  c = 'c',
  diff = 'diff',
  dtd = 'dtd',
  go = 'go',
  gomod = 'gomod',
  gosum = 'gosum',
  gotmpl = 'gotmpl',
  gowork = 'gowork',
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
  ['yaml.docker-compose'] = 'yaml',
  zsh = 'bash',
}

-- Filetypes the language servers expect and Neovim does not detect by itself: Compose files (the Compose
-- language service attaches to yaml.docker-compose, yamlls too), Terraform (.tf is TinyFugue otherwise) and Go
-- templates (gopls and the gotmpl parser; the unambiguous extensions only, not the generic .tmpl).
M.filetypes = {
  extension = { tf = 'terraform', tfvars = 'terraform-vars', gotmpl = 'gotmpl', gohtml = 'gotmpl' },
  filename = {
    ['compose.yaml'] = 'yaml.docker-compose',
    ['compose.yml'] = 'yaml.docker-compose',
    ['docker-compose.yaml'] = 'yaml.docker-compose',
    ['docker-compose.yml'] = 'yaml.docker-compose',
  },
  pattern = {
    ['.*/compose%.[%w%-_.]+%.ya?ml'] = 'yaml.docker-compose',
    ['.*/docker%-compose%.[%w%-_.]+%.ya?ml'] = 'yaml.docker-compose',
  },
}

M.indent_parsers = {
  bash = true,
  c = true,
  diff = true,
  dtd = true,
  go = true,
  html = true,
  json = true,
  lua = true,
  query = true,
  toml = true,
  vim = true,
  xml = true,
  yaml = true,
}

-- Every language server Neovim knows. A server is enabled only while its executable is on PATH (or in
-- Mason's bin), except a default one that Mason is about to install. The defaults come from the bootstrap
-- (the nvim component's package lists) and have a Mason package below, which fills one in only where it
-- is missing; the opt-in servers (the lsp-extra component) have none, so Mason never downloads them.
M.servers = {
  -- TypeScript 7's own language server (`tsc --lsp`): a project's TypeScript 7 where it has one, else tsc on PATH.
  tsc = { executable = 'tsc' },
  html = { executable = 'vscode-html-language-server' },
  cssls = { executable = 'vscode-css-language-server' },
  eslint = { executable = 'vscode-eslint-language-server' },
  jsonls = { executable = 'vscode-json-language-server' },
  yamlls = { executable = 'yaml-language-server' },
  lemminx = { executable = 'lemminx' },
  taplo = { executable = 'taplo' },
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
  -- Python: basedpyright for types, hover and navigation; ruff for lint, format and import sorting.
  basedpyright = {
    executable = 'basedpyright-langserver',
    settings = { basedpyright = { disableOrganizeImports = true } },
  },
  ruff = {
    executable = 'ruff',
    on_attach = function(client)
      client.server_capabilities.hoverProvider = false
    end,
  },
  bashls = { executable = 'bash-language-server' },
  dockerls = { executable = 'docker-langserver' },
  docker_compose_language_service = { executable = 'docker-compose-langserver' },
  -- Opt-in: enabled only when installed (bootstrap install --components lsp-extra; rust-analyzer by hand).
  rust_analyzer = { executable = 'rust-analyzer' },
  gopls = { executable = 'gopls' },
  terraformls = { executable = 'terraform-ls' },
  postgres_lsp = { executable = 'postgres-language-server' },
  tailwindcss = { executable = 'tailwindcss-language-server' },
}

M.formatters_by_ft = {
  lua = { 'stylua' },
  python = { 'ruff_format' },
  json = { 'prettierd', 'prettier', stop_after_first = true },
  jsonc = { 'prettierd', 'prettier', stop_after_first = true },
}

-- Mason packages for the default servers and tools only: never for an opt-in server.
M.mason = {
  servers = {
    tsc = 'tsc',
    html = 'html-lsp',
    cssls = 'css-lsp',
    eslint = 'eslint-lsp',
    jsonls = 'json-lsp',
    yamlls = 'yaml-language-server',
    lemminx = 'lemminx',
    taplo = 'taplo',
    lua_ls = 'lua-language-server',
    marksman = 'marksman',
    basedpyright = 'basedpyright',
    ruff = 'ruff',
    bashls = 'bash-language-server',
    dockerls = 'dockerfile-language-server',
    docker_compose_language_service = 'docker-compose-language-service',
  },
  tools = {
    prettierd = 'prettierd',
    stylua = 'stylua',
  },
}

return M
