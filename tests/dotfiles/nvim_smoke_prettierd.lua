-- The runtime smoke owns this formatter's runtime directory, even with setup-nvim --live. Never stop a user's daemon.
local M = {}

function M.new(root)
	local runtime = vim.fs.joinpath(root, "prettierd-runtime")
	vim.fn.mkdir(runtime, "p")
	local env = { XDG_RUNTIME_DIR = runtime }
	local executable, cwd
	local identities, ports = {}, {}

	local function started(pid)
		local result = vim.system({ "ps", "-p", tostring(pid), "-o", "lstart=" }, { text = true }):wait()
		return result.code == 0 and vim.fn.trim(result.stdout) or nil
	end

	local function record(pid)
		if not identities[pid] then
			identities[pid] = started(pid)
			assert(identities[pid] and identities[pid] ~= "", "could not identify the smoke's Prettierd daemon")
		end
	end

	local function capture()
		local daemon_runtime = vim.fs.joinpath(runtime, ".prettierd")
		if vim.fn.isdirectory("/proc") == 1 then
			local listed = vim.system({ "pgrep", "-x", "prettierd" }, { text = true }):wait()
			assert(listed.code == 0 or listed.code == 1, "could not list Prettierd daemon PIDs")
			for value in (listed.stdout or ""):gmatch("%d+") do
				local file = io.open("/proc/" .. value .. "/environ", "rb")
				local environ = file and file:read("*a") or ""
				if file then
					file:close()
				end
				if environ:find("XDG_RUNTIME_DIR=" .. daemon_runtime .. "\0", 1, true) then
					record(tonumber(value))
				end
			end
		else
			-- macOS has no /proc. Only inspect listeners named by this smoke's private portfiles; never kill by name.
			assert(vim.fn.executable("lsof") == 1, "lsof is required to identify the smoke's Prettierd daemon")
			if vim.fn.isdirectory(daemon_runtime) == 1 then
				for name, kind in vim.fs.dir(daemon_runtime) do
					if kind == "file" and name:match("^%.prettierd@") then
						local file = assert(io.open(vim.fs.joinpath(daemon_runtime, name), "r"))
						local port = tonumber((file:read("*l") or ""):match("^(%d+) "))
						file:close()
						assert(port and port > 0 and port < 65536, "invalid smoke Prettierd portfile")
						ports[port] = true
					end
				end
			end
			for port in pairs(ports) do
				local listed = vim.system(
					{ "lsof", "-nP", "-a", "-iTCP@127.0.0.1:" .. port, "-sTCP:LISTEN", "-t" },
					{ text = true }
				):wait()
				assert(listed.code == 0 or listed.code == 1, "could not inspect the smoke's Prettierd listener")
				for value in (listed.stdout or ""):gmatch("%d+") do
					record(tonumber(value))
				end
			end
		end
	end

	local function command(action)
		return vim.system({ executable, action }, { cwd = cwd, env = env, text = true }):wait()
	end

	return {
		prepare = function()
			-- Mason is lazy-loaded on the first buffer: resolving this at smoke startup returns an empty executable.
			executable = vim.fn.exepath("prettierd")
			assert(executable ~= "", "Prettierd is not on PATH after loading the JSON fixture")
			cwd = vim.fn.getcwd()
			local conform = require("conform")
			conform.formatters.prettierd =
				vim.tbl_deep_extend("force", conform.formatters.prettierd or {}, { env = env })
		end,
		verify = function()
			capture()
			assert(next(identities), "Prettierd did not record its smoke-scoped daemon PID")
			local status = command("status")
			assert(
				status.code == 0 and vim.fn.trim(status.stdout):match("^Running"),
				"Prettierd smoke daemon is not visible to cleanup"
			)
		end,
		stop = function()
			if not executable or executable == "" then
				return
			end
			capture()
			local stopped = command("stop")
			assert(
				stopped.code == 0,
				"Prettierd could not stop its smoke-scoped daemon: " .. vim.fn.trim(stopped.stderr or "")
			)
			for pid, identity in pairs(identities) do
				if vim.uv.kill(pid, 0) == 0 then
					-- Guard against PID reuse before every signal, including the escalation after waiting.
					if started(pid) == identity then
						vim.uv.kill(pid, 15)
					end
					if
						not vim.wait(1000, function()
							return vim.uv.kill(pid, 0) ~= 0
						end, 50) and started(pid) == identity
					then
						vim.uv.kill(pid, 9)
					end
				end
			end
			local exited = vim.wait(5000, function()
				for pid in pairs(identities) do
					if vim.uv.kill(pid, 0) == 0 then
						return false
					end
				end
				return true
			end, 50)
			assert(exited, "Prettierd daemon PID survived smoke cleanup")
			local status = command("status")
			-- core_d prints a running status to stdout but "Not running" to stderr, both with exit code zero.
			assert(
				status.code == 0 and vim.fn.trim((status.stdout or "") .. (status.stderr or "")) == "Not running",
				"Prettierd daemon survived smoke cleanup"
			)
		end,
	}
end

return M
