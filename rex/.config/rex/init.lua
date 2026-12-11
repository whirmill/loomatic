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

-- Pane layouts on demand (docs/mux.md, "Layouts on Rex"): the "Layout…" action in the command palette
-- (shift+cmd+p). No key is bound: Rex's native shortcuts already split, move, zoom and focus panes.
-- mux-layout on Rex (docs/mux.md): the focused pane is the main one.
local function mux_layout(ctx, argv)
  local command = { "/bin/zsh", "-lc", 'exec mux-layout "$@"', "mux-layout" }
  for _, arg in ipairs(argv) do command[#command + 1] = arg end
  local r, err = rex.exec(command, { env = { MUX_BACKEND = "rex", REX_BLOCK = ctx.block_id }, timeout = 25 })
  if r == nil then error(err, 0) end
  if not r.ok then error(r.stderr ~= "" and r.stderr or ("mux-layout exited " .. r.code), 0) end
  return r.stdout
end

local function pick(ctx, command, title, multiple)
  local items = rex.json.decode(mux_layout(ctx, { command, "--choices" }))
  if #items == 0 then error("mux-layout: no other tab in this session", 0) end
  local answer, why = rex.ui.pick{ title = title, items = items, multiple = multiple }
  if answer == nil and why ~= "cancelled" then error("mux-layout: no answer (" .. why .. ")", 0) end
  return answer
end

rex.action{
  name = "mux_layout",
  title = "Layout…",
  description = "Arrange this tab around the focused pane (mux-layout)",
  category = "Layout",
  args = { command = "string?" },
  run = function(ctx, args)
    local command = args.command
      or pick(ctx, "menu", "Layout for the current tab (the focused pane is the main one)", false)
    if command == nil then return end
    local argv = { command }
    if command == "collect" then
      local tabs = pick(ctx, "collect", "Bring these tabs beside the main pane", true)
      if tabs == nil or #tabs == 0 then return end
      for _, id in ipairs(tabs) do argv[#argv + 1] = id end
    elseif command == "gather" then
      local pane = pick(ctx, "gather", "Bring this tab's panes beside", false)
      if pane == nil then return end
      argv[2] = pane
    end
    return { output = mux_layout(ctx, argv) }
  end,
}
