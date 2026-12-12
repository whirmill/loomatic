# Yazi file manager

The opt-in `yazi` component installs [Yazi](https://github.com/sxyazi/yazi)
26.9.1, a terminal file manager with built-in text previews and image previews
when the terminal supports a graphics protocol. The managed config opens text
files in `nvim`.

## Install

```sh
python3 scripts/bootstrap.py install --yes --components yazi --dependencies none
python3 scripts/bootstrap.py doctor --components yazi --dependencies yazi
```

Yazi's official release archive is SHA-256 verified and installed under
`~/.local/share/yazi/26.9.1`, with `~/.local/bin/yazi` linked to the managed
binary. The config is synced to `~/.config/yazi/yazi.toml`; a conflicting file
is backed up first. The component is opt-in; besides Yazi it installs only `chafa` (below) with the
native package manager, when it is missing.

## Previews

Text and common image formats use Yazi's built-in previewers. Image display uses
the terminal's graphics protocol (Kitty, iTerm2 or Sixel); in a terminal with none
of them, Yazi renders images with `chafa` as character art.

PDF and archive previews are optional. Install the matching tools when those
previews are useful:

```sh
# macOS
brew install poppler sevenzip

# Debian / Ubuntu
sudo apt install poppler-utils 7zip
```

Yazi invokes `pdftoppm` from poppler for PDFs, and `7z` or `7zz` from 7-Zip for
archives. Without them, the corresponding preview reports the missing helper;
navigation and other previews continue to work. Bootstrap does not install
these packages or require them to run Yazi.

## Open with and key bindings

| Key | Action |
|---|---|
| `Enter` | Enter a directory or open a text file in `nvim` |
| `o` | Open the selected item with Yazi's default opener |
| `O` | Choose an opener interactively |
| `q` | Quit Yazi |
| `j` / `k` | Move down / up |
| `.` | Toggle hidden files |

Yazi's built-in rules route text and code files to the managed `nvim` opener;
images and other non-text files retain Yazi's default open behavior.

## Remove

Delete `~/.local/bin/yazi`, `~/.local/share/yazi`,
`~/.config/yazi/yazi.toml` and `~/.local/state/loomatic/yazi.installed`, then remove `"yazi"` from both `components` and
`dependencies` in `~/.local/state/loomatic/installed.json` so
`--changed-since installed` no longer manages it.
