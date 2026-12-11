/** Opt-in Colab UI. No login, network or resource allocation on Pi startup. */
import { createHash } from "node:crypto";
import { existsSync, renameSync, rmSync, writeFileSync } from "node:fs";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { complete, ENV, exec, gpuJob, HOME, text } from "../pi-gpu-common/gpu-job.ts";

const CLI = `${HOME}/.local/bin/colab-llm`;
const CONFIG = `${HOME}/.config/colab-qwen`;
const STATE = `${HOME}/.local/state/colab-qwen`;
const SESSION = process.env.COLAB_LLM_SESSION || "llm";
const PROMPT = `${CONFIG}/system-append.md`;
const SUBS = ["status", "start", "load", "up", "stop", "log", "tunnel", "profiles"];
/** The session's mux-job name: colab-<session> when that is a valid name, else colab-<hash of the session>. */
export function muxName(session: string): string {
	return /^[a-z0-9]+(-[a-z0-9]+)*$/.test(session) && session.length <= 22
		? `colab-${session}` : `colab-${createHash("sha256").update(session).digest("hex").slice(0, 12)}`;
}
const jobs = gpuJob({
	name: "colab", cli: CLI, marker: "colab-llm", state: STATE, log: `${STATE}/job-${SESSION}.log`, job: `${STATE}/job-${SESSION}.json`,
	muxName: muxName(SESSION), prefix: `colab-qwen-${SESSION}`, run: /^colab-qwen-[a-zA-Z0-9_-]+-\d+-\d+$/,
	busy: "Job running: /colab log or /colab stop",
	// The launcher's knobs and the Colab CLI's path; HF_TOKEN only on the launcher's explicit opt-in (gated repos).
	envNames: ["COLAB_BIN", "GPU_UTIL", "VLLM_VERSION", "LLM_CATALOG"], envPrefixes: ["COLAB_LLM_"],
	envExtra: (run, source) => ({
		COLAB_QWEN_CANCEL_FILE: `${STATE}/cancel-${run}`,
		...(source.COLAB_LLM_USE_HF_TOKEN === "1" && source.HF_TOKEN ? { HF_TOKEN: source.HF_TOKEN } : {}),
	}),
	notice: (info, ok) => ok ? `colab ${info.command}: done` : "Job failed or interrupted: /colab log. The GPU may still be billing: /colab stop",
	// A job reattached after restart may no longer describe the live VM: only a start in this session switches.
	model: info => ["up", "load"].includes(info.command) ? info.args[1] : undefined,
});

function profiles(): Record<string, { gpu: string }> {
	try { return JSON.parse(text(`${CONFIG}/profiles.json`)).profiles ?? {}; } catch { return {}; }
}
async function run(command: string, args: string[], timeout = 120_000): Promise<string> {
	try {
		const out = await exec(command, args, { env: ENV, timeout });
		return `${out.stdout}\n${out.stderr}`.trim();
	} catch {
		// Do not echo arbitrary CLI exception payloads (may include authentication URLs).
		throw new Error("Command failed. Check the private log; the VM may still be billing.");
	}
}

export function completions(prefix: string) {
	return complete(prefix, SUBS, p => /^(up|load) /.test(p)
		? Object.keys(profiles()).map(id => `${p.split(" ")[0]} ${id}`)
		: p.startsWith("start ") ? ["start T4", "start A100", "start G4"] : []);
}

export default function (pi: ExtensionAPI) {
	// Reattaches only a recorded local job; never invokes `colab usage` implicitly (it logs in).
	const { clear, start: startJob } = jobs.attach(pi);
	async function start(args: string[], ctx: any) {
		if (!/^[a-zA-Z0-9][a-zA-Z0-9_-]*$/.test(SESSION)) throw new Error("COLAB_LLM_SESSION is invalid");
		return await startJob(args, ctx);
	}
	pi.on("before_agent_start", async (event, ctx) => {
		if (ctx.model?.provider === "colab" && text(PROMPT)) event.systemPromptOptions.sections.candor = text(PROMPT);
	});
	pi.registerCommand("candor", {
		description: "Local Colab prompt: /candor [show | edit | on | off]",
		handler: async (args, ctx) => {
			const off = `${PROMPT}.off`;
			switch (args.trim() || "show") {
				case "show": return ctx.ui.notify(text(PROMPT) || "Candor is off");
				case "off": if (existsSync(PROMPT)) renameSync(PROMPT, off); return;
				case "on": if (!existsSync(PROMPT) && existsSync(off)) renameSync(off, PROMPT); return;
				case "edit": {
					if (!ctx.hasUI) return;
					const value = await ctx.ui.editor("Prompt for the Colab models", text(PROMPT) || text(off));
					if (value === undefined) return;
					writeFileSync(PROMPT, `${value}\n`, { mode: 0o600 });
					rmSync(off, { force: true });
					return;
				}
				default: ctx.ui.notify("/candor [show | edit | on | off]", "warning");
			}
		},
	});
	pi.registerCommand("colab", {
		description: "Colab GPU: status | start [GPU] | load/up <profile> | stop | log | tunnel | profiles",
		getArgumentCompletions: completions,
		handler: async (raw, ctx) => {
			const [sub = "status", arg, ...extra] = raw.trim().split(/\s+/).filter(Boolean);
			try {
				if (extra.length || ![...SUBS, "down"].includes(sub)) throw new Error("Usage: /colab [status | start [GPU] | load/up <profile> | stop | log | tunnel | profiles]");
				if (["start", "up", "load"].includes(sub)) {
					if (["up", "load"].includes(sub) && (!arg || !profiles()[arg])) throw new Error("Choose a profile: /colab profiles");
					if (sub === "start" && arg && !["T4", "A100", "G4"].includes(arg)) throw new Error("GPU: T4, A100, G4");
					if (!ctx.hasUI || !(await ctx.ui.confirm("Paid Colab operation", `${sub} ${arg ?? ""}: uses compute units and may allocate a GPU. Closing pi does not stop it. Continue?`))) return;
					return await start(arg ? [sub, arg] : [sub], ctx);
				}
				if (sub === "stop" || sub === "down") {
					clear(ctx);
					// Launcher owns cancellation/markers too, so terminal shutdown is equally safe.
					ctx.ui.notify(await run(CLI, ["stop"]));
					return;
				}
				if (sub === "log") return ctx.ui.notify(jobs.recent() || "No local log");
				if (sub === "status") {
					if (!ctx.hasUI || !(await ctx.ui.confirm("Colab status", "Queries Colab: the CLI may ask for a Google login. Continue?"))) return;
				}
				ctx.ui.notify(await run(CLI, [sub]));
			} catch (error: any) { ctx.ui.notify(error.message, "error"); }
		},
	});
}
