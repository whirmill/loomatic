/**
 * Engram recall and compaction checkpoints over the shared Engram CLI the
 * engram-memory component installs (~/.local/share/agent-memory). No tools: the
 * model uses the `agent-memory` CLI through bash. Active in every Git repository
 * once the core is installed; silent without that CLI, outside Git and in
 * repositories disabled with `agent-memory disable`.
 */
import { spawn } from "node:child_process";
import { accessSync, constants, statSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";

// The one installed Engram CLI (engram-memory component), as agent-memory and pi-memory run it.
const CLI_REL = ".local/share/agent-memory/engram_memory.py";
// The Python the Loomatic bootstrap records for every managed hook (scripts/harness_config.py's HOOK_PYTHON), never
// a python3 on PATH that may be too old.
const PYTHON_REL = ".local/lib/loomatic/python3";
const TIMEOUT = 20_000;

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

// `context`: the session-start injection the CLI composes (protocol and recall), as the other harnesses' hooks inject it.
type Recall = { enabled: boolean; context?: string; notes?: number; checkpoint?: boolean };

export default function engram(pi: ExtensionAPI): void {
	let section: string | undefined;
	let stale = true;
	// Why the next recall happens: a resume or fork adds a checkpoint excerpt, a compaction shows it by reference only.
	let source = "startup";

	/** The installed CLI, or undefined without the engram-memory component: memory is then off, silently. */
	function installedCli(): string | undefined {
		const cli = join(process.env.HOME || homedir(), CLI_REL);
		try {
			return statSync(cli).isFile() ? cli : undefined;
		} catch {
			return undefined;
		}
	}

	// Summaries go through stdin, never argv. Bounded by a timeout; no retries.
	function cli(ctx: ExtensionContext, script: string, args: string[], input?: string): Promise<any> {
		return new Promise((resolve, reject) => {
			const python = join(process.env.HOME || homedir(), PYTHON_REL);
			if (!usablePython(python)) {
				return reject(new Error(`no Python 3.11+ recorded at ${python}: rerun the Loomatic bootstrap with Python 3.11+`));
			}
			const child = spawn(python, [script, ...args], { cwd: ctx.cwd, stdio: ["pipe", "pipe", "pipe"] });
			let out = "", err = "";
			const timer = setTimeout(() => { child.kill("SIGTERM"); reject(new Error("agent-memory timed out")); }, TIMEOUT);
			child.stdout.on("data", (chunk) => { out += chunk; });
			child.stderr.on("data", (chunk) => { err += chunk; });
			child.on("error", (error) => { clearTimeout(timer); reject(error); });
			child.on("close", (code) => {
				clearTimeout(timer);
				if (code !== 0) return reject(new Error((err || "agent-memory failed").trim().slice(0, 300)));
				try { resolve(JSON.parse(out)); } catch { reject(new Error("agent-memory returned invalid JSON")); }
			});
			child.stdin.end(input ?? "");
		});
	}

	async function refresh(ctx: ExtensionContext) {
		stale = false;
		const script = installedCli();
		if (!script) {
			section = undefined;
			return;
		}
		try {
			const recall: Recall = await cli(ctx, script, ["recall", "--source", source]);
			section = recall.enabled && recall.context?.trim() ? recall.context.trim() : undefined;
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
		const script = installedCli();
		if (!summary || !script) return;
		try {
			const result = await cli(ctx, script, ["checkpoint"], summary);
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
