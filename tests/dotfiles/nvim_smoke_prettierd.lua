-- The runtime smoke owns this formatter's runtime directory, even with setup-nvim --live. Never stop a user's daemon.
local M = {}

function M.new(root)
	local runtime = vim.fs.joinpath(root, "prettierd-runtime")
	vim.fn.mkdir(runtime, "p")
	local env = { XDG_RUNTIME_DIR = runtime }
	local executable, cwd
	local identities = {}

	local function started(pid)
		local result = vim.system({ "ps", "-p", tostring(pid), "-o", "lstart=" }, { text = true }):wait()
		return result.code == 0 and vim.fn.trim(result.stdout) or nil
	end

	local function record(pid, identity)
		if not identities[pid] then
			identities[pid] = identity or started(pid)
			assert(identities[pid] and identities[pid] ~= "", "could not identify the smoke's Prettierd daemon")
		end
	end

	local function command(action, directory)
		return vim.system({ executable, action }, { cwd = directory or cwd, env = env, text = true }):wait(10000)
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
			-- macOS has no /proc. Ephemeral ports are hints, not process identities: never cache them.
			assert(vim.fn.executable("lsof") == 1, "lsof is required to identify the smoke's Prettierd daemon")
			local ports = {}
			if vim.fn.isdirectory(daemon_runtime) == 1 then
				for name, kind in vim.fs.dir(daemon_runtime) do
					local directory = name:match("^%.prettierd@(.+)$")
					if kind == "file" and directory then
						local path = vim.fs.joinpath(daemon_runtime, name)
						local file = io.open(path, "r")
						if file then
							local contents = file:read("*a")
							file:close()
							local port = tonumber(contents:match("^(%d+) "))
							assert(port and port > 0 and port < 65536, "invalid smoke Prettierd portfile")
							ports[port] = { path = path, contents = contents, cwd = vim.uri_decode(directory) }
						end
					end
				end
			end
			for port, portfile in pairs(ports) do
				local listed = vim.system(
					{ "lsof", "-nP", "-a", "-iTCP@127.0.0.1:" .. port, "-sTCP:LISTEN", "-t" },
					{ text = true }
				):wait()
				assert(listed.code == 0 or listed.code == 1, "could not inspect the smoke's Prettierd listener")
				for value in (listed.stdout or ""):gmatch("%d+") do
					local pid = tonumber(value)
					local identity = started(pid)
					local process = vim.system({ "ps", "-p", value, "-o", "comm=" }, { text = true }):wait()
					if identity and process.code == 0 and vim.fn.trim(process.stdout) == "prettierd" then
						-- Status authenticates through this private portfile's token, not just a reused TCP port.
						local status = command("status", portfile.cwd)
						local file = io.open(portfile.path, "r")
						local unchanged = file and file:read("*a") == portfile.contents
						if file then
							file:close()
						end
						if
							unchanged
							and status.code == 0
							and vim.fn.trim(status.stdout or ""):match("^Running")
							and started(pid) == identity
						then
							record(pid, identity)
						end
					end
				end
			end
		end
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
			if not next(identities) then
				capture()
			end
			local stopped = command("stop")
			local function all_exited()
				for pid in pairs(identities) do
					if vim.uv.kill(pid, 0) == 0 then
						return false
					end
				end
				return true
			end
			-- core_d's stop client exits before the daemon drains its socket and exits.
			vim.wait(1000, all_exited, 50)
			local escalated = false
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
						escalated = true
					end
				end
			end
			local exited = vim.wait(5000, all_exited, 50)
			assert(exited, "Prettierd daemon PID survived smoke cleanup")
			local status = command("status")
			if escalated and status.code == 0 and vim.fn.trim(status.stderr or "") == "Could not connect" then
				-- SIGKILL skips core_d's exit handler; its first status check unlinks the stale portfile.
				status = command("status")
			end
			-- core_d prints a running status to stdout but "Not running" to stderr, both with exit code zero.
			assert(
				status.code == 0 and vim.fn.trim((status.stdout or "") .. (status.stderr or "")) == "Not running",
				"Prettierd daemon survived smoke cleanup"
			)
			assert(
				stopped.code == 0,
				"Prettierd could not stop its smoke-scoped daemon: " .. vim.fn.trim(stopped.stderr or "")
			)
		end,
	}
end

return M
