#!/usr/bin/env node
// Hermetic test of loomatic-core's root-notify.ts: against a fake ntfy server on 127.0.0.1 and a
// temporary HOME holding the real tools/mux/lib/mux_notify.py, a Pi root's ask_user_question call delivers its question,
// a Pi lane (LOOMATIC_LANE) sends nothing and spawns nothing, nothing is spawned while notify is off, and the
// tool_call handler returns at once (it never blocks the question). The notifier runs on the recorded interpreter
// (~/.local/lib/loomatic/python3), never a python3 on PATH: without it nothing is spawned, even with one on PATH.
// It also holds the helpers moved from the retired lane-authority.ts (#167): defaultPython, usablePython, inLane.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { copyFileSync, mkdirSync, mkdtempSync, rmSync, symlinkSync, unlinkSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const mod = await import(`${root}/pi-packages/pi-loomatic-core/root-notify.ts`);
const { default: register, defaultPython, inLane, notifyQuestion, shouldNotify, usablePython, QUESTION_TOOL } = mod;

const requests = [];
const server = createServer((req, res) => {
	let body = "";
	req.on("data", (chunk) => (body += chunk));
	req.on("end", () => {
		requests.push({ url: req.url, body: JSON.parse(body || "{}") });
		res.writeHead(200, { "Content-Type": "application/json" });
		res.end('{"id":"x"}');
	});
});
await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
const url = `http://127.0.0.1:${server.address().port}`;

const base = mkdtempSync(path.join(tmpdir(), "pi-root-notify-"));
const home = path.join(base, "home");
const state = path.join(base, "state");
const bin = path.join(base, "bin");
mkdirSync(path.join(home, ".local/lib/mux"), { recursive: true });
mkdirSync(bin);
writeFileSync(path.join(bin, "rex"), "#!/bin/sh\nexit 1\n", { mode: 0o755 }); // never the machine's own Rex
for (const name of ["mux_notify.py", "mux_shared.py"]) { // the notifier and, beside it, what it imports
	copyFileSync(path.join(root, "tools/mux/lib", name), path.join(home, ".local/lib/mux", name));
}
const config = path.join(home, ".config/mux/notify.toml");
mkdirSync(path.dirname(config), { recursive: true });
// XDG_CONFIG_HOME too: a CI runner (GitHub's Ubuntu image) exports its own, which would point the notifier at the
// runner's config instead of this temporary HOME once the extension reads process.env.
const env = (extra = {}) => ({ HOME: home, XDG_CONFIG_HOME: path.join(home, ".config"), XDG_STATE_HOME: state,
	PATH: `${bin}:${process.env.PATH}`, LANG: "C.UTF-8",
	MUX_NOTIFY_SYNC: "1", ...extra });
const ask = { questions: [{ question: "Merge the release branch?", header: "Release",
	options: [{ label: "Merge", description: "HIDDEN" }, { label: "Wait", description: "HIDDEN" }] }] };
const until = async (check, ms = 10_000) => {
	const end = Date.now() + ms;
	while (!check() && Date.now() < end) await new Promise((resolve) => setTimeout(resolve, 50));
};
const settle = () => new Promise((resolve) => setTimeout(resolve, 800));

