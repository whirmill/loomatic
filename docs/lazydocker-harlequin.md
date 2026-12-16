# lazydocker and Harlequin: containers and SQL in a pane

Two opt-in components for the databases the root contract allows, the ones
running in Docker on 127.0.0.1:

- `lazydocker` installs [lazydocker](https://github.com/jesseduffield/lazydocker)
  0.25.2 (MIT), a terminal UI for the local Docker daemon: containers, Compose
  services, images, volumes, logs, stats and a shell in a container.
- `harlequin` installs [Harlequin](https://github.com/tconbeer/harlequin) 2.18.0
  (MIT), a terminal SQL IDE (`harlequin`) with its headless companion `hsql`, and
  the PostgreSQL adapter [harlequin-postgres](https://github.com/tconbeer/harlequin-postgres) 1.6.0.

## Install

```sh
python3 installer/sync.py install --yes --components lazydocker,harlequin --dependencies none
```

Neither is a platform default or in a dependency alias; `--dependencies none`
keeps the run from installing the default toolchain too. Both install from the
package lists ([package sources](bootstrap.md#package-sources)) on an explicit
install only: the configuration-only sync (`--skip-dependency-install`, the
post-merge) installs neither tool (it still syncs Harlequin's config). Docker
itself is not installed or configured by either component.

- **lazydocker** is `aqua:jesseduffield/lazydocker` 0.25.2 in
  `installer/mise.toml`, installed with `mise install --locked`: the official
  release archive for macOS arm64/x64 and Linux x64/arm64, checked against the
  sha256 `installer/mise.lock` records for it, then linked from
  `~/.local/bin/lazydocker` (another file there moves to the bootstrap backup).
  mise itself comes from `installer/Brewfile` on macOS; on Linux a missing mise
  is reported with `sudo pacman -S --needed mise` (or install it with its
  documented installer) and the run exits 75. The component syncs no files: its
  only trace is the install marker `~/.local/state/loomatic/lazydocker.installed`.
  A home that had the former archive install keeps
  `~/.local/share/lazydocker/0.25.2`, no longer used: remove it by hand.
- **Harlequin** is `uv tool install --python 3.13 --exclude-newer
  2026-12-01T00:00:00Z --with harlequin-postgres==1.6.0 harlequin==2.18.0`, the
  entry of `installer/uv-tools.toml`, so every machine resolves the same
  transitive set (psycopg with its bundled libpq, DuckDB, Textual; wheels only on
  all four platforms, no compiler or system libpq needed). The environment is
  `~/.local/share/uv/tools/harlequin`, linked from `~/.local/bin/harlequin` and
  `hsql`. uv reinstalls when the pin or the adapter's pin changes; a
  `~/.local/bin` command uv does not manage stops the install (uv names it).
- Moving a pin is a repository change: lazydocker's in `installer/mise.toml`,
  then `mise lock` with the oldest mise in use (never `--upgrade`); Harlequin's
  and its adapter's in `installer/uv-tools.toml`. `mise outdated` and `uv tool
  list --outdated` show newer releases.

## lazydocker

```sh
lazydocker                    # the local daemon (DOCKER_HOST, else the default socket)
```

Beside it, the opt-in `dive` component (dive 0.13.1 from `installer/mise.toml`,
locked in `installer/mise.lock`, `python3 installer/sync.py install --yes --components dive`)
explores an image's layers and wasted space: `dive <image>`.

No managed config: its colors follow the terminal's palette (Dracula in Rex
and Herdr), like lazygit. Its own config, if you write one, is
`~/.config/lazydocker/config.yml` on Linux and
`~/Library/Application Support/jesseduffield/lazydocker/config.yml` on macOS
(`o` opens it, `e` edits it) and stays user-owned.

Inside a project directory with a Compose file, the Services panel shows its
services; elsewhere only the Containers, Images and Volumes panels have entries.
Check that a database is published on the loopback address only: its Ports
column (or `docker port <name>`) should read `127.0.0.1:<port>`, never
`0.0.0.0`.

| Key | Action |
|---|---|
| `[` / `]` | previous / next tab of the main panel (logs, stats, env, config, top) |
| `enter` | focus the main panel |
| `/` | filter the list |
| `m` | view logs (in a container or service) |
| `E` | exec a shell in the container |
| `s` / `r` / `S` | stop / restart / start (`S` on a service) |
| `d` | remove the container, image or volume (asks first) |
| `u` / `U` / `D` | up the service / up the project / down the project (Compose) |
| `b` | bulk commands (prune, stop all...) |
| `1`...`6` | focus the projects, services, containers, images, volumes or networks panel |
| `x` or `?` | the menu of every key in the focused panel |
| `q` | quit |

The full list is upstream's
[keybindings reference](https://github.com/jesseduffield/lazydocker/blob/v0.25.2/docs/keybindings/Keybindings_en.md).

## Harlequin

### Managed config

| File | Synced to | What it sets |
|---|---|---|
| `dotfiles/harlequin/.config/harlequin/config.toml` | `~/.config/harlequin/config.toml` (Linux), `~/Library/Application Support/harlequin/config.toml` (macOS) | the default profile `local`: the `postgres` adapter on host `127.0.0.1`, Textual's `dracula` theme (as in Herdr and Rex) |

It is synced as a real file; a conflicting local config is backed up first.
On Linux Harlequin reads `$XDG_CONFIG_HOME/harlequin/config.toml` instead when
`XDG_CONFIG_HOME` points elsewhere. The file holds no user, password, passfile
or connection string, and none belongs in a tracked file. `harlequin --config`
(the config wizard) can write into the managed file: edit the repository
copy instead, or the next install backs your edit up and replaces it.

### Connect to a Docker database

Publish the database on the loopback address only, then pass the published
port, user and database; the managed profile supplies the host:

```sh
docker run -d --name app-db -e POSTGRES_PASSWORD="$APP_DB_PASSWORD" \
  -p 127.0.0.1:5433:5432 postgres:17-alpine
PGPASSWORD="$APP_DB_PASSWORD" harlequin -p 5433 -U postgres -d postgres
hsql -p 5433 -U postgres -c 'select version()'   # one query, no TUI
```

The password reaches libpq from `PGPASSWORD` or `~/.pgpass` (mode 0600), never
from the config. A project can keep its own untracked `.harlequin.toml` (the
nearest file wins over the user config) with a profile per database that names
the secret as a variable, which Harlequin resolves from the environment when
the profile is selected:

```toml
default_profile = "app"

[profiles.app]
adapter = "postgres"
host = "127.0.0.1"
port = "5433"
user = "app"
dbname = "app"
password = "${APP_DB_PASSWORD}"
theme = "dracula"
```

`hsql --config validate` checks every config file Harlequin would read and
lists any key the adapter does not accept. Do not pass `--ssh-host` or a
remote `-h`: a database on another host is outside the contract.

### Adapters

Installed: `postgres` (harlequin-postgres 1.6.0), plus `duckdb` and `sqlite`,
which ship with Harlequin itself; `harlequin --version` lists them. To add one
(for example MySQL), add its package at an exact version to harlequin's `with`
list in `installer/uv-tools.toml` (`with = ["harlequin-postgres==1.6.0",
"harlequin-mysql==<version>"]`), check that it resolves with wheels under the
same cutoff on macOS and Linux, extend the table of
`installer/tests/test_package_lists.py`, and reinstall with `--components
harlequin`. Adding an adapter only on one machine
(`uv tool install --with ...`) is overwritten by the next pinned install.

### Key bindings that matter

Harlequin uses its `vscode` keymap; `f1` shows help and `f7` toggles a panel
of the keys in reach.

| Key | Action |
|---|---|
| `ctrl+enter` or `ctrl+j` | run the query (or the selected text) |
| `f2` / `f5` / `f6` | focus the editor / the results / the data catalog |
| `ctrl+b` or `f9` | toggle the data catalog sidebar |
| `f10` | full screen for the focused panel |
| `f8` | query history |
| `f4` | format the buffer |
| `ctrl+n` / `ctrl+w` / `ctrl+k` | new / close / next editor buffer |
| `ctrl+s` / `ctrl+o` | save the buffer to a file / open a file |
| `ctrl+e` | export the results (CSV, Parquet, JSON, ORC, Feather) |
| `ctrl+r` | refresh the data catalog |
| `ctrl+enter` in the catalog | insert the selected table or column name into the editor |
| `ctrl+p` | command palette |
| `ctrl+q` | quit |

### What stays user-owned

Never synced: project `.harlequin.toml` files; the query history
(`history.db` in `~/.local/state/harlequin` on Linux,
`~/Library/Application Support/harlequin` on macOS); the editor buffers and
catalog cache (`~/.cache/harlequin`, `~/Library/Caches/harlequin`). Buffers and
history keep the SQL you typed, so keep literal secrets out of queries.

## Remove

Run `uv tool uninstall harlequin`, delete `~/.local/bin/lazydocker` (and
`~/.local/share/lazydocker`, left by the former archive install; `mise uninstall
aqua:jesseduffield/lazydocker@0.25.2` removes mise's copy, and the next explicit install
that runs mise removes a `~/.local/bin` link it left dangling), the Harlequin config above and the markers
`~/.local/state/loomatic/lazydocker.installed` and `harlequin.installed`, then
drop the names from `components` and `dependencies` in
`~/.local/state/loomatic/installed.json` so the post-merge configuration-only sync
stops syncing them.
