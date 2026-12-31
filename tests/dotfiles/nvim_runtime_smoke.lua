local lazy_config = require("lazy.core.config")
local stats = require("lazy").stats()

assert(stats.loaded <= 12, ("too many startup plugins: %d"):format(stats.loaded))
assert(lazy_config.plugins["bufferline.nvim"], "Bufferline is absent from the plugin graph")
assert(not lazy_config.plugins["bufferline.nvim"]._.loaded, "Bufferline loaded outside IDE mode")
assert(package.loaded.trouble == nil, "statusline eagerly loaded Trouble")
assert(package.loaded.grapple == nil, "statusline eagerly loaded Grapple")

-- Merino Dark, Rex's dark theme (colors/merino-dark.lua on catppuccin.nvim): Neovim's background is the other
-- panes', and strings are green, not another blue.
assert(vim.g.colors_name == "merino-dark", "the Merino Dark colorscheme is not active")
assert(vim.api.nvim_get_hl(0, { name = "Normal" }).bg == 0x0d1117, "Normal's background is not Merino Dark's #0d1117")
assert(vim.api.nvim_get_hl(0, { name = "@string", link = false }).fg == 0x56d364, "strings are not Merino Dark's green")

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
		server = "tsc",
		file = "main.ts",
		marker = "tsconfig.json",
		marker_lines = { '{"compilerOptions":{"strict":true}}' },
		lines = { 'export const value: number = "one"' },
		root_marker = "package-lock.json", -- lsp/tsc.lua roots at a lock file or .git, else at the working directory.
		diagnostic = 2322, -- Type 'string' is not assignable to type 'number'.
	},
	{ server = "jsonls", file = "main.json", lines = { '{"value":1}' } },
	{ server = "yamlls", file = "main.yaml", lines = { "value: 1" } },
	{ server = "lemminx", file = "main.xml", lines = { "<root><value>1</value></root>" } },
	{ server = "taplo", file = "main.toml", lines = { "value = 1" } },
	{
		server = "marksman",
		file = "README.md",
		marker = ".marksman.toml",
		marker_lines = { "[core]" },
		lines = { "# Smoke" },
	},
	{
		server = "basedpyright",
		servers = { "basedpyright", "ruff" },
		file = "main.py",
		marker = "pyproject.toml",
		marker_lines = { "[project]", 'name = "smoke"' },
		lines = { "value=1" },
	},
	{ server = "html", file = "index.html", lines = { "<!doctype html><title>smoke</title>" } },
	{ server = "cssls", file = "main.css", lines = { "a { color: red; }" } },
	{
		server = "eslint",
		servers = { "eslint", "tsc" },
		file = "main.js",
		marker = "eslint.config.js",
		marker_lines = { "export default [];" },
		lines = { "const value = 1;" },
	},
	{ server = "bashls", file = "main.sh", lines = { "#!/bin/sh", "echo smoke" } },
	{ server = "dockerls", file = "Dockerfile", lines = { "FROM scratch" } },
	{
		server = "docker_compose_language_service",
		servers = { "docker_compose_language_service", "yamlls" },
		file = "compose.yaml",
		lines = { "services:", "  app:", "    image: scratch" },
	},
	-- Opt-in servers: checked where installed (lsp-extra), and otherwise required to stay disabled.
	{
		server = "rust_analyzer",
		optional = true,
		file = "src/main.rs",
		marker = "Cargo.toml",
		marker_lines = { "[package]", 'name = "smoke"', 'version = "0.1.0"', 'edition = "2021"' },
		lines = { "fn main() {}" },
	},
	{
		server = "gopls",
		optional = true,
		requires = { "go" },
		file = "main.go",
		marker = "go.mod",
		marker_lines = { "module smoke", "", "go 1.22" },
		lines = { "package main", "", 'import "os"', "", "func  main() {}" },
	},
	{ server = "terraformls", optional = true, file = "main.tf", marker = ".terraform/.keep", marker_lines = {}, lines = { 'terraform {}' } },
	{
		server = "postgres_lsp",
		optional = true,
		file = "query.sql",
		marker = "postgres-language-server.jsonc",
		marker_lines = { "{}" },
		lines = { "select 1;" },
	},
	{
		server = "tailwindcss",
		servers = { "cssls", "tailwindcss" },
		optional = true,
		file = "app.css",
		marker = "tailwind.config.js",
		marker_lines = { "module.exports = { content: [] };" },
		lines = { "a { color: red; }" },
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

local servers = require("loomatic.config").servers
local checked, skipped = {}, {}

local function installed(fixture)
	if vim.fn.executable(servers[fixture.server].executable) ~= 1 then
		return false
	end
	for _, executable in ipairs(fixture.requires or {}) do
		if vim.fn.executable(executable) ~= 1 then
			return false
		end
	end
	return true
end

local prettierd = vim.fn.exepath("prettierd")
local prettierd_cwd
local prettierd_pids = {}
local function smoke_prettierd_pids()
	if vim.fn.isdirectory("/proc") ~= 1 or vim.fn.executable("pgrep") ~= 1 then
		return {}
	end
	local listed = vim.system({ "pgrep", "-x", "prettierd" }, { text = true }):wait()
	if listed.code ~= 0 then
		return {}
	end
	local runtime = vim.fs.joinpath(vim.env.XDG_RUNTIME_DIR, ".prettierd")
	local pids = {}
	for value in listed.stdout:gmatch("%d+") do
		local pid = tonumber(value)
		local file = io.open("/proc/" .. value .. "/environ", "rb")
		local environ = file and file:read("*a") or ""
		if file then
			file:close()
		end
		if environ:find("XDG_RUNTIME_DIR=" .. runtime .. "\0", 1, true) then
			pids[#pids + 1] = pid
		end
	end
	return pids
end
local ok, failure = pcall(function()
	for index, fixture in ipairs(fixtures) do
		if fixture.optional and not installed(fixture) then
			if vim.fn.executable(servers[fixture.server].executable) ~= 1 then
				assert(not vim.lsp.is_enabled(fixture.server), fixture.server .. " is enabled but not installed")
			end
			skipped[#skipped + 1] = fixture.server
			goto continue
		end
		checked[#checked + 1] = fixture.server
		local directory = vim.fs.joinpath(root, fixture.server)
		vim.fn.mkdir(vim.fs.dirname(vim.fs.joinpath(directory, fixture.file)), "p")
		if fixture.marker then
			local marker = vim.fs.joinpath(directory, fixture.marker)
			vim.fn.mkdir(vim.fs.dirname(marker), "p")
			vim.fn.writefile(fixture.marker_lines, marker)
		end
		if fixture.root_marker then
			vim.fn.writefile({ "{}" }, vim.fs.joinpath(directory, fixture.root_marker))
		end
		-- The ESLint server runs the project's own eslint. The project's TypeScript 5 has no language server: tsc must
		-- skip it for the one on PATH. The TypeScript project has none of its own.
		local local_packages = ({
			eslint = { "typescript@5.9.3", "eslint@9.39.5" },
		})[fixture.server]
		if local_packages then
			local npm = vim.system(
				vim.list_extend({ "npm", "install", "--ignore-scripts", "--no-audit", "--no-fund", "--save-dev" }, local_packages),
				{ cwd = directory, text = true }
			):wait(120000)
			local wanted = table.concat(local_packages, " ")
			assert(npm.code == 0, "unable to provision fixture-local " .. wanted .. ": " .. (npm.stderr or ""))
		end
		local filename = vim.fs.joinpath(directory, fixture.file)
		vim.fn.writefile(fixture.lines, filename)
		vim.cmd.edit(vim.fn.fnameescape(filename))
		local buf = vim.api.nvim_get_current_buf()

		local expected = vim.deepcopy(fixture.servers or { fixture.server })
		table.sort(expected)
		local attached = vim.wait(30000, function()
			return #vim.lsp.get_clients({ bufnr = buf }) >= #expected
		end, 100)
		local names = client_names(buf)
		assert(attached, ("%s did not attach to %s"):format(fixture.server, fixture.file))
		assert(
			vim.deep_equal(names, expected),
			("%s attached clients: %s"):format(fixture.file, table.concat(names, ", "))
		)
		assert(not vim.tbl_contains(names, "stylua"), "stylua started as an LSP")

		if fixture.root_marker then
			local client_root = vim.lsp.get_clients({ bufnr = buf, name = fixture.server })[1].root_dir
			assert(
				client_root and vim.uv.fs_realpath(client_root) == vim.uv.fs_realpath(directory),
				("%s is rooted at %s, not at its project"):format(fixture.server, tostring(client_root))
			)
		end

		if fixture.diagnostic then
			local codes = {}
			local reported = vim.wait(30000, function()
				codes = vim.tbl_map(function(diagnostic)
					return diagnostic.code
				end, vim.diagnostic.get(buf))
				return vim.tbl_contains(codes, fixture.diagnostic)
			end, 100)
			assert(
				reported,
				("%s did not report %d on %s: %s"):format(fixture.server, fixture.diagnostic, fixture.file, vim.inspect(codes))
			)
		end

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
			prettierd_cwd = vim.fn.getcwd()
			require("conform").format({ bufnr = buf, async = false, lsp_format = "never" })
			if prettierd ~= "" and vim.fn.isdirectory("/proc") == 1 and vim.fn.executable("pgrep") == 1 then
				prettierd_pids = smoke_prettierd_pids()
				assert(#prettierd_pids > 0, "Prettierd did not record its smoke-scoped daemon PID")
			end
			local formatted = table.concat(vim.api.nvim_buf_get_lines(buf, 0, -1, false), "\n")
			assert(formatted:find('"value": 1', 1, true), "Prettierd did not format the JSON fixture")
		elseif fixture.server == "gopls" then
			-- Saving organizes the imports (gopls's source.organizeImports), then gopls formats: the unused import
			-- goes and the doubled space with it.
			vim.cmd.write()
			local saved = table.concat(vim.fn.readfile(filename), "\n")
			assert(not saved:find('"os"', 1, true), "saving did not organize the Go fixture's imports: " .. saved)
			assert(saved:find("func main() {}", 1, true), "saving lost the Go fixture's code: " .. saved)
		elseif fixture.server == "basedpyright" then
			require("conform").format({ bufnr = buf, async = false, lsp_format = "never" })
			local formatted = table.concat(vim.api.nvim_buf_get_lines(buf, 0, -1, false), "\n")
			assert(formatted:find("value = 1", 1, true), "Ruff did not format the Python fixture")
		end

		cleanup_buffer(buf)
		::continue::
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

-- Stop the daemon before deleting the scratch tree: its state lives under the isolated XDG_RUNTIME_DIR, and once that is
-- gone `prettierd stop` finds nothing to stop and `status` reports "Not running" while the daemon lives on.
if prettierd ~= "" and prettierd_cwd then
	for _, pid in ipairs(smoke_prettierd_pids()) do
		if not vim.tbl_contains(prettierd_pids, pid) then
			prettierd_pids[#prettierd_pids + 1] = pid
		end
	end
	local stopped = vim.system({ prettierd, "stop" }, { cwd = prettierd_cwd, text = true }):wait()
	assert(stopped.code == 0, "Prettierd could not stop its smoke-scoped daemon: " .. vim.fn.trim(stopped.stderr or ""))
	for _, pid in ipairs(prettierd_pids) do
		if vim.uv.kill(pid, 0) == 0 then
			vim.uv.kill(pid, 15)
			if not vim.wait(1000, function()
				return vim.uv.kill(pid, 0) ~= 0
			end, 50) then
				vim.uv.kill(pid, 9)
			end
		end
	end
	local exited = vim.wait(5000, function()
		for _, pid in ipairs(prettierd_pids) do
			if vim.uv.kill(pid, 0) == 0 then
				return false
			end
		end
		return true
	end, 50)
	assert(exited, "Prettierd daemon PID survived smoke cleanup")
	local status = vim.system({ prettierd, "status" }, { cwd = prettierd_cwd, text = true }):wait()
	assert(status.code == 0 and vim.fn.trim(status.stdout) == "Not running", "Prettierd daemon survived smoke cleanup")
end
vim.fn.delete(root, "rf")
assert(ok, failure)
print(vim.json.encode({ loaded_startup_plugins = stats.loaded, lsp_fixtures = checked, opt_in_not_installed = skipped, status = "ok" }))
