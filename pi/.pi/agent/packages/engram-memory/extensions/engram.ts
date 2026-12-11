/**
 * Engram recall and compaction checkpoints. No tools: the model uses the
 * `pi-memory` CLI through bash. Active in every Git repository once the core is
 * installed; silent outside Git and in repositories disabled with `pi-memory disable`.
 */
import { spawn } from "node:child_process";
import { accessSync, constants, statSync } from "node:fs";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";

const CLI = join(dirname(fileURLToPath(import.meta.url)), "../cli/engram_memory.py");
// The Python the Loomatic bootstrap records for every managed hook (scripts/harness_config.py's HOOK_PYTHON), never
// a python3 on PATH that may be too old.
const PYTHON_REL = ".local/lib/loomatic/python3";
const TIMEOUT = 20_000;

// The obligations only; the skill holds the rules and the contract says memory is never authority.
const PROTOCOL = `Engram project memory is active here (rules: skill \`engram-memory\`).
- Before investigating an area, incident or past decision, run \`pi-memory search "<terms>"\`.
- Once durable knowledge is established (a decision and its rationale, a root cause, a non-obvious discovery, a convention), save it to project scope without being asked.
- Verify the paths, commands and state a note names before relying on it.`;

/** An executable regular file: a missing or dangling link, a directory or a file without x is unusable. */
function usablePython(python: string): boolean {
	try {
		if (!statSync(python).isFile()) return false;
		accessSync(python, constants.X_OK);
		return true;
	} catch {
		return false;
	}
}

type Recall = { enabled: boolean; text?: string; notes?: number; checkpoint?: boolean };

export default function engram(pi: ExtensionAPI): void {
	let section: string | undefined;
	let stale = true;
	// Why the next recall happens: a resume or fork adds a checkpoint excerpt, a compaction shows it by reference only.
	let source = "startup";

	// Summaries go through stdin, never argv. Bounded by a timeout; no retries.
	function cli(ctx: ExtensionContext, args: string[], input?: string): Promise<any> {
		return new Promise((resolve, reject) => {
			const home = process.env.HOME || homedir();
			const python = join(home, PYTHON_REL);
			if (!usablePython(python)) {
				return reject(new Error(`no Python 3.11+ recorded at ${python}: rerun the Loomatic bootstrap with Python 3.11+`));
			}
			const child = spawn(python, [CLI, ...args], { cwd: ctx.cwd, stdio: ["pipe", "pipe", "pipe"] });
			let out = "", err = "";
			const timer = setTimeout(() => { child.kill("SIGTERM"); reject(new Error("pi-memory timed out")); }, TIMEOUT);
			child.stdout.on("data", (chunk) => { out += chunk; });
			child.stderr.on("data", (chunk) => { err += chunk; });
			child.on("error", (error) => { clearTimeout(timer); reject(error); });
			child.on("close", (code) => {
				clearTimeout(timer);
				if (code !== 0) return reject(new Error((err || "pi-memory failed").trim().slice(0, 300)));
				try { resolve(JSON.parse(out)); } catch { reject(new Error("pi-memory returned invalid JSON")); }
			});
			child.stdin.end(input ?? "");
		});
	}

	async function refresh(ctx: ExtensionContext) {
		stale = false;
		try {
			const recall: Recall = await cli(ctx, ["recall", "--source", source]);
			section = recall.enabled
				? `${PROTOCOL}\n\n${recall.text?.trim() || "No notes saved yet for this repository."}`
				: undefined;
		} catch (error) {
			section = undefined;
			if (ctx.hasUI) ctx.ui.notify(`Engram recall skipped: ${error instanceof Error ? error.message : error}`, "warning");
		}
	}

	const invalidate = () => { stale = true; };
	pi.on("session_start", (event) => {
		// A reload keeps the kind of the session it reloads.
		if (event.reason !== "reload") source = event.reason === "resume" || event.reason === "fork" ? "resume" : "startup";
		invalidate();
	});
	pi.on("session_tree", invalidate);

	pi.on("before_agent_start", async (event, ctx) => {
		if (stale) await refresh(ctx);
		if (section) event.systemPromptOptions.sections.engram_memory = section;
		else delete event.systemPromptOptions.sections.engram_memory;
	});

	// Observe only: never cancels or changes Pi's native compaction.
	pi.on("session_compact", async (event, ctx) => {
		stale = true;
		source = "compact";
		const summary = event.compactionEntry.summary?.trim();
		if (!summary) return;
		try {
			const result = await cli(ctx, ["checkpoint"], summary);
			if (result.enabled && ctx.hasUI) ctx.ui.notify(`Engram checkpoint saved (${result.topic})`, "info");
		} catch (error) {
			if (ctx.hasUI) ctx.ui.notify(`Engram checkpoint failed: ${error instanceof Error ? error.message : error}`, "warning");
		}
	});

	pi.registerCommand("memory", {
		description: "Show Engram status and the recall injected into this session",
		handler: async (_args, ctx) => {
			await refresh(ctx);
			ctx.ui.notify(section ? `Engram active; recall ${Buffer.byteLength(section)} bytes injected.` : "Engram inactive here (outside Git, not installed or disabled).", "info");
		},
	});
}
