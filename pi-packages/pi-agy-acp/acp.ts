/**
 * A minimal Agent Client Protocol client over one `agy acp --stdio` process (#648): newline-delimited JSON-RPC 2.0 on
 * its stdin and stdout. Requests get ids and a promise; notifications (`session/update`) and the agent's own requests
 * (`session/request_permission`, anything else: method not found) go to handlers. The process runs in its own process
 * group, so `kill()` ends agy and every command it started; its exit fails every pending request.
 */
import { type ChildProcessWithoutNullStreams, spawn } from "node:child_process";

export interface RpcError {
	code: number;
	message: string;
	data?: unknown;
}

/** A JSON-RPC error answer, as an Error. */
export class AcpError extends Error {
	code: number;
	data?: unknown;
	constructor(error: RpcError) {
		super(typeof error?.message === "string" && error.message ? error.message : `ACP error ${error?.code}`);
		this.code = typeof error?.code === "number" ? error.code : 0;
		this.data = error?.data;
	}
}

/** JSON-RPC: the method does not exist. */
export const METHOD_NOT_FOUND = -32601;
/** ACP: authentication required. */
export const AUTH_REQUIRED = -32000;
/** ACP: resource (a session) not found. */
export const NOT_FOUND = -32002;

export type NotificationHandler = (method: string, params: any) => void;
export type RequestHandler = (method: string, params: any) => Promise<unknown>;

export interface SpawnOptions {
	command: string;
	args: string[];
	cwd: string;
	env: NodeJS.ProcessEnv;
}

/** How many characters of agy's stderr are kept to explain an exit. */
const STDERR_KEEP = 2_000;

export class AcpClient {
	readonly child: ChildProcessWithoutNullStreams;
	/** Why the process is gone ("" while it runs). */
	exited = "";
	private nextId = 1;
	private pending = new Map<number, { resolve: (value: any) => void; reject: (error: Error) => void }>();
	private buffer = "";
	private stderr = "";
	private notificationHandlers = new Set<NotificationHandler>();
	private exitHandlers = new Set<(why: string) => void>();
	onRequest: RequestHandler = async (method) => {
		throw new AcpError({ code: METHOD_NOT_FOUND, message: `Method not found: ${method}` });
	};

	constructor(options: SpawnOptions) {
		this.child = spawn(options.command, options.args, {
			cwd: options.cwd,
			env: options.env,
			detached: true,
			stdio: ["pipe", "pipe", "pipe"],
		});
		this.child.stdout.setEncoding("utf8");
		this.child.stderr.setEncoding("utf8");
		this.child.stdout.on("data", (chunk: string) => this.read(chunk));
		this.child.stderr.on("data", (chunk: string) => {
			this.stderr = (this.stderr + chunk).slice(-STDERR_KEEP);
		});
		this.child.stdin.on("error", () => {});
		this.child.on("error", (error) => this.gone(`could not run ${options.command}: ${error.message}`));
		this.child.on("exit", (code, signal) => {
			const tail = this.stderr.trim().split("\n").slice(-5).join("\n");
			this.gone(`agy acp exited (${signal ? `signal ${signal}` : `code ${code}`})${tail ? `: ${tail}` : ""}`);
		});
	}

	/** Whether the process still runs. */
	get alive(): boolean {
		return this.exited === "";
	}

	onNotification(handler: NotificationHandler): () => void {
		this.notificationHandlers.add(handler);
		return () => this.notificationHandlers.delete(handler);
	}

	onExit(handler: (why: string) => void): () => void {
		this.exitHandlers.add(handler);
		return () => this.exitHandlers.delete(handler);
	}

	private gone(why: string): void {
		if (this.exited) return;
		this.exited = why;
		for (const { reject } of this.pending.values()) reject(new Error(why));
		this.pending.clear();
		for (const handler of [...this.exitHandlers]) handler(why);
	}

	private write(message: Record<string, unknown>): void {
		if (!this.alive) throw new Error(this.exited);
		this.child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", ...message })}\n`);
	}

	request(method: string, params: unknown): Promise<any> {
		if (!this.alive) return Promise.reject(new Error(this.exited));
		const id = this.nextId++;
		return new Promise((resolve, reject) => {
			this.pending.set(id, { resolve, reject });
			try {
				this.write({ id, method, params });
			} catch (error) {
				this.pending.delete(id);
				reject(error as Error);
			}
		});
	}

	notify(method: string, params: unknown): void {
		if (this.alive) this.write({ method, params });
	}

	private read(chunk: string): void {
		this.buffer += chunk;
		let index: number;
		while ((index = this.buffer.indexOf("\n")) >= 0) {
			const line = this.buffer.slice(0, index).trim();
			this.buffer = this.buffer.slice(index + 1);
			if (line) this.dispatch(line);
		}
	}

	private dispatch(line: string): void {
		let message: any;
		try {
			message = JSON.parse(line);
		} catch {
			return; // not JSON-RPC (a stray log line): ignored
		}
		if (message === null || typeof message !== "object") return;
		if (typeof message.method === "string" && message.id !== undefined && message.id !== null) {
			const id = message.id;
			this.onRequest(message.method, message.params).then(
				(result) => this.alive && this.write({ id, result: result ?? null }),
				(error: any) => this.alive && this.write({
					id,
					error: { code: typeof error?.code === "number" ? error.code : -32603, message: String(error?.message ?? error) },
				}),
			);
			return;
		}
		if (typeof message.method === "string") {
			for (const handler of [...this.notificationHandlers]) handler(message.method, message.params);
			return;
		}
		const waiting = this.pending.get(message.id);
		if (!waiting) return;
		this.pending.delete(message.id);
		if (message.error) waiting.reject(new AcpError(message.error));
		else waiting.resolve(message.result);
	}

	/** Ends the process group (agy and what it started): SIGTERM, then SIGKILL after graceMs. */
	kill(graceMs = 3_000): void {
		const pid = this.child.pid;
		if (!pid || !this.alive) return;
		const signal = (name: NodeJS.Signals) => {
			try {
				process.kill(-pid, name);
			} catch {
				try {
					this.child.kill(name);
				} catch {
					// already gone
				}
			}
		};
		signal("SIGTERM");
		const timer = setTimeout(() => this.alive && signal("SIGKILL"), graceMs);
		timer.unref();
	}
}
