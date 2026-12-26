#!/usr/bin/env node
// Hermetic test of loomatic-core's root-notify.ts: in a temporary HOME, a Pi root's ask_user_question call hands the
// question to the mux component's notifier (`~/.local/bin/loomux --as=loomux-notify hook pi`, a recording fake here:
// the notifier itself is tools/loomux/internal/notify's, tested there), a Pi lane (LOOMATIC_LANE) spawns nothing,
// nothing is spawned while notify is off, and the tool_call handler returns at once (it never blocks the question).
// notify.toml is the loomux one (the former ~/.config/mux one is not read since v0.2.0). Without the loomux binary nothing
// is spawned, never the former Python notifier (#311). It also holds the helpers moved from the retired
// lane-authority.ts (#167): usableExecutable (formerly usablePython), inLane.
import assert from "node:assert/strict";
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, symlinkSync, unlinkSync,
	writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const mod = await import(`${root}/pi-packages/pi-loomatic-core/root-notify.ts`);
const { default: register, configPath, inLane, notifyQuestion, shouldNotify, usableExecutable, QUESTION_TOOL } = mod;

const base = mkdtempSync(path.join(tmpdir(), "pi-root-notify-"));
const home = path.join(base, "home");
const calls = path.join(base, "calls");
mkdirSync(calls);
// A recording program: its arguments and stdin, one file per run (no network, no notifier of the machine's).
const recorder = (name) => `#!/bin/sh\nout="${calls}/$$"\nprintf '%s\\n' "${name}" "$@" > "$out.args"\n` +
	`cat > "$out.stdin"\nmv "$out.args" "$out.done"\n`;
const loomux = path.join(home, ".local/bin/loomux");
const former = path.join(home, ".local/lib/mux/mux_notify.py");
const python = path.join(home, ".local/lib/loomatic/python3");
for (const dir of [loomux, former, python]) mkdirSync(path.dirname(dir), { recursive: true });
const done = () => (existsSync(calls) ? readdirSync(calls).filter((name) => name.endsWith(".done")).sort() : []);
const runs = () => done().map((name) => ({
	args: readFileSync(path.join(calls, name), "utf8").trimEnd().split("\n"),
	stdin: JSON.parse(readFileSync(path.join(calls, name.replace(/\.done$/, ".stdin")), "utf8")),
}));
const clear = () => { rmSync(calls, { recursive: true, force: true }); mkdirSync(calls); };
const loomuxConfig = path.join(home, ".config/loomux/notify.toml");
const formerConfig = path.join(home, ".config/mux/notify.toml");
// XDG_CONFIG_HOME too: a CI runner (GitHub's Ubuntu image) exports its own, which would point the notifier at the
// runner's config instead of this temporary HOME once the extension reads process.env.
const env = (extra = {}) => ({ HOME: home, XDG_CONFIG_HOME: path.join(home, ".config"), PATH: process.env.PATH,
	LANG: "C.UTF-8", ...extra });
const ask = { questions: [{ question: "Merge the release branch?", header: "Release",
	options: [{ label: "Merge", description: "HIDDEN" }, { label: "Wait", description: "HIDDEN" }] }] };
const until = async (check, ms = 10_000) => {
	const end = Date.now() + ms;
	while (!check() && Date.now() < end) await new Promise((resolve) => setTimeout(resolve, 50));
};
const settle = () => new Promise((resolve) => setTimeout(resolve, 800));

