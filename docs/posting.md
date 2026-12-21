# Posting: API requests in a pane

The opt-in `posting` component installs [Posting](https://github.com/darvid/posting)
2.11.1 (Apache-2.0), a terminal API client whose requests are plain YAML files on
disk: what an agent tried can be saved as a file and reused by hand in the TUI.
The component also carries the shared `api-probes` skill, installed in every
harness where `posting` is: it tells agents how to save a successful API call as
a request file, with secrets only as variables.

## Install

```sh
installer/sync install --yes --components posting
```

The component brings uv (if missing) and installs Posting from the package list
`installer/uv-tools.toml` ([package sources](package-sources.md)) on an
explicit install, and the configuration-only sync (`--skip-dependency-install`, the
post-merge) installs nothing.

- It is `uv tool install --python 3.13 --exclude-newer 2026-12-01T00:00:00Z
  posting==2.11.1`, the pin, Python and cutoff of `installer/uv-tools.toml`, so every
  machine resolves the same transitive set (uv keeps the cutoff in the tool
  receipt). Environment: `~/.local/share/uv/tools/posting`, linked from
  `~/.local/bin/posting`. uv reinstalls on a new pin and leaves a matching one
  alone; a `~/.local/bin/posting` uv does not manage stops the install (uv names
  it): move it away and rerun.
- macOS (arm64) and Linux (x64, arm64) resolve to wheels only, so no compiler is
  needed. It runs over SSH on a Linux machine.
- Moving a pin is a repository change: the version in `installer/uv-tools.toml`
  and, when the dependencies should move too, the cutoff (`uv tool list
  --outdated` shows when a newer release exists).

### Managed config

| File | Synced to (macOS and Linux) | What it sets |
|---|---|---|
| `dotfiles/posting/.config/posting/config.yaml` | `~/.config/posting/config.yaml` | the `merino-dark` theme, Rex's Merino Dark (Posting 2.11 drops Textual's `textual-ansi`); variables only from the `--env` files, never from the shell environment (`use_host_environment: false`, Posting's default kept explicit); values of variables named like secrets (`token`, `key`, `password`, `secret`) masked in the URL bar preview |
| `dotfiles/posting/themes/merino-dark.yaml` | `~/.local/share/posting/themes/merino-dark.yaml` (Posting's theme directory, `$XDG_DATA_HOME/posting/themes` when set) | the `merino-dark` user theme: Merino Dark's `#0d1117` background, blue primary, purple secondary, its JSON syntax colours |

They are synced as real files; a conflicting local copy is backed up first.
Posting uses XDG paths on macOS too: with `XDG_CONFIG_HOME` set elsewhere it reads
`$XDG_CONFIG_HOME/posting/config.yaml` instead. Posting creates an empty
`config.yaml` on its first run when none exists; that does not mark the component
installed, since its marker is the bootstrap's own
`~/.local/state/loomatic/posting.installed`.

What stays user-owned and is never synced: collections and `.env` files; Posting's
response history (`~/.local/share/posting/history`, one private SQLite file per
collection, at most 100 responses; it holds response bodies, so it may hold tokens a
server returned).

## Collections

A collection is a directory; each request is one `<name>.posting.yaml` file, and
subdirectories are folders in the collection browser. Variables are written
`$NAME` or `${NAME}` and come from `.env` files given with `-e` (several merge, the
last wins):

```yaml
name: Create item
method: POST
url: ${BASE_URL}/v1/items
headers:
- name: Content-Type
  value: application/json
body:
  content: '{"name": "demo"}'
auth:
  type: bearer_token
  bearer_token:
    token: ${API_TOKEN}
```

```sh
posting --collection api --env api/.env       # open a collection with an environment
posting                                       # the default collection (~/.local/share/posting/default)
```

Keep secrets out of request files: write `${API_TOKEN}` and put the value in an
untracked `.env`.

### Import

| From | How |
|---|---|
| curl | paste the whole `curl ...` command into the URL bar of a new request (`ctrl+n`): method, URL, headers and body are filled in |
| OpenAPI 3 | `posting import spec.yaml -o api` writes one request per operation and a README; the generated `.env` (server URL, auth placeholders) lands in the **current directory**, not in `-o`: move it next to the collection |
| Postman v2.1 | `posting import -t postman collection.json -o api` keeps the folders and writes `<collection name>.env` from the collection's variables; `{{base_url}}` in URLs becomes `$BASE_URL`, but `{{var}}` in headers stays as written (edit it to `$VAR`), and a raw body is imported only when its language is JSON |

Out of Posting: `export: copy as curl` and `export: copy as YAML` in the command
palette (`ctrl+p`).

## Key bindings that matter (Posting)

| Key | Action |
|---|---|
| `ctrl+j` (or `alt+enter`) | send the request |
| `ctrl+n` | new request |
| `ctrl+s` | save the request (overwrites the open one) |
| `ctrl+l` | focus the URL bar |
| `ctrl+t` | method selector |
| `ctrl+o` | jump mode: one key moves focus to any widget |
| `/` in the collection browser, `ctrl+shift+p` | search requests by name |
| `ctrl+p` | command palette (theme, layout, environment switch, export as curl/YAML) |
| `ctrl+shift+v` | show the variables in scope |
| `ctrl+m` | expand the focused section (request or response) |
| `f1` | help for the focused widget |
| `ctrl+c` | quit |

## Remove

Run `uv tool uninstall posting`, delete the config above and
`~/.local/state/loomatic/posting.installed`, then drop `"posting"` from
`components` and `dependencies` in `~/.local/state/loomatic/installed.json` so
the post-merge configuration-only sync stops syncing it (either the marker or the
record keeps it installed).

The former opt-in `httpie` component was removed. Where it was installed, run
`uv tool uninstall httpie`, delete `~/.config/httpie/config.json` and
`~/.local/state/loomatic/httpie.installed`, and drop `httpie` from
`~/.local/state/loomatic/installed.json`.
