#!/usr/bin/env node
// Hermetic test of loomatic-core's pi-aliases.ts and pi-failure.ts (#644), with a fake built-in openai-codex provider
// (the real one is exercised offline by installer/checks/check_pi_runtime.mjs): the aliases come from the lane engine
// only, an alias lane is refused before Pi is ready (the factory throws and writes a configuration record) or at
// session start, every request is checked by the alias's stream wrapper (a mismatch sends nothing), the built-in
// transport gets the canonical provider, and a failed request keeps its typed evidence, so a throttle Pi words as a
// usage limit is never entitlement.
import assert from "node:assert/strict";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const aliasesTs = await import(pathToFileURL(path.join(root, "pi-packages/pi-loomatic-core/pi-aliases.ts")).href);
const failureTs = await import(pathToFileURL(path.join(root, "pi-packages/pi-loomatic-core/pi-failure.ts")).href);
const { default: register, aliasProvider, Attempts, evidenceClass, evidenceFetch, errorEvidence, laneRoute, readAliases, CANONICAL } = aliasesTs;
const within = (promise, ms) => Promise.race([promise, new Promise((resolve) => setTimeout(resolve, ms, "pending"))]);
const { resetFailureState, sanitize } = failureTs;

const base = mkdtempSync(path.join(tmpdir(), "pi-aliases-"));
const home = path.join(base, "home");
const state = path.join(base, "state");
const agent = path.join(base, "agent");
mkdirSync(home, { recursive: true });
mkdirSync(agent, { recursive: true });
const LEVELS = ["off", "minimal", "low", "medium", "high", "xhigh"];
const BASE_URL = "https://chatgpt.com/backend-api";

// A fake built-in openai-codex provider: two models, the calls it gets.
function builtin(calls) {
	const models = [
		{ id: "gpt-6-luna", provider: CANONICAL, api: "openai-codex-responses", baseUrl: BASE_URL, reasoning: true },
		{ id: "gpt-6.2-sol", provider: CANONICAL, api: "openai-codex-responses", baseUrl: BASE_URL, reasoning: true },
	];
	const call = (kind) => (model, context, options) => {
		calls.push({ kind, model, context, options });
		return { inner: true, model };
	};
	return { id: CANONICAL, baseUrl: BASE_URL, auth: { oauth: { name: "OpenAI" }, apiKey: { resolve() {} } }, getModels: () => models,
		stream: call("stream"), streamSimple: call("streamSimple") };
}
// A fake built-in openai provider: an API key and an OAuth method, the Responses API.
function openaiBuiltin(calls) {
	const models = [{ id: "gpt-6.2-sol", provider: "openai", api: "openai-responses", baseUrl: "https://api.openai.com/v1", reasoning: true }];
	const call = (kind) => (model, context, options) => { calls.push({ kind, model, context, options }); return { inner: true, model }; };
	return { id: "openai", name: "OpenAI", baseUrl: "https://api.openai.com/v1", auth: { apiKey: { resolve() {} }, oauth: { name: "OpenAI (ChatGPT subscription)" } },
		getModels: () => models, stream: call("stream"), streamSimple: call("streamSimple") };
}
const runtime = (calls, extra = {}) => ({
	builtin: (id = CANONICAL) => (id === CANONICAL ? builtin(calls) : id === "openai" ? openaiBuiltin(calls) : undefined),
	builtinIds: () => ["openai", CANONICAL, "anthropic"],
	clamp: (_model, level) => (LEVELS.includes(level) ? level : "high"),
	errorStream: (model, message) => ({ error: message, model }),
	...extra,
});
// A fake Pi: its registered providers and handlers, and its thinking level.
function fakePi(level = "high") {
	const providers = new Map();
	const handlers = new Map();
	return {
		providers, handlers, level,
		registerProvider: (provider) => providers.set(provider.id, provider),
		on: (event, handler) => handlers.set(event, handler),
		getThinkingLevel() { return this.level; },
	};
}
const ALIASES = { "openai-codex-team": CANONICAL, "openai-codex-luna": CANONICAL };
const route = (extra = {}) => JSON.stringify({ provider: "openai-codex-luna", canonical: CANONICAL, model: "gpt-6-luna", effort: "high", max_effort: "high", ...extra });
const laneEnv = (extra = {}) => ({ HOME: home, XDG_STATE_HOME: state, PI_CODING_AGENT_DIR: agent, LOOMATIC_LANE: "lane-a",
	LOOMATIC_LANE_GENERATION: "g1", LOOMATIC_LANE_PI_ROUTE: route(), ...extra });
const meta = path.join(state, "lane/lane-a/.meta");
const record = () => (existsSync(path.join(meta, "pi-failure.json")) ? JSON.parse(readFileSync(path.join(meta, "pi-failure.json"), "utf8")) : undefined);
const startRecord = (kind = "pi", generation = "g1") => {
	mkdirSync(meta, { recursive: true });
	writeFileSync(path.join(meta, "lane.json"), JSON.stringify({ kind, generation }));
	rmSync(path.join(meta, "pi-failure.json"), { force: true });
	resetFailureState();
};

