/**
 * Opt-in GPU kits UI: one `/gpu <provider>` command (colab, vast, azure) over the installed kits' launchers. No
 * provider call, login or rental on Pi startup.
 *
 * The provider logic is the loomgpu provider command (tools/gpu/cmd/loomgpu, #334, which every kit component installs
 * into ~/.local/bin; for one release the former ~/.local/bin/gpu-provider where loomgpu is not there): `describe`
 * names the installed providers and their job specs (a one-kit home offers exactly its provider), `plan` turns
 * `/gpu <provider> <args>` into one action (confirmation, job, launcher call, log), `complete` its argument
 * completions. This file only runs those actions with Pi: confirmations, the loomux-job runner (gpu-job.ts), notices and
 * the model switch after a start.
 */
import { execFileSync } from "node:child_process";
import { accessSync, constants, existsSync, readdirSync, renameSync, rmSync, statSync, writeFileSync } from "node:fs";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { complete, ENV, exec, gpuJob, HOME, type Job, type JobSpec, runTail, summary, text } from "./gpu-job.ts";

const SHARE = `${HOME}/.local/share`;
/** A kit's ownership receipt (the installer's): the provider interface runs only where a kit is installed. */
const RECEIPT = ".loomatic-managed.json";
/** The provider interface the kit components install, the first of these that is an executable regular file:
 * loomgpu provider (a managed real file, built from the checkout), then for one release (#334) the former gpu-provider
 * a machine on the previous release still has. Resolved on every call (installed): a running Pi picks up a loomgpu a
 * later sync builds, and keeps working once the gpu-provider link is removed. */
type Interface = { command: string; prefix: string[] };
const INTERFACES: Interface[] = [
	{ command: `${HOME}/.local/bin/loomgpu`, prefix: ["provider"] },
	{ command: `${HOME}/.local/bin/gpu-provider`, prefix: [] },
];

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

/** The installed provider interface now, or undefined. */
function installed(): Interface | undefined {
	return INTERFACES.find(item => executable(item.command));
}

type Data = {
	name: string; cli: string; marker: string; state: string; log: string; job: string; muxName: string; prefix: string;
	run: string; busy: string; envNames: string[]; envPrefixes: string[];
	envExtra: { cancelFile?: { name: string; dir: string; prefix: string }; optIn?: { flag: string; names: string[] } };
	notice: { ok: string; fail: string; summary: string[]; summaryFallback?: string };
	model: { from: "served" } | { from: "arg"; index: number; commands: string[] };
};
type Prompt = { file: string; section: string; command: string; description: string; editor: string };
type Provider = { name: string; kit: string; description: string; subs: string[]; usage: string; job: Data; prompt: Prompt | null };
type Plan = {
	action: "job" | "run" | "log"; args: string[]; confirm: { title: string; body: string } | null;
	stop: "job" | "clear" | null; served?: string | null; timeout?: number; fallback?: string; hidden?: boolean; empty?: string;
	stopFailed?: { warning: string; args: string[]; timeout: number; fallback: string };
};

/** The provider interface, once a kit is installed (its launcher next to its receipt) and loomgpu with it. */
function member(): Interface | undefined {
	let names: string[] = [];
	try { names = readdirSync(SHARE); } catch { return undefined; }
	const found = installed();
	if (!found) return undefined;
	for (const name of names.sort()) {
		if (/^[a-z]+-llm$/.test(name) && existsSync(`${SHARE}/${name}/${RECEIPT}`) && existsSync(`${SHARE}/${name}/${name}`))
			return found;
	}
}


let problem = "";
function describe(): Provider[] {
	const found = member();
	if (!found) return [];
	try {
		return JSON.parse(execFileSync(found.command, [...found.prefix, "describe"], { env: ENV, encoding: "utf8", timeout: 15_000 })).providers;
	} catch (error: any) {
		problem = `${error.stderr ?? ""}`.trim().split("\n").slice(-3).join(" ") || error.message;
		return [];
	}
}

const fill = (template: string, info: Job) => template.replaceAll("{command}", info.command);
/** The runner's spec from the provider's data: the notices and model rule are data, not provider code. */
function spec(data: Data): JobSpec {
	return {
		...data, run: new RegExp(data.run),
		envExtra: (run, source) => {
			const { cancelFile, optIn } = data.envExtra;
			const extra: Record<string, string> = {};
			if (cancelFile) extra[cancelFile.name] = `${cancelFile.dir}/${cancelFile.prefix}${run}`;
			if (optIn && source[optIn.flag] === "1") for (const name of optIn.names) if (source[name]) extra[name] = source[name]!;
			return extra;
		},
		notice: (info, ok, log) => data.notice.summary.includes(info.command)
			? summary(log, data.marker) || fill(data.notice.summaryFallback ?? "", info)
			: ok ? fill(data.notice.ok, info) : data.notice.fail,
		model: info => data.model.from === "served" ? info.served
			: data.model.commands.includes(info.command) ? info.args[data.model.index] : undefined,
	};
}

// Created once per module, so a reloaded extension stops the previous pollers.
const PROVIDERS = new Map(describe().map(provider => [provider.name, { ...provider, jobs: gpuJob(spec(provider.job)) }]));

