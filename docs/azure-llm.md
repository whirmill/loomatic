# azure-llm: catalog models on Azure GPU VMs, served locally for Pi

`azure-llm` creates an Azure GPU VM (spot by default) in the development subscription pinned in the config,
installs the runtime and model from a validated `vast-llm` profile, serves it with `llama-server` or
`vllm serve`, and brings it to the local computer through an SSH tunnel, where Pi sees it as the `azure`
provider. The kit is in [`tools/gpu/providers/azure/`](../tools/gpu/providers/azure/), a thin provider on the GPU
kits' generic layer, which it shares with Vast and Colab and never reaches past (#227): the model catalog
([`tools/gpu/catalog`](../tools/gpu/catalog/catalog.json)), the serving profiles' validation (`loomgpu profiles azure`,
built from `tools/gpu/cmd/loomgpu`; the profiles themselves are vast-llm's `tools/gpu/providers/vast/profiles.json`, which an Azure
profile names), the instance scripts (`tools/gpu/remote/`: setup, verified download, serve, probe, the deadline and
idle watch), the shared Bash flow and its billing guards (`tools/gpu/lib/flow.sh`), the provider interface Pi's `/gpu`
runs (`loomgpu provider`), the benchmark (`loomgpu bench`) and eval (`loomgpu eval`): the one Go binary the component
builds into `~/.local/bin` (#309, #334).

```text
pi → http://127.0.0.1:18082/v1 ──ssh -L──▶ Azure VM: llama-server / vLLM on 127.0.0.1:18081
                                           (guard: deletes the resource group at expiry,
                                            after inactivity, or on spot eviction)
```

**Every VM hour is billable, even when you are not using it.** Closing Pi, the terminal, or the laptop does
not stop anything. A VM *stopped by the operating system* keeps accruing charges as if it were running; a
*deallocated* VM no longer incurs compute charges, but its disk and public IP still do. Only deleting the
resource group (`azure-llm down`, or the guard) ends all charges. Billable commands: `up` and `extend`; all
others create nothing.

## 1. Prerequisites

- macOS or Linux with `ssh`, `scp`, `ssh-keygen`, `curl`, and the Azure CLI `az` (install it yourself: the component
  does not install it); the kit's Go commands need the pinned Go and its modules, which the explicit install below puts
  in place.
- For the `/gpu azure` jobs in Pi, `loomux-job` (the default `mux` component) and a chosen backend, Rex or Herdr
  ([GPU kit jobs](pi-harness.md#gpu-kit-jobs)); the terminal launcher does not need it. tmux is no longer
  used: a tmux installed earlier stays, remove it yourself if nothing else needs it.
- Access to a **development** Azure subscription. You run `az login`; the kit does not
  read or print tokens and never changes the CLI's default subscription: every `az` call passes
  `--subscription` with the one pinned in the config and an explicit output format (`-o json`, `tsv`, or
  `none`, never your `core.output`), and ignores configured defaults (`az configure --defaults group=...`,
  `AZURE_DEFAULTS_GROUP` / `AZURE_DEFAULTS_LOCATION`): no command targets another resource group.
- **GPU quota in the profiles' region** (North Europe by default, see §6): a new or development
  subscription often has no GPU-family quota and only a few spot (low-priority) vCPUs. Without quota, `up`
  stops before creating anything.
- **Permissions**: to create a resource group, network, and VM (Contributor on the subscription) and, for
  the guard, to assign a role on the session resource group (Owner or User Access Administrator: see §4).
  Without the latter, `up` works but warns that only the backstop remains.
- Pi, if you want to use it as the client (any OpenAI-compatible client works over the tunnel).

Installation (an opt-in bootstrap component: its Go commands and files, no Azure calls, login, or VM; the explicit
install brings the pinned Go and its modules once, a configuration-only sync then keeps the kit current):

```bash
installer/sync install --yes --components azure-llm
azure-llm init-key      # dedicated SSH key in ~/.local/state/azure-llm/ssh, no network
azure-llm profiles
```

The component first builds its Go binary into `~/.local/bin` (`loomgpu`, #334: `provider`, which also renders the kit's
Pi models, `helper`, `bench`, `eval` and `profiles azure`; the same file every GPU kit installs; the kit's former
names `gpu-provider`, `gpu-helper`, `gpu-bench`, `gpu-eval` and `azure-profiles`, links to it until v0.3.0, are refused:
docs/cleanup.md), which
`azure-llm` runs from `~/.local/bin` whatever the caller's PATH and stops before anything runs, `down` included, when
it is missing; without the pinned Go a
configuration-only sync leaves the kit, and a Pi sync its pi-gpu package, as it is, with one line naming the explicit
install). Then (its entry of the one install spec,
`tools/gpu/install/kits.toml`) it copies the launcher, profiles, the serving profiles and the generic layer's files to
`~/.local/share/azure-llm` (it works without the `vast-llm`
component), puts `azure-llm` in `~/.local/bin`, enables pi-gpu's one extension (`index.ts` in the `./packages/pi-gpu`
entry's `extensions` filter: `/gpu`, which offers the providers whose kits are installed; the package comes with
`gpu-job.ts`, its loomux-job runner), adds the `azure` provider to `models.json` without
touching the others, and creates the `~/.config/azure-llm/config.toml` configuration template **only if
it is missing** (permissions 600, empty values). From the checkout, `tools/gpu/providers/azure/azure-llm` also works (same
commands, `pi-sync` for the provider). Manually modified installed files are not overwritten.

### The pinned subscription (required)

`azure-llm` uses **one** subscription, which you enter in `~/.config/azure-llm/config.toml`; that file is
not in the repository:

```toml
subscription = "00000000-0000-0000-0000-000000000000"   # the ID (GUID): az account list -o table
subscription_name = "Exact name of the development subscription"
# region = "northeurope"   # optional: overrides the profiles' region
```

Before creating anything, the kit:

1. rejects a missing file, an empty value, or an ID that is not a GUID;
2. rejects a name containing `production` (case-insensitive: defense in depth, even if the
   file says so);
3. asks Azure with `az account show --subscription <id>` and rejects a mismatched ID, a real name
   different from the one entered (was it renamed?) or containing `production`, or a status other than
   `Enabled`.

The session records the subscription it was created in: `status`, `down`, `extend`, and `allow-ip` refuse
to run if the config now specifies a different one.

## 2. Profiles, sizes, and costs

An Azure profile is a `vast-llm` profile (model, runtime, server flags, context, and slots: unchanged)
plus the VM sizes that support it. `azure-llm offers` reads public list prices from the [Retail Prices
API](https://prices.azure.com/api/retail/prices) (no login needed), for spot and on-demand Linux VMs in
the profiles' region, and estimates setup time.

| Profile | Vast profile | Size (default first) | GPU, vCPU, RAM | Spot / on-demand $/h (list price, Dec 2026) |
|---|---|---|---|---|
| `qwen4-heretic-fp8-1m-pro6000` (default) | `qwen4-heretic-fp8-1m-1xpro6000` (vLLM nightly, FP8 1M, 8 seq., alias orchestrator/lane) | `Standard_NC36ds_xl_RTXPRO6000BSE_v6`; `Standard_NC72lds_xl_RTXPRO6000BSE_v6` | RTX PRO 6000 96 GB, 36 / 72 vCPU, 132 GB | 0.38 / 2.06; 0.59 / 3.17 |
| `qwen4-heretic-q8-1m-pro6000` | `qwen4-heretic-q8-1m-1x80gb` (llama.cpp Q8, 1M, 1 slot) | `Standard_NC24lds_xl_RTXPRO6000BSE_v6`; `Standard_NC36ds_xl_RTXPRO6000BSE_v6` | RTX PRO 6000 96 GB, 24 / 36 vCPU, 72 / 132 GB | 0.27 / 1.47; 0.38 / 2.06 |
| `qwen4-heretic-q8-1m-a100` | `qwen4-heretic-q8-1m-1x80gb` | `Standard_NC24ads_A100_v4` | A100 80 GB, 24 vCPU, 220 GB | 0.81 / 4.41 |

Choices and constraints:

- **Host RAM**: the vLLM FP8 profile requires `min_container_ram_gb` 96 (RSS ~70 GB during online FP8
  quantization): the kit accepts only sizes with at least that much RAM, so not the 72 GB `lds` sizes. The
  llama.cpp Q8 profile keeps the weights in VRAM and fits in 72 GB.
- **CUDA architecture**: for llama.cpp, only the size's architecture is compiled (`sm_120` for RTX PRO
  6000, `sm_80` for A100), and it must be among those listed in the Vast profile.
- **A100 v4 (like other restricted families) may not be offered to your subscription in North Europe**
  (`NotAvailableForSubscription` in `az vm list-skus --all`): then requesting access to the size is
  required, not just quota. `up` checks this and stops before creating anything.
- **Disk**: Premium SSD OS disk sized to the Vast profile (e.g. 180 GB → P15, ~0.05 $/h). If the VM
  has an empty local NVMe disk (v6 sizes have 1.6 TB, A100 v4 about 900 GB), cloud-init formats it and
  mounts it at `/workspace`: downloads and loading run at GB/s, at no cost, and the disk disappears with
  the VM.
- **Image**: `microsoft-dsvm:ubuntu-hpc:2404:24.04.2026110201` (Ubuntu-HPC 24.04 with NVIDIA and CUDA
  drivers, no marketplace plan, Standard security type), pinned to this version; cloud-init adds
  `supervisor`, `python3-venv`, `cmake`, and build tools.
- **Setup estimate**: the same as vast-llm, at ~2000 Mb/s to Hugging Face (`download_mbps` in the profiles)
  using the size's vCPUs, plus 5 minutes to create the VM and run cloud-init. Inbound traffic to Azure is
  free.

```bash
azure-llm offers                                   # default profile, setup + 2 h
azure-llm offers qwen4-heretic-q8-1m-pro6000 4     # setup + 4 h
azure-llm quota qwen4-heretic-fp8-1m-pro6000       # available vCPUs for spot and on-demand (reads the subscription)
```

Prices are pay-as-you-go list prices; a commercial agreement may differ.

## 3. Lifecycle

```bash
azure-llm up qwen4-heretic-fp8-1m-pro6000 --hours 3        # spot (default)
azure-llm up qwen4-heretic-q8-1m-pro6000 --hours 3 --size Standard_NC36ds_xl_RTXPRO6000BSE_v6
azure-llm up qwen4-heretic-fp8-1m-pro6000 --hours 3 --on-demand   # no eviction, full price
azure-llm up ... --max-price 0.5                            # spot with price cap ($/h)
azure-llm status
azure-llm down
```

`up` (prompts you to type the profile name, or use `--yes`):

1. read-only checks, without creating anything: subscription (§1), size offered to the subscription in the
   region (`az vm list-skus --all`: without `--all`, az hides restricted sizes, so their restriction reason
   would not be visible), the **zone** (the first one where the size is offered and not restricted for the
   subscription: logical zone numbers vary by subscription, so no zone is pinned in the profiles; none is
   used if the region has no zones), and available quota (`az vm list-usage`: spot uses regional
   *low-priority* quota, on-demand uses both family and regional quota);
2. one **resource group per session**, `azure-llm-<profile>-<UTC date>`, with the tags `managed-by=azure-llm`,
   `azure-llm-session`, `azure-llm-deadline`, `azure-llm-profile`;
3. an NSG with **SSH (22) open only to this computer's public IP** (`/32`, from `api.ipify.org` or
   `AZURE_LLM_CALLER_IP`); no other ports: the server listens on 127.0.0.1 on the VM;
