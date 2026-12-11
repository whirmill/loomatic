local M = {}

local state = {
  editor_win = nil,
  mini_map_configured = false,
  tool_wins = {},
}

-- `g:loomatic_ide`, which `nvimide` sets before startup.
local function ide_requested()
  return vim.g.loomatic_ide == 1
end

local function project_root()
  return vim.fs.root(0, '.git') or vim.uv.cwd()
end

local function valid_window(win)
  return type(win) == 'number' and vim.api.nvim_win_is_valid(win)
end

local function normal_buffer(buf)
  return vim.bo[buf].buftype == '' and vim.bo[buf].filetype ~= 'oil'
end

function M.is_file_tab_buffer(buf)
  return vim.api.nvim_buf_is_valid(buf)
    and vim.bo[buf].buflisted
    and vim.bo[buf].buftype == ''
    and vim.bo[buf].filetype ~= 'oil'
    and vim.api.nvim_buf_get_name(buf) ~= ''
end

local function remember_editor(win)
  if valid_window(win) then
    state.editor_win = win
  end
end

local function find_editor()
  if valid_window(state.editor_win) and normal_buffer(vim.api.nvim_win_get_buf(state.editor_win)) then
    return state.editor_win
  end
  for _, win in ipairs(vim.api.nvim_list_wins()) do
    if normal_buffer(vim.api.nvim_win_get_buf(win)) then
      remember_editor(win)
      return win
    end
  end
end

local function ensure_editor()
  local win = find_editor()
  if win then
    return win
  end
  if not normal_buffer(vim.api.nvim_get_current_buf()) then
    vim.cmd.enew()
  end
  win = vim.api.nvim_get_current_win()
  remember_editor(win)
  return win
end

local function ensure_minimap()
  if state.mini_map_configured then
    return true
  end
  local ok, map = pcall(require, 'mini.map')
  if not ok then
    vim.notify('mini.map is unavailable', vim.log.levels.WARN)
    return false
  end
  map.setup {
    integrations = {
      map.gen_integration.builtin_search(),
      map.gen_integration.diagnostic(),
      map.gen_integration.gitsigns(),
    },
    symbols = { scroll_line = '>', scroll_view = '|' },
    window = { side = 'right', width = 10, winblend = 20, show_integration_count = false },
  }
  state.mini_map_configured = true
  return true
end

local function fallback_buffer(excluded)
  for _, buf in ipairs(vim.api.nvim_list_bufs()) do
    if buf ~= excluded and M.is_file_tab_buffer(buf) then
      return buf
    end
  end
  local buf = vim.api.nvim_create_buf(false, false)
  vim.bo[buf].bufhidden = 'wipe'
  vim.bo[buf].swapfile = false
  return buf
end

function M.close_buffer(buf)
  buf = tonumber(buf)
  if not buf or not M.is_file_tab_buffer(buf) then
    return
  end
  if vim.bo[buf].modified then
    vim.notify('Buffer has unsaved changes: ' .. vim.fn.fnamemodify(vim.api.nvim_buf_get_name(buf), ':t'), vim.log.levels.WARN)
    return
  end
  local fallback = fallback_buffer(buf)
  for _, win in ipairs(vim.api.nvim_list_wins()) do
    if vim.api.nvim_win_get_buf(win) == buf then
      vim.api.nvim_win_set_buf(win, fallback)
    end
  end
  local ok, err = pcall(vim.api.nvim_buf_delete, buf, { force = false })
  if not ok then
    vim.notify(tostring(err), vim.log.levels.ERROR)
  end
end

function M.open_minimap()
  if ensure_minimap() and MiniMap then
    MiniMap.open()
  end
end

function M.toggle_minimap()
  if ensure_minimap() and MiniMap then
    MiniMap.toggle()
  end
end

