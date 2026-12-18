#!/usr/bin/env node
// Hermetic public-contract tests for the thin Pi Engram extension.  The extension
// must invoke the shared agent-memory installation, not a second CLI assembled
// into this package; pi-memory remains a compatibility alias to that same CLI.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import test from "node:test";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const extension = path.join(root, "pi-packages/pi-engram-memory/extensions/engram.ts");
const launcher = path.join(root, "tools/engram/bin/pi-memory");

// Pi supplies types at runtime; the extension's public event wiring only needs
// this small recorder in a standalone Node test.
registerHooks({
	resolve(specifier, context, next) {
		if (specifier === "@earendil-works/pi-coding-agent") {
			return { url: `data:text/javascript,${encodeURIComponent("export {};")}`, shortCircuit: true };
		}
		return next(specifier, context);
	},
});

const savedHome = process.env.HOME;
const base = mkdtempSync(path.join(tmpdir(), "pi-engram-memory-"));
const home = path.join(base, "home");
const calls = path.join(base, "calls.jsonl");
const python = path.join(home, ".local/lib/loomatic/python3");
const installedCli = path.join(home, ".local/share/agent-memory/engram_memory.py");

function writeFakePython() {
	mkdirSync(path.dirname(python), { recursive: true });
	const fake = path.join(base, "fake-python.mjs");
	writeFileSync(fake, `
import { appendFileSync } from "node:fs";
const [cli, ...args] = process.argv.slice(2);
appendFileSync(process.env.PI_ENGRAM_TEST_CALLS, JSON.stringify({ cli, args }) + "\\n");
process.stdout.write(JSON.stringify({ enabled: true, context: "Durable notes: fixture" }));
`);
	writeFileSync(python, `#!/bin/sh\nexec ${JSON.stringify(process.execPath)} ${JSON.stringify(fake)} "$@"\n`);
	chmodSync(python, 0o755);
}

function instance() {
	const handlers = new Map();
	const commands = new Map();
	return {
		pi: {
			on(event, handler) { handlers.set(event, handler); },
			registerCommand(name, command) { commands.set(name, command); },
		},
		handlers,
		commands,
	};
}

async function loadExtension() {
	// A query string gives every test fresh module state while retaining Node's
	// native TypeScript stripping for the checked-in extension.
	return import(`${pathToFileURL(extension).href}?test=${Math.random()}`);
}

function context() {
	const notices = [];
	return {
		cwd: base,
		hasUI: true,
		ui: { notify(message, level) { notices.push({ message, level }); } },
		notices,
	};
}

async function recall(subject) {
	const event = { systemPromptOptions: { sections: {} } };
	await subject.handlers.get("before_agent_start")(event, context());
	return event;
}

test.after(() => {
	if (savedHome === undefined) delete process.env.HOME;
	else process.env.HOME = savedHome;
	rmSync(base, { recursive: true, force: true });
});

test("the extension resolves and runs the installed agent-memory CLI", async () => {
	process.env.HOME = home;
	process.env.PI_ENGRAM_TEST_CALLS = calls;
	writeFakePython();
	mkdirSync(path.dirname(installedCli), { recursive: true });
	writeFileSync(installedCli, "# fixture installed agent-memory\n");
	const loaded = await loadExtension();
	const subject = instance();
	loaded.default(subject.pi);

	const event = await recall(subject);
	assert.ok(event.systemPromptOptions.sections.engram_memory, "a successful recall must be injected");
	const [call] = readFileSync(calls, "utf8").trim().split("\n").map(JSON.parse);
	assert.deepEqual(call, { cli: installedCli, args: ["recall", "--source", "startup"] });
});

test("the extension is silent when the installed agent-memory CLI is absent", async () => {
	rmSync(path.dirname(installedCli), { recursive: true, force: true });
	rmSync(calls, { force: true });
	process.env.HOME = home;
	process.env.PI_ENGRAM_TEST_CALLS = calls;
	writeFakePython();
	const loaded = await loadExtension();
	const subject = instance();
	loaded.default(subject.pi);

	const ctx = context();
	const event = { systemPromptOptions: { sections: {} } };
	await subject.handlers.get("before_agent_start")(event, ctx);
	assert.deepEqual(event.systemPromptOptions.sections, {});
	assert.equal(existsSync(calls), false, "a missing installed CLI must not be spawned");
	assert.deepEqual(ctx.notices, [], "a missing installed CLI must not notify");
});

test("the extension ignores an installed agent-memory CLI directory", async () => {
	rmSync(path.dirname(installedCli), { recursive: true, force: true });
	rmSync(calls, { force: true });
	process.env.HOME = home;
	process.env.PI_ENGRAM_TEST_CALLS = calls;
	writeFakePython();
	mkdirSync(installedCli, { recursive: true });
	const loaded = await loadExtension();
	const subject = instance();
	loaded.default(subject.pi);

	const ctx = context();
	const event = { systemPromptOptions: { sections: {} } };
	await subject.handlers.get("before_agent_start")(event, ctx);
	assert.deepEqual(event.systemPromptOptions.sections, {});
	assert.equal(existsSync(calls), false, "a CLI directory must not be spawned");
	assert.deepEqual(ctx.notices, [], "a CLI directory must not notify");
});

test("pi-memory forwards to the installed agent-memory CLI", () => {
	rmSync(calls, { force: true });
	rmSync(path.dirname(installedCli), { recursive: true, force: true });
	process.env.HOME = home;
	process.env.PI_ENGRAM_TEST_CALLS = calls;
	writeFakePython();
	mkdirSync(path.dirname(installedCli), { recursive: true });
	writeFileSync(installedCli, "# fixture installed agent-memory\n");
	execFileSync(launcher, ["status"], { env: process.env });
	const [call] = readFileSync(calls, "utf8").trim().split("\n").map(JSON.parse);
	assert.deepEqual(call, { cli: installedCli, args: ["status"] });
});
