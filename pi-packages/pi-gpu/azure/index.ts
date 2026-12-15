/** Opt-in Azure GPU UI over the azure-llm launcher. No Azure call or rental on Pi startup. */
import { existsSync } from "node:fs";
import { resolve } from "node:path";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { complete, gpuJob, HOME, runTail, summary, text } from "../pi-gpu-common/gpu-job.ts";

const CLI = `${HOME}/.local/bin/azure-llm`;
const KIT = `${HOME}/.local/share/azure-llm`;
const STATE = `${HOME}/.local/state/azure-llm`;
const SUBS = ["status", "offers", "quota", "up", "prepare", "down", "extend", "idle", "bench", "log", "server", "tunnel", "allow-ip", "profiles"];
const USAGE = "Usage: /azure [status | offers [profile] | quota [profile] | up <profile> <hours> [--on-demand] [--size <size>] | prepare | down | extend <hours> | idle <minutes> | bench [file...] | log | server | tunnel | allow-ip | profiles]";
type Profile = { vast_profile: string; vm_sizes: string[] };
const jobs = gpuJob({
	name: "azure", cli: CLI, marker: "azure-llm", state: STATE, log: `${STATE}/job.log`, job: `${STATE}/job.json`,
	muxName: "azure-llm", prefix: "azure-llm", run: /^azure-llm-\d+-\d+$/,
	// The launcher's knobs and az's own config directory (its login store): no credential in the environment.
	envNames: ["AZURE_CONFIG_DIR"], envPrefixes: ["AZURE_LLM_"],
	busy: "Job running: /azure log or /azure down",
	notice: (info, ok, log) => info.command === "bench" || info.command === "down"
		// The bench rents nothing: its summary (or its error) is the notice; the JSON report is saved. down's
		// last lines say whether the group is gone and nothing is left, or what may still bill.
		? summary(log, "azure-llm") || `azure ${info.command} finished: /azure log`
		: ok ? `azure ${info.command}: ready` : "Job failed: /azure log. The VM may still be billing: /azure status, /azure down",
	model: info => info.served,
});

function profiles(): Record<string, Profile> {
	const path = process.env.AZURE_LLM_PROFILES || `${KIT}/profiles.json`;
	try { return JSON.parse(text(path)).profiles ?? {}; } catch { return {}; }
}
function served(profile: string): string | undefined {
	const base = profiles()[profile]?.vast_profile;
	const path = process.env.AZURE_LLM_VAST_PROFILES || `${KIT}/vast-profiles.json`;
	try {
		const vast = JSON.parse(text(path)).profiles?.[base ?? ""];
		return vast ? vast.served ?? vast.model : undefined;
	} catch { return undefined; }
}
// The launcher's cap: Azure's daily auto-shutdown backstop (10 min after the deadline) would wrap past 23 h.
const MAX_HOURS = 23;
const hours = (value?: string) => !!value && /^\d+(\.\d+)?$/.test(value) && Number(value) > 0 && Number(value) <= MAX_HOURS;
// The launcher never prints credentials: its own last lines say what failed and what may still bill.
const run = (args: string[], timeout?: number) =>
	runTail(CLI, args, "azure-llm failed: Azure resources may still be billing (/azure status)", timeout);

export function completions(prefix: string) {
	return complete(prefix, SUBS, p => /^(up|offers|quota) [^ ]*$/.test(p) ? Object.keys(profiles()).map(id => `${p.split(" ")[0]} ${id}`) : []);
}

