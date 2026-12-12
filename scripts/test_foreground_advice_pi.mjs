#!/usr/bin/env node
// Hermetic black-box tests for loomatic-core's foreground-advice.ts (issue #75, items 7-12):
// - advised bash tool_call returns undefined and tool_result appends advice while preserving details
// - safe bash commands and non-bash tools spawn no Python process
// - classifier runs concurrently with the command (slow classifier does not delay tool_call)
// - hanging, crashing or missing classifier fails open within the timeout bound
// - blocked tool_call (lane-authority) skips tool_result and tool_execution_end clears the map entry
// - source uses no spawnSync/execFileSync and package.json pi.extensions + files list the extension
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import {
	chmodSync,
	copyFileSync,
	cpSync,
	existsSync,
	mkdirSync,
	mkdtempSync,
	readFileSync,
	rmSync,
	symlinkSync,
	unlinkSync,
	writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const packageDir = path.join(root, "pi/.pi/agent/packages/loomatic-core");
const extensionPath = path.join(packageDir, "foreground-advice.ts");
const packageJsonPath = path.join(packageDir, "package.json");
const adviceScriptSource = path.join(root, "mux/lib/foreground_advice.py");
const guardScriptSource = path.join(root, "mux/lib/lane_authority.py");

const base = mkdtempSync(path.join(tmpdir(), "pi-foreground-advice-"));
const home = path.join(base, "home");
const fakeBin = path.join(base, "fake-bin");
const installedAdvice = path.join(home, ".local/lib/mux/foreground_advice.py");
const installedGuard = path.join(home, ".local/lib/mux/lane_authority.py");
const recordedPython = path.join(home, ".local/lib/loomatic/python3");
const realPython = execFileSync("python3", ["-c", "import sys; print(sys.executable)"], { encoding: "utf8" }).trim();

const prevEnv = {
	HOME: process.env.HOME,
	PATH: process.env.PATH,
	LOOMATIC_LANE: process.env.LOOMATIC_LANE,
	LOOMATIC_LANE_ALLOW: process.env.LOOMATIC_LANE_ALLOW,
	LOOMATIC_LANE_SHIMS: process.env.LOOMATIC_LANE_SHIMS,
	DOTFILES_LANE: process.env.DOTFILES_LANE,
	DOTFILES_LANE_SHIMS: process.env.DOTFILES_LANE_SHIMS,
	GIT_CONFIG_GLOBAL: process.env.GIT_CONFIG_GLOBAL,
};

function resetInstalledFiles() {
	mkdirSync(path.dirname(installedAdvice), { recursive: true });
	mkdirSync(path.dirname(recordedPython), { recursive: true });
	mkdirSync(fakeBin, { recursive: true });
	copyFileSync(adviceScriptSource, installedAdvice);
	rmSync(recordedPython, { force: true });
	symlinkSync(realPython, recordedPython);
	rmSync(path.join(fakeBin, "python3"), { force: true });
	process.env.HOME = home;
	process.env.PATH = prevEnv.PATH ?? "/usr/bin:/bin";
	delete process.env.LOOMATIC_LANE;
	delete process.env.LOOMATIC_LANE_ALLOW;
	delete process.env.LOOMATIC_LANE_SHIMS;
	delete process.env.DOTFILES_LANE;
	delete process.env.DOTFILES_LANE_SHIMS;
}

function writeExecutable(target, body) {
	mkdirSync(path.dirname(target), { recursive: true });
	rmSync(target, { force: true });
	writeFileSync(target, body);
	chmodSync(target, 0o755);
}

function makeFakePi() {
	const handlers = new Map();
	const registered = {
		tools: [],
		commands: [],
		flags: [],
		shortcuts: [],
		messageRenderers: [],
		entryRenderers: [],
	};
	const api = {
		on(name, fn) {
			handlers.set(name, [...(handlers.get(name) ?? []), fn]);
		},
		registerTool(t) {
			registered.tools.push(t);
		},
		registerCommand(c) {
			registered.commands.push(c);
		},
		registerFlag(f) {
			registered.flags.push(f);
		},
		registerShortcut(s) {
			registered.shortcuts.push(s);
		},
		registerMessageRenderer(r) {
			registered.messageRenderers.push(r);
		},
		registerEntryRenderer(r) {
			registered.entryRenderers.push(r);
		},
	};
	return { api, handlers, registered };
}

async function emitToolCall(handlers, event, ctx = { cwd: base }) {
	let reply;
	for (const fn of handlers.get("tool_call") ?? []) {
		const res = await fn(event, ctx);
		if (res?.block) return res;
		if (res !== undefined) reply = res;
	}
	return reply;
}

// Mirrors Pi ExtensionRunner.emitToolResult partial patch merge semantics.
async function emitToolResult(handlers, event, ctx = { cwd: base }) {
	const current = { ...event };
	let rawPatch;
	for (const fn of handlers.get("tool_result") ?? []) {
		const patch = await fn(current, ctx);
		if (!patch) continue;
		rawPatch = patch;
		if (patch.content !== undefined) {
			current.content = patch.content;
			if (patch.structuredContent === undefined) delete current.structuredContent;
		}
		if (patch.details !== undefined) {
			current.details = patch.details;
		}
		if (patch.isError !== undefined) {
			current.isError = patch.isError;
		}
	}
	return { rawPatch, merged: current };
}

async function emitToolExecutionEnd(handlers, event, ctx = { cwd: base }) {
	for (const fn of handlers.get("tool_execution_end") ?? []) {
		await fn(event, ctx);
	}
}

let cachedRegister;
async function loadExtension() {
	assert.ok(existsSync(extensionPath), `missing Pi extension file: ${extensionPath}`);
	if (!cachedRegister) {
		const mod = await import(pathToFileURL(extensionPath).href);
		assert.equal(typeof mod.default, "function", "foreground-advice.ts must export a default register function");
		cachedRegister = mod.default;
	}
	return cachedRegister;
}

const results = [];
async function runCase(name, fn) {
	resetInstalledFiles();
	try {
		await fn();
		results.push({ name, ok: true });
		console.log(`PASS ${name}`);
	} catch (err) {
		results.push({ name, ok: false, err });
		console.error(`FAIL ${name}: ${err?.name ?? "Error"}: ${err?.message ?? err}`);
	}
}

try {
	// Set HOME before any dynamic import so extensions that read homedir() at load time stay hermetic.
	resetInstalledFiles();

	// Item 7: advised bash tool_call returns undefined; tool_result appends advice text and preserves details.
	await runCase("7. advised bash appends advice and preserves details", async () => {
		const register = await loadExtension();
		const { api, handlers } = makeFakePi();
		register(api);

		const origContent = [
			{ type: "text", text: "CONTAINER ID   IMAGE\n" },
			{ type: "text", text: "abc123         alpine\n" },
		];
		const origDetails = { truncation: { truncated: false }, fullOutputPath: "/tmp/bash-out.log" };

		const callRes = await emitToolCall(handlers, {
			type: "tool_call",
			toolCallId: "adv-1",
			toolName: "bash",
			input: { command: "docker ps" },
		});
		assert.equal(callRes, undefined, "advised bash tool_call must return undefined (never block)");

		const { rawPatch, merged } = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "adv-1",
			toolName: "bash",
			input: { command: "docker ps" },
			content: origContent,
			details: origDetails,
			isError: false,
		});
		assert.ok(rawPatch && typeof rawPatch === "object", "advised bash tool_result must return a patch object");
		assert.ok(Array.isArray(rawPatch.content), "tool_result patch must return content array");
		assert.equal(rawPatch.content.length, origContent.length + 1, "must append exactly one block");
		assert.deepEqual(rawPatch.content.slice(0, origContent.length), origContent, "original blocks must be preserved");
		const appended = rawPatch.content.at(-1);
		assert.equal(appended.type, "text", "appended block must be a text block");
		assert.ok(appended.text.includes("mux-job"), `advice must mention mux-job: ${appended.text}`);
		assert.ok(appended.text.includes("job_wait"), `advice must mention job_wait: ${appended.text}`);
		assert.match(appended.text.toLowerCase(), /\bdocker\b/, `advice must name category: ${appended.text}`);
		assert.deepEqual(merged.details, origDetails, "bash details must be preserved");

		// Map entry must be consumed by tool_result (a duplicate tool_result sees nothing).
		const second = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "adv-1",
			toolName: "bash",
			input: { command: "docker ps" },
			content: origContent,
			details: origDetails,
			isError: false,
		});
		assert.equal(second.rawPatch, undefined, "consumed toolCallId must not advise twice");

		// Pi's bash timeout does not suppress advice.
		const timeoutCall = await emitToolCall(handlers, {
			type: "tool_call",
			toolCallId: "adv-timeout",
			toolName: "bash",
			input: { command: "pytest", timeout: 30 },
		});
		assert.equal(timeoutCall, undefined);
		const timeoutRes = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "adv-timeout",
			toolName: "bash",
			input: { command: "pytest", timeout: 30 },
			content: [{ type: "text", text: "ok" }],
			details: undefined,
			isError: false,
		});
		assert.ok(timeoutRes.rawPatch?.content?.at(-1)?.text.includes("job_wait"), "timeout must not suppress advice");
		assert.match(timeoutRes.rawPatch.content.at(-1).text.toLowerCase(), /\btests\b/);

		// Fallback to python3 on PATH when recorded ~/.local/lib/loomatic/python3 is absent.
		unlinkSync(recordedPython);
		const fbCall = await emitToolCall(handlers, {
			type: "tool_call",
			toolCallId: "adv-fallback",
			toolName: "bash",
			input: { command: "ssh tuxedo uptime" },
		});
		assert.equal(fbCall, undefined);
		const fbRes = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "adv-fallback",
			toolName: "bash",
			input: { command: "ssh tuxedo uptime" },
			content: [{ type: "text", text: "up 1 day" }],
			details: origDetails,
			isError: false,
		});
		assert.ok(fbRes.rawPatch?.content?.at(-1)?.text.includes("job_wait"), "fallback to PATH python3 must still advise");
		assert.match(fbRes.rawPatch.content.at(-1).text.toLowerCase(), /\bremote\b/);
		assert.deepEqual(fbRes.merged.details, origDetails);
	});

	// Item 8: safe commands spawn no process (spy interpreter stays unrun).
	await runCase("8. safe commands spawn no python process", async () => {
		const register = await loadExtension();
		const { api, handlers } = makeFakePi();
		register(api);

		const spyLog = path.join(base, "spy-safe.log");
		const spyScript = `#!/bin/sh\necho "$*" >> '${spyLog}'\nexec '${realPython}' "$@"\n`;
		writeExecutable(recordedPython, spyScript);
		writeExecutable(path.join(fakeBin, "python3"), spyScript);
		process.env.PATH = `${fakeBin}:${prevEnv.PATH ?? "/usr/bin:/bin"}`;

		for (const [idx, cmd] of ["git status", "ls -la", "rg -n foo scripts/", "uptime"].entries()) {
			const id = `safe-${idx}`;
			const c = await emitToolCall(handlers, {
				type: "tool_call",
				toolCallId: id,
				toolName: "bash",
				input: { command: cmd },
			});
			assert.equal(c, undefined, `safe command must not block: ${cmd}`);
			const r = await emitToolResult(handlers, {
				type: "tool_result",
				toolCallId: id,
				toolName: "bash",
				input: { command: cmd },
				content: [{ type: "text", text: "ok" }],
				details: undefined,
				isError: false,
			});
			assert.equal(r.rawPatch, undefined, `safe command must not modify tool_result: ${cmd}`);
		}

		// Non-bash tool with a candidate word also spawns nothing.
		const nonBashCall = await emitToolCall(handlers, {
			type: "tool_call",
			toolCallId: "read-1",
			toolName: "read",
			input: { path: "docker-compose.yml", command: "docker ps" },
		});
		assert.equal(nonBashCall, undefined);
		const nonBashRes = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "read-1",
			toolName: "read",
			input: { path: "docker-compose.yml" },
			content: [{ type: "text", text: "services:" }],
			details: undefined,
			isError: false,
		});
		assert.equal(nonBashRes.rawPatch, undefined);

		assert.equal(existsSync(spyLog), false, "safe commands and non-bash tools must not spawn python");

		// Prefilter hit that classifier declines ("echo docker") returns undefined from tool_result.
		await emitToolCall(handlers, {
			type: "tool_call",
			toolCallId: "echo-docker",
			toolName: "bash",
			input: { command: "echo docker" },
		});
		const echoRes = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "echo-docker",
			toolName: "bash",
			input: { command: "echo docker" },
			content: [{ type: "text", text: "docker\n" }],
			details: undefined,
			isError: false,
		});
		assert.equal(echoRes.rawPatch, undefined, "non-advised prefilter hit must not modify tool_result");

		// Sanity check: spy actually records calls when python IS spawned.
		if (existsSync(spyLog)) unlinkSync(spyLog);
		await emitToolCall(handlers, {
			type: "tool_call",
			toolCallId: "sanity-docker",
			toolName: "bash",
			input: { command: "docker ps" },
		});
		const sanityRes = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "sanity-docker",
			toolName: "bash",
			input: { command: "docker ps" },
			content: [{ type: "text", text: "ok" }],
			details: undefined,
			isError: false,
		});
		assert.ok(sanityRes.rawPatch?.content?.at(-1)?.text.includes("mux-job"));
		assert.equal(existsSync(spyLog), true, "spy python must record invocation on advised command");
	});

	// Item 9: classifier runs concurrently; slow interpreter does not delay tool_call.
	await runCase("9. slow classifier runs concurrently without delaying tool_call", async () => {
		const register = await loadExtension();
		const { api, handlers } = makeFakePi();
		register(api);

		writeExecutable(recordedPython, `#!/bin/sh\nsleep 0.5\nexec '${realPython}' "$@"\n`);

		const t0 = Date.now();
		const callRes = await emitToolCall(handlers, {
			type: "tool_call",
			toolCallId: "slow-1",
			toolName: "bash",
			input: { command: "docker ps" },
		});
		const callElapsed = Date.now() - t0;
		assert.equal(callRes, undefined, "tool_call must return undefined");
		assert.ok(callElapsed < 250, `tool_call must not wait for 500ms classifier (took ${callElapsed}ms)`);

		const res = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "slow-1",
			toolName: "bash",
			input: { command: "docker ps" },
			content: [{ type: "text", text: "ok" }],
			details: undefined,
			isError: false,
		});
		assert.ok(
			res.rawPatch?.content?.at(-1)?.text.includes("job_wait"),
			"tool_result must receive advice from the concurrently started classifier",
		);
	});

	// Item 10: hanging, crashing or missing classifier fails open within the timeout bound.
	await runCase("10. hanging or crashing classifier fails open within timeout bound", async () => {
		const register = await loadExtension();
		const { api, handlers } = makeFakePi();
		register(api);

		// (a) Crashing interpreter -> tool_result returns undefined promptly.
		writeExecutable(recordedPython, "#!/bin/sh\necho 'boom' >&2\nexit 1\n");
		await emitToolCall(handlers, {
			type: "tool_call",
			toolCallId: "crash-1",
			toolName: "bash",
			input: { command: "docker ps" },
		});
		const crashStart = Date.now();
		const crashRes = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "crash-1",
			toolName: "bash",
			input: { command: "docker ps" },
			content: [{ type: "text", text: "ok" }],
			details: undefined,
			isError: false,
		});
		assert.equal(crashRes.rawPatch, undefined, "crashing classifier must fail open (undefined)");
		assert.ok(Date.now() - crashStart < 2000, "crashing classifier must resolve promptly");

		// (b) Missing script -> tool_result returns undefined promptly.
		unlinkSync(recordedPython);
		symlinkSync(realPython, recordedPython);
		unlinkSync(installedAdvice);
		await emitToolCall(handlers, {
			type: "tool_call",
			toolCallId: "missing-1",
			toolName: "bash",
			input: { command: "docker ps" },
		});
		const missingRes = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "missing-1",
			toolName: "bash",
			input: { command: "docker ps" },
			content: [{ type: "text", text: "ok" }],
			details: undefined,
			isError: false,
		});
		assert.equal(missingRes.rawPatch, undefined, "missing script must fail open (undefined)");

		// (c) Hanging interpreter -> tool_result returns undefined within the timeout bound (~5 s, < 10 s).
		copyFileSync(adviceScriptSource, installedAdvice);
		writeExecutable(recordedPython, "#!/bin/sh\nexec sleep 30\n");
		const hangStart = Date.now();
		const hangCall = await emitToolCall(handlers, {
			type: "tool_call",
			toolCallId: "hang-1",
			toolName: "bash",
			input: { command: "docker ps" },
		});
		assert.equal(hangCall, undefined);
		assert.ok(Date.now() - hangStart < 250, "hanging classifier must not block tool_call");
		const hangRes = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "hang-1",
			toolName: "bash",
			input: { command: "docker ps" },
			content: [{ type: "text", text: "ok" }],
			details: undefined,
			isError: false,
		});
		const hangElapsed = Date.now() - hangStart;
		assert.equal(hangRes.rawPatch, undefined, "hanging classifier past timeout must return undefined");
		assert.ok(hangElapsed < 10_000, `hanging classifier must time out within 10s bound (took ${hangElapsed}ms)`);
	});

	// Item 11: blocked call (lane-authority blocks, tool_result never fires) -> tool_execution_end clears map entry.
	await runCase("11. blocked call cleans up pending entry on tool_execution_end", async () => {
		const registerAdvice = await loadExtension();
		const { default: registerGuard } = await import(pathToFileURL(path.join(packageDir, "lane-authority.ts")).href);

		// Install lane guard + lane_auth package in temporary HOME so real lane-authority blocks.
		copyFileSync(guardScriptSource, installedGuard);
		cpSync(path.join(root, "mux/lib/lane_auth"), path.join(path.dirname(installedGuard), "lane_auth"), {
			recursive: true,
			filter: (src) => !src.includes("__pycache__"),
		});
		process.env.LOOMATIC_LANE = "lane-pi";
		process.env.LOOMATIC_LANE_ALLOW = "";
		process.env.GIT_CONFIG_GLOBAL = "/dev/null";

		// Register foreground-advice BEFORE lane-authority so foreground-advice's tool_call starts a pending
		// classification, then lane-authority blocks the call and Pi skips tool_result.
		const { api, handlers } = makeFakePi();
		registerAdvice(api);
		assert.ok(
			(handlers.get("tool_execution_end")?.length ?? 0) >= 1,
			"foreground-advice must register a tool_execution_end handler to clean up blocked/aborted calls",
		);
		registerGuard(api);

		const callEvent = {
			type: "tool_call",
			toolCallId: "blocked-1",
			toolName: "bash",
			input: { command: "gh pr merge 1 && docker ps" },
		};
		const callRes = await emitToolCall(handlers, callEvent, { cwd: base });
		assert.equal(callRes?.block, true, "lane-authority must block unauthorized gh pr merge in a lane");

		// Pi skips execution and tool_result, and finalizes with tool_execution_end.
		await emitToolExecutionEnd(handlers, {
			type: "tool_execution_end",
			toolCallId: "blocked-1",
			toolName: "bash",
			result: { content: [{ type: "text", text: callRes.reason }] },
			isError: true,
		});

		// Give the background classifier time to finish; if the entry was leaked instead of deleted,
		// a probe tool_result for blocked-1 would return the advice.
		await new Promise((resolve) => setTimeout(resolve, 250));
		const probe = await emitToolResult(handlers, {
			type: "tool_result",
			toolCallId: "blocked-1",
			toolName: "bash",
			input: { command: "gh pr merge 1 && docker ps" },
			content: [{ type: "text", text: "probe" }],
			details: undefined,
			isError: false,
		});
		assert.equal(probe.rawPatch, undefined, "tool_execution_end must remove pending entry so no state leaks");
	});

	// Item 12: source uses no spawnSync/execFileSync; package.json pi.extensions & files invariants.
	await runCase("12. source sync-spawn ban and package.json manifest invariants", async () => {
		const pkg = JSON.parse(readFileSync(packageJsonPath, "utf8"));
		assert.equal(pkg.private, true, "loomatic-core must stay private");
		assert.equal(pkg.publishConfig, undefined, "loomatic-core must have no publishConfig");
		assert.ok(
			Array.isArray(pkg.pi?.extensions) && pkg.pi.extensions.includes("./foreground-advice.ts"),
			`package.json pi.extensions must include './foreground-advice.ts', got ${JSON.stringify(pkg.pi?.extensions)}`,
		);
		assert.ok(
			Array.isArray(pkg.files) && pkg.files.includes("foreground-advice.ts"),
			`package.json files must include 'foreground-advice.ts', got ${JSON.stringify(pkg.files)}`,
		);

		assert.ok(existsSync(extensionPath), `missing Pi extension file: ${extensionPath}`);
		const source = readFileSync(extensionPath, "utf8");
		assert.ok(!source.includes("spawnSync"), "foreground-advice.ts must use async spawn, not spawnSync");
		assert.ok(!source.includes("execFileSync"), "foreground-advice.ts must not use execFileSync");

		const register = await loadExtension();
		const { api, handlers, registered } = makeFakePi();
		register(api);
		for (const [kind, items] of Object.entries(registered)) {
			assert.equal(items.length, 0, `foreground-advice.ts must register no ${kind}`);
		}
		assert.ok(handlers.has("tool_call"), "must register tool_call");
		assert.ok(handlers.has("tool_result"), "must register tool_result");
		assert.ok(handlers.has("tool_execution_end"), "must register tool_execution_end");
		assert.equal(handlers.has("session_before_compact"), false, "must not hook session_before_compact");
		assert.equal(handlers.has("context_with_system"), false, "must not hook context_with_system");
	});

	const passed = results.filter((r) => r.ok).length;
	const failed = results.length - passed;
	if (failed > 0) {
		console.error(`FAIL test_foreground_advice_pi.mjs (${passed} passed, ${failed} failed)`);
		process.exitCode = 1;
	} else {
		console.log(`PASS test_foreground_advice_pi.mjs (${passed}/${results.length})`);
	}
} finally {
	for (const [key, value] of Object.entries(prevEnv)) {
		if (value === undefined) delete process.env[key];
		else process.env[key] = value;
	}
	rmSync(base, { recursive: true, force: true });
}
