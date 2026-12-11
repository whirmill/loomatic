local lazy_config = require("lazy.core.config")
local stats = require("lazy").stats()

assert(stats.loaded <= 12, ("too many startup plugins: %d"):format(stats.loaded))
assert(lazy_config.plugins["bufferline.nvim"], "Bufferline is absent from the plugin graph")
assert(not lazy_config.plugins["bufferline.nvim"]._.loaded, "Bufferline loaded outside IDE mode")
assert(package.loaded.trouble == nil, "statusline eagerly loaded Trouble")
assert(package.loaded.grapple == nil, "statusline eagerly loaded Grapple")

for _, command in ipairs({ "Cheatsheet", "Ide", "IdeLazygit", "IdeCodex", "IdeToggleMinimap" }) do
	assert(vim.fn.exists(":" .. command) == 2, command .. " command missing")
end

for _, key in ipairs({ "<C-a>", "<C-x>", ";", ",", "H", "L" }) do
	assert(vim.fn.maparg(key, "n") == "", "native normal-mode key was overridden: " .. key)
end
for _, key in ipairs({ " sf", " sg", " sG", " sw", " sc", " s:", " s?" }) do
	assert(vim.fn.maparg(key, "n") ~= "", "leader mapping missing: " .. key)
end

assert(#require("loomatic.treesitter").missing() == 0, "curated Treesitter parsers are missing")

local root = vim.fn.tempname()
vim.fn.mkdir(root, "p")

local fixtures = {
	{
		server = "lua_ls",
		file = "main.lua",
		marker = ".luarc.json",
		marker_lines = { "{}" },
		lines = { "local value={1,2}" },
	},
	{
		server = "ts_ls",
		file = "main.ts",
		marker = "package.json",
		marker_lines = { '{"private":true}' },
		lines = { "const value: number = 1" },
	},
	{ server = "jsonls", file = "main.json", lines = { '{"value":1}' } },
	{ server = "yamlls", file = "main.yaml", lines = { "value: 1" } },
	{ server = "lemminx", file = "main.xml", lines = { "<root><value>1</value></root>" } },
	{ server = "taplo", file = "main.toml", lines = { "value = 1" } },
	{
		server = "elixirls",
		file = "lib/main.ex",
		marker = "mix.exs",
		marker_lines = {
			"defmodule Smoke.MixProject do",
			"  use Mix.Project",
			'  def project, do: [app: :smoke, version: "0.1.0"]',
			"end",
		},
		lines = { "defmodule Smoke do", "  def value, do: 1", "end" },
	},
	{
		server = "marksman",
		file = "README.md",
		marker = ".marksman.toml",
		marker_lines = { "[core]" },
		lines = { "# Smoke" },
	},
}

local function client_names(buf)
	local names = vim.tbl_map(function(client)
		return client.name
	end, vim.lsp.get_clients({ bufnr = buf }))
	table.sort(names)
	return names
end

local function cleanup_buffer(buf)
	if vim.api.nvim_buf_is_valid(buf) then
		vim.api.nvim_buf_delete(buf, { force = true })
	end
end

local ok, failure = pcall(function()
	for index, fixture in ipairs(fixtures) do
		local directory = vim.fs.joinpath(root, fixture.server)
		vim.fn.mkdir(vim.fs.dirname(vim.fs.joinpath(directory, fixture.file)), "p")
		if fixture.marker then
			vim.fn.writefile(fixture.marker_lines, vim.fs.joinpath(directory, fixture.marker))
		end
		if fixture.server == "ts_ls" then
			local npm = vim.system(
				{ "npm", "install", "--ignore-scripts", "--no-audit", "--no-fund", "--save-dev", "typescript@5.9.3" },
				{ cwd = directory, text = true }
			):wait(120000)
			assert(npm.code == 0, "unable to provision fixture-local TypeScript: " .. (npm.stderr or ""))
		end
		local filename = vim.fs.joinpath(directory, fixture.file)
		vim.fn.writefile(fixture.lines, filename)
		vim.cmd.edit(vim.fn.fnameescape(filename))
		local buf = vim.api.nvim_get_current_buf()

		local attached = vim.wait(30000, function()
			return #vim.lsp.get_clients({ bufnr = buf }) > 0
		end, 100)
		local names = client_names(buf)
		assert(attached, ("%s did not attach to %s"):format(fixture.server, fixture.file))
		assert(
			#names == 1 and names[1] == fixture.server,
			("%s attached clients: %s"):format(fixture.file, table.concat(names, ", "))
		)
		assert(not vim.tbl_contains(names, "stylua"), "stylua started as an LSP")

		local language = require("loomatic.config").parser_for_filetype[vim.bo[buf].filetype]
		if language then
			assert(
				vim.treesitter.highlighter.active[buf],
				("Treesitter highlighting missing for %s"):format(vim.bo[buf].filetype)
			)
			if require("loomatic.config").indent_parsers[language] then
				assert(
					vim.bo[buf].indentexpr:find("loomatic.treesitter", 1, true),
					("Treesitter indent missing for %s"):format(language)
				)
			end
		end
		if index == 1 then
			assert(vim.fn.maparg("af", "x") ~= "", "Treesitter textobject mappings are missing")
			require("conform").format({ bufnr = buf, async = false, lsp_format = "never" })
			local formatted = table.concat(vim.api.nvim_buf_get_lines(buf, 0, -1, false), "\n")
			assert(formatted:find("local value =", 1, true), "Stylua did not format the Lua fixture")
		elseif fixture.server == "jsonls" then
			require("conform").format({ bufnr = buf, async = false, lsp_format = "never" })
			local formatted = table.concat(vim.api.nvim_buf_get_lines(buf, 0, -1, false), "\n")
			assert(formatted:find('"value": 1', 1, true), "Prettierd did not format the JSON fixture")
		end

		cleanup_buffer(buf)
	end

	for _, client in ipairs(vim.lsp.get_clients()) do
		client:stop(false)
	end
	vim.wait(5000, function()
		return #vim.lsp.get_clients() == 0
	end, 100)

	require("lazy").load({ plugins = { "bufferline.nvim" } })
	assert(lazy_config.plugins["bufferline.nvim"]._.loaded, "Bufferline did not load for IDE mode")
end)

vim.fn.delete(root, "rf")
assert(ok, failure)
print(vim.json.encode({ loaded_startup_plugins = stats.loaded, lsp_fixtures = #fixtures, status = "ok" }))
