/**
 * Engram recall and compaction checkpoints over the shared Engram CLI the
 * engram-memory component installs (~/.local/bin/loomem, a Go command; for one
 * release its former name ~/.local/bin/agent-memory where loomem is not there). No
 * tools: the model uses the `loomem` CLI through bash. Active in every Git
 * repository once the core is installed; silent without that CLI, outside Git and
 * in repositories disabled with `loomem disable`.
 */
import { spawn } from "node:child_process";
import { accessSync, constants, statSync } from "node:fs";
import { homedir } from "node:os";
import { join } from "node:path";
import type { ExtensionAPI, ExtensionContext } from "@earendil-works/pi-coding-agent";

// The installed Engram CLI (engram-memory component), the first executable of these: loomem, then for one release
// (#334) its former name agent-memory, which a machine on the previous release still has. Run as itself: no
// interpreter.
const CLI_RELS = [".local/bin/loomem", ".local/bin/agent-memory"];
const TIMEOUT = 20_000;

/** An executable regular file: a missing or dangling link, a directory or a file without x is unusable. */
function executable(path: string): boolean {
	try {
		if (!statSync(path).isFile()) return false;
		accessSync(path, constants.X_OK);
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

	/** The installed CLI, or undefined without the engram-memory component (or not executable): memory is then off,
	 * silently. */
	function installedCli(): string | undefined {
		const home = process.env.HOME || homedir();
		return CLI_RELS.map((relative) => join(home, relative)).find(executable);
	}

	// Summaries go through stdin, never argv. Bounded by a timeout; no retries.
	function cli(ctx: ExtensionContext, command: string, args: string[], input?: string): Promise<any> {
		return new Promise((resolve, reject) => {
			const child = spawn(command, args, { cwd: ctx.cwd, stdio: ["pipe", "pipe", "pipe"] });
			let out = "", err = "";
			const timer = setTimeout(() => { child.kill("SIGTERM"); reject(new Error("loomem timed out")); }, TIMEOUT);
			child.stdout.on("data", (chunk) => { out += chunk; });
			child.stderr.on("data", (chunk) => { err += chunk; });
			child.on("error", (error) => { clearTimeout(timer); reject(error); });
			child.on("close", (code) => {
				clearTimeout(timer);
				if (code !== 0) return reject(new Error((err || "loomem failed").trim().slice(0, 300)));
				try { resolve(JSON.parse(out)); } catch { reject(new Error("loomem returned invalid JSON")); }
			});
			child.stdin.end(input ?? "");
		});
	}

	async function refresh(ctx: ExtensionContext) {
		stale = false;
		const command = installedCli();
		if (!command) {
			section = undefined;
			return;
		}
		try {
			const recall: Recall = await cli(ctx, command, ["recall", "--source", source]);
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
		const command = installedCli();
		if (!summary || !command) return;
		try {
			const result = await cli(ctx, command, ["checkpoint"], summary);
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
