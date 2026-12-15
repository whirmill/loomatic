/** Opt-in Vast UI over the vast-llm launcher. No Vast call or rental on Pi startup. */
import { existsSync } from "node:fs";
import { resolve } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { complete, gpuJob, HOME, runTail, summary, text } from "../pi-gpu-common/gpu-job.ts";

const CLI = `${HOME}/.local/bin/vast-llm`;
const KIT = `${HOME}/.local/share/vast-llm`;
const STATE = `${HOME}/.local/state/vast-llm`;
const SUBS = ["status", "offers", "up", "prepare", "down", "extend", "idle", "bench", "log", "server", "tunnel", "profiles"];
const USAGE = "Usage: /vast [status | offers [profile] [--fast] | up <profile> <offer> <hours> | prepare | down | extend <hours> | idle <minutes> | bench [file...] | log | server | tunnel | profiles]";
type Profile = { model: string; served?: string };
const jobs = gpuJob({
	name: "vast", cli: CLI, marker: "vast-llm", state: STATE, log: `${STATE}/job.log`, job: `${STATE}/job.json`,
	muxName: "vast-llm", prefix: "vast-llm", run: /^vast-llm-\d+-\d+$/,
	// The launcher's knobs; the Vast key stays in ~/.config/vastai/vast_api_key, never in the job's environment.
	envNames: [], envPrefixes: ["VAST_LLM_"],
	busy: "Job running: /vast log or /vast down",
	notice: (info, ok, log) => info.command === "bench"
		// The bench rents nothing: its summary (or its error) is the notice; the JSON report is saved.
		? summary(log, "vast-llm") || "Bench finished: /vast log"
		: ok ? `vast ${info.command}: ready` : "Job failed: /vast log. The instance may still be billing: /vast status, /vast down",
	model: info => info.served,
});

function profiles(): Record<string, Profile> {
	const path = process.env.VAST_LLM_PROFILES || `${KIT}/profiles.json`;
	try { return JSON.parse(text(path)).profiles ?? {}; } catch { return {}; }
}
const hours = (value?: string) => !!value && /^\d+(\.\d+)?$/.test(value) && Number(value) > 0 && Number(value) <= 72;
// The launcher never prints credentials: its own last lines say what failed and what may still bill.
const run = (args: string[], timeout?: number) =>
	runTail(CLI, args, "vast-llm failed: an instance may still be billing (/vast status)", timeout);

export function completions(prefix: string) {
	return complete(prefix, SUBS, p => /^(up|offers) [^ ]*$/.test(p) ? Object.keys(profiles()).map(id => `${p.split(" ")[0]} ${id}`) : []);
}

export default function (pi: ExtensionAPI) {
	const { start, stop } = jobs.attach(pi);
	pi.registerCommand("vast", {
		description: "Vast.ai GPU: status | offers [profile] [--fast] | up <profile> <offer> <hours> | prepare | down | extend <hours> | idle <minutes> | bench [file...] | log | server | tunnel | profiles",
		getArgumentCompletions: completions,
		handler: async (raw, ctx) => {
			const [sub = "status", ...args] = raw.trim().split(/\s+/).filter(Boolean);
			try {
				if (!SUBS.includes(sub)) throw new Error(USAGE);
				if (sub === "up") {
					const [profile, offer, h, ...rest] = args;
					if (rest.length || !profile || !profiles()[profile] || !/^\d+$/.test(offer ?? "") || !hours(h))
						throw new Error("Usage: /vast up <profile> <offer> <hours>  (profiles: /vast profiles, offers: /vast offers <profile>, hours 0-72)");
					if (!ctx.hasUI || !(await ctx.ui.confirm("Paid Vast rental",
						`Rents offer ${offer} for ${profile} with a ${h}-hour deadline. It bills from start until /vast down or the deadline (the guard destroys the instance). Closing pi does not stop it. Continue?`))) return;
					return await start(["up", profile, offer, "--hours", h, "--yes"], ctx, profiles()[profile].served ?? profiles()[profile].model);
				}
				if (sub === "prepare") {
					if (args.length) throw new Error("Usage: /vast prepare");
					return await start(["prepare"], ctx);
				}
				if (sub === "extend") {
					if (args.length !== 1 || !hours(args[0])) throw new Error("Usage: /vast extend <hours>");
					if (!ctx.hasUI || !(await ctx.ui.confirm("Paid Vast extension", `Moves the deadline by ${args[0]} hours: the instance keeps billing longer. Continue?`))) return;
					return ctx.ui.notify(await run(["extend", args[0], "--yes"]));
				}
				if (sub === "down") {
					if (args.length) throw new Error("Usage: /vast down");
					if (!ctx.hasUI || !(await ctx.ui.confirm("Destroy the Vast instance", "Stops any start in progress and destroys the recorded instance, weights and disk included. Continue?"))) return;
					await stop(ctx);
					return ctx.ui.notify(await run(["down", "--yes"]));
				}
				if (sub === "idle") {
					// Lowers or disables spending only: no confirmation needed.
					if (args.length !== 1 || !/^\d+$/.test(args[0])) throw new Error("Usage: /vast idle <minutes>  (0 = no idle shutdown)");
					return ctx.ui.notify(await run(["idle", args[0]]));
				}
				if (sub === "log") return ctx.ui.notify(jobs.recent() || "No local job");
				if (sub === "server") return ctx.ui.notify(await run(["logs", "40"], 60_000));
				if (sub === "offers") {
					// --fast ranks by time to ready (READY) instead of the cost of setup + use.
					const fast = args.includes("--fast");
					const rest = args.filter(arg => arg !== "--fast");
					if (rest.length > 1 || (rest[0] && !profiles()[rest[0]])) throw new Error("Usage: /vast offers [profile] [--fast]");
					return ctx.ui.notify(await run(["offers", ...rest, ...(fast ? ["--by", "time"] : [])], 120_000));
				}
				if (sub === "bench") {
					// Read-only on the running instance; minutes with long prompts, so it runs as a job like up.
					const files = args.map(arg => resolve(ctx.cwd ?? process.cwd(), arg));
					const missing = files.find(file => !existsSync(file));
					if (missing) throw new Error(`Usage: /vast bench [file...]  (prefill files; not found: ${missing})`);
					return await start(["bench", ...(files.length ? ["--prefill", ...files] : [])], ctx);
				}
				if (args.length) throw new Error(USAGE);
				ctx.ui.notify(await run([sub], 120_000));
			} catch (error: any) { ctx.ui.notify(error.message, "error"); }
		},
	});
}
