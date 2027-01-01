-- Exercise the runtime smoke's real error/cleanup wiring without plugins, LSPs, formatters or user state.
local original_dofile, original_delete = dofile, vim.fn.delete
local original_tempname = vim.fn.tempname
local root, deleted, stop_called
local fixture_error, cleanup_error
package.loaded["lazy.core.config"] = { plugins = { ["bufferline.nvim"] = { _ = {} } } }
package.loaded.lazy = {
	stats = function()
		return { loaded = 0 }
	end,
}
package.loaded["loomatic.treesitter"] = {
	missing = function()
		return {}
	end,
}
package.loaded["loomatic.config"] = { servers = {} }
vim.g.colors_name = "merino-dark"
vim.api.nvim_get_hl = function(_, opts)
	return opts.name == "Normal" and { bg = 0x0d1117 } or { fg = 0x56d364 }
end
vim.fn.exists = function()
	return 2
end
vim.fn.maparg = function(key)
	return key:sub(1, 1) == " " and "mapped" or ""
end
vim.fn.tempname = function()
	root = original_tempname()
	return root
end
vim.fn.delete = function(directory, flags)
	assert(directory == root and flags == "rf", "deleted something other than the scratch root")
	deleted = true
	return original_delete(directory, flags)
end
vim.cmd.edit = function()
	error(fixture_error)
end
_G.dofile = function(filename)
	if vim.fs.basename(filename) == "nvim_smoke_prettierd.lua" then
		return {
			new = function(directory)
				assert(directory == root)
				return {
					stop = function()
						stop_called = true
						if cleanup_error then
							error(cleanup_error)
						end
					end,
				}
			end,
		}
	end
	return original_dofile(filename)
end

for _, cleanup_fails in ipairs({ false, true }) do
	deleted, stop_called = false, false
	fixture_error = "synthetic fixture failure"
	cleanup_error = cleanup_fails and "synthetic cleanup failure" or nil
	local ok, failure = pcall(dofile, vim.env.LOOMATIC_RUNTIME_SMOKE)
	assert(stop_called, "fixture failure bypassed daemon cleanup")
	local still_exists = vim.fn.isdirectory(root) == 1
	-- Also remove the hermetic test's root when testing the unfixed smoke's deletion failure.
	if still_exists then
		original_delete(root, "rf")
	end
	assert(deleted and not still_exists, "cleanup failure skipped scratch-root deletion")
	assert(not ok and tostring(failure):find(fixture_error, 1, true), "cleanup masked the original fixture failure")
	if cleanup_fails then
		assert(tostring(failure):find(cleanup_error, 1, true), "combined failure omitted the cleanup error")
	end
end
print("runtime cleanup: fixture and cleanup errors preserved")
