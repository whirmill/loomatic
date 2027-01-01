# Bootstrap reference

How `installer/sync` selects, installs and validates components; the
[README](../README.md) has the overview and the quick start.

## Commands

```sh
installer/sync                      # interactive TUI in a terminal
installer/sync install --yes        # non-interactive, platform defaults
installer/sync install --yes --skip-dependency-install   # configuration only (the post-merge sync)
installer/sync render-contracts [--write]                # check or regenerate the root contracts
installer/sync verify [--changed [REF]] [--live]         # the installed-runtime probes (Validation)
LOOMATIC_PACKAGES="zsh nvim codex git ssh" installer/sync install --yes   # headless host
installer/sync doctor --components claude                # manifest and platform state
```

Every flag is in `--help` (`installer/sync install --help`); `list` lists the components, `preview` describes a
selection ([below](#preview-a-selection)). `--components` (alias `--packages`, environment `LOOMATIC_PACKAGES`) takes
names, comma or space separated, `none` to skip; `--dependencies` (`LOOMATIC_DEPENDENCIES`) only [retired dependency
names](#retired-dependency-names). Other knobs: `LOOMATIC_INSTALL_LOCK_TIMEOUT`, `LOOMATIC_PROBE_TIMEOUT`,
`LOOMATIC_REX_AGENT_SETUP`, `LOOMATIC_HERDR_AGENT_SETUP`, and the shell's `LOOMATIC_FF_DEFAULT`,
`LOOMATIC_ZSH_BASH_COMPAT` and `LOOMATIC_MISE_ACTIVATE` ([shell-and-editor.md](shell-and-editor.md)). `deps`,
`install --deps-only`, `--changed-since` and `pins` are retired; `mise outdated` and uv report the pins.

The installer is Go (#311): `installer/sync`, a POSIX shell wrapper, finds the Go `installer/mise.toml` pins (mise's
install of it, `<MISE_DATA_DIR>/installs/go/<version>`; for any command but `install`, else a `go` on `PATH` of
exactly that version), builds `tools/installer/cmd/loomatic-sync` once per source hash into
`~/.cache/loomatic/installer/<hash>/` and runs it with the same arguments, every command, flag, output and exit status
of the former `sync.py`; no command at all (or only `--`) is `install`, as the installer's parser takes it. An install
needs mise's Go: the components' Go commands build with it alone, so with only a `go` on `PATH` an install changes
nothing and exits 69 like a machine without Go (never a sync that switches hooks to commands it could not build).
Every run holds a shared `flock` on `~/.cache/loomatic/installer.lock` (`flock(1)` or `perl`) until the installer
exits (it writes through no symbolic link there: one at `loomatic`, `installer`, `installer.lock` or an entry's
directory fails with exit 70 before anything is written), and a build removes the other builds only while it can hold that lock exclusively, so syncs of different
checkouts at once never remove a build another one runs; a broken entry (a directory or an empty file) is rebuilt. The
build is offline (`GOPROXY=off`) from the module cache; only an explicit install (`install` without
`--skip-dependency-install`, `--dry-run` or `--help`) downloads a module `go.sum` pins that the cache lacks. Without
the pinned Go it changes nothing and exits 69 naming `installer/bootstrap`, which installs mise (`brew install mise`
on macOS, `HOMEBREW_NO_ASK=1`; the distribution's package on Linux, named when missing) and the pinned Go (`mise
install --locked go`), then runs the explicit install with its arguments; it reads `--help`, `--dry-run` (it names
what it would install) and `--skip-dependency-install` (exit 69 while mise or the pinned Go is missing) before it
changes anything. The `access-only` profile takes a pure-shell path instead (below, in [Profiles](#profiles)), and
the release binary source needs no Go at a release tag ([Binary source](#binary-source)). The former entry point
`installer/sync.py` is gone: run `installer/sync`.

### Configuration-only sync

`install --yes --skip-dependency-install` is the configuration-only sync `forge-task finish` runs on every machine after
a merge (`.agents/forge.toml` `[post_merge]`). Without `--components` it syncs the machine's recorded selection (the
pinned selection or the platform defaults, every installed opt-in, dependencies-kind ones keeping their skills, the
remembered overlay and its selection): all their files, with backups. It runs no package effect (no package list, no
`npm ci` of the local Pi packages, no module download), and names each skipped one in a `Configuration only:` line with the explicit command
(`installer/sync install --yes`, `... --components pi`). antidote is checked on every run ([antidote](package-sources.md#antidote)).
A dependencies-kind component the home lacks is neither marked, recorded nor enabled. New pins and package-list entries
need an explicit install. Its last line compares the lane and the Pi packages now on the host, and a mismatch fails it
([below](#loomux-pi-and-the-routing-table)).

The install record, `~/.local/state/loomatic/installed.json`, is the machine's selection: installed components and
opt-ins, pinned selection, remembered overlay, [profile](#profiles) and [binary source](#binary-source). Every install syncs its whole selection. The
first run migrates a record an earlier Loomatic wrote in place, dropping its commit and dependencies (a component
adopting them, `adopts_dependencies`, is recorded by name).

### loomux, Pi and the routing table

`lane` (loomux), the Pi packages that call it (`pi-loomatic-core`, `pi-agy-acp`, `pi-gpu`) and the machine's routing
table change together (#649; `tools/installer/internal/app/cohort.go`):

- **Checked first, by the lane that will be in effect.** The loomux this run installs (the build, or the verified
  release's binary; whichever component brings it: `mux`, `herdr` or `git`) loads the routing table the install leaves in
  effect, with `lane route --json` on a copy: the overlay's, else the one already at
  `${XDG_CONFIG_HOME:-~/.config}/loomux/routing.toml`, which no overlay need manage. A lane the run does not replace
  checks the overlay's table itself: where no component installs loomux, or where only `git` or `herdr` does and
  `~/.local/bin/lane` is a file of its own (they do not link it, `mux` does) or becomes one: an install replaces a
  `~/.local/bin` linked into the checkout with a real copy, in which `lane` is the former binary. `--dry-run` builds
  nothing and only names the check of a loomux it would install.
- **Before anything changes.** A refusal, exit 1, comes before the renamed GPU kits' directories move, the package lists,
  the release's receipt and any binary, Pi file or configuration. One exception, on an explicit install that cannot have
  its loomux yet (no pinned Go or a module missing, and always with `--binary-source release`, which verifies the release
  each time): once the preflight has passed it first fetches only what loads the table, that is the pinned Go and the Go
  modules, or the verified release, and mise itself from Homebrew on a Mac without it. All but that mise stay in mise's
  and Go's own directories, with no link in `~/.local/bin`, and the refusal names what it fetched.
- **Then in order:** loomux, Pi's files, the other components, Pi's npm extensions (explicit install), and the overlay's
  routing table last; the overlay's other files go before the components, which render from them. A run that fails on
  the way leaves the former table.
- **All or nothing.** A run that should bring loomux and cannot (no pinned Go, a module missing from the cache, a
  release not installed) is refused, exit 1 with nothing changed, if it would change the Pi packages or the table beside
  an installed lane; it names the explicit install to run. If neither changes, only the build is skipped, as for any Go
  command ([Go commands](#go-commands)). A home with no lane yet syncs the rest and has the table held back until an
  install brings loomux. An install of loomux that leaves Pi packages of another checkout in the home is refused if it
  would write a new table. A run that changes those packages without replacing the lane (`--components pi`, a GPU kit's
  `pi-gpu`, or `git,pi` beside a lane of its own) goes on only where the lane is this checkout's loomux, byte for byte
  (it builds one to compare); otherwise, or where it cannot build one, it is refused and names `mux,pi`.
- **Leftovers count.** Any of those packages in the home counts, also one alone (a GPU kit's `pi-gpu`, under
  `PI_CODING_AGENT_DIR` too) or without its `package.json`. Nothing uninstalls them: on a machine that dropped Pi or a
  kit, remove the directory the message names.
- **Compared after.** A run that synced loomux or one of those packages on a home that has both ends with one line: they
  match (both this checkout's), they could not be compared (the run installed no loomux), or they do not match. A
  mismatch fails the configuration-only sync (exit 1, everything synced), so `forge-task finish` shows that host as
  failed; an explicit install only prints it.

### Profiles

An install runs under a profile, `installer/profiles/<name>.toml`, kept in the install record: later installs (the
configuration-only sync among them) reapply it, and `--profile NAME` changes it.

- `full` (the default): every component; without `--components` the platform defaults ([Components](#components)) with
  the machine's [multiplexer backend](#one-multiplexer-backend-per-machine), the pinned selection, the installed
  opt-ins and an overlay's selection; an explicit install runs the package steps.
- `access-only`: a home-only host reached over SSH, without root ([its steps](package-sources.md#access-only-a-no-root-linux-host)). It
  syncs the `zsh` component and `bash-login` (a `~/.bash_profile` that reads `~/.profile`, then starts zsh,
  `~/.local/bin/zsh` first, for interactive login shells; a zsh that fails to start leaves bash) and nothing else: no
  package step, fetch or `sudo`, no harness, lane, loomux tool or service, no write outside the home. `--components` may
  name only those two; `--dependencies`, `--pin-selection`, `--unpin-selection`, `--mux-backend` and an overlay are
  refused before anything is written. Its backend is Rex only (the profile's `mux_backend = "rex"`, the owner's
  selection; no Herdr TUI or herdr-core). Each missing manual step (zsh, antidote, the Rex Linux server) is one `Manual
  step:` line. The record lists only what the profile syncs (a former full install's components leave it); a pinned
  selection stays in it, unused, for a later full install to reapply, and a remembered overlay is refused until
  `--overlay none` forgets it. Where the pinned Go is missing, `installer/sync install` under this profile
  (`--profile access-only`, or a record naming it and no `--profile`) runs `installer/bootstrap`'s pure-shell path
  (owner, #311): no mise, Go or download; the same files, backups, record and manual steps as the Go installer
  (`tools/installer/internal/syncmain`'s comparison test), `--yes`,
  `--profile` and `--skip-dependency-install` (a no-op there) only (not `--home`: it installs into `$HOME`), the
  home's install lock held as the Go installer holds it (with `perl`, else `flock(1)` with GNU `stat` and `/dev/fd`;
  without them, or with a directory or an unopenable file at the lock's path, it fails before waiting or writing), and
  a symbolic link at any path it would write or on the way
  there from the home (a link to nothing too; the state, backup and lock paths included) refused before it writes
  anything, rather than reconciled, so it never writes outside the home. It keeps a recorded pin as the Go installer
  does (#454) and refuses, before it writes anything, a record it cannot carry, read under the install lock as the Go
  installer reads it: one it cannot read, one that remembers an overlay, one that lists components recorded without
  their Go commands (`go_skipped`: which entries stay takes the Go installer), and a pin not written as the Go installer
  writes it (two-space JSON, one component name a line).
  `forge-task finish` skips the machine, with that reason (`[post_merge.skip]`): update it by hand (`git pull`, then
  the same install).

### One multiplexer backend per machine

Each machine installs and runs one multiplexer backend, the `rex` or the `herdr` component; the other is an opt-in
([principle 3](principles.md#3-root-sessions-only-rex-and-herdr-are-peers)), and there is no built-in default. An
install without `--components` or a pinned selection adds the backend the machine is told, the first of:

1. `--mux-backend rex|herdr`, which also writes `backend` to `${XDG_CONFIG_HOME:-~/.config}/loomux/config.toml` (the file
   `loomux backend set` writes, read outside a Rex or Herdr session: [backend choice](loomux.md#backend-choice)), backed up
   like an overlay file; an overlay that installs the same file refuses it;
2. the remembered overlay's `~/.config/loomux/config.toml`;
3. `backend` in `~/.config/loomux/config.toml`;
4. the profile's `mux_backend` (`access-only`: `rex`).

Told nothing, the interactive selector asks (`m` cycles not set, rex, herdr while `mux` is selected), and `install
--yes`, CI and configuration-only runs never ask: they install no backend and print how to choose. A backend the home
has (its `~/.local/state/loomatic/<rex|herdr>.installed` marker or the install record) stays selected without
`--components` (a pin excepted), so a sync uninstalls nothing: the development machines keep Herdr, stopped, beside Rex
for live smokes. On Linux, Herdr is the local terminal UI and Rex a server you drive from the Rex app or CLI.
`installer/sync verify` probes only the backends the home has ([Validation](#validation)).

### Preview a selection

```sh
installer/sync preview
installer/sync preview --components pi,claude --home /path/to/home --format json
```

`preview` reads only the checkout's `installer/manifest.toml` and the current platform. It takes `install`'s
selectors, retired dependency names and environment overrides, adds the implied components, and shows each sync
component's declared roots for this platform (with any directory deletion policy), the others' manifest summaries and
managed categories; `--format json` adds per-component metadata with the package-list entries (dynamic destinations stay
templates, `"path": null`). `--home` (default `$HOME`; required if unset) only supplies the base of the displayed `~/`
paths. It never inspects that home or its symlinks, reads no installed settings, auth, secrets or install records, runs
no command, probe or download, renders no config, takes no lock and writes nothing (limits of the bootstrap code, not
of user startup hooks). It is not an action list, a content diff, a preflight or a safety guarantee, and does
not predict merges, backups, runtime path overrides or installer decisions. Write `preview` without a leading `--`
(as the former Python's argument parser required). `install --dry-run` instead runs the live planning path without the
installation writes and the install lock, so it can read installed configuration, source `secrets.zsh` and execute
probes: it is not an isolation boundary.

### Install behavior

- **Backups.** A conflicting file goes into the run's backup directory,
  `~/.local/state/loomatic/backups/<YYYYmmdd-HHMMSS>/`, laid out like the home: a rewritten file is copied there, then
  replaced in one rename (never missing); a retired path, or one whose type changes, is moved. A synced directory with
  `delete = true` copies each unmanaged path it removes (a directory with its contents, a symlink as a link) there
  before the root swap; excluded paths are neither removed nor backed up. A run that backs nothing up creates no
  directory; after a successful run the 10 most recent are kept (the run names what it removed). Older
  `~/.dotfiles-prestow-*` and `~/.dotfiles-backups` directories are yours to remove. Repo-backed symlinks inside
  managed targets become real files first, so machine-local files never land in this checkout.
- **zsh caches.** `~/.zcompdump` is cleared after sync. When the zsh component changes or creates
  `~/.zsh_plugins.txt` (copied with the checkout's modification time; antidote rebuilds only from a newer list), it
  moves `~/.zsh_plugins.zsh` and its `.zwc` into the backup, and antidote rebuilds the bundle at the next shell.
- **One install per home.** A real run holds `~/.local/state/loomatic/install.lock`; a second one waits up to 300 s
  (`LOOMATIC_INSTALL_LOCK_TIMEOUT`), saying so, then fails (the access-only shell path holds the same lock); every
  retry of the lock is paused and ends at that timeout. A symbolic link at `~/.local`, `~/.local/state` or
  `~/.local/state/loomatic` (a link to nothing, to a file or to a real directory, as the access-only shell path
  refuses one), or a file or FIFO there, fails at once naming it, before the lock is created or opened; so does a home
  that is a link to nothing, and `install.lock` itself when it is no regular file (a link as one, a directory or a
  FIFO with `<path> is not a regular file: remove it`, as the access-only shell path): never opened, locked nor
  removed, even when it appears there between the check and the open. `--dry-run`, `doctor` and `list` take no lock. SIGTERM or
  SIGHUP removes the staging directories, releases the lock and exits 128 + the signal (143, 129), during the wait for
  the lock too.
- **No rollback.** A failed or stopped install keeps what it synced (each file is written in one rename); its last line
  names the backup directory holding what it replaced, removed or retired, and the next install syncs the rest. A
  `~/.bootstrap-config-journal-*` an earlier Loomatic left is no longer read: restore what you need by hand (its
  `index.json` names each path and its copy), then remove it.
- **Bounded probes.** Probes (`pacman -T`) and `herdr plugin link` read `/dev/null` and stop after 60 s
  (`LOOMATIC_PROBE_TIMEOUT`): a timed-out probe is logged and counts as not present, the plugin link as "Herdr server
  not reachable". Installers (`mise install`, `uv tool install`, `npm ci`) are not bounded.
- **No sudo.** The installer never runs sudo or a Linux package manager's install. A missing distro package (git and
  zsh among the defaults) ends an otherwise complete explicit install with one line, `PENDING (distro packages the
  installer never installs, it runs no sudo): sudo pacman -S --needed ...`, naming the rerun, and exit 75 (a warning
  for `forge-task finish`); a component waiting on it is not recorded until then ([Package steps](package-sources.md#package-steps)).
  Homebrew needs no sudo (`HOMEBREW_NO_ASK=1`).

### Go commands

The Go port (epic #303) installs each unit's commands as it is ported: a component names a
`[[components.<name>.sync_roots]]` of `type = "go"` with `source`, the command's package `tools/<unit>/cmd/<binary>`,
and `target`, the file it installs (`~/.local/bin/<binary>`); `platform` or `platforms` may limit it; `links` names other
command names of the same binary (managed symlinks beside its target), and `former_links` marks those of them that are
former names kept for one compatibility release, no longer installed in the next ([former command
names](cleanup.md#former-command-names); the marker installs nothing differently and removes nothing; no root marks
one since v0.4.0); no other key
applies (the manifest check refuses one). A `sync` component's go sync roots sit beside its other sync roots; a
`dependencies` or custom-kind component may have go sync roots and only them: a dependencies one builds them as its
only files (on every sync where the home has the component; a configuration-only sync of a home without it builds
nothing), a custom kind after its own files (`tools/installer/internal/app/gobuild.go`).
Each is installed once into `~/.local/bin`, run by name, never compiled into a harness's skill tree. The commands so
far: `loomcord` (`discord`, #305 and #334);
`wt-hydrate` and `wt-env` (`worktrunk`), `rex-app-settings` (`rex`, macOS), `via-egress` (`herdr`), `focused-checks` (`agent-shell`, which every harness implies: the implementation skill's checks) and
`browser-session` (`browser-debug`: its skill's session helper) (the helpers, #308); `forge-task` (`git`, a default
on every full machine: the forge-pr-workflow skill's command and the remote post-merge watchdog finish runs there,
#307); `loomem` (`engram-memory`, a custom kind, #306 and #334: the memory CLI and its hook in one binary; its hook
lines run `loomem hook <harness>` and fail closed with one line naming the explicit install where it is not built).
The former names these commands had until v0.3.0 (`discord-bot`, `agent-memory`, `pi-memory`, `agent-memory-hook`,
the GPU kits' `gpu-*` and `*-profiles`, `mux-service`, `herdr-service`, `herdr-job`) are no longer linked, and their
binaries refuse them ([former command names](cleanup.md#former-command-names)).

- **The Go.** The one `installer/mise.toml` pins, run by its path under mise's installs
  (`<MISE_DATA_DIR>/installs/go/<version>/bin/go`), never the `go` on `PATH`. The agent toolbelt (`agent-shell`, which
  every harness implies) installs it on an explicit install, and a selected component with a go sync root implies the
  `go` key too (`mise install --locked go`). It is not linked into `~/.local/bin`, so the `go` on `PATH` stays yours.
- **The modules.** `go.mod` and `go.sum` pin them; they are not in the repository (no `vendor/`: `modernc.org/sqlite`
  and its libc alone would add about 141 MB). An explicit install whose selection has the `go` key runs `go mod
  download` in its package step, before any configuration is written (a failed download stops it with the home's
  configuration untouched): online, into your normal module cache, each module checked against `go.sum` and the Go
  checksum database. A merge
  that changes `go.mod` or `go.sum` prints that explicit install for each machine (`.agents/forge.toml`
  `[post_merge.packages]`).
- **The build.** Every install builds the command, the explicit one and the configuration-only sync alike (code
  arrives with every merge): `go build -trimpath -buildvcs=false -o <staging file> ./<source>` from the checkout,
  offline (`GOPROXY=off`, every module from the cache), with `GOTOOLCHAIN=local`, `GOFLAGS=-mod=readonly`,
  `GOWORK=off`, `CGO_ENABLED=0` and `GOENV=off`; every other inherited `GO*` and `CGO_*` variable is dropped except
  the caches (`GOCACHE`, `GOMODCACHE`, `GOPATH`), which stay yours and warm across runs. The binary is then placed
  like a `file` sync root's managed real file: an unchanged (and executable) one is left as it is, anything else
  there goes to the run's backup and the new file replaces it in one rename.
- **What is missing.** Without the pinned Go, or with a module missing from the cache (checked offline with `go mod
  download` and `GOPROXY=off`, which leaves no empty module cache behind), the configuration-only sync skips that
  component's Go commands and says so in one `Configuration only: <name>: its Go commands <list> not built` line
  naming `installer/sync install --yes --components <name>` (the run goes on and exits 0, as for the other skipped
  package steps; without its loomux a run that would change the Pi packages or the routing table is
  [refused](#loomux-pi-and-the-routing-table) instead). Each skipped command keeps its former file; the component's other files (configuration, hooks,
  launchers) still sync, and it is marked and recorded as otherwise (owner decision, #308). A component that is
  nothing but its Go commands (`discord`) is stopped whole instead: nothing synced, and where the home did not have
  it, not recorded. Either way, a component the home did not have brings no optional skill without its command: its
  skill does not reach the harnesses, nor pulls them into the sync, whatever the components' order, and on every
  later run until one builds its commands (the install record lists it under `go_skipped` until then; one the home
  had before keeps its skill, as it keeps its command). An explicit install whose mise is pending leaves the
  component pending, and any other explicit install without the Go, or whose download fails, fails before any
  configuration is written (in its package step for the download), also for a component the home already has. `install_go_binary` makes this check itself, so a custom kind's command cannot skip it. `--dry-run`
  builds nothing and says what it would build.
- **Files that run a Go command** (Herdr's plugins, whose manifests run `~/.local/bin/loomux`) sync on every run,
  whether or not it can build the commands: their commands do nothing until it is built (#311: a former Python
  version is never kept; `delete = true` moves its files to the run's backup).

### Binary source

Where the Go commands of the [go sync roots](#go-commands) come from (#330): `install --binary-source source|release`,
recorded in the install record (`binary_source`, written only for `release`) so later installs, the
configuration-only sync included, reapply it; `--binary-source source` returns to the default and forgets it. The
`access-only` profile, which builds nothing, refuses the flag (the Go installer and the shell path alike) and drops a
recorded one. The one place that installs a go sync root's command
(`InstallGoBinary`, `tools/installer/internal/app/gobuild.go`) takes it from the chosen source, so every component
whose consequences say its command is built with the pinned Go gets it from the release instead, with no
per-component setting (`tools/installer/internal/app/release.go`). Every consequence in `installer/manifest.toml` that
says a command is "built from tools/... with the Go pinned in installer/mise.toml" (or "with the pinned Go") means "or
installed from the verified release when `binary_source = release`" (the comment above the manifest's first go sync
root says so once).

- **`source`** (the default, unchanged): built from the checkout with the pinned Go, as [above](#go-commands).
- **`release`** (opt-in): the [release](#releases) whose tag is exactly the checkout's commit. The checkout must be a
  release tag's commit: `HEAD` carries one `vX.Y.Z` tag and the Go sources (`go.mod`, `go.sum`, `internal/`, `tools/`,
  untracked files included) have no local change; a release of another commit is never mixed in. An explicit install
  then, in its package step:
  1. checks the tag upstream, without a login: `git ls-remote` of `https://github.com/whirmill/loomatic.git` for
     `refs/tags/<tag>` and its peeled `^{}` must name the checkout's commit, so a local tag that drifted or was moved
     never selects another commit's release. That git reads no configuration but its own flags: no inherited `GIT_*`
     variable (`GIT_CONFIG_COUNT`, `GIT_CONFIG_PARAMETERS`, `GIT_DIR`, ...), no system or global file, and it runs
     from a fresh scratch directory under `GIT_CEILING_DIRECTORIES`, so no repository's `.git/config`
     (`url.*.insteadOf`, `protocol.file.allow`) can rewrite the url or allow another protocol; no login, no prompt;
  2. fetches the release's `SHA256SUMS` with `curl -q` (no `~/.curlrc`; HTTPS only, redirects too, at most 30 s and
     65536 bytes per request, at most 3 redirects, each only to an HTTPS URL on `github.com`,
     `objects.githubusercontent.com` or `release-assets.githubusercontent.com`; curl follows none itself) and takes this
     platform's archive line (every line `<sha256>  <file>`, each file once, this platform's present);
  3. writes a machine-local `mise.toml` and `mise.lock` in a scratch directory (lockfile format 4: the archive's url,
     `checksum = "sha256:<SHA256SUMS' digest>"` and `provenance = "github-attestations"`; the checkout cannot carry
     them, since its archives are built after its commit);
  4. runs `mise install --locked github:whirmill/loomatic` in an environment of its own: every inherited `MISE_*`
     variable dropped (an inherited `MISE_LOCKFILE=false`, `MISE_URL_REPLACEMENTS` or `MISE_LOCKED_SCOPES` could bypass
     the lock or rewrite its url) but the cache and state directories, then `MISE_DATA_DIR`, the scratch configuration,
     `MISE_LOCKED=1`, `MISE_LOCKFILE=true`, `MISE_LOCKED_SCOPES=global`, `MISE_YES=1` and, forced to `true`,
     `MISE_GITHUB_ATTESTATIONS`, `MISE_GITHUB_GITHUB_ATTESTATIONS`, `MISE_LOCKED_VERIFY_PROVENANCE` and
     `MISE_PROVENANCE_API_FAILURES_FATAL`. Without `locked_verify_provenance` a locked install trusts the lock's
     provenance line and checks only the digest (verified with mise 2026.11.8 against a forged archive: installed
     without it, refused with it); a mise older than 2026.11.8, or one whose `mise settings get` does not answer `true`
     for each forced setting, is refused before it runs. mise then refuses an archive whose digest is not
     `SHA256SUMS`', and one whose GitHub artifact attestation it cannot verify or fetch (it asks GitHub's attestation
     API through its versions host, `mise-versions.jdx.dev`, by default).

  **What the attestation proves:** that the archive was attested for the repository `whirmill/loomatic`, not that
  `.github/workflows/release.yml` on `refs/heads/main` built it from this commit: the upstream tag check (1) binds the
  commit, and `gh attestation verify --source-digest` (which needs a GitHub login) binds the workflow and commit too;
  check a release by hand as in [Releases](#releases). An installed version is kept only when the receipt vouches for
  this very digest; anything else is reinstalled (`--force`) and verified. The installer then writes the receipt
  `~/.local/state/loomatic/release-install` (`<tag> <platform> <sha256> <commit> <mise install directory>`), once the
  [routing table's check](#loomux-pi-and-the-routing-table) has passed, and places
  each command from the release's `bin/` like a built one (an unchanged file is left as it is, anything else goes to
  the run's backup). The implied `go` key is not installed: a component that names it itself (`agent-shell`, which
  every harness implies, and `lsp-extra` for gopls) still installs the pinned Go, so on most machines `release` saves
  the module download and the builds, not the Go. `--dry-run` names the release it would install for each command.
- **When the release is not used.** A checkout that is no release tag's commit, a tag the public remote does not have
  or a remote it cannot reach, an unpublished release (`SHA256SUMS` not found) or one curl cannot reach: the commands
  are built from the checkout with the pinned Go where it is (one `Binary source release: <why>` line), and without it
  the explicit install stops before any configuration with exit 69 saying why (it never installs the Go for this). A
  release that fails a check (the public remote's tag on another commit; `SHA256SUMS` malformed, oversized,
  redirected off GitHub's hosts or more than 3 times, missing or duplicating this platform's line; a digest or
  attestation mise refuses; a mise too old or not honoring a forced setting) is refused, exit 1: never installed and
  never replaced by a local build.
- **The configuration-only sync** downloads nothing: it takes the commands from the installed release only where the
  receipt (a regular file of one line, never a link) names the checkout's tag and very commit, this platform and mise's
  install directory of it (a real directory, never a link); otherwise it builds them with the
  pinned Go where it is, else skips them with the usual `Configuration only:` line, saying why the release is not used
  (exit 0, owner decision #308). After a promotion merges, a machine's post-merge sync finds the new merge commit
  untagged until the release workflow has tagged it and the tag is fetched: until then it builds or skips as above, or is
  [refused](#loomux-pi-and-the-routing-table) where the merge changes the Pi packages or the routing table.
- **Without the pinned Go** (bootstrap without Go): `installer/bootstrap --binary-source release` (or a home whose
  record names it) at a release tag installs mise, then the release exactly as above (`installer/release-source.sh`,
  the same checks in shell) instead of the Go, and runs `installer/sync install` with its arguments; `installer/sync`,
  finding no pinned Go, runs the release's own `loomatic-sync` (built from the same commit) instead of building the
  installer, but only from the install directory the receipt names for the tag at `HEAD`, its commit and this
  platform (a real directory with a real executable `loomatic-sync`; another version's, another commit's, another
  path's or a link is never run, and anything else exits 69 saying why; repeated or trailing slashes on `HOME`,
  `MISE_DATA_DIR` or `XDG_DATA_HOME` do not matter: the shell writes and compares the directory as Go's
  `filepath.Clean` does). Its `--dry-run` names what it would install; `--skip-dependency-install` runs only an
  already verified release, else exits 69. **What still needs Go:** a checkout that is not exactly a release tag's
  commit (a branch, a later commit, local changes), a release not published yet, `--home` for another home
  (`installer/bootstrap --home` installs the pinned Go as usual and the wrapper reads a release only for `$HOME`), the components that name the `go` key themselves (`agent-shell`,
  `lsp-extra`: their mise `go:` tools build with it), and `installer/sync verify`'s provider probes, which build
  `loomux` from the checkout. A release covers darwin-arm64, linux-amd64 and linux-arm64 only.

### Pinned selection

A machine that should not carry the defaults (a server without harnesses, a box that only needs zsh, git and the mux
tools) pins its own selection:

```sh
installer/sync install --yes --components zsh,git,mux,nvim --pin-selection
```

The run installs that list and records it as the machine's pinned selection (`pinned_components` in the install
record), which starts the record afresh: its components become what this run installed (less any left pending). Later
runs follow the pin instead of the platform defaults: `install --yes` without `--components` installs it (a former
default the home has, such as `nvim` or `ssh`, is not added) plus the overlay's selection, whose components are recorded
and stay synced; the configuration-only sync syncs the pin, the recorded opt-ins and the overlay's selection, never an
unselected default. `--components LIST` without `--pin-selection` is a partial install that keeps the pin; pinning again
replaces it; `--unpin-selection` forgets it and installs the platform defaults (it can be combined with `--components`).
`--pin-selection` needs `--components`, and it and `--unpin-selection` exclude each other. A pinned name the manifest
no longer has (removed, retired or unknown) stops every install before anything is written, except one that pins a
valid list again or passes `--unpin-selection`.

### State

State lives in `~/.local/state/loomatic/` (install record, opt-in markers, backup runs, install lock, the verified
release's receipt `release-install`). The
bootstrap's ownership receipts are `.loomatic-managed.json` (`~/.codex/skills/`, the GPU kits under `~/.local/share/`)
and a local Pi package's `node_modules/.loomatic-lock-sha256`; an overwrite guard takes as its own only a file with the
managed header ("Managed by loomatic bootstrap" in `~/.codex/config.toml`, "Managed Pi CLI shim by loomatic bootstrap"
in `~/.local/bin/pi` and `playwright-cli`). Names from before the project became Loomatic are no longer read; an install
still drops managed hook groups an earlier sync wrote in their former forms on the current interpreter link, so an
upgrade never doubles one. Everything else a rename or a retired component left (the former link
`~/.local/lib/dotfiles/python3`, hook groups on it, retired files and settings) is in [cleanup.md](cleanup.md).

Loomatic runs on no Python (#311). The agent-shell component installs Python 3.15.3 (`installer/mise.toml`'s `python`,
locked like every mise tool) as a tool provided for the user, unused by Loomatic: no Loomatic command, hook, probe or
installer step runs it. Like every mise tool its executables are linked into `~/.local/bin` (`python`, `python3`,
`python3.15`, `pip`, `pip3`, ...), which comes first on `PATH`: `~/.local/bin/python3` and `pip` shadow Homebrew's and
the system's `python3` and `pip` in your shells. The former managed CPython (`~/.local/share/loomatic/python`) and its
link (`~/.local/lib/loomatic/python3`) are neither installed nor updated; an earlier install's copies stay until you
remove them ([cleanup](cleanup.md)).

The root notifier's and the lane session's hook lines run the loomux binary (`~/.local/bin/loomux`) when it is built,
and else nothing (they only notify or record; #311: never the former Python hooks, [cleanup](cleanup.md)). Engram's hook and the Pi engram extension run the
Go command itself (#306, `loomem` since #334): the hook command fails closed with one line naming the explicit
install when `loomem` is not built (Antigravity's injects the line as a message instead: memory never blocks a session). No
Python launcher is installed into `~/.local/bin` any more: the commands there are Go binaries (`loomux` and its command
names, links to it: `lane`, `lane-heavy`, `loomux-*`, `git-ff-default`; `loomcord`, `via-egress`, `wt-hydrate`, `wt-env`,
`rex-app-settings`, `focused-checks`, `browser-session`, `forge-task`, `loomem`, `loomgpu`) or shell scripts, copied
byte for byte. Nothing writes
bytecode, and the install compiles nothing but the Go commands.

### Legacy cleanup

What an earlier sync or a retired component may have left in a home is in [cleanup.md](cleanup.md), each item with its
removal command. In the sections below, "removed by hand" means that page; no install removes it.

### Retired components

Removal details for retired components are in [cleanup.md](cleanup.md#retired-components).

### Overlay: your machine-local files from a repository of your own

The machine-local files Loomatic reads but never writes (the contract profile,
the lane routing table, the `*.local` overrides) can live in a directory of your
own, typically a private Git repository kept outside this checkout, and be
installed by the bootstrap on every machine:

```sh
installer/sync install --yes --overlay ~/src/my-overlay --overlay-machine box2
installer/sync install --yes --overlay ~/src/my-overlay --dry-run   # the plan, nothing written
```

The overlay holds `loomatic-overlay.toml`, mapping each target to a file in the
overlay (paths relative to it):

```toml
format = 1

[files]                                    # every machine
"~/.config/loomatic/profile.toml" = "profile.toml"
"~/.gitconfig.local" = "gitconfig.local"
"~/.ssh/config.local" = "ssh/config.local"

[machines.box2.files]                      # only with --overlay-machine box2
"~/.config/loomux/routing.toml" = "box2/routing.toml"
"~/.gitconfig.local" = "box2/gitconfig.local"   # wins over [files] for this target

[selection]                                # every machine: opt-in items to install with the defaults
components = ["posting", "discord", "kubernetes-azure", "toolkit"]   # toolkit: the people tools

[machines.box2.selection]                  # only with --overlay-machine box2; added to [selection]
components = ["lazydocker", "harlequin"]
```

The optional `[selection]` names the opt-in components you
want on your machines, so a new machine gets them from the overlay rather than
from a `--components` list typed by hand:

- **Adds, never removes.** An install without `--components`/`--packages` (or
  `LOOMATIC_PACKAGES`) installs the platform defaults plus `[selection]`
  `components` plus, with `--overlay-machine <label>`, that label's
  `[machines.<label>.selection]` `components`. An
  explicit list still wins, as without an overlay: `--components claude`
  installs claude only (`default` there means the platform defaults, without
  the selection). The interactive selector starts with the selection ticked.
- **Checked like the rest.** `[selection]` and every
  `[machines.<label>.selection]` (the other machines' too) may hold only
  `components` and `dependencies`, lists of names; a component name the manifest does not
  know stops the install before anything is written, listing the valid ones
  (`all`, `default` and `none` are not names here); a name Loomatic removed
  (such as `yazi`) stops it too, saying so and naming its "Retired" section
  above, so drop it from the selection. A component the manifest
  renamed (`renamed_from`) is accepted by its former name and installed under
  its current one. `dependencies` may name only a former dependency name or
  alias that moved to the package lists (`[retired.dependencies]` in
  `installer/manifest.toml`, such as `kubectl` or the former `kubernetes-azure`
  alias; the dependency engine retired, #239); any other name stops the install
  like an unknown component, and so does one in `--dependencies` (`Unknown
  selection item: NAME`). A retired name is accepted there and in
  `--dependencies` with one `Deprecated:` line on stderr each: it selects the
  component that carries it now (`kubernetes-azure`), or nothing when it became
  a manual step (`az-log-analytics`), unless `--components` or `--dependencies`
  chooses the run's selection; name the component in `components`
  instead. A label matching no `[machines.<label>]` table, whether it
  holds `files`, `selection` or both, is refused as for the files.
- **When a selection change lands.** The remembered overlay is reread on every
  install without `--components` and `--dependencies`: the configuration-only
  post-merge sync syncs a newly selected component's files (a dependencies-kind
  one waits for its packages), and the next explicit install
  (`installer/sync install --yes`) installs the selected components' packages.
  Once installed it is in the install record, and later configuration-only
  syncs keep it current. Removing a name from the selection uninstalls nothing.

Allowed targets (any other is refused; `ALLOWED_TARGETS` in
`tools/installer/internal/app/overlay.go`'s `AllowedTargets` is the list):

| Target | New file mode | Checked as |
|---|---|---|
| `~/.config/loomatic/profile.toml` | 0644 | the contract profile (`contracts/profile.example.toml`) |
| `~/.config/loomux/routing.toml` | 0644 | TOML, then loaded by the lane being installed, and written last ([order](#loomux-pi-and-the-routing-table)); installed under `$XDG_CONFIG_HOME/loomux/` when that is set (it must be inside the home). The former `~/.config/mux/` path of it and of `config.toml` below (#310, accepted until v0.2.0) is refused |
| `~/.config/loomux/config.toml` | 0644 | TOML with `backend = "rex"` or `"herdr"`: the machine's multiplexer outside a Rex or Herdr session ([backend choice](loomux.md#backend-choice)); under `$XDG_CONFIG_HOME/loomux/` when set |
| `~/.codex/config.local.toml` | 0600 | TOML |
| `~/.config/loomatic/billing.local.toml` | 0644 | the billing overrides of Claude Code and Antigravity (`tools/installer/internal/billing`): one table per harness, only their billing settings ([billing settings](orchestration.md#billing-settings)) |
| `~/.ssh/config.local` | 0600 | text (a new `~/.ssh` is created 0700) |
| `~/.gitconfig.local` | 0644 | text |
| `~/.config/direnv/direnvrc` | 0644 | text; under `$XDG_CONFIG_HOME/direnv/` when set. Your direnv helper functions, for example one that exports a per-project tool config directory, called by a one-line `.envrc`: paths only, no secrets |
| `~/.config/direnv/direnv.toml` | 0644 | TOML; under `$XDG_CONFIG_HOME/direnv/` when set. direnv's `[global]` options. Avoid a `[whitelist]` prefix covering shared repository trees: any collaborator could then run code in your shell on `cd` |
| `~/.config/mise/config.toml` | 0644 | TOML; under `$XDG_CONFIG_HOME/mise/` when set. mise's global config: your default runtime versions and settings ([Runtime policy](#runtime-policy)); Loomatic ships none |

- **Never secrets.** `~/.config/zsh/secrets.zsh`, auth stores (`auth.json`,
  `~/.claude.json`, `~/.netrc`, `~/.git-credentials`), credentials directories
  (`~/.aws`, `~/.azure`, `~/.kube`, `~/.gnupg`, `~/.config/gh`...), SSH keys and identities,
  sessions, and any target or source whose name looks like a secret, token,
  credential, password or key are refused by name before any file is read; a
  source holding a private key is refused too. Errors name the file, never its
  content, and the install prints only paths. Keep secrets in
  `secrets.zsh` and `~/.ssh`, filled in by hand on each machine.
- **Checked before anything is written.** The manifest (every machine's
  section), each source (a regular file inside the overlay, reached through no
  symlink, at most 1 MiB, UTF-8) and its content (the profile schema, TOML) are
  checked first; any refusal stops the install with nothing changed. The routing table is then loaded by the lane that
  will read it, [before anything changes](#loomux-pi-and-the-routing-table) too. An overlay
  inside this repository is refused, and so is a machine label (passed or
  remembered) that matches none of the manifest's `[machines.<label>.files]`
  tables, rather than installing only `[files]` there; with no machine table at
  all, a label installs the common `[files]`.
- **Copied, backed up.** The files are copied (never linked) before the components sync (the routing table [after
  them](#loomux-pi-and-the-routing-table)), so the contracts render with the
  overlay's profile and the Codex config merges its `config.local.toml` in the
  same run. A target whose content changes is backed up into the
  run's backup directory first; an identical one is left untouched; a symlink at
  a target is replaced by a file, never followed; a replaced file keeps a
  stricter mode it had. The `*.local` templates are seeded only where the
  overlay wrote nothing.
- **Dependents follow.** When the overlay changes the profile, the installed
  harness components rendering a root contract (claude, codex, pi, antigravity:
  those whose contract is in the home) are synced in the same run even if not
  selected, a changed `config.local.toml` syncs codex and a changed `billing.local.toml` syncs claude and
  antigravity, so
  `installer/sync render-contracts --installed` agrees afterwards.
- **Remembered.** A successful run stores the overlay's path (and the
  `--overlay-machine` label) in `~/.local/state/loomatic/installed.json`; every
  later install without `--overlay`, the configuration-only sync after a merge
  included, reapplies it (pull your overlay repository yourself first).
  `--overlay none` forgets it, leaving its installed files in place; a
  remembered overlay that moved stops the install until you pass the new path
  or `none`. Dry runs apply and record nothing.

Platform runbooks: [macOS](macos-bootstrap-runbook.md),
[Linux](linux-bootstrap-runbook.md).

## Components

`installer/manifest.toml` is the source of truth: each component's sources, install targets, `consequences` and
package-list entries (`installer/sync list`; `preview --components NAME` shows the targets). The defaults on macOS
and Linux, with the machine's backend, `rex` or `herdr` ([one backend per machine](#one-multiplexer-backend-per-machine)):

| Component | What it brings |
|---|---|
| `zsh` | the zsh configuration ([shell notes](shell-and-editor.md)); zsh and antidote from the package lists ([antidote](package-sources.md#antidote); manual steps on access-only); on macOS an empty `~/.hushlogin`, so new terminals print no "Last login" line |
| `git` | `~/.gitconfig`, `agent-aware-ssh-sign`, `git-ff-default`, `forge-task` (a Go command, [Go commands](#go-commands)); git from the package lists ([Git and SSH](#git-and-ssh)) |
| `claude`, `codex`, `pi`, `antigravity` | each harness's managed files and pinned CLI ([AI harnesses](#ai-harnesses)); `pi` also its helpers (`safe-run`) |
| `orchestration` | the shared orchestration skill and the Codex lane hooks (Antigravity's copy comes with `antigravity`) |
| `engram-memory` | the `loomem` CLI and its hook (one Go binary), hooks and skill for Codex and Claude ([Engram memory](pi-engram-memory.md)) |
| `worktrunk` | the Worktrunk config and hooks, `wt-hydrate`, `wt-env` and `wt` (every harness component installs `wt` too) |
| `mux` | the loomux binary (`~/.local/bin/loomux`, built with the pinned Go) and its command names, links to it: `lane`, `lane-heavy`, `loomux-service`, `loomux-job` ([loomux](loomux.md)) |
| `rex` | macOS: the Rex config, `rex-app-settings`, the `rex` CLI shim and Rex.app (`rex-app` cask); Linux: only the pinned `rex` server binary, so a Linux machine can be a Rex host; both: `rex skill setup` ([Rex](rex.md)) |
| `herdr` | the Herdr config, the loomux binary (the mux component's too), `via-egress`, the `autoname` and `laneguard` plugins and the pinned Herdr TUI ([Herdr](herdr.md)) |

Every harness component implies `agent-shell` (the manifest's `implies`; an install says so in one `Implied
components` line): the agent toolbelt every root contract names, packages only: the search tools (`ripgrep fd jq fzf
gh`), the shell tools (`uv yq shellcheck shfmt actionlint ast-grep glab`) the implementation skill's focused checks
(`timeout yamllint`) and `gawk`, GNU sed and `flock` (#638; on macOS `gawk`, `gsed` and `flock`). Validation refuses an `implies` cycle and an implied component that is not of the `dependencies`
kind. A configuration-only sync keeps an implied component the home already has (`Implied components: also keeping`)
and installs none it lacks (`Configuration only: implied components not installed`).

Former defaults, kept where a home has them: `nvim` (`~/.config/nvim` and, from the package lists, `ripgrep fd uv`,
Node 26.15.1, the Neovim toolchain (Neovim, the tree-sitter CLI, the C compiler, `make unzip tar curl`), `lazygit`, the
default [language servers](#language-servers), StyLua and `ruff`) and `ssh` (`~/.ssh/config`). `install --yes` without
`--components` syncs a `former_default` component whose marker exists or which the install record names, and nothing is
uninstalled; a fresh home gets them only from the overlay's `[selection]` or `--components`
(`components = ["nvim", "ssh", "toolkit", "agent-shell", "browser-debug", "git", "herdr", "zsh"]` restores the former
default set).

Opt-in: `colab-llm` ([Colab](colab-llm.md)), `vast-llm` ([Vast.ai](vast-llm.md)) and `azure-llm` ([Azure
GPU](azure-llm.md)), whose Pi packages run their jobs with `loomux-job` ([GPU kit jobs](pi-harness.md#gpu-kit-jobs));
`bash-login` (`~/.bash_profile`, the [access-only profile](#profiles)'s login wiring); `kubernetes-azure`
([below](#kubernetes-on-azure-opt-in)); `herdr-app` ([Herdr app; herdr-core on Linux is a manual
step](herdr.md#herdr-app-and-herdr-core)); `discord` ([Discord bot CLI](discord.md)); `browser-debug` ([Playwright
CLI](browser-tools-and-process-lifecycle.md)); `semgrep` (Semgrep with local rules); `posting` ([API
client](posting.md)); `lazydocker` and `harlequin` ([container and SQL TUIs](lazydocker-harlequin.md)); `toolkit`, the
people tools (`bat glances watch direnv tree pv lazygit gitleaks`; where it is installed, the shared skills have agents
scan staged changes with gitleaks and read glances once in JSON, and leave the interactive ones to people); `lsp-extra`
([language servers](#language-servers)); and the stack-specific [opt-in tools](#opt-in-tools). Loomatic installs what
its defaults and the agents need, nothing for people alone: list the opt-ins you want on every machine in your
overlay's [`[selection]`](#overlay-your-machine-local-files-from-a-repository-of-your-own).

- **Installed means recorded.** The configuration-only sync keeps an opt-in component current only where the install
  record names it or its marker `~/.local/state/loomatic/<component>.installed` exists, written by the install only
  (the manifest check enforces it), never a path the tool can create itself. A component installed before this rule and
  missing from the record is not found: install it once with `--components <name>`. A component that now carries a
  former plain dependency names it in `adopts_dependencies` (`browser-debug` adopts `playwright-cli`, `semgrep` adopts
  `semgrep`; the manifest check allows only names `[retired.dependencies]` maps to it): a record listing them all
  counts as having the component, skill included.
- **Tool instructions come with their tool.** An opt-in component may carry a shared skill (`[optional.<skill>]
  component = "<name>"` in `skills/selection.toml`: `discord`, `browser-debug`, `semgrep`, and `api-probes` with
  `posting`). Every harness sync installs the skill where the component is installed and retires it elsewhere (an exact
  copy to the backup; an edited copy stays and is reported); selecting the component alone also syncs the installed
  harnesses, so the skill arrives at once. No contract or always-installed skill says "if installed".
- **Dependencies-kind components** (`agent-shell`, `browser-debug`, `semgrep`, `lazydocker`, `toolkit`,
  `kubernetes-azure`) are only their packages (`kubernetes-azure` also seeds kdash's theme where kdash has no config,
  [below](#kubernetes-on-azure-opt-in)): with `--skip-dependency-install`, one the home lacks is neither marked,
  recorded, seeded nor enabled (one it has stays, with its skill).
- **Evaluated, not adopted:** fff (an MCP search index) and RTK (an output-rewriting hook); the contracts send agents
  shell-first with bounded output.

Install notes the [inventory](package-sources.md#inventory) does not show:

- Node 26.15.1 is mise's `node`, which replaced nvm, selected by every component with an `npm:` key (`pi`, `nvim`,
  `lsp-extra`, `browser-debug`), installed first and linked from `~/.local/bin` with `npm` and `npx`. Its consumers (the
  `pi` and `playwright-cli` shims, `pi install`, the local Pi packages' `npm ci`) run it by its resolved path, never
  through shell startup. An old `~/.nvm` and `npm install -g --prefix ~/.local` copies of Pi and the Playwright CLI stay:
  the explicit install that moves the shims off them (`install --yes --components pi,browser-debug`) names their `rm -rf`.
- On macOS `timeout` is Homebrew `coreutils`, linked unprefixed (only the tools macOS has are g-prefixed; `gnubin` stays
  off `PATH`); `gawk`, `gsed` and `flock` come from Homebrew under those names, so the system `awk` and `sed` stay first.
- `check_agent_shell_tools.py` probes the toolbelt's pins as floors: a newer copy of your own first on `PATH` passes.
  ruff, Semgrep and the toolkit come as CLIs only: no hook, CI job or project configuration.
- `installer/sync check check_stale_paths` lists the missing absolute paths your own configuration still names after
  a tool moved between managers (Homebrew to mise, a retired runtime manager), and the dangling links in the bin
  directories ([cleanup](cleanup.md#runtime-managers-the-runtime-policy-replaced-tfswitch-component-zsh-component)).
- The tree-sitter CLI, a single binary, also leaves its platform-named file (`tree-sitter-linux-x64`, ...) in
  `~/.local/bin`. Neovim and tree-sitter stay on the minor lines the Neovim config was checked with (`0.13`, `0.27`);
  the config and `installer/sync setup-nvim` accept older ones down to their minimums (`0.12+`, `0.26.1+`). A minor
  bump is a change of its own ([nvim-treesitter notes](nvim-treesitter-bootstrap-notes.md)).
- glances replaced btop; an installed `btop` stays, like every Homebrew or distribution copy of a tool now from mise
  ([copies](package-sources.md#copies-from-homebrew-or-the-distribution)). A former archive install's `~/.local/share/<tool>/<version>`
  is yours to remove (its `~/.local/bin` link moves to the run's backup).

### Language servers

Neovim enables a server only while its executable is on `PATH` (Mason's `bin` counts), so each works as soon as it is
installed and costs nothing where it is not. They come from the package lists on an explicit install (pins: the
[inventory](package-sources.md#inventory), rows 47-61 and 63; each `npm:` key locked through aube and run on mise's Node):

- `nvim`: `basedpyright`, `ruff` (lint, format, imports; a uv tool), `lua_ls`, `marksman`, `tsc` (TypeScript 7's own
  server, `tsc --lsp`), `html`, `cssls`, `eslint` and `jsonls` (one package, `vscode-langservers-extracted`),
  `bashls` (ShellCheck diagnostics), `dockerls`, `docker_compose_language_service`, `yamlls`, `taplo`, and StyLua;
- `lsp-extra` (opt-in): `gopls` (built with your Go), `terraformls`, `postgres_lsp` and `tailwindcss`;
- by hand: `rust_analyzer` (`rustup component add rust-analyzer`, the toolchain's version).

`tsc` needs TypeScript 7 or newer. An older `tsc` of your own (a global npm install or Homebrew's, say) that comes before
`~/.local/bin` on `PATH` hides the pinned one: except in projects with their own TypeScript 7, the server then does not
start and Neovim warns that no binary supports `--lsp`. Upgrade or remove that copy (`type -a tsc` lists them all).

Mason never downloads the opt-in servers: it only fills in a missing default server or tool (and `lemminx` and
`prettierd`, which the bootstrap does not install). Install them where you have their stacks (Go first for gopls), or
name `lsp-extra` in an overlay `[selection]`:

```sh
installer/sync install --yes --components lsp-extra
rustup component add rust-analyzer
```

`postgres_lsp` is the Postgres language server (PostgreSQL is the database the skills and Harlequin target): `sqlls`
(`sql-language-server` 1.7.1, its last release) does not run on Node 26: npm installs it, but it exits at start with
`ERR_PACKAGE_PATH_NOT_EXPORTED`, importing a path its `vscode-languageserver-protocol` dependency no longer exports.

### Opt-in tools

Stack-specific tools are opt-in components, one per tool, outside every default: install them on the machines that need
them with `install --yes --components <names>`, or list them under `components` in your overlay's
[`[selection]`](#overlay-your-machine-local-files-from-a-repository-of-your-own) (per machine under
`[machines.<label>.selection]`), never in the manifest; an explicit install keeps them current (the post-merge sync
installs no package). Sources and pins: the [inventory](package-sources.md#inventory).

| Component | Tool |
|---|---|
| `pandoc` | document converter; no LaTeX engine |
| `act` | GitHub Actions run locally in Docker (needs a running Docker) |
| `psql` | PostgreSQL client for databases outside Docker (Homebrew `libpq` is keg-only: `env.zsh` puts it on `PATH`) |
| `redis-cli` | Redis/Valkey client for servers outside Docker (Homebrew `redis`, never started; distro `valkey`, with `valkey-cli` and its `redis-cli` link) |
| `hadolint` | Dockerfile linter |
| `ty` | Astral's Python type checker |
| `bash` | bash 4+ on macOS (`/bin/bash` is 3.2); nothing on Linux (the distribution's bash) |
| `1password-cli` | 1Password CLI `op` ([1password-cli](package-sources.md#1password-cli)); Loomatic never runs it: no probe, sign-in or secret read |
| `dive` | Docker image layer explorer, beside `lazydocker` |

`sofka`, `kdash`, `stern` and `argocd` come with `kubernetes-azure`, the stack-specific language servers with `lsp-extra`. All of
them at once, as an overlay selection (or the same list in `--components`):

```toml
[selection]
components = ["kubernetes-azure", "lsp-extra", "pandoc", "act", "psql", "redis-cli", "hadolint", "ty", "bash",
              "1password-cli", "dive"]
```

### Retired dependency names

The dependency engine is retired: former dependency names and aliases are components now. `[retired.dependencies]` in
`installer/manifest.toml` maps each former name to the components that carry it (an empty list: a documented manual
step, such as `az-log-analytics`, `lsp-rust` or `herdr-core`, or `tfswitch`, whose component
[retired](cleanup.md#retired-tfswitch)). `--dependencies` and an overlay's `[selection]` `dependencies` still accept such a name:
it selects those components, with one `Deprecated:` line on stderr naming the new spelling, unless `--components` or
`--dependencies` (or their environment knobs) choose the run's selection. Move the names to `components` when
convenient. `full` and `base` select `agent-shell`, `git`, `herdr`, `nvim`, `toolkit` and `zsh` (`full` also
`browser-debug`); `nvm` selects the whole `pi` harness, so name `nvim`, `lsp-extra` or `browser-debug` instead for Node
without Pi. Any other name (`all` and `default` included) fails closed before anything is written (`Unknown selection
item: NAME`; a name Loomatic removed, such as `tmux`, names its "Retired" section). `preview` shows what a retired name
selects; `doctor` checks nothing for it and names the install command. `none` among `--dependencies` selects nothing.

### Kubernetes on Azure (opt-in)

`kubernetes-azure` brings, on an explicit install, the AKS toolchain at exact pins, the same on macOS
and Linux (x64/ARM64): kubectl, helm, kubelogin, two cluster TUIs (sofka and kdash; k9s left the bundle, #610:
[Retired: k9s](cleanup.md#retired-k9s)), stern and the Argo CD CLI from mise, and azure-cli from
`installer/uv-tools.toml` with pip (`az extension add` runs it; `az upgrade` is not used) (the [inventory](package-sources.md#inventory),
rows 10-12, 14-17, 85 and 86). kubelogin is `aqua:Azure/kubelogin`, the AKS credential plugin (its `--login azurecli` uses az), never
int128's OIDC plugin a bare `kubelogin` names. The log-analytics extension is a manual step
([az-log-analytics](package-sources.md#az-log-analytics)).

Its one file is kdash's theme, `dotfiles/kdash/.config/kdash/config.yaml` (#610): sofka's default palette
(Catppuccin Mocha) on kdash 2.1.2's `custom_theme` slots, started with `default_theme: custom`, colours only. Every sync
of a home that has the component, the configuration-only one included, seeds it where kdash reads its config,
`~/Library/Application Support/kdash/config.yaml` on macOS and `~/.config/kdash/config.yaml` on Linux, only when
nothing is there: a file, link or directory already there is yours, left untouched with one `Leaving ... untouched`
line, and a seeded copy is yours too, never rewritten (move it away to have the current one seeded). The copy is
written whole beside the target and linked into place, so kdash finds the whole theme or nothing, and what appears there
meanwhile stays yours; an install whose package step is pending (the `PENDING` line) seeds nothing yet. kdash's
`KDASH_CONFIG` and a Linux `XDG_CONFIG_HOME` point it elsewhere, where nothing is seeded. Nothing logs in, writes a
sofka or argocd config or any other kdash setting, or touches a kubeconfig: `az login`, `argocd login`, `~/.azure` and
`~/.kube` stay yours.

```sh
installer/sync install --yes --components kubernetes-azure
```

## AI harnesses

Pi, Claude Code, Codex and Antigravity run as root sessions only, native subagents disabled: every delegated lane is a
separate root CLI session through Rex or Herdr ([root-only orchestration](orchestration.md)). They share the method
skills of `skills/`; Engram is the only memory ([shared Engram memory](pi-engram-memory.md)), native memories are off.
Other shared pieces: [Herdr preferences](herdr.md), [browser tools and process
lifecycle](browser-tools-and-process-lifecycle.md). The installer describes each harness once, in
`tools/installer/internal/harness/registry.go`; loomux keeps its own lane-kind tables (Go), which
`tests/repo/harness_parity_test.go` keeps agreeing with it.

| Harness | Default model set in | Runbook |
|---|---|---|
| Pi 1.12.0 | `dotfiles/pi/.pi/agent/settings.json` | [Pi harness](pi-harness.md) |
| Claude Code 2.1.358 | `dotfiles/claude/.claude/settings.json` | [Claude Code](claude-code.md) |
| Codex 0.180.0 | `dotfiles/codex/.codex/config.toml` | [Codex](codex.md) |
| Antigravity CLI 1.6.1 | `dotfiles/antigravity/.gemini/antigravity-cli/settings.json` | [Antigravity](antigravity.md) |

The shipped model and effort values are the author's choices; set your own in those files. Which models a harness
offers depends on the account you sign in with. The bootstrap never logs in, buys usage, runs paid prompts or
starts/restarts Rex or Herdr; logins stay user-owned.

### Pinned harnesses

Claude Code 2.1.358, Codex 0.180.0, Pi 1.12.0, Antigravity CLI (agy) 1.6.1 and Worktrunk 0.85.1 are exact pins, the
same on macOS and Linux, always from the pinned official artifacts with self-updates off, so every machine runs the same
versions. Claude Code, Codex, agy and Worktrunk (`aqua:max-sixty/worktrunk`, with the `worktrunk` component and every
harness) come from `installer/mise.toml`: an explicit install runs `mise install --locked`, each archive checked against
`installer/mise.lock`'s sha256, and links their executables from `~/.local/bin`; `check_claude_runtime.py`,
`check_antigravity_runtime.py` and `check_worktrunk_runtime.py` check the pinned version (agy's also that
`~/.local/bin/agy` links into mise's install). Pi is the `npm:@earendil-works/pi-coding-agent` key (its npm graph locked
through aube) on mise's Node 26.15.1: `~/.local/bin/pi` is a managed shim that runs its `cli.js` on that Node's resolved
path, never the `PATH`'s, a project's or nvm's Node, with `PI_SKIP_VERSION_CHECK=1`. herdr 0.9.5 is the `herdr`
component's mise key.

Only the bootstrap-managed copy satisfies a pin: any other, even at the pinned version (older, newer or unmanaged), is
reported and replaced, and a different `~/.local/bin/<command>` moves into the run's backup, never deleted in place.
Package-manager and self-installer copies (Homebrew casks and formulae such as `pi-coding-agent`, distro or AUR
packages, Codex's standalone package, Claude Code's native-installer versions, the former `~/.local/share/claude-code`,
`codex`, `antigravity` and `worktrunk` archive installs) are not uninstalled: they stay shadowed, so a package upgrade or
an updater never decides what runs.

Self-updaters are off through each tool's own documented setting: Claude Code `env.DISABLE_AUTOUPDATER` in
`~/.claude/settings.json`; Codex `check_for_update_on_startup = false` plus the app-server daemon's
`updater.autoUpdateEnabled = false` (an existing daemon's package copy is reselected at the pin with `codex app-server
daemon update --from-cli --yes`: [Codex](codex.md)); agy `AGY_CLI_DISABLE_AUTO_UPDATE=true` from the managed zsh env.
herdr and Pi only announce updates. Moving a pin is a repository change followed by a bootstrap on every machine.

The package lists, source rules, inventory and bootstrap order are in
[package-sources.md](package-sources.md).

## Runtime policy

One manager per language runtime on every machine (owner decision, #255); Loomatic's own tools do not depend on it
(they are the pinned `installer/mise.toml` keys, linked into `~/.local/bin`):

| Runtime | Manager | A project chooses its version in |
|---|---|---|
| Node (with npm, pnpm, yarn) | mise `node` | mise files |
| Java, with Maven, Gradle and Kotlin | mise `java`, `maven`, `gradle`, `kotlin` (or the project's `./mvnw`, `./gradlew`) | mise files |
| Ruby | mise `ruby` (precompiled builds) | mise files |
| Go | mise `go` | mise files (`go.mod`'s `toolchain` line is Go's own) |
| Terraform | mise `terraform` | mise files |
| Python | uv (`uv python`, a project's `.venv`) | `.python-version`, `requires-python` |
| Rust | rustup (`~/.cargo/bin`) | `rust-toolchain.toml` |

- **Explicit mise files only.** An organization's `mise.toml` sits above its repositories (for example
  `$SOURCES_ROOT/<org>/mise.toml`): mise reads every config file from the current directory up, so it covers each
  repository and Worktrunk worktree below it. A repository's committed `mise.toml` refines it, and `mise.local.toml`
  is the machine's own override (a Terraform version matching CI, for one). Git-ignore `mise.local.toml` globally,
  in git's global excludes file (`~/.config/git/ignore` by default, which Loomatic does not manage). A file with
  `[env]`, tasks or templates needs `mise trust` once (or `trusted_config_paths` in the global config); `[tools]`
  alone does not.
- **No idiomatic version files.** mise reads no `.nvmrc`, `.node-version`, `.java-version`, `.sdkmanrc`,
  `.ruby-version`, `.go-version` or `.terraform-version`: leave `idiomatic_version_file_enable_tools` unset (mise's
  default, none). A repository that has only such a file, or only Terraform's `required_version` constraint, gets
  its version from a `mise.local.toml` beside it. uv's and rustup's own files above are theirs, not mise's.
- **The global config comes from your overlay.** `~/.config/mise/config.toml` (default versions under `[tools]`,
  `[settings]`) is an [overlay](#overlay-your-machine-local-files-from-a-repository-of-your-own) target, never a
  file of this repository; `~/.config/mise/config.local.toml` stays machine-local.
  Keep secrets out of it (no `[env]` tokens: the file is 0644 and the overlay checks only its syntax and a private-key
  marker) and add no broad `trusted_config_paths` (a prefix over your source roots would run a cloned repository's own
  `mise.toml` env, hooks and tasks on `cd`, the same hazard as a broad direnv whitelist).
- The shell activates mise in every zsh but a plain `zsh -c` ([mise activation](shell-and-editor.md#mise-activation));
  SDKMAN, tfswitch, nvm, rvm, rbenv, pyenv, jenv, goenv, nodenv and asdf are not used: the managed `.zshrc` loads none
  of them and the prompt has no segment for them. What they left is in [cleanup.md](cleanup.md).

## Git and SSH

- `git`: a versioned base config includes `~/.gitconfig.local` last, which holds
  identity, signing and machine overrides. Commits are always made as you; inside
  Codex, Claude Code, Pi or Antigravity they are signed with that harness's own unattended key,
  in your shells with plain `ssh-keygen` unless `~/.gitconfig.local` opts into another
  signer such as 1Password ([GitHub keys](github-keys.md#1password-opt-in)).
- `ssh`: the versioned `~/.ssh/config` includes `~/.ssh/config.local` first, then
  portable defaults; OpenSSH keeps the first match. No SSH agent is forced: an agent such as 1Password's is an opt-in
  block in `~/.ssh/config.local`. All SSH to `github.com` can use one unattended
  authentication key ("herdr auth"). Private keys are never in the repository.

Details, setup and troubleshooting: [GitHub keys](github-keys.md).

## Validation

The commands are in [AGENTS.md](../AGENTS.md#commands) and [CONTRIBUTING](../CONTRIBUTING.md#running-the-gate): a unit's
tests (`go test ./tools/<unit>/...`, the installer's included), the repository and configuration tests (`go test
./tests/repo/... ./tests/dotfiles/... ./tests/pi-testkit/...`), a Pi package's `node --test`, and `installer/sync verify [--changed [REF]]`, the installed-runtime probes. Run the focused tests of
the area you changed; the runbooks list them. How pull requests are gated (feature pull requests into `develop` on the
workstation, a `develop -> main` promotion with CI green and `verify --changed`): [the develop
flow](orchestration.md#gating-pull-requests-the-develop-flow). The details live beside the code:

- Go: `go mod download`, then `go build ./... && go vet ./... && go test ./...` and `gofmt -l` with
  `GOTOOLCHAIN=local GOFLAGS=-mod=readonly GOWORK=off CGO_ENABLED=0` (AGENTS.md,
  "Commands"); the Go test kit `tests/gokit` (its package comment), the Go pin
  and module checks `tests/repo/go_module_test.go`.
- Test layout and hermetic tests: AGENTS.md, "Coding style and tests"; the Go test kit's `Main` and `Env` (the hermetic
  environment and temporary `HOME`) and `SystemPath`, `tests/gokit/gokit.go`.
- The installer's suites (Go, `tools/installer`) install from a fixture repository, never the checkout's trees:
  `tools/installer/internal/fixture` (its `testdata/tree`); pr-gate reruns the assertions about the real trees
  (`tests/repo/installer_cli_test.go`). A guard about secrets, privacy, machine-local data or neutrality always
  reads the real files.
- A restructuring that must leave installed homes unchanged proves it with `go run
  ./tests/stagedhomes/cmd/compare-staged-homes --base <base> [--head HEAD]` (the Go environment above; exit 0 equal,
  1 different, 2 an install failed; usage in `--help` and `tests/stagedhomes`' package comment).
- CI: each workflow's header comment in `.github/workflows/` (`pr-gate.yml`, `unit-<name>.yml`, `_node-unit.yml`
  and `_go-unit.yml` with what each installs and why, `on-demand.yml`, `on-demand-rerun.yml`). None is scheduled:
  `on-demand` runs when dispatched, on standard runners only ([when](orchestration.md#gating-pull-requests-the-develop-flow);
  `tests/repo/ci_on_demand_test.go`).
  `tests/repo/ci_paths_test.go` keeps each unit's paths equal to the closure its manifests declare (a Go unit's
  `tools/<unit>/unit.toml`, with the Go module's files; its `reads` include the docs its suites compare)
  and to `.agents/forge.toml`'s `[[expected_jobs]]`; a change to any other doc runs only `pr-gate`. The workflows have
  read-only permissions (`on-demand-rerun.yml` adds `actions: write` and `checks: read`), use no secrets and no
  `pull_request_target`, and pin every action by commit SHA.
- `installer/sync verify`: the package comment of `tools/installer/internal/verify/verify.go` (the probes, `--changed`
  and its `RUNTIME` map, a missing runtime skipped and never passing, a failed probe retried once, the exit codes). It
  probes only the multiplexer backends the home has (the record's components or its profile's `mux_backend`; with no
  record, the command on `PATH`), and a backend's probe skips its loomux checks where the record lists no
  `mux` component (`access-only`'s manual Rex). Bare `verify` is offline and CI-safe: it contacts no multiplexer
  server and no account (Herdr's probe is `check_herdr_runtime.py`, the CLI, config and installed helpers).
- `installer/sync verify --live` (stage 15), on a workstation only: it exits 3 before any probe when `CI` or
  `GITHUB_ACTIONS` is present (empty included), and no workflow passes it. After the same probes it runs the live
  ones, each only where this home has it:
  `check_provider_smoke.py --provider rex|herdr --write` for each backend the home has (the read-only calls on the
  server already running, then a `loomux-job` and a `loomux-service` in a scratch state directory, closed on a failure too;
  it never starts, stops or restarts a server). A backend whose terminal is not the current one is reported as
  skipped, not passing (`REX_BLOCK` for Rex; `HERDR_PANE_ID` for Herdr), so a home recording both
  runs only its current backend's write smoke and a non-multiplexer terminal skips both. For a component the install
  record lists it also runs `check_claude_auth.py` (`claude auth
  status --json` only), `check_pi_credentials.py` (Pi's local `auth.json`, offline, nothing printed but a count) and
  the three Codex diagnostics (`check_codex_agents.py --runtime-models`, `check_codex_plugins.py`,
  `check_codex_skills.py`). The probes keep their former file names; each is in the installer's binary
  (`tools/installer/internal/checks`, #311: no probe runs a Python) but the Node `installer/checks/*.mjs`. No login, token refresh, model prompt, install or
  sync. A live probe whose command is missing, or whose component the record does not list (or with no record), is
  skipped and never passing; `--changed` selects live probes as it does the others, and they get the same retry.
  Sync `$HOME` first (`install --yes --skip-dependency-install`) so the installed helpers match the tree it checks.

## Releases

`.github/workflows/release.yml` (#330) tags and releases Loomatic's Go binaries when a `develop -> main` promotion
merges: the owner's ok to the promotion is the release's authority, with no second approval. It runs on every push to
main and releases only when the pushed commit is the merge commit of a merged `develop -> main` pull request of this
repository (its `plan` job asks the API; any other push to main, a fork's included, releases nothing). A push rather
than the pull request's `closed` event, so the tag, the build and the provenance all name `refs/heads/main`. Feature
pull requests never run it, and it is no pull request check (no `[[expected_jobs]]` entry).

- **Version:** SemVer, pre-1.0, as [v0.1.0](https://github.com/whirmill/loomatic/releases/tag/v0.1.0) set it: from the
  highest `vX.Y.Z` tag the commit contains, a promotion bumps the minor (a plan stage), one whose title is a
  Conventional Commit `fix` (`fix: ...`, `fix(scope): ...`) the patch. A commit that already carries a version tag, or
  a next version tagged elsewhere, stops the run. The notes are GitHub's generated ones (the pull requests merged since
  the previous tag) after a line naming the promotion.
- **Build:** GitHub-hosted Ubuntu runners only, never macOS: `ubuntu-24.04` for linux-amd64 and for darwin-arm64,
  cross-compiled (CGO off), `ubuntu-24.04-arm` for linux-arm64. The owner's decision (#482): the free macOS runner is
  scarce, and a promotion's release, which needed it, was cancelled for want of one; cross-compiling darwin-arm64 on
  Ubuntu removes the wait without a paid or self-hosted runner. It changes no binary: v0.13.0's 12 darwin-arm64
  binaries, rebuilt on Linux by cross-compilation, are byte for byte the ones its `macos-15` leg built (only the
  archive's tar headers differed: bsdtar's numeric field encoding and symlink modes against GNU tar's). Each leg sets
  `GOOS` and `GOARCH` from its platform and checks `go env GOOS`-`GOARCH` against it (no emulation). The macOS check
  is the dispatched `on-demand` job `release-smoke-macos` (`scope=macos`, `macos-latest`): it checks a release's
  darwin-arm64 archive against `SHA256SUMS` and its attestation, then runs every `bin/` entry (`--help`) on a Mac;
  nothing in the release path waits on macOS. The Go pinned in `installer/mise.toml`, with no module or build cache,
  `go mod download` and `go mod verify`, `CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-mod=readonly` and `go build
  -trimpath -buildvcs=false`, as the installer builds. The archive holds every Go command `installer/manifest.toml`
  builds (the workflow's `COMMANDS`; `rex-app-settings` on darwin only, as the manifest), the names it links to them
  (`LINKS`: `lane`, `loomux-job`, `git-ff-default`, `lane-heavy`, `loomux-service`) as relative symlinks, and the
  installer `loomatic-sync`; `tests/repo/release_workflow_test.go` checks both lists against the manifest.
- **Assets:** `loomatic-<version>-<os>-<arch>.tar.gz` per platform, one top-level directory with `bin/` inside (the
  layout mise's `github:` backend strips and puts on `PATH`; it picks the asset by OS and architecture and checks it
  against `SHA256SUMS`, in `sha256sum`'s format, and the asset's attestation); a build provenance attestation per
  archive (`actions/attest-build-provenance`). Each build leg uploads only its own platform's archive and checksum
  (exact paths); `attest` and `release` each download every platform's artifact into its own directory and check that
  they are exactly the three archives of the version, each matching a checksum file that names it alone, before
  attesting or publishing anything, and `release` publishes only a `SHA256SUMS` byte for byte the one `attest` checked.
  Check one by hand: `gh attestation verify <archive> -R whirmill/loomatic --source-ref refs/heads/main
  --source-digest <commit>` and `sha256sum -c` against `SHA256SUMS`.
- **Permissions and concurrency:** none at the workflow's top; `contents: write` only in the `release` job, `id-token`
  and `attestations: write` only in `attest`, read scopes elsewhere. One `release` concurrency group: a release in
  progress is never cancelled and two promotions never race (GitHub keeps one waiting run per group: a third promotion
  merged while one runs and one waits replaces the waiting one, which then needs a rerun).
- **Reproducibility:** the archive is a function of the commit and the runner's tar and gzip (fixed modes and mtimes,
  the commit's time, `umask 022`, owner 0, sorted ustar entries, `gzip -n`); the build refuses a tar other than GNU
  tar. The `reproduce` job rebuilds darwin-arm64 and linux-amd64 on `ubuntu-24.04` from the same commit with the build
  job's own steps (YAML aliases) after the release, downloads each published archive and compares it byte for byte
  with the rebuild and with `SHA256SUMS`, and verifies the published archive's attestation for that commit
  (`--source-digest`). By hand, on a linux-amd64 machine with the pinned Go, GNU tar and `yq` (`PLATFORM=darwin-arm64`
  for the darwin archive):

  ```sh
  git checkout vX.Y.Z
  export GOTOOLCHAIN=local GOFLAGS=-mod=readonly GOWORK=off CGO_ENABLED=0 PATH="$(mise where go@1.27.5)/bin:$PATH"
  wf=.github/workflows/release.yml
  export COMMANDS="$(yq '.env.COMMANDS' "$wf")" LINKS="$(yq '.env.LINKS' "$wf")"
  export PLATFORM=linux-amd64 VERSION=vX.Y.Z RUNNER_TEMP="$(mktemp -d)"
  bash -c "$(yq '.jobs.build.steps[2].run' "$wf")" && bash -c "$(yq '.jobs.build.steps[3].run' "$wf")"
  gh release download vX.Y.Z -R whirmill/loomatic -p SHA256SUMS -p loomatic-vX.Y.Z-linux-amd64.tar.gz -D "$RUNNER_TEMP"
  cmp "$RUNNER_TEMP/loomatic-vX.Y.Z-linux-amd64.tar.gz" "$RUNNER_TEMP/out/loomatic-vX.Y.Z-linux-amd64.tar.gz"
  (cd "$RUNNER_TEMP/out" && grep " loomatic-vX.Y.Z-linux-amd64.tar.gz$" ../SHA256SUMS | sha256sum -c -)
  ```

  A different tar or gzip can change the archive's bytes but not the binaries': compare those (`bin/`) when only the
  archive differs.

Machines build the binaries from source with the pinned Go by default ([Go commands](#go-commands)); `install
--binary-source release` installs the release of the checkout's own commit instead, through mise's `github:` backend
([Binary source](#binary-source)). Only a real release proves the parts the tests fake: the asset layout mise extracts,
GitHub's redirect host for release downloads, the public remote's tag, and mise's attestation verification of a real
archive (which binds the repository, not the workflow or the commit).

## Shell, editor and terminal notes

Moved to [shell-and-editor.md](shell-and-editor.md): zsh startup, the agent tool shell, antidote and compinit, direnv,
mise activation, the fresh default branch and Neovim.
