#!/usr/bin/env node
// Hermetic test of loomatic-core's lane-prompt.ts (#690): in a delegated lane the request's system messages carry no
// `docs` section, every other section, the tools and the conversation unchanged; outside a lane the hook returns
// nothing, so Pi sends its own prompt. installer/checks/check_pi_packages.mjs runs it on the pinned Pi's real prompt.
import assert from "node:assert/strict";
import path from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../../..");
const { default: register } = await import(`${root}/pi-packages/pi-loomatic-core/lane-prompt.ts`);

// What Pi fires before each request: the one handler the extension registers, under a given environment.
const handlers = new Map();
register({ on: (name, handler) => { assert(!handlers.has(name)); handlers.set(name, handler); } });
const LANE = /^(LOOMATIC_LANE|DOTFILES_LANE)/;
const request = async (messages, env) => {
	const saved = { ...process.env };
	for (const key of Object.keys(process.env)) if (LANE.test(key)) delete process.env[key];
	Object.assign(process.env, env);
	try {
		return await handlers.get("context_with_system")({ type: "context_with_system", messages }, {});
	} finally {
		for (const key of Object.keys(process.env)) if (!(key in saved)) delete process.env[key];
		Object.assign(process.env, saved);
	}
};
const lane = { LOOMATIC_LANE: "lane-a" };

// Pi 1.12.0's shape: empty content, the sections in order, the tool declarations beside them.
const sections = {
	preamble: "You are a coding assistant running inside pi.",
	tools: "<tools>\n- read: Read a file\n</tools>",
	rules: "<rules>\n- Be concise; see <docs> in the project\n</rules>",
	docs: "<docs>\nPi documentation (read only when asked):\n- Main documentation: /pi/README.md\n</docs>",
	project_context: "<project_context>\nRead docs/a.md\n</project_context>",
	skills: "<skills>\nreview\n</skills>",
	model: "<model>\nYou are powered by the model M.\n</model>",
	cwd: "<cwd>\n/work\n</cwd>",
	engram_memory: "<engram_memory>\nnotes\n</engram_memory>",
};
const { docs, ...withoutDocs } = sections;
const head = { role: "system", content: "", sections, toolsAdded: [{ name: "read", description: "Read", parameters: {} }], timestamp: 1 };
const talk = [
	{ role: "user", content: [{ type: "text", text: "<docs>mine</docs>" }], timestamp: 2 },
	{ role: "assistant", content: [{ type: "text", text: "ok" }], timestamp: 3 },
];

test("registers only the request hook", () => {
	assert.deepEqual([...handlers.keys()], ["context_with_system"]);
});

test("in a lane the prompt loses its docs section and nothing else", async () => {
	const input = [head, ...talk];
	const before = structuredClone(input);
	const sent = (await request(input, lane))?.messages;
	assert(sent, "the lane's request is rewritten");
	assert.deepEqual(sent, [{ ...head, sections: withoutDocs }, ...talk]);
	assert.deepEqual(Object.keys(sent[0].sections), Object.keys(withoutDocs), "the sections keep their order");
	assert.deepEqual(input, before, "the event's own messages are not edited");
});

test("outside a lane the request is Pi's", async () => {
	// The hook's own return, not its messages, and the event's messages unedited: Pi sends an in-place edit, and it may
	// not treat an empty object as nothing in a later version.
	const input = [head, ...talk];
	const before = structuredClone(input);
	assert.equal(await request(input, {}), undefined);
	assert.equal(await request(input, { LOOMATIC_LANE: "" }), undefined);
	assert.deepEqual(input, before, "the event's own messages are not edited");
});

test("a later patch never brings the docs section back", async () => {
	const at = (patch) => ({ role: "system", content: "", timestamp: 4, ...patch });
	const mixed = at({ sections: { docs: "<docs>\nnew\n</docs>", model: "<model>\nN\n</model>", skills: null } });
	const tools = at({ sections: { docs: null }, toolsRemoved: [{ name: "read" }] });
	const text = at({ content: "Note.", sections: { docs: null } });
	const only = at({ sections: { docs: "<docs>\nnew\n</docs>" } });
	const gone = at({ sections: { docs: null } });
	const sent = (await request([head, talk[0], mixed, only, tools, gone, text, talk[1]], lane))?.messages;
	assert.deepEqual(sent, [
		{ ...head, sections: withoutDocs }, talk[0],
		at({ sections: { model: "<model>\nN\n</model>", skills: null } }),
		at({ toolsRemoved: [{ name: "read" }] }), at({ content: "Note." }), talk[1],
	], "a patch of docs alone is dropped, the others keep the rest");
});

test("a prompt without a docs section is left alone; the leading message always stays", async () => {
	// A custom prompt (SYSTEM.md) or a forced one has none.
	assert.equal(await request([{ role: "system", content: "Forced.", timestamp: 1 }, ...talk], lane), undefined);
	assert.equal(await request([{ ...head, sections: withoutDocs }, ...talk], lane), undefined);
	assert.equal(await request(talk, lane), undefined);
	assert.deepEqual((await request([{ role: "system", content: "", sections: { docs }, timestamp: 1 }, ...talk], lane))?.messages,
		[{ role: "system", content: "", timestamp: 1 }, ...talk]);
});
