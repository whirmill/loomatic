# Codex MCP startup latency

How to troubleshoot Codex appearing stuck on "loading MCPs", and why the portable
baseline defines no global MCP server. See the [Codex runbook](codex.md#mcp) for the
current MCP policy.

## Usual causes

- **Remote MCP authentication.** Every globally enabled remote MCP server pays its
  OAuth discovery or login check at each thread start, even when none of its tools
  is used; a server that is not logged in (repeated `401 Unauthorized`, `Not logged
  in`) still adds that cost. `mcp_manager_init` itself is negligible.
- **Shell snapshot.** `shell_snapshot` can add around a second or more to a thread
  start, which pushes `session_init` past two seconds together with MCP
  authentication.
- **Plugin manifest warnings.** Invalid cached plugin manifests (`prompt must be at
  most 128 characters`, `maximum of 3 prompts is supported`) add noise and repeated
  manifest processing, though not the worst delays.

## Troubleshooting

1. Check `~/.codex/log/codex-tui.log` for `session_init.auth_mcp`,
   `session_init:shell_snapshot` and `thread_spawn ... session_init:
   codex_core::codex: close`, and `~/.codex/logs_2.sqlite` for repeated network or
   authentication activity of remote MCP servers.
2. Decide which cost dominates: MCP authentication, the shell snapshot, plugin
   manifest noise, or model warm-up overlap.
3. Keep the portable baseline conservative and put machine-specific choices in
   `~/.codex/config.local.toml`: disable the remote MCP servers you do not use
   there, and, if the snapshot dominates, `features.shell_snapshot = false`
   (commented in `dotfiles/codex/.codex/config.local.example.toml`).
4. A plugin warning from the local cache (`~/.codex/.tmp/plugins/plugins`) comes
   back when the cache is refreshed from upstream, until the upstream manifest is
   fixed.

## What the repository keeps

- `dotfiles/codex/.codex/config.toml` defines no global MCP server. Browser evidence uses
  available desktop tools, then the standalone Playwright CLI
  ([browser tools](browser-tools-and-process-lifecycle.md)).
- `dotfiles/codex/.codex/config.local.example.toml` documents rare machine-wide MCP
  overrides as full server definitions (add an explicit `tool_timeout_sec` when
  you copy one, as [Codex](codex.md) recommends), and keeps
  the `shell_snapshot` disable snippet commented so copying the file does not
  change startup behavior.

## A CLI that works while its MCP is not logged in

A CLI can succeed in your shell because the shell exports its token, while the
same tool launched as an MCP server by Codex fails as not logged in. For an
intentional machine-local MCP override, declare the variable passthrough in
`~/.codex/config.local.toml`:

```toml
[mcp_servers.example]
command = "example-cli"
args = ["mcp"]
env_vars = ["EXAMPLE_API_TOKEN"]
```

The parent Codex process must already inherit the variable. Store only its name
in configuration, never the token value. Bootstrap merges this local stanza into
the effective config; the portable baseline still defines no global MCP.
