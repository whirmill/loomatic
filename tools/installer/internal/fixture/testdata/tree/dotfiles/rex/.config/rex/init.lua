-- Managed by the loomatic rex component (rex/.config/rex/init.lua, docs/rex.md):
-- edit it there, sync with bootstrap, then `rex config check` and `rex config reload`.
-- Theme, notifications and Remote Control are Rex.app settings, not this file.
--
-- Keys: Rex's native shortcuts only (split cmd+d, focus alt+cmd+arrow, move
-- alt+shift+cmd+arrow, zoom shift+cmd+enter, palette shift+cmd+p; docs/rex.md).
-- The ctrl+b prefix key map Rex migrated from other terminals was removed by choice.

-- Shift+Enter inserts a newline in Claude Code and similar prompts instead of
-- submitting.
rex.bind("shift+enter", "pane.send_key", { key = "ctrl+j" })