try {
	// No notifier installed: nothing, whatever the config says.
	mkdirSync(path.dirname(loomuxConfig), { recursive: true });
	writeFileSync(loomuxConfig, "enabled = true\n");
	assert.equal(shouldNotify(env()), false, "no notifier installed");
	rmSync(loomuxConfig);

	writeFileSync(loomux, recorder("loomux"), { mode: 0o755 });
	// Off (no config): nothing to spawn.
	assert.equal(shouldNotify(env()), false);
	assert.equal(notifyQuestion(ask, base, { env: env() }), false);
	writeFileSync(loomuxConfig, "enabled = false\n");
	assert.equal(notifyQuestion(ask, base, { env: env() }), false);

	// The former ~/.config/mux one (#310, read until v0.2.0, its compatibility release) is not read: only the loomux one.
	rmSync(loomuxConfig);
	mkdirSync(path.dirname(formerConfig), { recursive: true });
	writeFileSync(formerConfig, "enabled = true\n");
	assert.equal(configPath(env()), loomuxConfig);
	assert.equal(shouldNotify(env()), false, "the former config switches nothing on");
	writeFileSync(loomuxConfig, "enabled = true\n");
	assert.equal(shouldNotify(env()), true, "the loomux config, on");

	// A lane: never spawns (including unnamed LOOMATIC_LANE_SHIMS and pre-rename DOTFILES_LANE*).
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
	assert.equal(runs().length, 0, "a Pi lane must spawn nothing");

	// An owner-facing lane (#490) hands its question over as a root does: the marker is exactly "user", beside the
	// lane's name; any other value, or the marker without a name, spawns nothing.
	for (const lane of [
		{ LOOMATIC_LANE: "own-a", LOOMATIC_LANE_REPORTS_TO: "" },
		{ LOOMATIC_LANE: "own-a", LOOMATIC_LANE_REPORTS_TO: "block:01" },
		{ LOOMATIC_LANE: "own-a", LOOMATIC_LANE_REPORTS_TO: "user " },
		{ LOOMATIC_LANE_SHIMS: "/tmp/fake-shims", LOOMATIC_LANE_REPORTS_TO: "user" },
	]) assert.equal(shouldNotify(env(lane)), false, JSON.stringify(lane));
	const owner = { LOOMATIC_LANE: "own-a", LOOMATIC_LANE_REPORTS_TO: "user" };
	assert.equal(shouldNotify(env(owner)), true, "an owner-facing lane notifies");
	assert.equal(notifyQuestion(ask, base, { env: env(owner) }), true);
	await until(() => runs().length === 1);
	assert.deepEqual(runs().map((run) => [run.args, run.stdin]),
		[[["loomux", "--as=loomux-notify", "hook", "pi"], { input: ask, cwd: base }]]);
	clear();

	// An advisor lane (#545) hands its question over too: the marker is exactly "owner", beside the lane's name; any
	// other value, a reports_to of "owner", or the marker without a name, spawns nothing.
	for (const lane of [
		{ LOOMATIC_LANE: "adv-a", LOOMATIC_LANE_NOTIFY: "" },
		{ LOOMATIC_LANE: "adv-a", LOOMATIC_LANE_NOTIFY: "user" },
		{ LOOMATIC_LANE: "adv-a", LOOMATIC_LANE_NOTIFY: "owner " },
		{ LOOMATIC_LANE: "adv-a", LOOMATIC_LANE_REPORTS_TO: "owner" },
		{ LOOMATIC_LANE_SHIMS: "/tmp/fake-shims", LOOMATIC_LANE_NOTIFY: "owner" },
	]) assert.equal(shouldNotify(env(lane)), false, JSON.stringify(lane));
	const adviser = { LOOMATIC_LANE: "adv-a", LOOMATIC_LANE_NOTIFY: "owner" };
	assert.equal(shouldNotify(env(adviser)), true, "an advisor lane notifies");
	assert.equal(notifyQuestion(ask, base, { env: env(adviser) }), true);
	await until(() => runs().length === 1);
	assert.deepEqual(runs().map((run) => [run.args, run.stdin]),
		[[["loomux", "--as=loomux-notify", "hook", "pi"], { input: ask, cwd: base }]]);
	clear();

	// The helpers moved from lane-authority.ts (#167). inLane: LOOMATIC_LANE, the shims of a lane started before the
	// guard's retirement, and the pre-rename DOTFILES_LANE*; an empty value is no lane.
	assert.equal(inLane({ LOOMATIC_LANE: "lane-pi" }), true);
	assert.equal(inLane({ LOOMATIC_LANE: "" }), false);
	assert.equal(inLane({}), false);
	for (const lane of [{ LOOMATIC_LANE_SHIMS: "/tmp/fake-shims" }, { DOTFILES_LANE: "lane-old" },
		{ DOTFILES_LANE_SHIMS: "/tmp/fake-shims" }]) {
		assert.equal(inLane(lane), true, JSON.stringify(lane));
	}
	// usableExecutable takes an executable regular file only (a missing path, a directory, a dangling link or a file
	// without x is not).
	const probe = path.join(base, "loomux-probe");
	writeFileSync(probe, "#!/bin/sh\nexit 0\n", { mode: 0o755 });
	assert.equal(usableExecutable(probe), true);
	rmSync(probe);
	assert.equal(usableExecutable(probe), false, "a missing file");
	mkdirSync(probe);
	assert.equal(usableExecutable(probe), false, "a directory");
	rmSync(probe, { recursive: true });
	symlinkSync(path.join(base, "no-such-loomux"), probe);
	assert.equal(usableExecutable(probe), false, "a dangling link");
	unlinkSync(probe);
	writeFileSync(probe, "#!/bin/sh\nexit 0\n", { mode: 0o644 });
	assert.equal(usableExecutable(probe), false, "a file without x");
	rmSync(probe);

	// A root: the question goes to the loomux notifier, as the hook's payload on stdin.
	assert.equal(notifyQuestion(ask, base, { env: env() }), true);
	await until(() => runs().length === 1);
	assert.deepEqual(runs().map((run) => run.args), [["loomux", "--as=loomux-notify", "hook", "pi"]]);
	assert.deepEqual(runs()[0].stdin, { input: ask, cwd: base });

	// Without the loomux binary (a home of the Python era): nothing, even with the former Python notifier and the
	// recorded interpreter there (#311: no Python fallback).
	clear();
	unlinkSync(loomux);
	writeFileSync(former, "# the former notifier\n");
	writeFileSync(python, recorder("python"), { mode: 0o755 });
	assert.equal(shouldNotify(env()), false, "no loomux: off");
	assert.equal(notifyQuestion(ask, base, { env: env() }), false, "no loomux: nothing spawned");
	await settle();
	assert.equal(runs().length, 0, "the former Python notifier never runs");
	unlinkSync(former);
	unlinkSync(python);
	writeFileSync(loomux, recorder("loomux"), { mode: 0o755 });
	clear();

	// The extension: only the question tool, and the handler returns without waiting for the notifier.
	const handlers = new Map();
	register({ on: (name, handler) => handlers.set(name, handler) });
	assert.deepEqual([...handlers.keys()], ["tool_call"]);
	const saved = { ...process.env };
	Object.assign(process.env, env());
	// Inherited lane state must not make this synthetic Pi root look like a lane.
	for (const marker of ["LOOMATIC_LANE", "LOOMATIC_LANE_SHIMS", "LOOMATIC_LANE_PYTHON",
		"LOOMATIC_LANE_GENERATION", "LOOMATIC_LANE_SERVICE", "LOOMATIC_LANE_REPORTS_TO", "LOOMATIC_LANE_NOTIFY"])
		delete process.env[marker];
	delete process.env.REX_BLOCK;
	try {
		const reply = await handlers.get("tool_call")({ toolName: "bash", input: { command: "ls" } }, { cwd: base });
		assert.equal(reply, undefined);
		await settle();
		assert.equal(runs().length, 0, "other tools spawn nothing");
		const started = Date.now();
		const answer = await handlers.get("tool_call")({ toolName: QUESTION_TOOL, input: ask }, { cwd: base });
		assert.equal(answer, undefined, "the question is never blocked");
		assert.ok(Date.now() - started < 500, "the handler does not wait for the notifier");
		await until(() => runs().length === 1);
		assert.equal(runs().length, 1);
		process.env.LOOMATIC_LANE = "lane-pi";
		await handlers.get("tool_call")({ toolName: QUESTION_TOOL, input: ask }, { cwd: base });
		await settle();
		assert.equal(runs().length, 1, "the extension in a lane spawns nothing");
	} finally {
		for (const key of Object.keys(process.env)) if (!(key in saved)) delete process.env[key];
		Object.assign(process.env, saved);
	}
	console.log(JSON.stringify({ status: "PASS", rootHandedOver: true, noPythonFallback: true, laneSilent: true,
		offSilent: true }));
} finally {
	rmSync(base, { recursive: true, force: true });
}
