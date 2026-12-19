/**
 * Pi's current activity as one short line, from an allowlist: paths for the file tools, the program and at
 * most one allowlisted subcommand for bash, fixed labels for search and web tools; never arguments,
 * patterns, queries or URLs. Keeps the same `SUBCOMMAND_PROGRAMS` allowlist as loomux-job's
 * summarize (tools/loomux/internal/job/store.go; verified by test/test_pi_herdr_status.mjs).
 */
import { homedir } from "node:os";
import path from "node:path";

const CONTROL_CHARS = /[\x00-\x1f\x7f-\x9f]+/g;
const PROGRAM_NAME = /^[A-Za-z0-9][A-Za-z0-9._+-]{0,31}$/;
const SUBCOMMAND = /^[a-z][a-z0-9-]{0,23}$/;
const ASSIGNMENT = /^[A-Za-z_][A-Za-z0-9_]*=/;
const SHELL_TOKEN = /(?:[^\s|;&<>()"']|"(?:\\.|[^"\\])*"|'[^']*')+|&&|\|\||[|;&<>()]/g;
export const MAX_ACTIVITY_CHARS = 80;
const MAX_ARG_CHARS = 56;

// Programs whose first positional word is a subcommand, not data, a URL or a credential.
export const SUBCOMMAND_PROGRAMS = new Set(`
agent-memory apk apt apt-get asdf aws az bazel brew bun cargo cmake colima conda deno direnv dnf docker doctl
dotnet dpkg engram flatpak fly flyctl forge-task gcloud gh git glab go gradle gsutil hatch hcloud helm herdr
herdr-job herdr-service hg jj journalctl just kubectl kustomize lane launchctl limactl loomem loomux loomux-job
loomux-service make mamba mise mux mux-job mux-service mvn nerdctl netlify next nix npm nx openssl orb orbctl
packer pacman pdm pi-memory pip pip3 pipx playwright pnpm podman poetry prisma pulumi railway rex ruff rustup
service snap supabase svn swift systemctl tailscale terraform tmux tofu turbo uv vagrant vastai vercel vite
wrangler wt yarn yum zellij zig
`.split(/\s+/).filter(Boolean));
// Wrappers looked through, with the options that take a value (loomux-job's wrappers).
const WRAPPERS: Record<string, Set<string>> = {
	env: new Set(["-u", "--unset", "-C", "--chdir", "-S"]), "lane-heavy": new Set(["--wait-min"]),
	nice: new Set(["-n"]), nohup: new Set(), time: new Set(),
	caffeinate: new Set(["-w", "-t"]), unbuffer: new Set(), stdbuf: new Set(["-i", "-o", "-e"]),
	timeout: new Set(["-s", "-k", "--signal", "--kill-after"]), gtimeout: new Set(["-s", "-k", "--signal", "--kill-after"]),
	exec: new Set(["-a"]), command: new Set(), "safe-run": new Set(["--rw"]),
};

export function oneLine(text: unknown, maxChars?: number): string | undefined {
	if (typeof text !== "string") return undefined;
	const cleaned = text.replace(CONTROL_CHARS, " ").replace(/\s+/g, " ").trim();
	if (!cleaned) return undefined;
	const chars = [...cleaned];
	if (maxChars !== undefined && chars.length > maxChars) return `${chars.slice(0, Math.max(1, maxChars - 1)).join("").trimEnd()}…`;
	return cleaned;
}

/** `program subcommand` (subcommand only for SUBCOMMAND_PROGRAMS), `program`, or undefined. */
export function summarizeCommand(raw: unknown): string | undefined {
	if (typeof raw !== "string") return undefined;
	const line = raw.split(/\r?\n/).map((part) => part.trim()).find((part) => part && !part.startsWith("#"));
	if (!line) return undefined;
	const words = line.slice(0, 4096).match(SHELL_TOKEN) ?? [];
	let index = 0;
	while (index < words.length) {
		const word = words[index]!;
		const name = path.posix.basename(word);
		if (ASSIGNMENT.test(word)) {
			index += 1;
			continue;
		}
		const valued = WRAPPERS[name];
		if (!valued) break;
		const rest = words.slice(index + 1);
		if (name === "safe-run" && rest.includes("--")) {
			index += rest.indexOf("--") + 2;
			continue;
		}
		index += 1;
		while (index < words.length && (words[index]!.startsWith("-") || ASSIGNMENT.test(words[index]!))) {
			if (words[index] === "--") {
				index += 1;
				break;
			}
			index += valued.has(words[index]!) ? 2 : 1;
		}
		if (name === "timeout" || name === "gtimeout") index += 1; // the duration
	}
	const raw0 = words[index];
	if (!raw0 || raw0.includes("://") || /[@$`"']/.test(raw0)) return undefined;
	const program = path.posix.basename(raw0);
	if (!PROGRAM_NAME.test(program)) return undefined;
	const next = words[index + 1];
	return SUBCOMMAND_PROGRAMS.has(program) && next !== undefined && SUBCOMMAND.test(next) ? `${program} ${next}` : program;
}

export function shortPath(raw: unknown, cwd: string, home = homedir()): string | undefined {
	const text = oneLine(raw);
	if (!text) return undefined;
	let shown = text;
	if (cwd && path.isAbsolute(text)) {
		const relative = path.relative(cwd, text);
		if (relative && !relative.startsWith("..") && !path.isAbsolute(relative)) shown = relative;
		else if (home && (text === home || text.startsWith(`${home}${path.sep}`))) shown = `~${text.slice(home.length)}`;
	}
	if (shown.length > MAX_ARG_CHARS) {
		const tail = shown.split("/").filter(Boolean).slice(-2).join("/");
		if (tail && tail.length + 2 <= MAX_ARG_CHARS) return `…/${tail}`;
		return oneLine(shown, MAX_ARG_CHARS);
	}
	return shown;
}

const FIXED: Record<string, string> = {
	grep: "Searching files", find: "Finding files", web_search: "Searching the web", fetch_content: "Fetching content",
	source_check: "Checking sources", get_search_content: "Reading search results", web_enable: "Enabling web tools",
	ask_user_question: "Asking user", job_wait: "Arming a job wait",
	job_run: "Starting a job",
};
const FILE_VERBS: Record<string, [string, string]> = {
	read: ["Reading", "file"], edit: ["Editing", "file"], write: ["Writing", "file"], ls: ["Listing", "directory"],
};

/** One tool call as an activity line. */
export function toolActivity(toolName: string, args: unknown, cwd: string, home = homedir()): string {
	const record = args && typeof args === "object" ? (args as Record<string, unknown>) : {};
	let text: string;
	if (FILE_VERBS[toolName]) {
		const [verb, what] = FILE_VERBS[toolName]!;
		const target = shortPath(record.path, cwd, home);
		text = target ? `${verb} ${target}` : `${verb} ${what}`;
	} else if (toolName === "bash") {
		const command = summarizeCommand(record.command);
		text = command ? `Running ${command}` : "Running command";
	} else if (FIXED[toolName]) {
		text = FIXED[toolName]!;
	} else if (toolName === "worktrunk") {
		const sub = oneLine(record.command);
		text = sub && SUBCOMMAND.test(sub) ? `Worktrunk ${sub}` : "Running Worktrunk";
	} else if (toolName === "lane_wait") {
		const lane = oneLine(record.lane, 32);
		const sending = record.brief === true || (typeof record.prompt === "string" && record.prompt.trim().length > 0);
		text = lane ? `${sending ? "Sending to" : "Waiting for"} lane ${lane}` : "Waiting for lane";
	} else {
		text = `Running ${toolName.replace(/[_-]+/g, " ").trim() || "tool"}`;
	}
	return oneLine(text, MAX_ACTIVITY_CHARS) ?? "Working";
}