export default function (pi: ExtensionAPI) {
	const { start, stop } = jobs.attach(pi);
	pi.registerCommand("azure", {
		description: "Azure GPU (spot): status | offers [profile] | quota [profile] | up <profile> <hours> [--on-demand] [--size <size>] | prepare | down | extend <hours> | idle <minutes> | bench [file...] | log | server | tunnel | allow-ip | profiles",
		getArgumentCompletions: completions,
		handler: async (raw, ctx) => {
			const [sub = "status", ...args] = raw.trim().split(/\s+/).filter(Boolean);
			try {
				if (!SUBS.includes(sub)) throw new Error(USAGE);
				if (sub === "up") {
					const [profile, h, ...rest] = args;
					const onDemand = rest.includes("--on-demand");
					const sizeAt = rest.indexOf("--size");
					const size = sizeAt >= 0 ? rest[sizeAt + 1] : undefined;
					const known = rest.every((arg, i) => arg === "--on-demand" || arg === "--size" || (i > 0 && rest[i - 1] === "--size"));
					if (!profile || !profiles()[profile] || !hours(h) || !known || (sizeAt >= 0 && !profiles()[profile].vm_sizes?.includes(size ?? "")))
						throw new Error(`Usage: /azure up <profile> <hours> [--on-demand] [--size <size>]  (profiles: /azure profiles, prices: /azure offers <profile>, hours 0-${MAX_HOURS})`);
					const kind = onDemand ? "on-demand" : "spot (Azure can evict it at any time)";
					if (!ctx.hasUI || !(await ctx.ui.confirm("Paid Azure rental",
						`Creates a ${kind} VM for ${profile}${size ? ` (${size})` : ""} with a ${h}-hour deadline. It bills from start until /azure down or the deadline (the guard deletes the resource group). Closing pi does not stop it. Continue?`))) return;
					return await start(["up", profile, "--hours", h, ...(onDemand ? ["--on-demand"] : []), ...(size ? ["--size", size] : []), "--yes"], ctx, served(profile));
				}
				if (sub === "prepare") {
					if (args.length) throw new Error("Usage: /azure prepare");
					return await start(["prepare"], ctx);
				}
				if (sub === "extend") {
					if (args.length !== 1 || !hours(args[0])) throw new Error(`Usage: /azure extend <hours>  (deadline within ${MAX_HOURS} hours from now)`);
					if (!ctx.hasUI || !(await ctx.ui.confirm("Paid Azure extension", `Moves the deadline by ${args[0]} hours: the VM keeps billing longer. Continue?`))) return;
					return ctx.ui.notify(await run(["extend", args[0], "--yes"]));
				}
				if (sub === "down") {
					if (args.length) throw new Error("Usage: /azure down");
					if (!ctx.hasUI || !(await ctx.ui.confirm("Delete the Azure session", "Stops any start in progress and deletes the session's resource group: VM, disk, network and weights. Continue?"))) return;
					// Azure takes minutes to delete a resource group (the launcher waits up to 15): a tracked job, not a
					// timed-out call, so the wait finishes even if Pi closes and its progress shows in the widget. When the
					// running job could not be stopped, mux-job refuses a new run under its name: run down directly.
					if (await stop(ctx)) return await start(["down", "--yes"], ctx);
					ctx.ui.notify("The running job could not be stopped (its record is kept): running azure-llm down directly", "warning");
					return ctx.ui.notify(await run(["down", "--yes"], 20 * 60_000));
				}
				if (sub === "idle") {
					// Lowers or disables spending only: no confirmation needed.
					if (args.length !== 1 || !/^\d+$/.test(args[0])) throw new Error("Usage: /azure idle <minutes>  (0 = no idle shutdown)");
					return ctx.ui.notify(await run(["idle", args[0]]));
				}
				if (sub === "log") return ctx.ui.notify(jobs.recent() || "No local job");
				if (sub === "server") return ctx.ui.notify(await run(["logs", "40"], 60_000));
				if (sub === "offers" || sub === "quota") {
					// Read-only: offers needs no login (public list prices); quota reads the pinned subscription.
					if (args.length > 1 || (args[0] && !profiles()[args[0]])) throw new Error(`Usage: /azure ${sub} [profile]`);
					return ctx.ui.notify(await run([sub, ...args], 120_000));
				}
				if (sub === "bench") {
					// Read-only on the running instance; minutes with long prompts, so it runs as a job like up.
					const files = args.map(arg => resolve(ctx.cwd ?? process.cwd(), arg));
					const missing = files.find(file => !existsSync(file));
					if (missing) throw new Error(`Usage: /azure bench [file...]  (prefill files; not found: ${missing})`);
					return await start(["bench", ...(files.length ? ["--prefill", ...files] : [])], ctx);
				}
				if (args.length) throw new Error(USAGE);
				ctx.ui.notify(await run([sub], 120_000));
			} catch (error: any) { ctx.ui.notify(error.message, "error"); }
		},
	});
}