try {
	// The lane route: read from the environment; a bad one is an Error (a refusal), none outside an alias lane.
	assert.equal(laneRoute({}), undefined);
	assert.deepEqual(laneRoute({ LOOMATIC_LANE_PI_ROUTE: route({ effort: null }) }), { provider: "openai-codex-luna", canonical: CANONICAL, model: "gpt-6-luna", effort: undefined, maxEffort: "high" });
	for (const bad of ["{", route({ provider: "openai-codex" }), route({ provider: "openai" }), route({ provider: "anthropic", canonical: "anthropic" }), route({ model: "gpt-6-luna:high" }), route({ effort: "turbo" }), route({ max_effort: "" })]) {
		assert.ok(laneRoute({ LOOMATIC_LANE_PI_ROUTE: bad }) instanceof Error, bad);
	}

	// readAliases runs `lane route --pi-aliases`, bounded, and accepts only alias -> openai-codex.
	const lane = path.join(base, "lane");
	const fakeLane = (body) => { writeFileSync(lane, `#!/bin/sh\n${body}\n`); chmodSync(lane, 0o755); };
	fakeLane(`[ "$1 $2" = "route --pi-aliases" ] && echo '${JSON.stringify(ALIASES)}'`);
	assert.deepEqual(await readAliases(lane, 2000, { PATH: process.env.PATH }), ALIASES);
	for (const body of ["exit 1", "echo nope", "echo '[]'", `echo '{"openai-codex-x": "google-ai-ultra"}'`, `echo '{"other": "openai-codex"}'`, "sleep 5"]) {
		fakeLane(body);
		await assert.rejects(readAliases(lane, 300, { PATH: process.env.PATH }), Error, body);
	}

	// A root session: two aliases registered, each a clone named after it, OAuth only; a read failure registers none
	// and throws nothing.
	{
		const calls = [];
		const pi = fakePi();
		await register(pi, { env: { HOME: home, PI_CODING_AGENT_DIR: agent }, runtime: runtime(calls), aliases: async () => ALIASES });
		assert.deepEqual([...pi.providers.keys()], ["openai-codex-luna", "openai-codex-team"]);
		for (const [alias, provider] of pi.providers) {
			assert.equal(provider.auth.apiKey, undefined, "OAuth only");
			assert.deepEqual(provider.auth.oauth, { name: "OpenAI" });
			assert.ok(provider.getModels().every((model) => model.provider === alias));
		}
		const none = fakePi();
		await register(none, { env: { HOME: home }, runtime: runtime(calls), aliases: async () => { throw new Error("no lane"); } });
		assert.equal(none.providers.size, 0);
		assert.equal(none.handlers.size, 0);
		const colliding = fakePi();
		await register(colliding, { env: { HOME: home }, runtime: runtime(calls, { builtinIds: () => ["openai-codex-team"] }), aliases: async () => ALIASES });
		assert.equal(colliding.providers.size, 0, "a collision registers none");
		assert.equal(calls.length, 0);
	}

	// The factory gate of an alias lane: every negative writes the configuration record and throws (Pi exits 1 before
	// it is ready), registering nothing and calling no transport.
	const negatives = [
		["the alias read fails", {}, async () => { throw new Error("lane route --pi-aliases failed (exit 1)"); }, "lane route --pi-aliases failed"],
		["the alias is not declared", {}, async () => ({ "openai-codex-team": CANONICAL }), "openai-codex-luna is not declared"],
		["the model is not exactly in the catalog", { LOOMATIC_LANE_PI_ROUTE: route({ model: "gpt-6-lun" }) }, async () => ALIASES, "not in openai-codex's catalog"],
		["the effort would be changed", { LOOMATIC_LANE_PI_ROUTE: route({ effort: "max", max_effort: "max" }) }, async () => ALIASES, "Pi would change it to high"],
		["a bad route", { LOOMATIC_LANE_PI_ROUTE: "{" }, async () => ALIASES, "is not JSON"],
	];
	for (const [what, extra, aliases, words] of negatives) {
		startRecord();
		const calls = [];
		const pi = fakePi();
		await assert.rejects(register(pi, { env: laneEnv(extra), runtime: runtime(calls), aliases, argv: [] }), new RegExp(words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")), what);
		const found = record();
		assert.equal(found?.class, "configuration", what);
		assert.equal(found.generation, "g1");
		assert.match(found.message, /subscription route refused/);
		assert.equal(pi.providers.size, 0, what);
		assert.equal(calls.length, 0, what);
	}
	// A models.json provider of the alias's name, or --api-key, is refused too.
	startRecord();
	writeFileSync(path.join(agent, "models.json"), JSON.stringify({ providers: { "openai-codex-luna": { baseUrl: "https://elsewhere" } } }));
	await assert.rejects(register(fakePi(), { env: laneEnv(), runtime: runtime([]), aliases: async () => ALIASES, argv: [] }), /already exists/);
	assert.equal(record()?.class, "configuration");
	rmSync(path.join(agent, "models.json"));
	startRecord();
	await assert.rejects(register(fakePi(), { env: laneEnv(), runtime: runtime([]), aliases: async () => ALIASES, argv: ["pi", "--api-key", "x"] }), /--api-key is refused/);
	// A lane whose start record is another's (another kind or generation) writes no record, and still throws.
	startRecord("claude");
	await assert.rejects(register(fakePi(), { env: laneEnv({ LOOMATIC_LANE_PI_ROUTE: "{" }), runtime: runtime([]), aliases: async () => ALIASES }));
	assert.equal(record(), undefined);

	// An admitted alias lane: the session check (startup and resume) and the stream wrapper.
	startRecord();
	const calls = [];
	const pi = fakePi("high");
	await register(pi, { env: laneEnv(), runtime: runtime(calls), aliases: async () => ALIASES, argv: ["pi", "--model", "openai-codex-luna/gpt-6-luna"] });
	const luna = pi.providers.get("openai-codex-luna");
	// A route-bound lane serves its admitted provider alone (PR #661 review I3): no other alias, no instrumented built-in.
	assert.deepEqual([...pi.providers.keys()], ["openai-codex-luna"]);
	const model = luna.getModels().find((item) => item.id === "gpt-6-luna");
	for (const reason of ["startup", "resume"]) {
		let shut = 0;
		await pi.handlers.get("session_start")({ reason }, { model, modelRegistry: { getProvider: () => luna }, shutdown: () => shut++ });
		assert.equal(shut, 0, reason);
		assert.equal(record(), undefined, reason);
	}
	const sessionNegatives = [
		[{ ...model, provider: CANONICAL }, "high", luna, "not the lane's openai-codex-luna/gpt-6-luna"],
		[luna.getModels()[1], "high", luna, "not the lane's"],
		[model, "medium", luna, "thinking level is medium"],
		[model, "high", { ...luna, [Symbol.for("loomatic.pi-alias")]: undefined }, "another registration replaced it"],
	];
	for (const [current, level, provider, words] of sessionNegatives) {
		startRecord();
		let shut = 0;
		pi.level = level;
		await pi.handlers.get("session_start")({ reason: "resume" }, { model: current, modelRegistry: { getProvider: () => provider }, shutdown: () => shut++ });
		assert.equal(shut, 1, words);
		assert.equal(record()?.class, "configuration", words);
		assert.ok(record().message.includes(words), record().message);
	}
	pi.level = "high";
	// An omitted effort: the session's level must stay within max_effort.
	{
		startRecord();
		const omitted = fakePi("high");
		await register(omitted, { env: laneEnv({ LOOMATIC_LANE_PI_ROUTE: route({ effort: null, max_effort: "medium" }) }), runtime: runtime([]), aliases: async () => ALIASES, argv: [] });
		let shut = 0;
		const provider = omitted.providers.get("openai-codex-luna");
		await omitted.handlers.get("session_start")({ reason: "startup" }, { model: provider.getModels()[0], modelRegistry: { getProvider: () => provider }, shutdown: () => shut++ });
		assert.equal(shut, 1);
		assert.match(record().message, /above max_effort medium/);
	}

	// The wrapper: a matching request reaches the built-in transport with the canonical provider (tool-call ids), its
	// options kept; each mismatch is a terminal error with zero transport calls.
	startRecord();
	const context = { messages: [] };
	const onPayload = () => {};
	luna.streamSimple(model, context, { reasoning: "high", onPayload, transport: "auto", apiKey: "oauth-token" });
	assert.equal(calls.length, 1);
	assert.equal(calls[0].model.provider, CANONICAL);
	assert.equal(calls[0].model.id, "gpt-6-luna");
	assert.equal(calls[0].options.onPayload, onPayload);
	assert.equal(calls[0].options.transport, "auto");
	assert.equal(typeof calls[0].options.fetch, "function");
	const requestNegatives = [
		[{ ...model, provider: CANONICAL }, { reasoning: "high" }, "names provider openai-codex"],
		[{ ...luna.getModels()[1] }, { reasoning: "high" }, "not the lane's gpt-6-luna"],
		[{ ...model, id: "gpt-6-nova" }, { reasoning: "high" }, "is no openai-codex model"],
		[{ ...model, api: "openai-responses" }, { reasoning: "high" }, "api openai-responses"],
		[{ ...model, baseUrl: "https://elsewhere/v1" }, { reasoning: "high" }, "base URL"],
		[model, { reasoning: "xhigh" }, "above the lane's admitted high"],
	];
	for (const [requested, options, words] of requestNegatives) {
		startRecord();
		const answer = luna.streamSimple(requested, context, options);
		assert.ok(answer.error?.includes(words), `${words}: ${answer.error}`);
		assert.match(answer.error, /no request was sent/);
		assert.equal(record()?.class, "configuration", words);
	}
	assert.equal(calls.length, 1, "no mismatch reached the transport");
	// A lower effort (compaction, a summary) stays admitted: never above the lane's.
	luna.streamSimple(model, context, { reasoning: "low" });
	assert.equal(calls.length, 2);
	assert.equal(calls.at(-1).model.provider, CANONICAL);

	// Typed evidence: an SSE non-2xx body, read through a bounded clone; the response returned untouched.
	const seen = [];
	const reads = [];
	const track = { track: (work) => reads.push(work) };
	const body = (code, extra = {}) => JSON.stringify({ error: { code, message: "secret-detail", resets_at: 1767200000, ...extra } });
	const fetched = await evidenceFetch(async () => new Response(body("usage_not_included"), { status: 429 }), (found) => seen.push(found), track)("https://x", {});
	assert.equal(fetched.status, 429);
	assert.equal(await fetched.text(), body("usage_not_included"), "the body is still the transport's to read");
	await Promise.all(reads);
	assert.deepEqual(seen.at(-1), { status: 429, code: "usage_not_included", resetsAt: 1767200000 });
	await evidenceFetch(async () => new Response("not json", { status: 429 }), (found) => seen.push(found), track)("https://x", {});
	await Promise.all(reads);
	assert.deepEqual(seen.at(-1), { status: 429 });
	const counted = seen.length;
	let oks = 0;
	await evidenceFetch(async () => new Response("{}", { status: 200 }), (found) => seen.push(found), { ...track, onClear: () => oks++ })("https://x", {});
	await Promise.all(reads);
	assert.deepEqual([seen.length, oks], [counted, 1], "a 2xx answer is not read; it clears");
	// A finite error body over the byte bound (the clone's cancellation stays pending until the original is read): the
	// response is returned promptly and its whole body is unchanged; the evidence read still ends (the status alone).
	{
		const big = JSON.stringify({ error: { code: "rate_limit_exceeded", message: "x".repeat(40_000) } });
		const answer = await within(evidenceFetch(async () => new Response(big, { status: 429 }), (found) => seen.push(found), track)("https://x", {}), 500);
		assert.notEqual(answer, "pending", "an oversized error body never holds the response back");
		assert.equal(await within(answer.text(), 500), big, "the original body, whole and unchanged");
		assert.notEqual(await within(Promise.all(reads), 500), "pending");
		assert.deepEqual(seen.at(-1), { status: 429 });
		// A three-chunk closed stream over the bound, the same.
		const chunk = new TextEncoder().encode("y".repeat(10_000));
		const stream = () => new ReadableStream({ start(controller) { for (let i = 0; i < 3; i++) controller.enqueue(chunk); controller.close(); } });
		const streamed = await within(evidenceFetch(async () => new Response(stream(), { status: 503 }), (found) => seen.push(found), track)("https://x", {}), 500);
		assert.notEqual(streamed, "pending");
		assert.equal((await within(streamed.text(), 500)).length, 30_000);
	}
	// A body that trickles and never ends: returned at once; the read stops at its time bound with the status alone.
	{
		const endless = new ReadableStream({ start(controller) { controller.enqueue(new TextEncoder().encode("{\"error\"")); } });
		const before = seen.length;
		const answer = await within(evidenceFetch(async () => new Response(endless, { status: 429 }), (found) => seen.push(found), { ...track, ms: 50 })("https://x", {}), 500);
		assert.notEqual(answer, "pending");
		assert.notEqual(await within(Promise.all(reads), 1000), "pending", "the time bound ends the read");
		assert.deepEqual(seen.slice(before), [{ status: 429 }, { status: 429 }], "the status at once, the read's (still the status) at its bound");
		answer.body.cancel().catch(() => {});
	}
	// The same status and Pi text, entitlement vs throttle: only the usage-limit code is entitlement.
	assert.equal(evidenceClass({ status: 429, code: "usage_limit_reached" }), "entitlement");
	assert.equal(evidenceClass({ status: 429, code: "usage_not_included" }), "entitlement");
	assert.equal(evidenceClass({ status: 429, code: "rate_limit_exceeded" }), "throttle");
	assert.equal(evidenceClass({ status: 429 }), "throttle");
	assert.equal(evidenceClass({ status: 500, code: "server_error" }), "unclassified");
	assert.equal(evidenceClass(undefined), undefined);
	// A WebSocket error frame's evidence.
	assert.deepEqual(errorEvidence({ type: "error", error: { code: "usage_limit_reached", resets_at: 5 } }), { code: "usage_limit_reached", resetsAt: 5 });
	assert.deepEqual(errorEvidence({ type: "response.failed", response: { error: { code: "rate_limit_exceeded" } } }), { code: "rate_limit_exceeded", resetsAt: undefined });
	assert.equal(errorEvidence({ type: "error", error: { code: "x y $(z)" } }), undefined, "a code is a short plain one");

	// One turn's failure through the wrapper: the evidence of its own attempt, written at message_end; a late write of
	// an older attempt never mixes in; agent_start clears it.
	for (const [code, cls] of [["usage_limit_reached", "entitlement"], ["rate_limit_exceeded", "throttle"]]) {
		startRecord();
		await pi.handlers.get("agent_start")();
		luna.streamSimple(model, context, { reasoning: "high" });
		await calls.at(-1).options.onProviderStreamEvent({ type: "error", error: { code, resets_at: 1767200000 } }, calls.at(-1).model);
		await pi.handlers.get("message_end")({ message: { role: "assistant", stopReason: "error", errorMessage: "You have hit your ChatGPT usage limit (plus plan). Try again in ~42 min." } });
		const found = record();
		assert.deepEqual([found.class, found.code, found.resets_at], [cls, code, 1767200000], code);
		assert.equal(found.route, "openai-codex-luna/gpt-6-luna");
		assert.equal(found.generation, "g1");
		assert.equal(statSync(path.join(meta, "pi-failure.json")).mode & 0o777, 0o600);
		await pi.handlers.get("agent_start")();
		assert.equal(record(), undefined, "agent_start clears it");
	}
	// A turn's evidence never reaches the next turn's failure: after agent_start, an error with no request of its own (an
	// OAuth refresh that failed before the transport) is classified by its message alone, both ways.
	for (const [code, cls] of [["usage_not_included", "entitlement"], ["rate_limit_exceeded", "throttle"]]) {
		startRecord();
		await pi.handlers.get("agent_start")();
		luna.streamSimple(model, context, { reasoning: "high" });
		await calls.at(-1).options.onProviderStreamEvent({ type: "error", error: { code, resets_at: 1767200000 } }, calls.at(-1).model);
		await pi.handlers.get("message_end")({ message: { role: "assistant", stopReason: "error", errorMessage: "You have hit your ChatGPT usage limit." } });
		assert.equal(record().class, cls, code);
		const before = calls.length;
		await pi.handlers.get("agent_start")();
		await pi.handlers.get("message_end")({ message: { role: "assistant", stopReason: "error", errorMessage: "OAuth token refresh failed" } });
		assert.equal(calls.length, before, "no stream call in the second turn");
		const second = record();
		assert.deepEqual([second.class, second.code, second.resets_at, second.message], ["unclassified", undefined, undefined, "OAuth token refresh failed"], `after ${code}`);
	}
	// A late note of an earlier turn's attempt is dropped.
	{
		const attempts = new Attempts();
		const first = attempts.start(["openai-codex"]);
		attempts.turn();
		attempts.note(first, { code: "usage_limit_reached" });
		assert.equal(await attempts.settled("openai-codex"), undefined);
		assert.ok(attempts.current > first, "the attempt order goes on");
	}
	// Retries inside one attempt (PR #661 review 2 I1): each HTTP answer's evidence replaces the earlier ones', a 2xx one
	// clears them. 429 rate_limit_exceeded then 500: the 500 decides (unclassified); 429 usage_limit_reached then 200 and a
	// stream error: no code left.
	for (const [second, words] of [[new Response("{}", { status: 500 }), "429 -> 500"], [new Response("{}", { status: 200 }), "429 -> 200-then-error"]]) {
		startRecord();
		await pi.handlers.get("agent_start")();
		const answers = [new Response(body("usage_limit_reached"), { status: 429 }), second];
		luna.streamSimple(model, context, { reasoning: "high", fetch: async () => answers.shift() });
		const retried = calls.at(-1).options.fetch;
		await (await retried("https://x", {})).text();
		await new Promise((resolve) => setTimeout(resolve, 50)); // the first answer's evidence read ends before the retry
		await (await retried("https://x", {})).text();
		await pi.handlers.get("message_end")({ message: { role: "assistant", stopReason: "error", errorMessage: "You have hit your ChatGPT usage limit." } });
		assert.deepEqual([record().class, record().code, record().resets_at], ["unclassified", undefined, undefined], words);
	}
	// A retry that rejects with no HTTP answer (a network error) clears the earlier answer's evidence (PR #661 re-review N1).
	{
		startRecord();
		await pi.handlers.get("agent_start")();
		const answers = [async () => new Response(body("usage_limit_reached"), { status: 429 }), async () => { throw new TypeError("fetch failed"); }];
		luna.streamSimple(model, context, { reasoning: "high", fetch: (...args) => answers.shift()(...args) });
		const retried = calls.at(-1).options.fetch;
		await (await retried("https://x", {})).text();
		await new Promise((resolve) => setTimeout(resolve, 50));
		await assert.rejects(retried("https://x", {}), /fetch failed/, "the rejection is the caller's, unchanged");
		await pi.handlers.get("message_end")({ message: { role: "assistant", stopReason: "error", errorMessage: "Connection error." } });
		assert.deepEqual([record().class, record().code, record().resets_at], ["unclassified", undefined, undefined], "429 -> network error");
	}
	// A late read of an earlier answer never overwrites a later one's: a slow 429 body, then a 500 answered first.
	{
		startRecord();
		await pi.handlers.get("agent_start")();
		let release;
		const slow = new ReadableStream({ start(controller) { release = () => { controller.enqueue(new TextEncoder().encode(body("usage_limit_reached"))); controller.close(); }; } });
		const answers = [new Response(slow, { status: 429 }), new Response("{}", { status: 500 })];
		luna.streamSimple(model, context, { reasoning: "high", fetch: async () => answers.shift() });
		const retried = calls.at(-1).options.fetch;
		const first = await retried("https://x", {});
		await (await retried("https://x", {})).text();
		release();
		await first.text();
		await pi.handlers.get("message_end")({ message: { role: "assistant", stopReason: "error", errorMessage: "Server error" } });
		assert.deepEqual([record().class, record().code], ["unclassified", undefined], "the 500 is the attempt's last answer");
	}
	// SSE end to end through the wrapper's fetch, the inner fetch answering with the body.
	for (const [code, cls] of [["usage_not_included", "entitlement"], ["rate_limit_exceeded", "throttle"]]) {
		startRecord();
		luna.streamSimple(model, context, { reasoning: "high", fetch: async () => new Response(body(code), { status: 429 }) });
		const response = await calls.at(-1).options.fetch("https://x", {});
		assert.equal(response.status, 429);
		await pi.handlers.get("message_end")({ message: { role: "assistant", stopReason: "error", errorMessage: "You have hit your ChatGPT usage limit." } });
		assert.equal(record().class, cls, code);
		assert.ok(!JSON.stringify(record()).includes("secret-detail"), "only code and resets_at are kept");
	}
	// Two failures in one generation: the second, without evidence, never takes the first's reset; a late evidence of
	// the first attempt is ignored.
	{
		const attempts = new Attempts();
		const first = attempts.start();
		attempts.note(first, { code: "usage_limit_reached", resetsAt: 10 });
		const second = attempts.start();
		attempts.note(first, { code: "usage_limit_reached", resetsAt: 11 });
		assert.equal(second, 2);
		assert.equal(attempts.latest(), undefined);
	}
	// A non-alias Pi lane: its failures are recorded too (unclassified: the lane engine reads Pi's text), no alias; its
	// built-in openai-codex instrumented for evidence only.
	{
		startRecord();
		const plain = fakePi();
		await register(plain, { env: laneEnv({ LOOMATIC_LANE_PI_ROUTE: "" }), runtime: runtime([]), aliases: async () => ({}) });
		assert.deepEqual([...plain.providers.keys()], [CANONICAL]);
		await plain.handlers.get("message_end")({ message: { role: "assistant", provider: "google-ai-ultra", model: "gemini-4-neon", stopReason: "error", errorMessage: "Monthly Google AI Ultra allowance reached" } });
		assert.deepEqual([record().class, record().route], ["unclassified", "google-ai-ultra/gemini-4-neon"]);
		await plain.handlers.get("message_end")({ message: { role: "assistant", stopReason: "stop" } });
		assert.equal(record().class, "unclassified", "an ordinary turn writes nothing");
		// An agy-acp turn's error (#648): agy's status and code from its text, a 429 a throttle; its quota error stays
		// unclassified (the lane engine reads that text); the same text from another provider is no such evidence.
		for (const [provider, errorMessage, expected] of [
			["agy-acp", "RESOURCE_EXHAUSTED (code 429): Resource has been exhausted (e.g. check quota).", ["throttle", "RESOURCE_EXHAUSTED"]],
			["agy-acp", "UNAVAILABLE (code 503): overloaded", ["unclassified", "UNAVAILABLE"]],
			["agy-acp", "Individual quota reached. Resets in 5h34m51s.", ["unclassified", undefined]],
			["google-ai-ultra", "RESOURCE_EXHAUSTED (code 429): x", ["unclassified", undefined]],
		]) {
			await plain.handlers.get("agent_start")();
			await plain.handlers.get("message_end")({ message: { role: "assistant", provider, model: "gemini-4-neon-high", stopReason: "error", errorMessage } });
			assert.deepEqual([record().class, record().code], expected, `${provider}: ${errorMessage}`);
		}
	}
	// The built-in openai-codex in a Pi lane (the owner's credit account, no alias): instrumented for typed evidence only
	// (same id, auth and models; the transport gets the request as Pi made it, no identity check), so its rate limit or a
	// bare 429 is a throttle while a usage-limit code is entitlement, over SSE and WebSocket alike; a root session's is
	// Pi's own.
	{
		const calls = [];
		const lanePi = fakePi("medium");
		await register(lanePi, { env: laneEnv({ LOOMATIC_LANE_PI_ROUTE: "" }), runtime: runtime(calls), aliases: async () => ALIASES, argv: [] });
		const codex = lanePi.providers.get(CANONICAL);
		assert.ok(codex, "instrumented");
		assert.deepEqual([Object.keys(codex.auth).sort(), codex.auth.oauth], [["apiKey", "oauth"], { name: "OpenAI" }], "auth unchanged (billing unchanged)");
		assert.deepEqual(codex.getModels(), builtin([]).getModels());
		const luna6 = codex.getModels()[0];
		const fail = { role: "assistant", provider: CANONICAL, model: "gpt-6-luna", stopReason: "error", errorMessage: "You have hit your ChatGPT usage limit (plus plan). Try again in ~42 min." };
		const sse = (status, payload) => async () => new Response(payload === undefined ? "" : JSON.stringify(payload), { status });
		for (const [name, send, cls, code] of [
			["SSE rate_limit_exceeded", { fetch: sse(429, { error: { code: "rate_limit_exceeded", message: "Rate limit reached" } }) }, "throttle", "rate_limit_exceeded"],
			["SSE bare 429", { fetch: sse(429) }, "throttle", undefined],
			["SSE usage_limit_reached", { fetch: sse(429, { error: { type: "usage_limit_reached", resets_at: 1767200000 } }) }, "entitlement", "usage_limit_reached"],
			["WebSocket rate_limit_exceeded", { frame: { type: "error", error: { code: "rate_limit_exceeded" } } }, "throttle", "rate_limit_exceeded"],
			["WebSocket usage_limit_reached", { frame: { type: "response.failed", response: { error: { code: "usage_limit_reached" } } } }, "entitlement", "usage_limit_reached"],
		]) {
			startRecord();
			await lanePi.handlers.get("agent_start")();
			codex.streamSimple(luna6, context, { reasoning: "medium", ...(send.fetch ? { fetch: send.fetch } : {}) });
			const options = calls.at(-1).options;
			assert.equal(calls.at(-1).model, luna6, "the request as Pi made it");
			if (send.fetch) await (await options.fetch("https://chatgpt.com/backend-api/codex/responses", {})).text();
			if (send.frame) await options.onProviderStreamEvent(send.frame, luna6);
			await lanePi.handlers.get("message_end")({ message: fail });
			assert.deepEqual([record().class, record().code, record().route], [cls, code, "openai-codex/gpt-6-luna"], name);
		}
		// Another provider's failure in the same turn takes none of openai-codex's evidence.
		startRecord();
		await lanePi.handlers.get("agent_start")();
		codex.streamSimple(luna6, context, { fetch: sse(429, { error: { code: "rate_limit_exceeded" } }) });
		await (await calls.at(-1).options.fetch("https://x", {})).text();
		await lanePi.handlers.get("message_end")({ message: { ...fail, provider: "google-ai-ultra", model: "gemini-4-neon" } });
		assert.deepEqual([record().class, record().code], ["unclassified", undefined]);
		// models.json redefining openai-codex: left as Pi builds it.
		writeFileSync(path.join(agent, "models.json"), JSON.stringify({ providers: { [CANONICAL]: { baseUrl: "https://proxy" } } }));
		const custom = fakePi();
		await register(custom, { env: laneEnv({ LOOMATIC_LANE_PI_ROUTE: "" }), runtime: runtime([]), aliases: async () => ({}), argv: [] });
		assert.ok(!custom.providers.has(CANONICAL));
		rmSync(path.join(agent, "models.json"));
		// A root session: nothing instrumented.
		const rootPi = fakePi();
		await register(rootPi, { env: { HOME: home, PI_CODING_AGENT_DIR: agent }, runtime: runtime([]), aliases: async () => ALIASES });
		assert.ok(!rootPi.providers.has(CANONICAL));
	}
	// An opted-in openai OAuth route: OPENAI_API_KEY dropped, the stored credential must be OAuth, the built-in openai
	// replaced in this lane by an OAuth-only guarded clone (the transport gets provider openai); a root session keeps
	// Pi's own openai.
	{
		const openaiRoute = JSON.stringify({ provider: "openai", canonical: "openai", model: "gpt-6.2-sol", effort: "high", max_effort: "high" });
		const auth = (type) => writeFileSync(path.join(agent, "auth.json"), type ? JSON.stringify({ openai: { type, key: "sk-secret" } }) : "{}");
		for (const [type, words] of [[undefined, "stored credential is missing"], ["api_key", "of type api_key"]]) {
			startRecord();
			auth(type);
			const env = laneEnv({ LOOMATIC_LANE_PI_ROUTE: openaiRoute, OPENAI_API_KEY: "sk-from-the-shell" });
			const pi = fakePi();
			await assert.rejects(register(pi, { env, runtime: runtime([]), aliases: async () => ({}), argv: [] }), new RegExp(words), String(type));
			assert.equal(env.OPENAI_API_KEY, undefined, "the API key is dropped before anything else");
			assert.equal(record().class, "configuration");
			assert.ok(!record().message.includes("sk-"), "no key in the record");
			assert.equal(pi.providers.size, 0);
		}
		startRecord();
		auth("oauth");
		writeFileSync(path.join(agent, "models.json"), JSON.stringify({ providers: { openai: { apiKey: "$OPENAI_API_KEY" } } }));
		await assert.rejects(register(fakePi(), { env: laneEnv({ LOOMATIC_LANE_PI_ROUTE: openaiRoute }), runtime: runtime([]), aliases: async () => ({}), argv: [] }),
			/models.json overrides provider openai/);
		rmSync(path.join(agent, "models.json"));
		startRecord();
		const calls = [];
		const env = laneEnv({ LOOMATIC_LANE_PI_ROUTE: openaiRoute, OPENAI_API_KEY: "sk-from-the-shell" });
		const pi = fakePi("high");
		await register(pi, { env, runtime: runtime(calls), aliases: async () => ALIASES, argv: [] });
		assert.equal(env.OPENAI_API_KEY, undefined);
		const openai = pi.providers.get("openai");
		assert.ok(openai, "the lane's openai is the extension's clone");
		assert.deepEqual([...pi.providers.keys()], ["openai"], "no alias in a route-bound lane (PR #661 review I3)");
		assert.equal(openai.auth.apiKey, undefined, "OAuth only: no API key, no environment key");
		assert.deepEqual(openai.auth.oauth, { name: "OpenAI (ChatGPT subscription)" });
		const sol = openai.getModels()[0];
		let shut = 0;
		await pi.handlers.get("session_start")({ reason: "startup" }, { model: sol, modelRegistry: { getProvider: () => openai }, shutdown: () => shut++ });
		assert.equal(shut, 0);
		openai.streamSimple(sol, { messages: [] }, { reasoning: "high", apiKey: "eyJ.oauth.token" });
		assert.equal(calls.length, 1);
		assert.equal(calls[0].model.provider, "openai");
		const keyed = openai.streamSimple(sol, { messages: [] }, { reasoning: "high", apiKey: "sk-explicit" });
		assert.match(keyed.error, /carries an API key/);
		assert.equal(calls.length, 1, "an API key reaches no transport");
		const elsewhere = openai.streamSimple({ ...sol, baseUrl: "https://proxy" }, { messages: [] }, { reasoning: "high" });
		assert.match(elsewhere.error, /base URL/);
		assert.equal(calls.length, 1);
		// The account's typed evidence: a subscription limit code is entitlement, a rate limit a throttle.
		assert.equal(evidenceClass({ status: 429, code: "subscription_sharing_usage_limit_exceeded" }), "entitlement");
		assert.equal(evidenceClass({ status: 429, code: "subscription_sharing_workplace_individual_usage_limit_exceeded" }), "entitlement");
		assert.equal(evidenceClass({ status: 429, code: "rate_limit_exceeded" }), "throttle");
		assert.deepEqual(errorEvidence({ error: { message: "x", type: "tokens", code: "rate_limit_exceeded" } }), { code: "rate_limit_exceeded", resetsAt: undefined });
		// A root session: Pi's own openai stays (no clone registered).
		const rootPi = fakePi();
		await register(rootPi, { env: { HOME: home, PI_CODING_AGENT_DIR: agent }, runtime: runtime([]), aliases: async () => ALIASES });
		assert.ok(!rootPi.providers.has("openai"));
		rmSync(path.join(agent, "auth.json"));
	}
	// storedType (PR #661 review I4): retried a bounded time while auth.json's lock exists or it does not parse, a
	// symlink followed only to a regular file, as the lane engine's check; the file is never written or locked.
	{
		const { storedType } = aliasesTs;
		const dir = mkdtempSync(path.join(base, "auth-"));
		const env = { HOME: home, PI_CODING_AGENT_DIR: dir };
		const file = path.join(dir, "auth.json");
		let pauses = 0;
		const finishing = (text) => async () => { pauses++; writeFileSync(file, text); rmSync(`${file}.lock`, { force: true }); };
		assert.equal(await storedType("openai", env, async () => { pauses++; }), undefined, "no file, no lock: none");
		assert.equal(pauses, 0);
		writeFileSync(`${file}.lock`, "");
		assert.equal(await storedType("openai", env, finishing(JSON.stringify({ openai: { type: "oauth" } }))), "oauth", "missing under its lock: retried");
		assert.equal(pauses, 1);
		writeFileSync(file, '{"openai": {"ty');
		assert.equal(await storedType("openai", env, finishing('\uFEFF{"openai": {"type": "oauth"}}')), "oauth", "half written: retried");
		writeFileSync(file, "{");
		pauses = 0;
		await assert.rejects(storedType("openai", env, async () => { pauses++; }), /not JSON/);
		assert.equal(pauses, 4, "bounded: five tries");
		rmSync(file);
		symlinkSync(path.join(dir, "gone"), file);
		await assert.rejects(storedType("openai", env, async () => {}), /not a regular file/, "a dangling symlink");
		rmSync(file);
		mkdirSync(file);
		await assert.rejects(storedType("openai", env, async () => {}), /not a regular file/, "a directory");
		rmSync(file, { recursive: true });
		writeFileSync(path.join(dir, "real.json"), JSON.stringify({ openai: { type: "api_key", key: "sk-x" } }));
		symlinkSync(path.join(dir, "real.json"), file);
		assert.equal(await storedType("openai", env, async () => {}), "api_key", "a symlink to a regular file is followed");
	}
	// A refusal never echoes the file's own type text (PR #661 review N5).
	{
		startRecord();
		writeFileSync(path.join(agent, "auth.json"), JSON.stringify({ openai: { type: "x$(rm -rf)-weird" } }));
		const openaiRoute = JSON.stringify({ provider: "openai", canonical: "openai", model: "gpt-6.2-sol", effort: "high", max_effort: "high" });
		await assert.rejects(register(fakePi(), { env: laneEnv({ LOOMATIC_LANE_PI_ROUTE: openaiRoute }), runtime: runtime([]), aliases: async () => ({}), argv: [] }),
			(error) => error.message.includes("of another type") && !error.message.includes("weird"));
		rmSync(path.join(agent, "auth.json"));
	}
	// The message kept is sanitized and capped.
	assert.equal(sanitize("Bearer abcdefghijklmnopqrstuvwxyz0123456789ABCD rest\n\u0007"), "[redacted] rest");
	// Credential shapes are redacted; error codes and paths are kept (PR #661 review B2).
	for (const kept of ["OpenAI API error (429): subscription_sharing_usage_limit_exceeded Check your ChatGPT usage: https://chatgpt.com/settings/usage",
		"OpenAI API error (429): subscription_sharing_workplace_individual_usage_limit_exceeded",
		"Codex error: websocket_connection_limit_reached", "cannot read /Users/someone/.pi/agent/auth.json.lock.d/entries"]) {
		assert.equal(sanitize(kept), kept, kept);
	}
	for (const [secret, words] of [["Bearer short.token", "Bearer"], ["key sk-proj-abcDEF123456789xyz", "sk- key"],
		["eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0.c2lnbmF0dXJl", "JWT"], ["token Ab3dEf6hIj9kLm2nOp5qRs8tUv", "mixed-case token"]]) {
		const clean = sanitize(secret);
		assert.ok(clean.includes("[redacted]") && !clean.includes(secret.split(" ").at(-1)), `${words}: ${clean}`);
	}
	assert.ok(Buffer.byteLength(sanitize("é".repeat(2000))) <= 1000);
	console.log("pi-aliases ok");
} finally {
	rmSync(base, { recursive: true, force: true });
}
