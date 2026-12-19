---
name: browser-debug
description: Inspect and debug web UI behavior with live DOM, console, network and interaction evidence from a task-owned Playwright CLI browser session. Use when browser observation would resolve a frontend or runtime question.
---

# Browser debug

## Select the surface

1. Honor an explicit browser or tab selection. In Codex Desktop prefer a usable
   in-app browser; confirm the provider and the capabilities the task needs
   before a long interaction (exposed tools alone do not prove availability).
2. Otherwise, and in every CLI harness, use the standalone `playwright-cli`
   (pinned 0.1.25) through the helper below; it needs no MCP, extension,
   computer use or Node REPL.
3. For persistent E2E specifications use the project's own Playwright runner,
   configuration and test directory: a CLI snapshot is not an E2E test.

Never touch the user's own browsers: their profiles, tabs or default-browser
setting; Playwright's browser engines are separate distributions.

## Owned session helper

The helper is the `browser-session` command on PATH (installed with this
skill). Use a unique session name containing the task and lane:

```sh
browser-session --session <task>-<lane>-smoke open <url>        # Chrome, ephemeral profile
browser-session --session <task>-<lane>-smoke snapshot
browser-session --session <task>-<lane>-smoke click <ref>
browser-session --session <task>-<lane>-smoke fill <ref> <text>
browser-session --session <task>-<lane>-smoke console
browser-session --session <task>-<lane>-smoke requests
browser-session --session <task>-<lane>-smoke screenshot
browser-session --session <task>-<lane>-smoke close
```

The helper allows only owned-session commands, refuses attachment to existing
browsers, persistent profiles and global cleanup, isolates the CLI's global
config and sets a finite idle timeout (10 minutes, refreshed by each command).
It is a guardrail, not a security boundary: `eval`, `run-code` and request
inspection stay available. Use `playwright-cli <command> --help` for options;
`set-reduced-motion`/`clear-reduced-motion` support motion checks. Set
`NO_UPDATE_NOTIFIER=1` for offline or egress-restricted tasks.

## Evidence

Take a fresh snapshot before choosing targets; refresh it after navigation,
dialogs or structural changes. Collect only the console, network, DOM or visual
evidence that resolves the question; use screenshots for visual claims. Report
expected versus observed behavior and verify a fix through the same flow.

## Lifecycle

Record the session when you open it and `close` it on success, failure and
interruption; verify it is gone. Start dev servers with `loomux-service` in a named,
task-owned window or tab (the global instructions' persistent-process policy) and stop only what this
task created. Never use `close-all` or `kill-all`. Keep a
reproduction open only with a stated owner, reason and expiry.

Logical completion or interruption does not prove native runtime disposal: use
native close/unload when exposed and authorized, otherwise report the boundary
(Codex App Server may retain loaded MCP transports).
