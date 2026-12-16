# Browser tools and process lifecycle

The browser policy has three routes: usable desktop in-app browser first; standalone Playwright CLI with task-owned Chrome when running in CLI or when the in-app provider is unavailable; project Playwright configuration and persistent specifications when the task explicitly asks for E2E tests. An explicitly selected browser/tab takes precedence. Browsers and sessions the task does not own (the user's own browser included) are left alone.

`browser-debug` owns provider selection and cleanup. Node REPL is an execution host: browser control still requires a browser package/provider. The CLI path needs neither Node REPL nor computer use nor a registered Chrome DevTools MCP. The opt-in `browser-debug` component (`python3 installer/sync.py install --yes --components browser-debug`) installs `@playwright/cli@0.1.25` and the `browser-debug` skill in every harness, and launches no browser; a home whose install record already lists `playwright-cli` has the component (`adopts_dependencies`). Without it no harness gets browser instructions. Browser engine dependencies are those resolved by that package (an unpinned Playwright release, which can change between installs). This pin is not a guarantee of an immutable transitive dependency tree.

## Owned resources

Use the browser session helper with a unique task/lane name. It enforces a positive, bounded idle expiry on `open`, defaults to ten minutes, and allows only session commands and rejects global close/kill/dashboard/install, attachment and profile/config overrides. It supplies an explicit isolated configuration, strips MCP environment overrides and selects an empty dedicated global-config root; this last resolver interface is tied to the pinned CLI and requires compatibility verification on upgrades. Headed sessions receive the same expiry. Close in `finally` after success or failure and verify the named session disappears. Idle expiry is a crash fallback, not immediate cancellation cleanup, and commands refresh it. CLI actions are allowed only within the task's authority; a named session is an ownership convention, not a security boundary. Record any deliberate retained reproduction with owner, reason and expiry.

For development servers, retain the native execution/session ID, owner and finite startup deadline. Prefer a runner that can cancel its own process tree. Use `try/finally` for owned subprocesses; on termination send TERM, wait within a deadline and escalate only against positively identified owned processes. A PID alone may have been reused: check identity before acting. Do not launch an untracked `&` server or broad name-based cleanup. Never stop a shared or user-owned server as task cleanup.

## Native Codex runtime boundary

A final answer, `FINAL_ANSWER` receipt or child interruption establishes logical state, not disposal of a loaded native thread or MCP transport. Closing tabs/CLI sessions can be enforced here; unloading desktop App Server transports is controlled by the runtime. Use native close/unsubscribe if exposed and authorized. If unavailable, disclose the retention boundary, rather than substituting a process killer or background reaper.

The [App Server documentation](https://learn.chatgpt.com/docs/app-server#unsubscribe-from-a-loaded-thread) distinguishes loaded idle threads from unloaded threads: unsubscribe removes a subscriber, while unload depends on subscriber/activity conditions. MCP startup/tool timeouts are request limits, not idle process expiry. The [Codex changelog](https://learn.chatgpt.com/docs/changelog) includes unload/shutdown fixes; verify the actual desktop binary before attributing a fix to a release.

## Read-only audit and migration

Run `python3 tools/helpers/lib/audit_codex_processes.py` for a sanitized PID/parent/family/RSS census. It does not print command arguments or environments and never terminates processes. Compare snapshots around fresh sessions and controlled close, recording versions and native IDs. RSS totals are not a reclaimed-memory estimate. A sleeping or old process, or a directory with no visible active chat, does not prove abandonment.

An earlier audit found many Chrome DevTools launcher/server/watchdog groups whose ancestry led to a live desktop App Server; they were not demonstrated PPID=1 orphans. Removing the global Chrome MCP prevents new copies from that configuration; it does not retroactively terminate existing loaded threads.

The baseline now has no global MCP server, and the formerly agent-scoped operational MCPs retired with the native agent catalog ([Codex MCP policy](codex.md#mcp)). Machine-local plugins (including Node REPL, computer use and Codex app tools) may belong to desktop runtime capabilities; do not blindly disable them. Project-local and machine-local MCP or plugin configuration is a separate ownership/configuration boundary; change it only in its own scope after confirming consumers. Do not change another repository through this bootstrap.

Bootstrap only the Codex component and browser dependency, then verify effective configuration. Existing chats can retain old capabilities until their runtime closes; no automatic restart or process cleanup is performed.

Run `python3 installer/checks/check_browser_runtime.py` after installing or changing the CLI. It calls the installed resolver with hostile project/global/environment settings, without launching a browser, and verifies the owned adapter excludes them. This live dependency check is separate from the hermetic source gate.

The CLI is exactly 0.1.25: the `browser-debug` component's `npm:@playwright/cli` key in `installer/mise.toml`, its npm graph locked through aube (`minimum_release_age` 2026-11-19), installed by an explicit install after mise's Node 24.24.0. `~/.local/bin/playwright-cli` is a managed shim bound to that Node's resolved path and the installed CLI, never the `PATH`'s Node; a different file there (a former `npm install -g --prefix ~/.local` link included) moves to the run's backup. The configuration-only sync installs nothing.

The portable Codex baseline turns plugins off (`features.plugins = false`), so the policies below apply only on a machine whose `~/.codex/config.local.toml` turns them back on. Sites and Work Pets use stock native plugin behavior. The installed-plugin check accepts their native enabled state; Template Creator keeps its explicit disabled policy. This reset changes configuration policy, not plugin installation or native permissions.
