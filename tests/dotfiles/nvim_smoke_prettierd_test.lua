-- Hermetic lifecycle tests: no real formatter, process, user runtime directory or signal is used.
local module = dofile(vim.env.LOOMATIC_PRETTIERD_HELPER)
local original_isdirectory, original_open = vim.fn.isdirectory, io.open
local function scenario(platform, mode)
	local root = vim.fn.tempname()
	vim.fn.mkdir(root, "p")
	local runtime = vim.fs.joinpath(root, "prettierd-runtime")
	local portdir = vim.fs.joinpath(runtime, ".prettierd")
	local encoded_cwd = vim.fn.getcwd():gsub("[^%w_.~-]", function(char)
		return ("%%%02X"):format(char:byte())
	end)
	local portfile = vim.fs.joinpath(portdir, ".prettierd@" .. encoded_cwd)
	local mason_loaded, lookups, stopped, alive, foreign, signalled = false, 0, false, false, false, {}
	local stale_status, rechecked_status, false_reported, waits, listener_checks = false, false, false, 0, 0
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
			assert(mode ~= "graceful-delay", "signalled the daemon before its graceful stop completed")
			signalled[#signalled + 1] = signal
			if mode ~= "survive" and (mode ~= "escalate" or signal == 9) then
				alive = false
			end
			if mode == "escalate" and signal == 9 then
				stale_status = true -- SIGKILL cannot run core_d's exit handler to unlink its portfile.
			end
		end
		return alive and 0 or -1
	end
	vim.wait = function(_, condition)
		waits = waits + 1
		if stopped and mode == "graceful-delay" then
			alive = false
		end
		return condition()
	end
	vim.system = function(args, opts)
		local output, code = "", 0
		if args[1] == "pgrep" then
			assert(platform == "linux" and args[3] == "prettierd")
			output = alive and "777\n4242\n" or "777\n"
		elseif args[1] == "lsof" then
			assert(platform == "mac" and args[4] == "-iTCP@127.0.0.1:45678", "inspected an unrelated listener")
			listener_checks = listener_checks + 1
			output = alive and "4242\n" or (foreign and "777\n" or "")
		elseif args[1] == "ps" then
			assert(args[3] == "4242" or args[3] == "777")
			if args[5] == "comm=" then
				output = mode == "non-prettierd-listener" and "unrelated-server" or "prettierd"
			else
				assert(args[5] == "lstart=")
				output = stopped and mode == "reused" and "a different process start time" or identity
			end
		else
			assert(args[1] == "/isolated/mason/bin/prettierd", "cleanup did not resolve Mason's late PATH")
			assert(opts.env.XDG_RUNTIME_DIR == runtime, "stop/status used a different runtime directory")
			assert(opts.env.XDG_RUNTIME_DIR == conform.formatters.prettierd.env.XDG_RUNTIME_DIR)
			assert(opts.cwd == vim.fn.getcwd())
			if args[2] == "stop" then
				stopped = true
				if mode == "normal" then
					alive = false
				elseif mode == "stop-error" then
					code = 1
				end
			elseif args[2] == "status" then
				output = alive and "Running" or "Not running"
				if mode == "false-status" and not false_reported or stopped then
					output = "Not running"
					false_reported = true
				end
				if mode == "bad-final-status" and stopped then
					output = "Running"
				elseif mode == "non-prettierd-listener" and not stopped then
					output = "Running" -- An untrusted listener must also have the right process command.
				elseif stale_status then
					output = "Could not connect"
					stale_status = false -- Like core_d, this status check unlinks the stale portfile.
					vim.fn.delete(portfile)
				elseif mode == "escalate" and stopped then
					rechecked_status = true
				end
			else
				error("unexpected formatter command")
			end
		end
		return {
			wait = function()
				-- Match core_d: stopped and failed-connect statuses are written to stderr, not stdout.
				if args[2] == "status" and (output == "Not running" or output == "Could not connect") then
					return { code = code, stdout = "", stderr = output }
				end
				return { code = code, stdout = output, stderr = code ~= 0 and "synthetic stop failure" or "" }
			end,
		}
	end

	local daemon = module.new(root)
	assert(lookups == 0, "resolved Prettierd before lazy-loaded Mason added its bin to PATH")
	mason_loaded = true
	daemon.prepare()
	assert(lookups == 1)
	assert(conform.formatters.prettierd.env.XDG_RUNTIME_DIR == runtime, "formatter lacks private runtime env")
	vim.fn.mkdir(portdir, "p")
	vim.fn.writefile({ "45678 synthetic-test-token" }, portfile)
	alive = true
	local before_verify = mode == "failure-before-verify"
		or mode == "stale-before-verify"
		or mode == "non-prettierd-listener"
	if not before_verify then
		local verified, verify_error = pcall(daemon.verify)
		assert(verified == (mode ~= "false-status"), tostring(verify_error))
	end
	local foreign_mode = mode == "removed-port"
		or mode == "stale-port"
		or mode == "stale-before-verify"
		or mode == "non-prettierd-listener"
		or mode == "repeat-capture"
	if foreign_mode then
		alive, foreign = false, true
		if mode == "removed-port" or mode == "repeat-capture" then
			vim.fn.delete(portfile)
		end
		if mode == "repeat-capture" then
			local checks_before = listener_checks
			assert(not pcall(daemon.verify), "verified an exited daemon")
			assert(listener_checks == checks_before, "capture cached a removed portfile's ephemeral port")
		end
	end
	local checks_before = listener_checks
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
	elseif mode == "stop-error" then
		assert(not alive and signalled[1] == 15 and waits > 0, "nonzero stop bypassed PID termination or exit wait")
		assert(
			not ok and tostring(failure):find("synthetic stop failure", 1, true),
			"did not report prettierd stop's nonzero exit after PID cleanup"
		)
	else
		assert(ok, failure)
		assert(not alive and stopped, "smoke daemon survived cleanup")
		if mode == "failure-before-verify" then
			assert(signalled[1] == 15, "failure cleanup lost its daemon PID")
		elseif mode == "escalate" then
			assert(signalled[1] == 15 and signalled[2] == 9, "cleanup lost its escalation")
			assert(rechecked_status, "did not verify Not running after core_d removed the stale portfile")
		elseif mode == "graceful-delay" then
			assert(waits > 0 and #signalled == 0, "did not allow the graceful stop to complete")
		elseif foreign_mode then
			assert(foreign and #signalled == 0, "cleanup signalled a foreign listener on a recycled port")
			if not before_verify then
				assert(listener_checks == checks_before, "stop recaptured identities after verification")
			end
		end
	end
	vim.fn.delete(root, "rf")
end

local mac_only = {
	["removed-port"] = true,
	["stale-port"] = true,
	["stale-before-verify"] = true,
	["non-prettierd-listener"] = true,
	["repeat-capture"] = true,
}
for _, platform in ipairs({ "linux", "mac" }) do
	for _, mode in ipairs({
		"normal",
		"failure-before-verify",
		"escalate",
		"survive",
		"reused",
		"false-status",
		"bad-final-status",
		"stop-error",
		"graceful-delay",
		"removed-port",
		"stale-port",
		"stale-before-verify",
		"non-prettierd-listener",
		"repeat-capture",
	}) do
		if
			(platform == "mac" or not mac_only[mode])
			and (not vim.env.LOOMATIC_PRETTIERD_CASE or vim.env.LOOMATIC_PRETTIERD_CASE == mode)
		then
			scenario(platform, mode)
			print(platform .. "/" .. mode .. ": passed")
		end
	end
end
print("prettierd lifecycle: all scenarios passed")
