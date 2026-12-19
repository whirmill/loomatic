# Colab (macOS and Linux)

An **optional** component, not part of the default bootstrap. The kit is versioned
in [`tools/gpu/providers/colab/`](../tools/gpu/providers/colab/): it does not depend on a download folder, on
symlinks into the checkout or on the old installer. Provenance and differences:
[PROVENANCE.md](../tools/gpu/providers/colab/PROVENANCE.md).

```text
pi → /gpu colab → colab-llm → Google Colab CLI → remote GPU running vLLM
                └── local SSH tunnel 127.0.0.1:18000 → VM 127.0.0.1:8000
```

No local GPU, CUDA or vLLM is needed on the Mac/PC. **Closing pi, its job window or the
terminal does not stop the GPU.** Errors, computer sleep and timeouts do not necessarily stop
compute units from being consumed. No install command in this guide allocates a
GPU; the start commands of section 4, however, are paid.

## 1. Prerequisites

- The pinned Go for the install (`installer/bootstrap` installs it with mise); the installer needs no Python.
- Bash (macOS's Bash 3.2 works too), an OpenSSH client with `ssh`, `scp`,
  `ssh-keygen` and ControlMaster, `curl`, `tar` and common Unix tools.
- Pi, Node.js and npm at the repository's pins ([Pi harness](pi-harness.md), `installer/manifest.toml`).
- `uv`; the Colab CLI **0.7.5** needs Python >=3.12: the command below asks uv for
  an isolated Python 3.13 environment, without changing the system Python.
- For the extension's jobs, `loomux-job` (the default `mux` component) and a chosen backend, Rex or Herdr
  ([GPU kit jobs](pi-harness.md#gpu-kit-jobs)); the terminal launcher does not need it. tmux is no longer
  used: a tmux installed earlier (Homebrew, distribution package) stays, remove it yourself if nothing else
  needs it.
- A Colab account with compute units or access to the chosen GPU, a connection and
  a browser for the manual login. Having bought units **does not prove** CLI or A100
  access.

macOS: Bash, OpenSSH and curl are normally available already. If needed:

```bash
brew install python uv
```

Debian/Ubuntu (pick a release with Python >=3.11):

```bash
sudo apt update
sudo apt install bash python3 openssh-client curl ca-certificates tar
```

Fedora: `sudo dnf install bash python3 openssh-clients curl ca-certificates tar`.
For uv use a trusted distribution or the repository's bootstrap procedure; no local
SSH server is needed. To install Pi/Node/uv at the versions the repository maintains,
see [the Pi runbook](pi-harness.md). **There is no need to sync the whole Pi
component again to use Colab with a Pi already configured.**

## 2. Explicit installation (when authorized)

From the root of the checkout, **with no other pi, editor or installer instance
writing to the configuration during the sync**:

```bash
# Optional: the same directory must be used when pi starts.
# export PI_CODING_AGENT_DIR="$HOME/your-path/pi-agent"

# Preview, with no writes and no dependencies (it names the Go commands it would build).
installer/sync install --yes --packages colab-llm \
  --dependencies none --skip-dependency-install --dry-run

# Only the Colab component, not the other components, providers or preferences: its Go binary loomgpu (linked as
# gpu-provider, gpu-helper, gpu-eval and colab-profiles for one release; the explicit install brings the pinned Go and
# its modules once), then its files.
installer/sync install --yes --components colab-llm

export PATH="$HOME/.local/bin:$PATH"
# Explicit download of the tool (no login, no GPU). Do not use --force:
uv tool install --python 3.13 'google-colab-cli==0.7.5'
colab version

# Explicitly create a dedicated personal key, without contacting Colab.
colab-llm init-key
colab-llm profiles
```

The bootstrap **does not run** the old `install.sh`: it generates no keys, does not
read `auth.json` or the shell's secrets, does not install the CLI, does not run
`colab usage` and starts no GPU. Starting pi after the copy does not query Colab
either. `--dependencies none --skip-dependency-install` avoids unrelated installs
and upgrades. Do not use `--packages all` if you want only Colab.

If `colab` already exists, check `colab version`: do not blindly replace a command
with the same name. The launcher puts `~/.local/bin` before `PATH`; `COLAB_BIN` can
name the **absolute** path of a compatible alternative CLI. The 0.7.5 pin was
compared with the upstream source and authenticated in the live run recorded under
[First model](#4-first-model-a-paid-start-manual-only). The
transitive dependencies of the uv tool and of vLLM are not locked by a lockfile; an
identical binary environment over time is not guaranteed.

### Managed files, customizations and state

| Path | Responsibility |
|---|---|
| `~/.local/share/colab-llm/` | Managed code, isolated SSH configuration, `*.example.*` copies and `catalog.json` (the model catalog every GPU kit shares) and the generic layer's `lib/` (the shared flow); a receipt with the hashes of the managed files only |
| `~/.local/bin/loomgpu` and `~/.local/bin/{gpu-provider,gpu-helper,gpu-eval,colab-profiles}` | The kit's Go binary (#309, #334), built from the checkout with the pinned Go: `loomgpu provider` (the interface `/gpu` runs), `helper` (the launcher's and `proxy.sh`'s helpers), `eval` (the agentic eval) and `profiles colab`, the same file every GPU kit installs; the four former names are links to it for one release (docs/cleanup.md); without the pinned Go a configuration-only sync leaves the kit (and a Pi sync its pi-gpu package) as it is |
| `~/.local/bin/colab-llm` | A real launcher to the installed code; no symlink into a download folder or the repository |
| `~/.config/colab-llm/profiles.json` | Personal profiles, seeded only when absent. A profile can name a catalog model (`"model": "<key>"`, see [llm-catalog](../tools/gpu/catalog/README.md)): repository, pinned revision and Pi metadata come from there, and the download uses that revision; profiles with `repo` and `pi` written out in full stay valid |
| `~/.config/colab-llm/system-append.md[.off]` | Personal candor prompt, seeded only when absent; `.off` stays disabled across updates |
| `<agent-dir>/packages/pi-gpu/` | The GPU kits' Pi package, whole: its one extension (`index.ts`: `/gpu`, which offers the providers whose kits are installed, and this kit's `/candor`) and `gpu-job.ts`, its loomux-job runner (not an extension); `<agent-dir>` follows `PI_CODING_AGENT_DIR`, else `~/.pi/agent` |
| `<agent-dir>/models.json` | An **additive merge of `providers.colab` only**; other providers and existing values are not changed |
| `<agent-dir>/settings.json` | Additive merge: enables the pi-gpu extension (adds `index.ts` to the `./packages/pi-gpu` entry's `extensions` filter, dropping a former `colab/index.ts`, or adds that entry when absent); if `enabledModels` already exists, appends `colab/*` (when it is missing none is created, because Pi already shows every model). Existing entries and their order stay, and the install order relative to vast-llm does not change the result |
| `~/.local/state/colab-llm/` | Private state: the key in `ssh/id_ed25519`, SSH socket, model state, cache, logs, the job records and the jobs' environment snapshots (`env/`, removed when a job starts) |
| `~/.config/colab-cli/` | The upstream CLI's OAuth token, sessions and state: never synced or versioned |
| `/content/` on the VM | The vLLM environment, downloaded checkpoints, remote caches and logs, not in the checkout |

`~/.ssh/config`, Pi's defaults, `auth.json`, trust and sessions are not modified; in
`settings.json` only the two entries above change. The Colab installers and `pi-sync`
serialize with private advisory locks in the system temporary directory. The plan is
checked again before replacements. Editors and other programs do not share these locks: keep
a single writer anyway, because optimistic checks do not remove every possible race.
The provider uses a placeholder `apiKey: "colab"` so that Pi shows the models; **it
is not a Google token**. The endpoint has no authentication and is loopback only:
other local processes and users can reach it. No Tailscale or funnel sharing is
included. The SSH configuration disables host-key storage for the ephemeral VMs: it
relies on the Colab CLI's authenticated transport, not on persistent `known_hosts`
verification. The multiplex socket uses the short session alias (`cm-llm` for the
default), not the `%C` hash: OpenSSH adds a temporary suffix that would exceed the
macOS socket-path limit with the long path. With an unusually long home or alias the
limit can still require a shorter local path; do not disable multiplexing (Colab
allows one SSH connection per runtime).

If you already have a `colab` provider, the merge keeps its endpoint, keys, headers,
extra models and custom fields, adding only the missing fields and models. **It does
not fix an incompatible personal endpoint**: before use, check by hand that the
provider you want points to `http://127.0.0.1:18000/v1`. After changing profiles run
`colab-llm pi-sync`; this merge does not overwrite existing metadata nor delete
models removed from the profiles either. Align by hand only the Colab entries you
want to change. Open `/model` to reload `models.json`; for the extension, restart pi
or use `/reload`.

Pi paths must be absolute; the bootstrap refuses symlinks (ancestors included),
invalid JSON and destinations inside the repository before writing. An absolute Pi
directory outside the home is supported. Use the same variable for bootstrap,
`pi-sync` and pi. For trials with `--home`, **set or empty** `PI_CODING_AGENT_DIR`
so that it does not point to an active configuration by accident.

## 3. Manual authentication

Only after installing and checking the CLI, in your terminal:

```bash
colab usage
colab sessions
```

`usage` can open the browser for the Google login: complete it yourself with the
account that holds the compute units. If needed, open the proposed URL by hand;
do not paste OAuth URLs, tokens or session files into issues, chats or commits.
Check the balance and the sessions already active. Do not use `colab whoami` in
reports: it can show identity and credential details. SSH authorization to the VM
is handled by the CLI using only the public key derived from the dedicated local key.

For gated Hugging Face repositories, accept their conditions first and pass a token
**only if needed**, by explicitly enabling `COLAB_LLM_USE_HF_TOKEN=1` and setting
`HF_TOKEN` in your private environment (or the `hf-token` Keychain item on macOS, or
the local Hugging Face token). Without this opt-in the launcher reads no HF
credential from the environment, the Keychain or the cache. The launcher forwards it
to the VM over stdin, never in arguments; public profiles do not need it.
Do not version tokens and do not attach logs without checking them: upstream output
and download logs could contain sensitive data.

## 4. First model: a paid start, manual only

Start pi with the same environment and agent directory. For a smaller first test:

```text
/gpu colab profiles
/gpu colab up test-t4
```

Or, for the kit's A100 model:

```text
/gpu colab up qwen3.8-27b-swift-a100
```

The extension asks for confirmation before `start`, `up` and `load`. Selecting a
model with `/model` **does not allocate** a VM. `up` allocates or reuses the
profile's GPU, installs vLLM **0.32.0** on the VM, downloads the checkpoint, starts
the server and the tunnel; on success it selects the model in pi without changing
your default. The first start, with no prebuilt caches included, can take many
minutes. A real run of this integration verified the A100 profile
`qwen3.8-27b-swift-a100` at 131072 tokens with vLLM 0.32.0 end to end (local health
200 and a correct answer to a small request without thinking). This does not
certify performance, long conversations, tool calling or the other profiles
(T4/G4/262k), nor future capacity or prices on your account. `test-t4` consumes
units too. There is no automatic fallback to a different GPU.

| Command | Effect |
|---|---|
| `/gpu colab status` or `/gpu colab` | Queries the session, tunnel and balance; asks for confirmation because the CLI can ask for a login |
| `/gpu colab start A100`, then `/gpu colab load <profile>` | Separates allocation/installation from download/start |
| `/gpu colab log` | The last lines of the private local log |
| `/gpu colab tunnel` | Reopens the tunnel after sleep or a network change (only with a local session record) |
| `/gpu colab stop` (alias `down`) | Interrupts the recorded local job and asks for the VM to stop even when the cache or SSH do not work |
| `/candor [show \| edit \| on \| off]` | Manages the extra prompt applied **only** to the Colab provider's models |

The extension shows no fixed hint in the footer: `/gpu colab` stays available with
argument completion. The jobs widget and the notifications stay active; they do not
show a GPU state verified in real time.

The start and load jobs run as the loomux-job `colab-<session>` (`colab-llm` by default) in a Rex window or
Herdr tab and can go on after pi closes ([GPU kit jobs](pi-harness.md#gpu-kit-jobs)). With no loomux backend
chosen, `/gpu colab start`, `load` and `up` refuse and name `loomux backend set rex|herdr`. Each job starts from an
empty environment plus an allowlisted snapshot of pi's: `PATH`, `HOME`, the locale and XDG directories,
`PI_CODING_AGENT_DIR`, `COLAB_LLM_*`, `COLAB_BIN`, `GPU_UTIL`, `VLLM_VERSION`, `LLM_CATALOG`, the run's
`COLAB_LLM_CANCEL_FILE`, and `HF_TOKEN` only with `COLAB_LLM_USE_HF_TOKEN=1`; nothing else of pi's
environment (other API keys included) reaches it. The launcher's output goes to the private log, so the SSH
proxy it starts writes there and ignores the SIGHUP of the job window closing: the tunnel keeps working after
the job ends; the normal closing of the SSH pipes still ends the bridge. The job window follows that log live
(plain text, no colors) and ends with the launcher's exit. To inspect a job, use
`loomux-job status colab-llm`, `loomux-job log colab-llm` or `/gpu colab log` (the launcher's output).
A reopened pi follows the local record, but **does not automatically select an old
job's model**: the VM may have been stopped or changed meanwhile; check the state and
pick `/model` by hand. This does not prevent the computer from sleeping and does not
guarantee completion if the network drops. Do not run two concurrent operations on
the same session, not even from two pi instances or terminals.

The available profiles are `test-t4` (Qwen3-4B/T4, 32k), `qwen3.8-27b-swift-a100`
(A100, 128k), its `-262k` variant (A100, FP8 KV) and `qwen3.8-27b-swift` (G4, 262k).
The costs the kit reports are about 1.1/5.3/8.9 units per hour for T4/A100/G4:
**unverified indications**, not guaranteed prices. Refer to Colab for actual costs
and balance.

From a terminal you can use `colab-llm up <profile>`, `logs 40`, `status`, `stop`.

**Idle stop.** At the end of `up`/`load`, `colab-llm` starts a check on this computer
that reads vLLM's metrics through the tunnel and calls `stop` after
`COLAB_LLM_IDLE_MIN` minutes without requests (default 30, `0` = never). It works
only while the computer is on and the tunnel answers: with the laptop asleep the count
stops and the VM keeps costing, so `stop` remains the way to close it.
Terminal starts have no UI confirmation: they are explicit paid commands.
`COLAB_LLM_SESSION` changes the alias (default `llm`); `COLAB_LLM_PORT` changes the
port (default `18000`). Before changing GPU, stop the previous one; for several
sessions use different ports and keep track of every resource. A provider serves one
endpoint at a time. Changing the port and running `pi-sync` again does not overwrite
an existing `baseUrl`: update that entry by hand.

## 5. Stopping and checking costs (always)

```text
/gpu colab stop
```

Or, if pi is not available:

```bash
colab-llm stop
# Bypass the launcher, the job, cache and SSH when something is wrong:
colab stop -s llm

# Confirm from the service, not only from the local log:
colab sessions
colab usage
```

If you use `COLAB_LLM_SESSION`, replace `llm` in the direct stop. If the CLIs do not
work, open Colab in the browser, end the runtime from session management and check
the usage. A "stop requested" message, the tunnel closing or a local deletion **are
not proof that the remote runtime stopped**. If stopping the job (`loomux-job stop`) fails, the job
record stays available and the error is reported: run stop again. A private marker
prevents new allocation attempts from that job; if an allocation already in flight
returns after the marker, the launcher asks for stop at once. This does not replace
checking the sessions on the service, especially after network errors or interrupted
processes. To save the caches (optional): `colab-llm save-cache` **before** stop; if
it fails or hangs, do not wait: stop the VM directly. The stop path saves no cache.
Do not delete the session record while the VM is active: the upstream SSH CLI can
create a VM when the name does not exist. The kit's proxy refuses to connect without
the local record, but must not be used concurrently with changes to the session
database.

## 6. Updating and removing

**Renamed from colab-qwen (2026-12).** The component, its directories and its jobs were `colab-qwen`; they are
`colab-llm` now, like `vast-llm` and `azure-llm`. The next sync of this component (a full install picks it up from
the former install record entry or marker) first moves `~/.local/state/colab-qwen`, `~/.local/share/colab-qwen` and
`~/.config/colab-qwen` to the `colab-llm` names, each with one atomic rename (the SSH key, records, profiles and
permissions move as they are; nothing is copied or overwritten), then syncs as usual; `installed.json` names
`colab-llm`, and the former marker `~/.local/state/loomatic/colab-qwen.installed` is removed by hand
([cleanup.md](cleanup.md)). The sync stops before installing or writing anything, with a message, when
both a former and a new directory exist (keep one, merging by hand), when a former one is a symlink, or while the
former state still holds a job record or a live SSH socket (stop the job and the tunnel first: `/gpu colab stop` or
`colab-llm stop`). The Colab CLI's own `~/.config/colab-cli` is not touched.

1. Stop the GPU and the kit's jobs; update the checkout to the reviewed branch.
2. Run again **only** the bootstrap command `--packages colab-llm` of section 2.
   Unmodified code is updated through the hash receipts. A modified managed file or
   an unrecognized collision stops the plan **before any write**: keep your copy
   and reconcile by hand, without deleting the receipt to get around the check. An
   old `~/colab-qwen` (the kit before its import) is never adopted automatically: if it exists, stop its GPU
   first and migrate only the customizations you need, without deleting keys,
   tokens or state.
3. Personal profiles and prompts stay intact. Compare them with
   `~/.local/share/colab-llm/profiles.example.json` and `system-append.example.md`
   to adopt new defaults deliberately; run `colab-llm pi-sync`.
4. To update the CLI, review a new upstream version and change the pin explicitly;
   never run floating updates or `colab update` as part of the bootstrap. Shipped
   profiles name a catalog model, which pins a 40-hex Hugging Face revision (the
   VM downloads that revision; unlike vast-llm it does not check each file's
   SHA-256); a custom profile with only `repo`, or `colab-llm pull <HF_REPO>`, is
   unpinned, and vLLM's transitive dependencies are not locked.

Remove **only after a verified stop**: remove the launcher and the managed code (the `packages/pi-gpu` package
stays: the Pi component and the other kits install it too; so do `~/.local/bin/loomgpu` and its links
`gpu-provider`, `gpu-helper` and `gpu-eval` while another GPU kit stays installed: remove only `colab-profiles`, and
the rest once no GPU kit stays), then delete by hand only the `colab` provider from
`models.json` if it was not already yours, `index.ts` from the `./packages/pi-gpu` entry's `extensions`
filter (only when no other GPU kit stays installed) and the `colab/*` models of `enabledModels` in
`<agent-dir>/settings.json`, and `~/.local/state/loomatic/colab-llm.installed`,
and drop `"colab-llm"` from `components` in
`~/.local/state/loomatic/installed.json` so the post-merge configuration-only sync
stops reinstalling it. Do not remove other providers, settings or
auth. Keep configuration and state until you have decided what to keep.
`uv tool uninstall google-colab-cli` removes the tool, not necessarily the token and
sessions. To disconnect Google, follow the upstream instructions and revoke consent
if you want; `~/.config/colab-cli/token.json` stays a local secret. Deleting local
files neither stops remote runtimes nor revokes credentials.

## Reproducible checks without a real installation

```bash
go test ./tools/gpu/internal/iface && go test ./tools/gpu/internal/kits -run 'TestColab|TestContract'
go test ./tools/installer/internal/app -run 'Gpu|Colab|Pi' && go test ./tools/installer/internal/bsync  # the installer's
shellcheck tools/gpu/providers/colab/colab-llm tools/gpu/providers/colab/lib/proxy.sh tools/gpu/providers/colab/remote/*.sh
node installer/checks/check_gpu_kits.mjs  # /gpu in one-kit homes; needs the pinned Pi SDK already installed
```

The tests use temporary homes and simulated CLIs, including paths with spaces, an
external `PI_CODING_AGENT_DIR`, collisions, invalid JSON, symlinks, preservation,
stop, deletions and the refusal of SSH
auto-creation; a fake `loomux-job` that really runs the job checks the environment it inherits (the
allowlist, never an unrelated secret). The SDK check also
covers a failed deletion and stale completions, and loads the provider and the
extension without inference, authentication or network. **They are not end-to-end
GPU tests**. The source-only gate runs in CI (`unit-gpu` on Ubuntu, `nightly` on
macOS and Ubuntu) and locally. The one live end-to-end run (the A100
profile, [section 4](#4-first-model-a-paid-start-manual-only)) is the only check of real Colab access and the remote GPU cycle;
the other profiles, long conversations and tool calling remain unverified.
