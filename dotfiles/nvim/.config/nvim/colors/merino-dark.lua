-- Merino Dark, Rex's dark theme (background #0d1117), on catppuccin.nvim's highlight groups and plugin
-- integrations: Catppuccin Mocha's roles, one hue each (purple keywords, green strings, blue functions, yellow
-- types, orange numbers, salmon parameters), recoloured with Merino Dark's GitHub-style palette, so Neovim
-- matches the other panes. The named colours are Rex's ANSI palette; surfaces and overlays are its greys.
local merino = {
  rosewater = '#FFDCD7',
  flamingo = '#FFB4A9',
  pink = '#F778BA',
  mauve = '#BC8CFF',
  red = '#FF7B72',
  maroon = '#FFA198',
  peach = '#FFA657',
  yellow = '#E3B341',
  green = '#56D364',
  teal = '#39C5CF',
  sky = '#56D4DD',
  sapphire = '#79C0FF',
  blue = '#58A6FF',
  lavender = '#D2A8FF',
  text = '#E6EDF3',
  subtext1 = '#C9D1D9',
  subtext0 = '#B1BAC4',
  overlay2 = '#8B949E',
  overlay1 = '#6E7681',
  overlay0 = '#484F58',
  surface2 = '#30363D',
  surface1 = '#21262D',
  surface0 = '#161B22',
  base = '#0D1117',
  mantle = '#090C10',
  crust = '#010409',
}

require('catppuccin').setup {
  flavour = 'mocha',
  color_overrides = { mocha = merino },
  -- Line numbers one step brighter than Catppuccin's surface1, which fades into the background.
  custom_highlights = function(colors)
    return { LineNr = { fg = colors.overlay0 } }
  end,
  integrations = {
    blink_cmp = true,
    diffview = true,
    fidget = true,
    gitsigns = true,
    lsp_trouble = true,
    mason = true,
    mini = { enabled = true },
    native_lsp = { enabled = true },
    snacks = { enabled = true },
    telescope = { enabled = true },
    treesitter = true,
    which_key = true,
  },
}
require('catppuccin').load 'mocha'
vim.g.colors_name = 'merino-dark'
