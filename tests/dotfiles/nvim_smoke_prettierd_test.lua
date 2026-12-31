-- Hermetic lifecycle tests: no real formatter, process, user runtime directory or signal is used.
local module = dofile(vim.env.LOOMATIC_PRETTIERD_HELPER)
local original_isdirectory, original_open = vim.fn.isdirectory, io.open
local function scenario(platform, mode)
	local root = vim.fn.tempname()
	vim.fn.mkdir(root, "p")
	local runtime = vim.fs.joinpath(root, "prettierd-runtime")
	local mason_loaded, lookups, stopped, alive, signalled = false, 0, false, false, {}
	local identity = "Thu Dec 31 20:12:48 2026"
	local user_pid, smoke_pid = 777, 4242
	local conform = { formatters = {} }
	package.loaded.conform = conform
	vim.fn.exepath = function(name)
		assert(name == "prettierd")
		lookups = lookups + 1
		return mason_loaded and "/isolated/mason/bin/prettierd" or ""
	end
	vim.fn.executable = function(name)
		assert(name == "lsof")
		return 1
	end
	vim.fn.isdirectory = function(directory)
		if directory == "/proc" then
			return platform == "linux" and 1 or 0
		end
		return original_isdirectory(directory)
	end
	io.open = function(filename, ...)
		if filename == "/proc/4242/environ" or filename == "/proc/777/environ" then
			return {
				read = function()
					return "XDG_RUNTIME_DIR="
						.. (filename == "/proc/4242/environ" and runtime or "/user/runtime")
						.. "/.prettierd\0"
				end,
				close = function() end,
			}
		end
		return original_open(filename, ...)
	end
	vim.uv.kill = function(pid, signal)
		assert(pid ~= user_pid, "cleanup touched the user's daemon")
		assert(pid == smoke_pid)
		if signal ~= 0 then
			signalled[#signalled + 1] = signal
			if mode ~= "survive" and (mode ~= "escalate" or signal == 9) then
				alive = false
			end
		end
		return alive and 0 or -1
	end
	vim.wait = function(_, condition)
		return condition()
	end
	vim.system = function(args, opts)
		local output = ""
		if args[1] == "pgrep" then
			assert(platform == "linux" and args[3] == "prettierd")
			output = alive and "777\n4242\n" or "777\n"
		elseif args[1] == "lsof" then
			assert(platform == "mac" and args[4] == "-iTCP@127.0.0.1:45678", "inspected an unrelated listener")
			output = alive and "4242\n" or ""
		elseif args[1] == "ps" then
			assert(args[3] == "4242" and args[5] == "lstart=")
			output = stopped and mode == "reused" and "a different process start time" or identity
		else
			assert(args[1] == "/isolated/mason/bin/prettierd", "cleanup did not resolve Mason's late PATH")
			assert(opts.env.XDG_RUNTIME_DIR == runtime, "stop/status used a different runtime directory")
			assert(opts.env.XDG_RUNTIME_DIR == conform.formatters.prettierd.env.XDG_RUNTIME_DIR)
			assert(opts.cwd == vim.fn.getcwd())
			if args[2] == "stop" then
				stopped = true
				if mode == "normal" then
					alive = false
				end
			elseif args[2] == "status" then
				output = alive and "Running" or "Not running"
				if mode == "false-status" or stopped then
					output = "Not running"
				end
				if mode == "bad-final-status" and stopped then
					output = "Running"
				end
			else
				error("unexpected formatter command")
			end
		end
		return {
			wait = function()
				-- Match core_d: stopped status is written to stderr, not stdout.
				if args[2] == "status" and output == "Not running" then
					return { code = 0, stdout = "", stderr = output }
				end
				return { code = 0, stdout = output, stderr = "" }
			end,
		}
	end

	local daemon = module.new(root)
	assert(lookups == 0, "resolved Prettierd before lazy-loaded Mason added its bin to PATH")
	mason_loaded = true
	daemon.prepare()
	assert(lookups == 1)
	assert(conform.formatters.prettierd.env.XDG_RUNTIME_DIR == runtime, "formatter lacks private runtime env")
	local portdir = vim.fs.joinpath(runtime, ".prettierd")
	vim.fn.mkdir(portdir, "p")
	vim.fn.writefile({ "45678 synthetic-test-token" }, vim.fs.joinpath(portdir, ".prettierd@smoke"))
	alive = true
	if mode ~= "failure-before-verify" then
		local verified, verify_error = pcall(daemon.verify)
		assert(verified == (mode ~= "false-status"), tostring(verify_error))
	end
	local ok, failure = pcall(daemon.stop)
	if mode == "bad-final-status" then
		assert(
			not ok and tostring(failure):find("Prettierd daemon survived smoke cleanup", 1, true),
			"ignored final daemon status"
		)
	elseif mode == "survive" or mode == "reused" then
		assert(
			not ok and tostring(failure):find("PID survived smoke cleanup", 1, true),
			"a surviving daemon passed cleanup"
		)
		if mode == "reused" then
			assert(#signalled == 0, "signalled a recycled PID")
		end
	else
		assert(ok, failure)
		assert(not alive and stopped, "smoke daemon survived cleanup")
		if mode == "failure-before-verify" then
			assert(signalled[1] == 15, "failure cleanup lost its daemon PID")
		elseif mode == "escalate" then
			assert(signalled[1] == 15 and signalled[2] == 9, "cleanup lost its escalation")
		end
	end
	vim.fn.delete(root, "rf")
end

for _, platform in ipairs({ "linux", "mac" }) do
	for _, mode in ipairs({
		"normal",
		"failure-before-verify",
		"escalate",
		"survive",
		"reused",
		"false-status",
		"bad-final-status",
	}) do
		scenario(platform, mode)
	end
end
print("prettierd lifecycle: 14 scenarios passed")
