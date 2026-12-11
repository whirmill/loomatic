# TODO: portable Codex home and storage migration

Status: proposal, not scheduled. This document authorizes no data movement, process
shutdown, cleanup, volume changes, or new symlinks.

## Portable configuration

- Resolve effective Codex home from `CODEX_HOME`, otherwise `~/.codex`.
- Make bootstrap, renderer, checks, app and daemon use that same home.
- Preserve ordinary behavior when effective home equals the standard default.
- For a nonstandard home, verify accessibility and writability. If the path
  lies on a separately mounted volume, verify that volume is present and is
  the expected one before creating directories or starting runtime writers.
- A custom home on the internal drive must also work. Do not impose an external volume,
  `/Volumes`, or a specific layout on colleagues or Linux installations.
- Keep destination, optional volume identity, and desktop data path machine-local.
- Stop clearly when a required volume is absent; never silently fall back to
  internal storage or create a directory at an unmounted volume's mountpoint.
- Use real configuration paths, never relocation symlinks. Validate GUI launch,
  shell environment, daemon/updater restarts, bootstrap, logout and reboot.
- The installed desktop bundle recognized `CODEX_ELECTRON_USER_DATA_PATH` during
  the audit. Treat it as version-specific local evidence and test it before use.

## Parameterized migration

1. Refresh the inventory, source/destination map, runtime versions and writer
   census. Do not infer stopped writers from silence or from completed chats.
2. Record worktree HEAD, tracked changes, untracked and ignored files; preserve
   all recoverable work and inventory other internal Codex-owned locations.
3. Prepare an external backup, verification manifest and rollback procedure.
   Verify destination capacity, ownership and permissions for auth and dumps.
4. Rehearse migration on a copy, including SQLite integrity and session resume.
5. Agree a maintenance window, stop all writers, and finish a consistent copy
   with SQLite WAL state handled correctly and metadata preserved.
6. Repair Git worktree registrations and selectively update operational paths
   in config, databases, app state and automations. Preserve historical message
   content; avoid blind textual replacement. Handle multiple SQLite homes
   separately rather than merging state databases.
7. Verify old session resume, artifact access, unchanged worktree contents,
   MCP/computer use, automation and new session/worktree/artifact write paths.
8. Remove internal originals only after verified cutover and rollback backup.
   Monitor that internal directories do not start growing again.

## Audit before execution

Measure the Codex home and desktop user data by area (sessions, visualizations,
worktrees, thread history and logs databases, packages), count worktrees with
tracked or untracked changes, list absolute internal paths in sessions,
workspace references and MCP configuration, find every state database (the home
root and its `sqlite/` directory can both hold one), and list running app-server,
daemon and updater processes. Record the destination volume's filesystem and
ownership settings.

## Acceptance

Test standard home, custom internal home, custom separate-volume home, absent
volume, wrong volume and unwritable destination. Bootstrap must be repeatable,
existing sessions/worktrees must remain usable, and new bulk data must use the
configured destination across app/CLI/daemon and reboot.