export function completions(prefix: string) {
	const p = prefix.trimStart();
	if (!p.includes(" ")) return complete(p, [...PROVIDERS.keys()]);
	const name = p.slice(0, p.indexOf(" "));
	const provider = PROVIDERS.get(name);
	if (!provider) return [];
	if (!p.slice(name.length + 1).includes(" ")) return complete(p, provider.subs.map(sub => `${name} ${sub}`));
	const found = installed();
	if (!found) return [];
	try {
		const out = execFileSync(found.command, [...found.prefix, "complete", p], { env: ENV, encoding: "utf8", timeout: 5000 });
		return complete(p, out.split("\n").filter(Boolean));
	} catch { return []; }
}

/** The plan of `/gpu NAME WORDS`; a refusal (exit 2) is its usage. */
async function plan(name: string, words: string[], cwd: string): Promise<Plan> {
	const found = installed();
	if (!found) throw new Error("loomgpu is not installed (nor the former gpu-provider)");
	try {
		const out = await exec(found.command, [...found.prefix, "plan", name, "--cwd", cwd, ...words], { env: ENV, timeout: 30_000 });
		return JSON.parse(out.stdout);
	} catch (error: any) {
		const said = `${error.stderr ?? ""}`.trim();
		throw new Error(error.code === 2 && said ? said : `loomgpu provider plan failed: ${said.split("\n").slice(-3).join(" ") || error.message}`);
	}
}

/** Runs the launcher directly: its output, or its last lines when it fails (a hidden one shows only the fallback). */
async function launch(cli: string, args: string[], options: { timeout?: number; fallback?: string; hidden?: boolean }) {
	if (!options.hidden) return await runTail(cli, args, options.fallback ?? "failed", options.timeout);
	try {
		const out = await exec(cli, args, { env: ENV, timeout: options.timeout ?? 120_000 });
		return `${out.stdout}\n${out.stderr}`.trim();
	} catch {
		// Do not echo arbitrary CLI exception payloads (may include authentication URLs).
		throw new Error(options.fallback ?? "Command failed");
	}
}

export default function (pi: ExtensionAPI) {
	const handles = new Map([...PROVIDERS].map(([name, provider]) => [name, provider.jobs.attach(pi, false)]));
	// Reattach only a recorded local job; never call a provider implicitly.
	pi.on("session_start", async (_event, ctx) => { for (const handle of handles.values()) handle.resume(ctx); });
	pi.on("session_shutdown", async (_event, ctx) => { for (const handle of handles.values()) handle.clear(ctx); });
	const names = () => [...PROVIDERS.keys()].join(" | ");
	pi.registerCommand("gpu", {
		description: `GPU kits: /gpu <provider> <command> (installed: ${names() || "none"})`,
		getArgumentCompletions: completions,
		handler: async (raw, ctx) => {
			const [name, ...words] = raw.trim().split(/\s+/).filter(Boolean);
			try {
				const provider = name ? PROVIDERS.get(name) : undefined;
				if (!provider) {
					if (!PROVIDERS.size) throw new Error(`No GPU kit installed${problem ? ` (${problem})` : ""}: install a GPU kit component (docs/pi-harness.md)`);
					throw new Error(`Usage: /gpu <${names()}> [command]\n${[...PROVIDERS.values()].map(p => p.usage).join("\n")}`);
				}
				const handle = handles.get(provider.name)!;
				const action = await plan(provider.name, words, ctx.cwd ?? process.cwd());
				if (action.confirm && (!ctx.hasUI || !(await ctx.ui.confirm(action.confirm.title, action.confirm.body)))) return;
				if (action.stop === "clear") handle.clear(ctx);
				if (action.stop === "job" && !(await handle.stop(ctx)) && action.stopFailed) {
					ctx.ui.notify(action.stopFailed.warning, "warning");
					return ctx.ui.notify(await launch(provider.job.cli, action.stopFailed.args, action.stopFailed));
				}
				if (action.action === "log") return ctx.ui.notify(provider.jobs.recent() || action.empty || "No local job");
				if (action.action === "job") return await handle.start(action.args, ctx, action.served ?? undefined);
				ctx.ui.notify(await launch(provider.job.cli, action.args, action));
			} catch (error: any) { ctx.ui.notify(error.message, "error"); }
		},
	});
	for (const provider of PROVIDERS.values()) {
		const prompt = provider.prompt;
		if (!prompt) continue;
		// A provider's local prompt command (the interface names it): appended while one of its models is active.
		pi.on("before_agent_start", async (event, ctx) => {
			if (ctx.model?.provider === provider.name && text(prompt.file)) event.systemPromptOptions.sections[prompt.section] = text(prompt.file);
		});
		pi.registerCommand(prompt.command, {
			description: prompt.description,
			handler: async (args, ctx) => {
				const off = `${prompt.file}.off`;
				switch (args.trim() || "show") {
					case "show": return ctx.ui.notify(text(prompt.file) || `${prompt.command[0].toUpperCase()}${prompt.command.slice(1)} is off`);
					case "off": if (existsSync(prompt.file)) renameSync(prompt.file, off); return;
					case "on": if (!existsSync(prompt.file) && existsSync(off)) renameSync(off, prompt.file); return;
					case "edit": {
						if (!ctx.hasUI) return;
						const value = await ctx.ui.editor(prompt.editor, text(prompt.file) || text(off));
						if (value === undefined) return;
						writeFileSync(prompt.file, `${value}\n`, { mode: 0o600 });
						rmSync(off, { force: true });
						return;
					}
					default: ctx.ui.notify(`/${prompt.command} [show | edit | on | off]`, "warning");
				}
			},
		});
	}
}