function M.layout()
  vim.g.loomatic_ide = 1
  require('lazy').load { plugins = { 'bufferline.nvim' } }

  local editor = ensure_editor()
  local oil_window
  for _, win in ipairs(vim.api.nvim_list_wins()) do
    if vim.bo[vim.api.nvim_win_get_buf(win)].filetype == 'oil' then
      oil_window = win
      break
    end
  end
  if not valid_window(oil_window) then
    vim.api.nvim_set_current_win(editor)
    vim.cmd 'topleft 32vsplit'
    require('oil').open(project_root())
    vim.wo.winfixwidth = true
    vim.cmd 'vertical resize 32'
  end
  if valid_window(editor) then
    vim.api.nvim_set_current_win(editor)
  end
  M.open_minimap()
end

function M.oil_select()
  local oil = require 'oil'
  if not ide_requested() then
    oil.select()
    return
  end
  local entry = oil.get_cursor_entry()
  local directory = entry
    and (entry.type == 'directory' or (entry.type == 'link' and entry.meta and entry.meta.link_stat and entry.meta.link_stat.type == 'directory'))
  if directory then
    oil.select()
    return
  end
  oil.select {
    close = false,
    handle_buffer_callback = function(buf)
      local editor = ensure_editor()
      vim.api.nvim_win_set_buf(editor, buf)
      vim.bo[buf].buflisted = true
      remember_editor(editor)
      vim.api.nvim_set_current_win(editor)
      M.open_minimap()
    end,
  }
end

local function focus_or_open_tool(name, command)
  if valid_window(state.tool_wins[name]) then
    vim.api.nvim_set_current_win(state.tool_wins[name])
    return
  end
  if vim.fn.executable(command[1]) == 0 then
    vim.notify(command[1] .. ' is not executable', vim.log.levels.ERROR)
    return
  end
  vim.api.nvim_set_current_win(ensure_editor())
  vim.cmd 'botright 48vsplit'
  vim.cmd 'vertical resize 48'
  local win = vim.api.nvim_get_current_win()
  local buf = vim.api.nvim_create_buf(false, true)
  vim.api.nvim_win_set_buf(win, buf)
  vim.bo[buf].bufhidden = 'hide'
  vim.b[buf].loomatic_ide_tool = name
  local job = vim.fn.jobstart(command, { cwd = project_root(), term = true })
  if job <= 0 then
    vim.api.nvim_win_close(win, true)
    error(('Unable to start %s (jobstart=%d)'):format(name, job))
  end
  state.tool_wins[name] = win
  vim.cmd.startinsert()
end

function M.open_lazygit()
  focus_or_open_tool('lazygit', { 'lazygit' })
end

function M.open_codex()
  focus_or_open_tool('codex', { 'codex' })
end

function M.setup()
  vim.api.nvim_create_user_command('Ide', M.layout, { desc = 'Open the Loomatic IDE layout' })
  vim.api.nvim_create_user_command('IdeLazygit', M.open_lazygit, { desc = 'Open lazygit in an IDE pane' })
  vim.api.nvim_create_user_command('IdeCodex', M.open_codex, { desc = 'Open Codex in an IDE pane' })
  vim.api.nvim_create_user_command('IdeToggleMinimap', M.toggle_minimap, { desc = 'Toggle the IDE minimap' })

  vim.keymap.set('n', '<leader>ti', M.layout, { desc = 'IDE layout' })
  vim.keymap.set('n', '<leader>tg', M.open_lazygit, { desc = 'Lazygit side pane' })
  vim.keymap.set('n', '<leader>tc', M.open_codex, { desc = 'Codex side pane' })
  vim.keymap.set('n', '<leader>tm', M.toggle_minimap, { desc = 'Toggle minimap' })

  vim.api.nvim_create_autocmd('WinEnter', {
    group = vim.api.nvim_create_augroup('loomatic-ide-windows', { clear = true }),
    callback = function()
      if normal_buffer(vim.api.nvim_get_current_buf()) then
        remember_editor(vim.api.nvim_get_current_win())
      end
    end,
  })
  vim.api.nvim_create_autocmd('VimEnter', {
    group = vim.api.nvim_create_augroup('loomatic-ide-startup', { clear = true }),
    callback = function()
      if ide_requested() then
        vim.schedule(M.layout)
      end
    end,
  })
end

return M
