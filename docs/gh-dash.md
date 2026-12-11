# gh-dash: GitHub PRs and issues in a pane

The opt-in `gh-dash` component installs [gh-dash](https://github.com/dlvhdr/gh-dash)
4.27.0 and a managed dashboard config. It uses the GitHub CLI's existing login;
it creates no credentials. Open it with `gh-dash` (a standalone binary, not a `gh`
extension, so `gh dash` does not run it).

## Install

```sh
python3 scripts/bootstrap.py install --yes --components gh-dash --dependencies none
```

`--components gh-dash` selects its pinned binary and the GitHub CLI if missing;
`--dependencies none` avoids installing the rest of the default toolchain. Check it with
`python3 scripts/bootstrap.py doctor --components gh-dash --dependencies gh-dash`.

- Binary: `~/.local/share/gh-dash/4.27.0/gh-dash`, linked from
  `~/.local/bin/gh-dash`. The official release binary is SHA-256 verified for
  macOS arm64 and Linux x86_64; other architectures are not configured.
- Config: `~/.config/gh-dash/config.yml`, synced as a real file and backed up
  before replacement. The opt-in installed marker is
  `~/.local/state/loomatic/gh-dash.installed`, which the install writes (not the
  config, which gh-dash can write itself when it has none).
- Diff pager: none configured, so gh-dash opens a diff in its default `less`.
  The `~/.local/bin/gh-dash-diff-pager` wrapper of earlier syncs (it preferred
  the retired delta) is retired by the next gh-dash sync when unedited.
- The component is not a platform default or dependency alias. Later
  `install --changed-since installed` runs keep its pinned binary and config current.

## Dashboard sections

The managed config includes:

- Your open pull requests, in any repository.
- Open pull requests that request your review.
- Open issues involving you, assigned to you, and mentioning you.

Every section is relative to you (`@me`), never to one repository, so the PR
list shows each pull request's repository. The synced config is replaced on the
next sync.

### A private, repository-scoped view

To follow particular repositories (work or personal `repo:<owner>/<name>` or
`org:<owner>` filters), keep your own YAML file outside Loomatic, for example in
your private overlay repository (it is not an overlay target: the overlay does
not install or validate it), and point gh-dash at it for one run or one shell:

```sh
gh-dash --config ~/path/to/work-dash.yml
GH_DASH_CONFIG=~/path/to/work-dash.yml gh-dash
```

gh-dash 4.27.0 takes `--config` first, then a nonempty `GH_DASH_CONFIG`, then a
`.gh-dash.yml` (or `.yaml`) at the root of the current Git repository
([configuration docs](https://gh-dash.dev/configuration/),
[`internal/config/parser.go`](https://github.com/dlvhdr/gh-dash/blob/v4.27.0/internal/config/parser.go),
`getProvidedConfigPath`). It loads the synced global config first and that file
over it: a section list the file declares (`prSections`, `issuesSections`)
replaces the global one whole, other keys merge, so the file needs only its
sections and keeps Loomatic's theme, pager and layout
([reusing settings](https://gh-dash.dev/configuration/reusing/)). Set
`GH_DASH_CONFIG` per project with direnv (an `.envrc`, or a helper in the
overlay-managed `~/.config/direnv/direnvrc`) rather than globally, which would
replace the `@me` view everywhere.

The sections use gh-dash's supported GitHub search filters. GitHub Projects v2
status grouping is not supported by these filters.

## Open with

Run `gh-dash` from a terminal pane. gh-dash reads the synced config and the
GitHub CLI login already on the machine.

| Key | Action |
|---|---|
| `j` / `k` or arrows | Move through items |
| `h` / `l` or arrows | Move between sections |
| `d` | Open the selected PR diff in `less` |
| `?` | Show the current key bindings |
| `q` | Quit |

The preview opens by default; `p` toggles it. The Dracula palette matches the
Herdr and Rex theme. These are gh-dash's default key bindings; see the
[upstream key bindings](https://gh-dash.dev/getting-started/keybindings/) for
the rest.

## Update the pin

The release version, platform URLs and SHA-256 digests are recorded in
`config/bootstrap.toml`. The digests were checked against downloaded upstream
release binaries; `python3 scripts/bootstrap.py pins --dependencies gh-dash`
reports release freshness without editing the manifest.

## Remove

Delete `~/.local/bin/gh-dash`, `~/.local/share/gh-dash`, `~/.config/gh-dash/config.yml` and
`~/.local/state/loomatic/gh-dash.installed`, then drop `"gh-dash"` from
`components` and `dependencies` in `~/.local/state/loomatic/installed.json` so
`--changed-since installed` stops reinstalling it.
