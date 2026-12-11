# lnav and jless: logs and JSON in a pane

The opt-in `lnav-jless` component installs [lnav](https://github.com/tstack/lnav)
0.14.1 and [jless](https://github.com/PaulJuliusMartinez/jless) 0.9.0 from their
official, SHA-256-pinned release archives. It is supported on macOS arm64 and
Linux x86_64; the Linux lnav archive is the upstream static musl build. No tool
config is needed, so the component writes only its bootstrap install marker.

Install and check the pins:

```sh
python3 scripts/bootstrap.py install --yes --components lnav-jless --dependencies none
python3 scripts/bootstrap.py doctor --components lnav-jless --dependencies lnav,jless
```

The component is opt-in and does not add either tool to a platform default or
dependency alias. `--skip-dependency-install` syncs no tools. The managed copies
live under `~/.local/share/<tool>/<version>` and are linked from `~/.local/bin`;
existing package-manager copies remain installed and are shadowed while the
managed path comes first on `PATH`.

## Open logs and state

- **A mux-job log:** `mux-job run tests ...` reports its log path. Open that path
  with `lnav /path/from/the/mux-job/output`. A named log is
  `${XDG_STATE_HOME:-$HOME/.local/state}/mux-job/<backend>/tests.log`, where
  `<backend>` is `rex` or `herdr`. `lnav` follows new output, merges
  multiple timestamped logs, recognizes common formats and can pretty-print
  JSON-lines.
- **A lane's event ledger:** it is JSON Lines, so fold its events into one JSON
  array for jless:

  ```sh
  jq -s . "${XDG_STATE_HOME:-$HOME/.local/state}/herdr-lane/<lane>.events" | jless
  ```

- **A lane record or delivery record:** open the relevant JSON file directly,
  for example `jless "${XDG_STATE_HOME:-$HOME/.local/state}/herdr-lane/<lane>.lane"`
  or `.sent` in the same directory. `mux-job status --json | jless` opens job
  status without reading a record path by hand.
- **Pi or Antigravity settings:** `jless ~/.pi/agent/settings.json` or
  `jless ~/.gemini/antigravity-cli/settings.json`.

Do not open authentication stores or credential files with either viewer:
that includes `~/.pi/agent/auth.json`, `~/.codex/auth.json`,
`~/.claude/.credentials.json`, `~/.claude.json` and `~/.gemini/oauth_creds.json`.
The component does not read or copy any of those files.

## Keys

In **lnav**, `?` shows help, `/` searches, `n`/`N` move between matches,
`e`/`E` jump between errors and `q` quits. Its [hotkey reference](https://docs.lnav.org/en/latest/hotkeys.html)
lists the full set.

In **jless**, `j`/`k` move, `h`/`l` collapse or expand a value, `/` searches,
`n`/`N` move between matches and `q` quits; `?` opens the key reference. See
the [jless README](https://github.com/PaulJuliusMartinez/jless#features).

## Pin updates and removal

Each binary has an exact pin and a digest for every supported release URL in
`config/bootstrap.toml`; `python3 scripts/bootstrap.py pins --dependencies
lnav,jless` reports upstream release tags. It does not update the manifest.
To remove the component, delete `~/.local/bin/lnav`, `~/.local/bin/jless`,
`~/.local/share/lnav`, `~/.local/share/jless` and
`~/.local/state/loomatic/lnav-jless.installed`, then remove `lnav-jless`,
`lnav` and `jless` from `~/.local/state/loomatic/installed.json` if present.