try {
	// Off (no config): nothing to spawn.
	assert.equal(shouldNotify(env()), false);
	assert.equal(notifyQuestion(ask, base, { env: env() }), false);
	writeFileSync(config, `enabled = false\nserver = "${url}"\ntopic = "pi-test"\n`);
	assert.equal(notifyQuestion(ask, base, { env: env() }), false);

	writeFileSync(config, `enabled = true\nserver = "${url}"\ntopic = "pi-test"\n`);
	// No recorded interpreter: nothing spawned, even with a python3 on PATH (it may be macOS's 3.9).
	assert.equal(shouldNotify(env()), true);
	assert.equal(notifyQuestion(ask, base, { env: env() }), false, "no recorded interpreter: nothing spawned");
	const realPython = execFileSync("python3", ["-c", "import sys; print(sys.executable)"], { encoding: "utf8" }).trim();
	mkdirSync(path.join(home, ".local/lib/loomatic"), { recursive: true });
	symlinkSync(realPython, path.join(home, ".local/lib/loomatic/python3"));
	// A lane: never spawns, never sends (including unnamed LOOMATIC_LANE_SHIMS and pre-rename DOTFILES_LANE*).
	for (const lane of [
		{ LOOMATIC_LANE: "lane-pi" },
		{ LOOMATIC_LANE_SHIMS: "/tmp/fake-shims" },
		{ DOTFILES_LANE: "lane-old" },
		{ DOTFILES_LANE_SHIMS: "/tmp/fake-shims" },
	]) {
		assert.equal(shouldNotify(env(lane)), false, JSON.stringify(lane));
		assert.equal(notifyQuestion(ask, base, { env: env(lane) }), false, JSON.stringify(lane));
	}
	await settle();
	assert.equal(requests.length, 0, "a Pi lane must send nothing");

	// The helpers moved from lane-authority.ts (#167). inLane: LOOMATIC_LANE, the shims of a lane started before the
	// guard's retirement, and the pre-rename DOTFILES_LANE*; an empty value is no lane.
	assert.equal(inLane({ LOOMATIC_LANE: "lane-pi" }), true);
	assert.equal(inLane({ LOOMATIC_LANE: "" }), false);
	assert.equal(inLane({}), false);
	for (const lane of [{ LOOMATIC_LANE_SHIMS: "/tmp/fake-shims" }, { DOTFILES_LANE: "lane-old" },
		{ DOTFILES_LANE_SHIMS: "/tmp/fake-shims" }]) {
		assert.equal(inLane(lane), true, JSON.stringify(lane));
	}
	// defaultPython is the recorded link, whatever the former one (~/.local/lib/dotfiles/python3) is; usablePython
	// takes an executable regular file only (a missing path, a directory, a dangling link or a file without x is not).
	const recordedPython = path.join(home, ".local/lib/loomatic/python3");
	const legacyPython = path.join(home, ".local/lib/dotfiles/python3");
	mkdirSync(path.dirname(legacyPython), { recursive: true });
	symlinkSync(realPython, legacyPython);
	assert.equal(defaultPython({ HOME: home }), recordedPython, "the recorded link, whatever the former one is");
	assert.equal(usablePython(recordedPython), true);
	const probe = path.join(base, "python-probe");
	assert.equal(usablePython(probe), false, "a missing interpreter");
	mkdirSync(probe);
	assert.equal(usablePython(probe), false, "a directory");
	rmSync(probe, { recursive: true });
	symlinkSync(path.join(base, "no-such-python"), probe);
	assert.equal(usablePython(probe), false, "a dangling link");
	unlinkSync(probe);
	writeFileSync(probe, "#!/bin/sh\nexit 0\n", { mode: 0o644 });
	assert.equal(usablePython(probe), false, "a file without x");
	rmSync(probe);
	unlinkSync(legacyPython);

	// A root: delivered through the notifier, question and options only.
	assert.equal(notifyQuestion(ask, base, { env: env() }), true);
	await until(() => requests.length === 1);
	assert.equal(requests.length, 1, "a Pi root must deliver its question");
	const sent = requests[0].body;
	assert.equal(sent.topic, "pi-test");
	assert.match(sent.title, /^Pi root in pi-root-notify-\w+ asks$/);
	assert.match(sent.message, /\[Release\] Merge the release branch\?/);
	assert.match(sent.message, /1\. Merge/);
	assert.doesNotMatch(sent.message, /HIDDEN/);

	// The extension: only the question tool, and the handler returns without waiting for the send.
	const handlers = new Map();
	register({ on: (name, handler) => handlers.set(name, handler) });
	assert.deepEqual([...handlers.keys()], ["tool_call"]);
	const saved = { ...process.env };
	Object.assign(process.env, env());
	// mux_shared.LANE_MARKERS: inherited lane state must not make this synthetic Pi root look like a lane.
	for (const marker of ["LOOMATIC_LANE", "LOOMATIC_LANE_SHIMS", "LOOMATIC_LANE_PYTHON",
		"LOOMATIC_LANE_GENERATION", "LOOMATIC_LANE_SERVICE"]) delete process.env[marker];
	delete process.env.REX_BLOCK;
	try {
		const reply = await handlers.get("tool_call")({ toolName: "bash", input: { command: "ls" } }, { cwd: base });
		assert.equal(reply, undefined);
		await settle();
		assert.equal(requests.length, 1, "other tools send nothing");
		const started = Date.now();
		const answer = await handlers.get("tool_call")({ toolName: QUESTION_TOOL, input: ask }, { cwd: base });
		assert.equal(answer, undefined, "the question is never blocked");
		assert.ok(Date.now() - started < 500, "the handler does not wait for the notifier");
		await until(() => requests.length === 2);
		assert.equal(requests.length, 2);
		process.env.LOOMATIC_LANE = "lane-pi";
		await handlers.get("tool_call")({ toolName: QUESTION_TOOL, input: ask }, { cwd: base });
		await settle();
		assert.equal(requests.length, 2, "the extension in a lane sends nothing");
	} finally {
		for (const key of Object.keys(process.env)) if (!(key in saved)) delete process.env[key];
		Object.assign(process.env, saved);
	}
	console.log(JSON.stringify({ status: "PASS", rootDelivered: true, laneSilent: true, offSilent: true }));
} finally {
	server.close();
	rmSync(base, { recursive: true, force: true });
}
