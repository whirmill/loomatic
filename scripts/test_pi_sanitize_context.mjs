#!/usr/bin/env node
// Hermetic unit test of loomatic-core's sanitize-context.ts: empty custom/user text messages
// (notably pi-worktrunk's display-only transition card with `content: ""`) are removed before
// LLM requests so google-interactions never fails with `400 Missing text in content of type text.`,
// while non-empty text, images and other roles pass through untouched.
import assert from "node:assert/strict";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const mod = await import(`${root}/pi/.pi/agent/packages/loomatic-core/sanitize-context.ts`);
const { default: register, sanitizeContextMessages } = mod;

// 1. Clean transcript: returns undefined (no-op).
const clean = [
	{ role: "user", content: [{ type: "text", text: "hello" }], timestamp: 1 },
	{ role: "assistant", content: [{ type: "text", text: "hi" }], timestamp: 2 },
	{ role: "custom", customType: "pi-worktrunk-continuation", content: "Worktrunk done.", display: false, timestamp: 3 },
];
assert.equal(sanitizeContextMessages(clean), undefined, "clean transcript needs no rewrite");

// 2. Empty pi-worktrunk transition card (string content: "") is dropped; continuation stays.
const withWorktrunkMove = [
	{ role: "assistant", content: [{ type: "toolCall", id: "c1", name: "worktrunk", arguments: {} }], timestamp: 1 },
	{ role: "toolResult", toolCallId: "c1", toolName: "worktrunk", content: [{ type: "text", text: "Queued" }], timestamp: 2 },
	{ role: "custom", customType: "pi-worktrunk", content: "", display: true, details: { kind: "move" }, timestamp: 3 },
	{ role: "custom", customType: "pi-worktrunk-continuation", content: "Worktrunk completed.", display: false, timestamp: 4 },
];
const afterMove = sanitizeContextMessages(withWorktrunkMove);
assert.ok(afterMove);
assert.equal(afterMove.length, 3);
assert.equal(afterMove.some((m) => m.customType === "pi-worktrunk"), false);
assert.equal(afterMove[2].customType, "pi-worktrunk-continuation");

// 3. Array content with empty text blocks mixed with images or real text: strips only empty text blocks.
const withMixedArray = [
	{
		role: "user",
		content: [
			{ type: "text", text: "" },
			{ type: "image", mimeType: "image/png", data: "AAAA" },
			{ type: "text", text: "look" },
		],
		timestamp: 1,
	},
	{
		role: "custom",
		customType: "empty-blocks",
		content: [{ type: "text", text: "" }],
		display: true,
		timestamp: 2,
	},
	{
		role: "custom",
		customType: "empty-array",
		content: [],
		display: true,
		timestamp: 3,
	},
	{
		role: "user",
		content: "",
		timestamp: 4,
	},
];
const afterMixed = sanitizeContextMessages(withMixedArray);
assert.ok(afterMixed);
assert.equal(afterMixed.length, 1);
assert.deepEqual(afterMixed[0].content, [
	{ type: "image", mimeType: "image/png", data: "AAAA" },
	{ type: "text", text: "look" },
]);

// 4. Non-custom / non-user roles are never modified, even with empty text blocks.
const otherRoles = [
	{ role: "assistant", content: [{ type: "thinking", thinking: "" }, { type: "text", text: "" }], timestamp: 1 },
	{ role: "toolResult", toolCallId: "t1", toolName: "bash", content: [{ type: "text", text: "" }], timestamp: 2 },
	{ role: "bashExecution", command: "true", output: "", timestamp: 3 },
];
assert.equal(sanitizeContextMessages(otherRoles), undefined, "non-user/custom roles stay untouched");

// 5. Extension registers only `context` and wires sanitizeContextMessages properly.
const handlers = new Map();
register({
	on(name, handler) {
		handlers.set(name, handler);
	},
});
assert.deepEqual([...handlers.keys()], ["context"], "must register only context handler");
const onContext = handlers.get("context");
assert.equal(onContext({ type: "context", messages: clean }), undefined);
const sanitized = onContext({ type: "context", messages: withWorktrunkMove });
assert.equal(sanitized?.messages.length, 3);
assert.equal(sanitized?.messages.some((m) => m.customType === "pi-worktrunk"), false);

console.log(JSON.stringify({ status: "PASS", cases: 5 }));