4. the VM: spot with **Delete** eviction policy and `--max-price -1` (pays up to the on-demand price, never
   evicted for price; an explicit cap must be above 0) or, with `--on-demand`, Regular priority; the kit's
   SSH key, user `azureuser`, disk and NIC deleted with the VM, and system-assigned managed identity. The
   JSON output from `az vm create` is read without az's stderr; if the IP cannot be read from it, it is
   fetched again with `az vm show`, and if that fails too, the kit immediately deletes the session: a
   created VM is never left running without a guard;
5. the **Contributor role on only the session resource group** for the VM identity (the guard, §4), and
   Azure automatic shutdown 10 minutes after the deadline (backstop);
6. then, as in vast-llm: waits for SSH and cloud-init, verifies `nvidia-smi`, copies the shared scripts,
   arms the guard, builds or installs the runtime and downloads the model in parallel (SHA-256 verified),
   starts the server, sends a warm-up request, and opens the tunnel. Finally: `pi --provider azure --model <served>`.

If anything is interrupted after the VM is created: `azure-llm prepare` resumes (idempotently), `azure-llm
status` reports the state, and `azure-llm down` closes everything.

Other commands: `tunnel` (reopens the tunnel), `allow-ip` (moves the SSH rule to your current IP if it
changed), `extend H` (H > 0; moves the deadline for the guard, backstop, and tag), `idle MIN` (0 = never
delete for inactivity; default 30), `logs [N]`, `ssh [CMD]`, `bench [--prefill FILE...]` (the same
benchmark as vast-llm, with reports in `~/.local/state/azure-llm/bench`), `pi-sync`. The vast-llm agentic
evaluation works with any Pi model ID: `loomgpu eval --model azure/qwen4-35b-a3b-heretic-q8-1m --repeats 3` (see [agentic evaluation](vast-llm.md#agentic-evaluation-loomgpu-eval)).
Local port: 18082 (`AZURE_LLM_PORT`), so Vast and Azure can run side by side.

`down` deletes the entire resource group (`az group delete --force-deletion-types
Microsoft.Compute/virtualMachines`), waits for Azure to confirm it no longer exists, then searches the
entire subscription (never a default group) for resources left from the group or carrying its tag (disks,
NICs, public IPs, or others): it deletes local state only if none remain; otherwise, it lists them. If az
cannot list them, it reports that too. In either case, the state remains so you can retry. Azure takes
minutes to delete a group (`down` waits up to 15 minutes), so in Pi `/gpu azure down` runs as a job, like `up`.

### From Pi: `/gpu azure`

The `pi-azure` package (inactive until the component is installed) drives the same launcher; no Azure call
or rental happens at Pi's start. Bare `/gpu azure` is `/gpu azure status`.

| Command | Effect |
|---|---|
| `/gpu azure status` | the session's state |
| `/gpu azure profiles`, `/gpu azure offers [profile]`, `/gpu azure quota [profile]` | read-only: profiles, list prices, the subscription's quota |
| `/gpu azure up <profile> <hours> [--on-demand] [--size <size>]` | **paid**: asks for confirmation, runs as a job, selects the model when it is ready |
| `/gpu azure extend <hours>` | **paid**: asks for confirmation, moves the deadline |
| `/gpu azure idle <minutes>` | the idle-delete timeout (`0` = never); lowers spending only, no confirmation |
| `/gpu azure down` | asks for confirmation, stops a running job and deletes the resource group as a job |
| `/gpu azure bench [file...]` | the benchmark, read-only on the instance, as a job |
| `/gpu azure log`, `/gpu azure server` | the local job's last lines, the server's log |
| `/gpu azure prepare`, `/gpu azure tunnel`, `/gpu azure allow-ip` | as the launcher's commands of the same name |

Jobs run as the loomux-job `azure-llm` ([GPU kit jobs](pi-harness.md#gpu-kit-jobs)): with no loomux backend chosen,
`/gpu azure up`, `prepare`, `bench` and `down` refuse and name `loomux backend set rex|herdr` (from a terminal,
`azure-llm down` needs no backend). A job's environment is an allowlist of Pi's: `PATH`, `HOME`, the locale and
XDG directories, `PI_CODING_AGENT_DIR`, `AZURE_LLM_*` and `AZURE_CONFIG_DIR` (where `az` keeps your login);
no token or other exported variable is passed. The job window shows the launcher's output live. Inspect a job
with `loomux-job status azure-llm`, `loomux-job log azure-llm` or `/gpu azure log`.

## 4. The guard: expiry even when your computer is off, with no secrets on the VM

The deadline (`--hours`, at most 23 h; `extend` stays within 23 h from now) is enforced at two levels:

1. **VM guard** (`tools/gpu/providers/azure/remote/azure_guard.py`, managed by the kit's supervisord): it uses the expiry
   and inactivity watch shared with the Vast guard (`tools/gpu/remote/watch.py`) and, at the right time, deletes the **entire resource
   group** with an ARM call. It authenticates with the VM's **system-assigned managed identity**: a
   short-lived token is obtained for each call from the local metadata service (IMDS) and is never written
   or logged. The VM has no long-lived secret, and the identity has Contributor access **only** on the
   session resource group, which contains only the session and is deleted as well.
2. **Backstop**: Azure automatic shutdown (`az vm auto-shutdown`, daily, UTC) deallocates the VM 10 minutes
   after the deadline, even if the guard has stopped. It deallocates, not deletes: the disk and IP keep
   accruing small charges until you run `down`. That is why sessions last at most 23 h: the daily time
   (deadline + 10 minutes) first occurs after the deadline. At 24 h (or 23 h 55 m), the same daily time
   would fall just minutes after startup, on that same day, and deallocate the VM during setup; 23 h leave
   a 50-minute margin for VM creation and clock differences.

Rejected alternatives: shutdown from the operating system (the VM stays allocated and incurs charges); a
key or service principal stored on the VM (a long-lived secret); a custom role with only
`resourceGroups/delete` (requires creating a role definition at the subscription level, more permissions,
and a permanent object); Automation or Logic Apps (additional resources and permissions outside the
session).

If you cannot assign roles (Owner or User Access Administrator is required), or the VM's identity cannot read its
resource group once the guard is armed, `up` fails closed: nothing on the VM could delete the session and the
backstop only deallocates, so the kit deletes the session before setup and exits non-zero (never `ready`).

## 5. Spot and evictions

Spot costs ~80% less, but Azure can reclaim the VM at any time (capacity), with ~30 seconds' notice. With
the Delete eviction policy, Azure deletes the VM and disk; the NIC, public IP, NSG, and network would
remain.

- **On the VM**: the guard polls IMDS Scheduled Events every 10 s and immediately deletes the entire
  resource group on a `Preempt` event for this VM: nothing remains billable, even if your computer is off.
- **During `up`/`prepare`**: if the VM stops responding, the kit asks Azure for its state; if the VM no
  longer exists but the group does, it reports this clearly ("Azure evicted the spot VM"), deletes the rest,
  and verifies that nothing remains.
- **`status`** distinguishes an evicted VM (group still present: `down` deletes it), a group already deleted
  by the guard (expiry, inactivity, or eviction: `down` clears local state), and a deallocated VM
  (backstop).

After an eviction, just run `azure-llm up` again (optionally with another size from the profile, or with `--on-demand`).
Automatic restart (`up --retry-on-evict N`) is not available yet.

## 6. GPU quota (request before the live trial)

Read your subscription's quota with `azure-llm quota [profile]` (or `az vm list-usage`). The quotas that
matter are Total Regional Low-priority vCPUs (spot), Total Regional vCPUs and the GPU families of the
profiles (Standard NCdsRTXPRO6000BSEv6XL, NCADS_A100_v4).

Request in the portal → Quotas → Compute, North Europe region, for the RTX PRO 6000 profiles:

- **Regional low-priority vCPUs: at least 36** (72 to also try NC72lds) for spot VMs;
- for `--on-demand`: **NCdsRTXPRO6000BSEv6XL family at least 36** and **total regional vCPUs at least 36**;
- for A100: first request access to the `Standard_NC24ads_A100_v4` size for the subscription, then request quota
  for the NCADS_A100_v4 family (24).

`azure-llm quota [profile]` rereads the state at any time.

## 7. Live trial (after login and quota are available)

The kit has not yet been run live end to end on Azure; this is the first-run checklist.

1. Fill in `~/.config/azure-llm/config.toml` with the development subscription; run `az login`.
2. Run `azure-llm quota` and `azure-llm offers`.
3. Run `azure-llm up qwen4-heretic-q8-1m-pro6000 --hours 1` (the cheapest option): verify the image's
   drivers and CUDA with the RTX PRO 6000 (Blackwell, sm_120), the NVMe mount, the guard
   (`azure-llm ssh tail -n 5 /workspace/vast-llm/logs/guard.log`) and `guard: armed`.
4. Run `azure-llm down`, then `az group list --query "[?tags.\"managed-by\"=='azure-llm']" -o table` (empty).
5. Repeat with the vLLM FP8 profile and `azure-llm bench`.

## 8. Environment variables

`AZURE_LLM_PORT` (18082), `AZURE_LLM_RUNTIME` (another runtime of the same type), `AZURE_LLM_PROFILES`,
`AZURE_LLM_CONFIG`, `AZURE_LLM_CALLER_IP`, `AZURE_LLM_POLL` (10 s), `AZURE_LLM_{BOOT,SETUP,LOAD}_MIN` (20,
120, 40), `AZURE_LLM_LOST_MIN` (3), `AZURE_LLM_STALL_MIN` / `AZURE_LLM_STALL_MB` (10, 3000),
`AZURE_LLM_WARMUP` (1). For tests: `AZURE_LLM_AZ`, `AZURE_LLM_SSH`, `AZURE_LLM_SCP`,
`AZURE_LLM_PRICES_URL`, `AZURE_LLM_DELETE_POLLS`. Shared with the other kits: `LLM_CATALOG` (another model
catalog), `VAST_LLM_BENCH_TIMEOUT` (the benchmark, every kit's), and for Pi's `/gpu azure`, `AZURE_LLM_VAST_PROFILES`
(the serving profiles it reads).

## 9. Tests

```bash
go test ./tools/gpu/internal/kits -run 'TestAzure'  # fake az, ssh, and scp, local fake Retail API, IMDS, and ARM; temporary HOME
go test ./tools/gpu/internal/iface      # the generic layer and its billing guards
go test ./tools/gpu/internal/kits -run 'TestContract|TestOneKit'  # the provider contract, a one-kit home
go test ./tools/loomux/internal/job -run 'GPUJob|Window|Snapshot|LateWriter|AnswersBefore|FormerMux|NeitherInstalled'  # the Pi job runner
node installer/checks/check_gpu_kits.mjs         # /gpu with Pi's loader in one-kit homes; needs the pinned Pi SDK installed
```
