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
python3 installer/sync.py doctor --components lazydocker,harlequin --dependencies lazydocker,harlequin
```

Neither is a platform default or in a dependency alias; `--dependencies none`
keeps the run from installing the default toolchain too, and
`--skip-dependency-install` installs neither tool (it still syncs Harlequin's
config). Docker itself is not installed or configured by either component.

- **lazydocker** is the official release archive for macOS arm64/x64 and Linux
  x64/arm64, SHA-256 as in the release's `checksums.txt`, unpacked under
  `~/.local/share/lazydocker/0.25.2` and linked from `~/.local/bin/lazydocker`.
  The component syncs no files: its only trace is the install marker
  `~/.local/state/loomatic/lazydocker.installed`.
- **Harlequin** is `uv tool install --with harlequin-postgres==1.6.0
  harlequin==2.18.0` on Python 3.13 with `--exclude-newer 2026-12-01T00:00:00Z`,
  so every machine resolves the same transitive set (psycopg with its bundled
  libpq, DuckDB, Textual; wheels only on all four platforms, no compiler or
  system libpq needed). The environment is `~/.local/share/uv/tools/harlequin`,
  linked from `~/.local/bin/harlequin` and `hsql`.
- Only these managed copies satisfy the pins: a Homebrew or distro copy stays
  installed and shadowed (doctor lists it), and a different `~/.local/bin`
  command moves to the bootstrap backup. `harlequin --version` lists the
  installed adapters, and the pin holds only when it shows both harlequin
  2.18.0 and postgres 1.6.0, so a missing or different adapter is reinstalled.
- Moving a pin is a repository change (`python3 installer/sync.py pins
  --dependencies lazydocker,harlequin` reports when one is behind upstream).
  The adapter's pin is written twice in `installer/manifest.toml`, in the
  installer's `with` and in harlequin's `version_regex`: move both together.

## lazydocker

```sh
lazydocker                    # the local daemon (DOCKER_HOST, else the default socket)
```

Beside it, the opt-in `dive` dependency (dive 0.13.1, an exact SHA-256-verified
release pin, `python3 installer/sync.py deps install --dependencies dive --yes`)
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
(for example MySQL), add its package at an exact version to the installer's
`with` list in `installer/manifest.toml` (`with = ["harlequin-postgres==1.6.0",
"harlequin-mysql==<version>"]`), check that it resolves with wheels under the
same cutoff on macOS and Linux, extend the test's expected installer, and
reinstall with `--components harlequin`. Adding an adapter only on one machine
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

Run `uv tool uninstall harlequin`, delete `~/.local/bin/lazydocker` and
`~/.local/share/lazydocker`, the Harlequin config above and the markers
`~/.local/state/loomatic/lazydocker.installed` and `harlequin.installed`, then
drop the names from `components` and `dependencies` in
`~/.local/state/loomatic/installed.json` so the post-merge configuration-only sync
stops syncing them.
