local M = {}
local symbol_component

local function normal_buffer()
  return vim.bo.buftype == ''
end

local function grapple_status()
  local grapple = package.loaded.grapple
  if not normal_buffer() or not grapple or type(grapple.exists) ~= 'function' or not grapple.exists() then
    return ''
  end
  local label = type(grapple.name_or_index) == 'function' and grapple.name_or_index() or 'mark'
  return string.format('%s %s', vim.g.have_nerd_font and '󰛢' or 'M', label)
end

local function macro_status()
  local register = vim.fn.reg_recording()
  if register == '' then
    return ''
  end
  return string.format('%s @%s', vim.g.have_nerd_font and '󰑋' or 'REC', register)
end

local function symbol_status()
  local trouble = package.loaded.trouble
  if not normal_buffer() or not trouble or MiniStatusline.is_truncated(110) then
    return ''
  end
  symbol_component = symbol_component
    or trouble.statusline {
      mode = 'lsp_document_symbols',
      groups = {},
      title = false,
      filter = { range = true },
      format = '{kind_icon}{symbol.name:Normal}',
    }
  return symbol_component.has() and symbol_component.get() or ''
end

function M.active()
  local mode, mode_hl = MiniStatusline.section_mode { trunc_width = 120 }
  local filename = MiniStatusline.section_filename { trunc_width = 140 }
  return MiniStatusline.combine_groups {
    { hl = mode_hl, strings = { mode } },
    {
      hl = 'MiniStatuslineDevinfo',
      strings = {
        MiniStatusline.section_git { trunc_width = 40 },
        MiniStatusline.section_diff { trunc_width = 75 },
        MiniStatusline.section_diagnostics { trunc_width = 75 },
        MiniStatusline.section_lsp { trunc_width = 90 },
      },
    },
    { hl = mode_hl, strings = { macro_status() } },
    '%<',
    { hl = 'MiniStatuslineFilename', strings = { filename, symbol_status() } },
    '%=',
    {
      hl = 'MiniStatuslineFileinfo',
      strings = { grapple_status(), MiniStatusline.section_fileinfo { trunc_width = 120 } },
    },
    {
      hl = mode_hl,
      strings = {
        MiniStatusline.section_searchcount { trunc_width = 75 },
        MiniStatusline.section_location { trunc_width = 75 },
      },
    },
  }
end

function M.inactive()
  return MiniStatusline.combine_groups {
    { hl = 'MiniStatuslineInactive', strings = { MiniStatusline.section_filename { trunc_width = 140 } } },
    '%=',
    {
      hl = 'MiniStatuslineInactive',
      strings = { grapple_status(), MiniStatusline.section_location { trunc_width = 75 } },
    },
  }
end

function M.setup()
  require('mini.statusline').setup {
    use_icons = vim.g.have_nerd_font,
    content = { active = M.active, inactive = M.inactive },
  }
end

return M
