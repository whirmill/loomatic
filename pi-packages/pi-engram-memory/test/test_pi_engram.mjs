#!/usr/bin/env node
// Hermetic public-contract tests for the thin Pi Engram extension.  The extension
// must invoke the shared loomem installation (~/.local/bin/loomem, the engram-memory
// component's Go command, run as itself; never its former name
// ~/.local/bin/agent-memory, which loomem refuses since v0.4.0, #334), not a second
// CLI assembled into this package nor an interpreter.
import assert from "node:assert/strict";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import test from "node:test";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const extension = path.join(root, "pi-packages/pi-engram-memory/extensions/engram.ts");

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
const installedCli = path.join(home, ".local/bin/loomem");
const formerCli = path.join(home, ".local/bin/agent-memory");

/** A fake installed CLI at target (mode: its file mode): records the path it ran as, its arguments and stdin. */
function writeFakeCli(mode = 0o755, target = installedCli) {
	mkdirSync(path.dirname(target), { recursive: true });
	const fake = path.join(base, "fake-agent-memory.mjs");
	writeFileSync(fake, `
import { appendFileSync, readFileSync } from "node:fs";
const [cli, ...args] = process.argv.slice(2);
const stdin = readFileSync(0, "utf8");
appendFileSync(process.env.PI_ENGRAM_TEST_CALLS, JSON.stringify({ cli, args, stdin }) + "\\n");
process.stdout.write(JSON.stringify({ enabled: true, context: "Durable notes: fixture" }));
`);
	writeFileSync(target, `#!/bin/sh\nexec ${JSON.stringify(process.execPath)} ${JSON.stringify(fake)} "$0" "$@"\n`);
	chmodSync(target, mode);
}

function reset() {
	rmSync(path.join(home, ".local"), { recursive: true, force: true });
	rmSync(calls, { force: true });
	process.env.HOME = home;
	process.env.PI_ENGRAM_TEST_CALLS = calls;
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

test("the extension resolves and runs the installed loomem CLI", async () => {
	reset();
	writeFakeCli();
	const loaded = await loadExtension();
	const subject = instance();
	loaded.default(subject.pi);

	const event = await recall(subject);
	assert.equal(event.systemPromptOptions.sections.engram_memory, "Durable notes: fixture",
		"a successful recall must be injected");
	const [call] = readFileSync(calls, "utf8").trim().split("\n").map(JSON.parse);
	assert.deepEqual(call, { cli: installedCli, args: ["recall", "--source", "startup"], stdin: "" });
});

// #334 (v0.4.0): the former name agent-memory is no fallback: with a loomem that is missing, a directory or not
// executable the extension stays silent and never runs agent-memory, even an executable one; loomem runs whenever it
// is usable.
test("the extension never falls back to the former agent-memory CLI", async () => {
	for (const loomem of ["absent", "directory", "not executable", "usable"]) {
		reset();
		writeFakeCli(0o755, formerCli);
		if (loomem === "directory") mkdirSync(installedCli, { recursive: true });
		if (loomem === "not executable") writeFakeCli(0o644);
		if (loomem === "usable") writeFakeCli();
		const loaded = await loadExtension();
		const subject = instance();
		loaded.default(subject.pi);

		const event = await recall(subject);
		if (loomem !== "usable") {
			assert.equal(event.systemPromptOptions.sections.engram_memory, undefined, loomem);
			assert.equal(existsSync(calls), false, `${loomem}: agent-memory must not be spawned`);
			continue;
		}
		assert.equal(event.systemPromptOptions.sections.engram_memory, "Durable notes: fixture", loomem);
		const ran = readFileSync(calls, "utf8").trim().split("\n").map(JSON.parse).map((call) => call.cli);
		assert.deepEqual(ran, [installedCli], loomem);
	}
});

test("the extension never runs the former Python CLI or an interpreter", async () => {
	reset();
	// The Python era's files, as an earlier sync left them: never used.
	const former = path.join(home, ".local/share/agent-memory/engram_memory.py");
	const python = path.join(home, ".local/lib/loomatic/python3");
	for (const file of [former, python]) {
		mkdirSync(path.dirname(file), { recursive: true });
		writeFileSync(file, `#!/bin/sh\necho ran >> ${JSON.stringify(calls)}\n`);
		chmodSync(file, 0o755);
	}
	const loaded = await loadExtension();
	const subject = instance();
	loaded.default(subject.pi);

	const ctx = context();
	const event = { systemPromptOptions: { sections: {} } };
	await subject.handlers.get("before_agent_start")(event, ctx);
	assert.deepEqual(event.systemPromptOptions.sections, {});
	assert.equal(existsSync(calls), false, "the former CLI or interpreter must not be spawned");
	assert.deepEqual(ctx.notices, [], "no installed CLI: silent");
});

test("the extension is silent when the installed loomem CLI is absent", async () => {
	reset();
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

test("the extension ignores an installed loomem CLI directory", async () => {
	reset();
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

test("the extension ignores an installed loomem CLI that is not executable", async () => {
	reset();
	writeFakeCli(0o644);
	const loaded = await loadExtension();
	const subject = instance();
	loaded.default(subject.pi);

	const ctx = context();
	const event = { systemPromptOptions: { sections: {} } };
	await subject.handlers.get("before_agent_start")(event, ctx);
	assert.deepEqual(event.systemPromptOptions.sections, {});
	assert.equal(existsSync(calls), false, "a CLI without x must not be spawned");
	assert.deepEqual(ctx.notices, [], "a CLI without x must not notify");
});

test("a compaction checkpoint goes to the installed CLI on stdin", async () => {
	reset();
	writeFakeCli();
	const loaded = await loadExtension();
	const subject = instance();
	loaded.default(subject.pi);

	const ctx = context();
	await subject.handlers.get("session_compact")({ compactionEntry: { summary: "  Goal: fixture  " } }, ctx);
	const [call] = readFileSync(calls, "utf8").trim().split("\n").map(JSON.parse);
	assert.deepEqual(call, { cli: installedCli, args: ["checkpoint"], stdin: "Goal: fixture" });
});
