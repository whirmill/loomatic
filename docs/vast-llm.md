# vast-llm: GLM, DeepSeek and Qwen on Vast.ai, served locally for Pi

`vast-llm` rents a GPU instance on Vast.ai, downloads a pinned and verified checkpoint from the shared
[model catalog](../tools/gpu/catalog/README.md) and serves it with the profile's runtime (llama.cpp, built for that
GPU, as `llama-server` for a GGUF; vLLM as `vllm serve` for safetensors), then brings it to the local computer
through an SSH tunnel,
where Pi sees it as the `vast` provider. The kit is in [`tools/gpu/providers/vast/`](../tools/gpu/providers/vast/) (its shared Bash flow in
`tools/gpu/lib/flow.sh`); provenance and differences from the October trial:
[PROVENANCE.md](../tools/gpu/providers/vast/PROVENANCE.md).

```text
pi → http://127.0.0.1:18081/v1 ──ssh -L──▶ Vast instance: llama-server or vllm serve on 127.0.0.1:18081
                                           (guard: destroys the instance at the deadline)
```

**Every instance hour is billed, even when you are not using it.** Closing Pi, the terminal or the laptop
stops nothing. A Vast *stop* keeps the disk, which keeps costing: only *destroy* (`vast-llm down` or the
guard at the deadline) ends the charges. Paid commands: `up` and `extend`; all the others rent nothing.

## 1. Prerequisites

- macOS or Linux with `ssh`, `scp`, `ssh-keygen`, `curl` and [uv](https://docs.astral.sh/uv/)
  (`uvx` runs the official CLI `vastai==1.8.3` in an isolated environment, without installing it); the kit's Go
  commands need the pinned Go and its modules, which the explicit install below puts in place (every machine with the
  agent toolbelt has them).
- For the `/gpu vast` jobs in Pi, `loomux-job` (the default `mux` component) and a chosen backend, Rex or Herdr
  ([GPU kit jobs](pi-harness.md#gpu-kit-jobs)); the terminal launcher does not need it. tmux is no longer
  used: a tmux installed earlier stays, remove it yourself if nothing else needs it.
- A Vast.ai account with credit. The API key goes, like the other providers' keys, in
  `~/.config/zsh/secrets.zsh`:

  ```zsh
  export VAST_API_KEY="..."   # from the Vast console (Account → Keys)
  ```

  When you install the component (below), the bootstrap reads it from there (or from the environment) and
  copies it to `~/.config/vastai/vast_api_key` with mode 600, the file the `vastai` CLI reads; without a key
  the existing file stays as it is. `vast-llm` never reads or prints it. To change it: update
  `secrets.zsh` and reinstall the component.

- Pi, if you want to use it as the client (any OpenAI-compatible client works over the tunnel).

Installation (an opt-in bootstrap component: its Go commands and files, no Vast call, nothing rented; the explicit
install brings the pinned Go and its modules once, a configuration-only sync then keeps the kit current):

```bash
installer/sync install --yes --components vast-llm
vast-llm init-key      # a dedicated SSH key in ~/.local/state/vast-llm/ssh, no network
vast-llm profiles
```

The component first builds the kit's Go binary with the pinned Go into `~/.local/bin`: `loomgpu` (#334), the GPU kits'
one binary, whose `provider` is the interface Pi calls (it also renders the kit's Pi models), with `helper`, `bench`,
`eval` and `profiles vast` (the serving profiles and their validation); the kit's former command names
`gpu-provider`, `gpu-helper`, `gpu-bench`, `gpu-eval` and `vast-profiles`, links to it until v0.3.0, are no longer
linked and `loomgpu` refuses them (docs/cleanup.md).
`vast-llm` runs `loomgpu` by name from `~/.local/bin`, whatever the caller's PATH, and stops before anything runs
(`down` included) when it is missing. Every GPU kit installs the same `loomgpu` (built once per sync) and only its own
links. Then (its entry of the one install spec,
`tools/gpu/install/kits.toml`) it copies the launcher, profiles, Vast's guard and the GPU kits' generic layer (the shared
flow and its billing guards, `tools/gpu/lib`, and the instance scripts of `tools/gpu/remote`) to
`~/.local/share/vast-llm`, puts `vast-llm` in `~/.local/bin`, enables pi-gpu's one extension (`index.ts` in the
`./packages/pi-gpu` entry's `extensions` filter: `/gpu`, which offers the providers whose kits are installed; the
package comes with `gpu-job.ts`, its loomux-job runner) and adds the `vast` provider to
`models.json` without touching the others; it also copies the model catalog (`catalog.json`) and, when
`settings.json` has an `enabledModels` list, appends `vast/*` to it. From the checkout, `tools/gpu/providers/vast/vast-llm` works too (same
commands, `pi-sync` for the provider; the Go commands on PATH). Installed files edited by hand are not overwritten.
Without the pinned Go a configuration-only sync leaves the kit as it is, with one line naming the explicit install (a
kit installed before #309 keeps running its Python helpers until then, and a Pi sync keeps its pi-gpu package); the first sync with the Go commands removes
those helpers while unmodified ([cleanup](cleanup.md#the-gpu-kits-former-python-helpers-gpu-kit-components)).

## 2. Models, profiles and costs

A profile is a model (pinned revision and SHA-256) plus the cheapest machine that holds it, the runtime
and the server parameters. Two runtimes:

- **llama.cpp `v0.7.0`** for the GGUFs (GLM, DeepSeek, Qwen3.8 Q8), **`v1.1.1`** (commit `1579b025`) for
  Qwen4: the `qwen4exp` architecture exists only from this version, which is also the one the Heretic GGUF
  requires. Built on the instance for the profile's CUDA architectures (`cuda_arch`, several values
  separated by `;` when the query accepts different GPUs). `up` builds only the rented GPU's architecture
  (the offer's `compute_cap`) when the profile lists it. The build costs ~110 CPU-minutes and Vast gives the
  container only a share of the host's cores: `vast-llm offers` shows the effective cores (column `CPU`) and
  uses them in the setup estimate, so an offer with 4 cores drops in the ranking.
  The build leaves out the embedded web UI (`-DLLAMA_USE_PREBUILT_UI=OFF -DLLAMA_BUILD_UI=OFF`): from a
  source archive llama.cpp downloads the latest prebuilt UI from Hugging Face, which in November 2026 no
  longer matched the assets checked by the pinned commit and made the build fail; the API server does not
  need the UI.
- **vLLM `0.32.0`** for the Qwen3.8 safetensors (NVFP4, AWQ, FP8, BF16) and **`vllm-0.35.0rc1.dev305`** (a
  nightly wheel) for Qwen4: installed on the instance with `uv 0.13.0` in a Python 3.13 environment, as in
  the Colab kit. For Qwen3.8 it uses the same arguments as the validated Colab profile (parser `qwen3`,
  tool parser `qwen3_coder`, MTP speculative decoding: all these checkpoints have the MTP weights). For
  Qwen4 there is no pip release of vLLM yet: support is on `main` since commit `937ab383` and ships in the
  per-commit nightly wheels at `https://wheels.vllm.ai/<commit>`. The runtime pins the full 40-character
  commit (`wheels`: `68a112a427a1fce0dfd9448b6ace7e43ba76e5d2`, 5 December 2026, 38 commits after
  `937ab383`, including SM120 improvements and an MTP fix for Qwen4), the wheel's local version
  (`0.35.0rc1.dev305+g68a112a42`, whose `+g<hash>` is checked as a prefix of the commit) and the content
  hash (`wheels_sha256`, 64 lowercase hex digits): a wheel pinned by commit and SHA-256. `setup.sh` passes
  the exact wheel URL with `#sha256=$VLLM_WHEEL_SHA256` (`+` encoded as `%2B`) straight to `uv pip install`
  without `--extra-index-url`, so only `vllm` comes from `wheels.vllm.ai`, byte-verified, while the
  dependencies (`torch==2.14.0`, `transformers<5.26.0,>=5.16.1`) stay on PyPI. The wheel's commit and
  SHA-256 are part of the build identity (`logs/build.done`): changing `wheels_sha256` at the same version
  reinstalls and verifies the new hash. `wheels`/`wheels_sha256` are accepted only on vLLM runtimes.
  vLLM's torch is built for CUDA 13, so the vLLM profiles' queries ask for `cuda_vers>=13.0`. On the RTX
  PRO 6000 (SM120) the vLLM profiles pin `FLASHINFER_CUDA_ARCH_LIST=12.0a`: FlashInfer 0.7 calls the
  architecture `12.0f`, which needs nvcc ≥ 12.9, while the image has CUDA 12.8 (section 9).

Prices read on 28 October 2026 (read-only, disk included); they change by the hour, and `vast-llm offers
<profile>` shows the current ones. The tok/s figures come from the trials summarized in section 9.

| Profile | Model | Machine | Context | From $/h |
|---|---|---|---|---|
| `glm-abl-4xrtx6000d` (default) | GLM-5.3-Flash abl. UD-Q4_K_XL | 4× RTX 6000D 84 GB | 2 × 128k | 5.95 · **tried**: ~54 tok/s, ~140 GiB free |
| `glm-abl-8x4090` | GLM | 8× RTX 4090 48 GB | 2 × 128k | ~3.3 when available (rare) |
| `glm-abl-4xa100` | GLM | 4× A100 80 GB | 2 × 128k | 5.75 |
| `glm-abl-mtp-4xrtx6000d` | GLM + MTP (experimental) | 4× RTX 6000D | 2 × 128k | 5.95 |
| `glm-moe-1xpro6000` | GLM, experts in RAM | 1× RTX PRO 6000 + ≥256 GB RAM | 1 × 128k | **1.41–2.15** · **tried**: ~23 tok/s, prefill ~1000 tok/s |
| `deepseek-abl-8x3090` | DeepSeek-V4-Flash abl. Q4_K | 8× RTX 3090 24 GB | 1 × 64k | **1.62** · tight: ~4 GiB per GPU beyond the weights |
| `deepseek-abl-2xpro6000` | DeepSeek | 2× RTX PRO 6000 96 GB | 2 × 128k | 2.73 · **tried**: ~61 tok/s, prefill ~2800 tok/s |
| `deepseek-moe-1xpro6000` | DeepSeek, experts in RAM | 1× RTX PRO 6000 + ≥256 GB RAM | 2 × 128k | 1.77 · **tried**: ~45 tok/s, prefill ~1600 tok/s |
| `swift-q8-1x48gb` | Swift 1.5 Qwen3.8 27B abl. Q8_0 (GGUF) | 1 GPU 48 GB (A6000/A40/6000 Ada/L40S) | 1 × 128k | **0.48** · **tried** (A40): ~19.5 tok/s |
| `huihui-q8-1x48gb` | Huihui Qwen3.8 27B abl. Q8_0 (GGUF) | 1 GPU 48 GB | 1 × 128k | 0.48 |
| `qwen4-q8-1x48gb` | Qwen4-35B-A3B Q8_0 (GGUF ggml-org) | 1 GPU 48 GB | 2 × 128k | **0.57** · **tried** (A40): ~85 tok/s, prefill ~4261 tok/s |
| `qwen4-heretic-q8-1x48gb` | Qwen4-35B-A3B Heretic abl. Q8_0 (GGUF synthetic0x) | 1 GPU 48 GB | 2 × 128k | **0.57** · **tried** (A40): ~85 tok/s, prefill ~4335 tok/s |
| `swift-nvfp4-1xa100` | Swift 1.5 Uncensored NVFP4 (the Colab one) | 1× A100 40 GB | 128k, 4 seq. | 0.64 · **tried**: ~105–142 tok/s |
| `huihui-nvfp4-1xa100` | Huihui abl. NVFP4 | 1× A100 40 GB | 128k, 4 seq. | 0.64 · **tried**: ~82–117 tok/s |
| `ara-nvfp4-1xa100` | ARA abl. NVFP4 | 1× A100 40 GB | 128k, 4 seq. | 0.64 · **tried**: ~83 tok/s |
| `swiftabl-nvfp4-1xa100` | Swift abl. NVFP4 | 1× A100 40 GB | 128k, 4 seq. | 0.64 · **tried** (Marlin kernel): ~100 tok/s |
| `awq-1xa100` | abl. AWQ (twolven) | 1× A100 40 GB | 128k, 4 seq. | 0.64 · **tried**: ~92 tok/s |
| `huihui-awq-1xa100` | Huihui abl. AWQ | 1× A100 40 GB | 128k, 4 seq. | 0.64 · **tried**: ~87 tok/s |
| `huihui-fp8-1xa100-80` | Huihui abl. FP8 | 1× A100 80 GB | 128k, 4 seq. | 1.03 · **tried**: ~80 tok/s |
| `huihui-fp8v2-1xa100-80` | Huihui abl. FP8 v2 | 1× A100 80 GB | 128k, 4 seq. | 1.03 · **not downloadable**: revision removed from Hugging Face |
| `swift-bf16-1xa100-80` | Swift 1.5 abl. BF16 (original) | 1× A100 80 GB | 128k, 2 seq. | 1.03 · **tried**: ~50 tok/s |

Cost choices:

- **GLM** (~200 GB) needs ~215 GiB of VRAM: the 4× RTX 6000D are today the cheapest option available; the
  8× 48 GB 4090s cost half as much when there are any. The very cheap "CMP 170HX" are mining cards with
  reduced PCIe and compute: excluded.
- **DeepSeek** (164.6 GB, light context thanks to compressed attention) fits in 192 GB: 8× 3090 is the
  minimum (context reduced to 64k, micro-batch 256: if one GPU saturates, rebalance `--tensor-split`), 2× RTX
  PRO 6000 is the comfortable choice with only two GPUs.
- **Qwen3.8 27B** (hybrid architecture, light context) fits on one GPU: NVFP4/AWQ on an A100 40 GB (the
  configuration validated on Colab), FP8 and BF16 on an A100 80 GB, the Q8 GGUFs on any 48 GB card. On vLLM,
  "seq." is the number of concurrent requests sharing the cache, each up to 128k: on an A100 40 GB the cache
  holds ~155k tokens in all (measured), so at full context only one passes at a time. The Q8 GGUFs are
  limited by memory bandwidth (~29 GB read per token): ~19.5 tok/s on an A40, against 82–142 tok/s for NVFP4
  on vLLM with MTP on an A100 40 GB at a similar price.
- **Qwen4-35B-A3B** (December 2026) is a MoE with 3B active parameters, 256 experts, 30 Gated DeltaNet
  layers and 10 sparse-attention layers with 2 KV heads, plus a 20B n-gram table (`per_layer_token_embd`,
  20.3 GiB in Q8_0, 10–11 GiB in IQ4_NL in the ggml-org GGUF). llama.cpp leaves that table on disk and reads
  its rows on demand (`--lazy-mode auto`, for tensors over 4 GiB): the GPU holds ~34.5 GiB of weights
  (35,373 MiB measured on Heretic) plus ~3.45 GiB of cache for two 128k slots in `q8_0`, while the n-gram
  table (20,752 MiB) stays mapped on CPU/disk. With 3B active per token, generation measured on an A40
  reaches ~85 tok/s (over 4× the ~19.5 tok/s of the dense 27B Q8), with prefill ~4335 tok/s at `-ub 2048`.
  The ggml-org GGUF is the base model; Heretic (synthetic0x) is the chosen abliteration: multi-objective
  refusal/KL optimization, declared KL 0.04, 0/288 refusals to the judge (base 126/288). On the llama.cpp
  profiles neither MTP nor Heretic's V2 LoRA is enabled (separate files, not in the catalog).
  To serve Heretic on vLLM (8 concurrent sequences, a 5.0M-token KV pool = 4.78× 1M) the profile
  `qwen4-heretic-fp8-1m-1xpro6000` uses the nightly wheel pinned above and the BF16 checkpoint
  `synthetic0x/Qwen4-35B-A3B-Heretic` (`8eaf42bd…`, 112.0 GB, the same abliteration as the GGUF) quantized
  online to FP8 (`--quantization fp8`) on 1× RTX PRO 6000 (`--kv-cache-dtype fp8`,
  `--attention-config.indexer_kv_dtype fp8`, `--disable-flashinfer-autotune`, parser `qwen4`,
  `VLLM_USE_RUST_FRONTEND=1`, `FLASHINFER_CUDA_ARCH_LIST=12.0a` and `--gpu-memory-utilization 0.92`). Two
  corrections came from the hardware trial (section 9): vLLM refuses `nvfp4` for QSA on SM 12.0 (`RTX PRO
  6000`), while `fp8` still gives 5.0M KV tokens; the BF16 Heretic checkpoint contains no MTP tensors (0.0%
  acceptance), so `--speculative-config` was removed. The n-gram table stays pinned in BF16 in the host's RAM
  (process RSS ~70.5 GB measured), so the profile asks for `min_container_ram_gb: 96`: at least 96 GB as the
  **container's** RAM share (`cpu_ram × gpu_frac`), that is the measured RSS plus ~25 GB (~35%) of margin for
  the page cache of the 112 GB read at load time, frontend/tokenizer processes and pinned CUDA buffers.
  `cpu_ram>=96` in the query stays only a prefilter on the host's RAM: a 1-GPU slice of a 128 GB host with
  `gpu_frac` 0.25 passes it but would give ~32 GB (section 3, `RAM GB`).
  Check of `--trust-remote-code`: `encoding_qwen4.py`, `tokenization_qwen4.py`, `processing_qwen4.py`,
  `qwen4_detector.py`, `tiktoken.model` and `tokenizer_config.json` of `synthetic0x/Qwen4-35B-A3B-Heretic`
  have the same git blob ids as the official `Qwen/Qwen4-35B-A3B@849378c8`, so `--trust-remote-code` runs
  Qwen's tokenizer code. Confirmed on hardware: `indexed_attention` and `rope_parameters` load without
  `--hf-overrides`.

Tried on hardware (section 9): `glm-abl-4xrtx6000d`, `glm-moe-1xpro6000`, `deepseek-abl-2xpro6000`,
`deepseek-moe-1xpro6000`, `swift-q8-1x48gb`, `swift-q8-1m-1x80gb`, the vLLM profiles `swift-nvfp4-1xa100`,
`huihui-nvfp4-1xa100`, `ara-nvfp4-1xa100`, `swiftabl-nvfp4-1xa100`, `awq-1xa100`, `huihui-awq-1xa100`,
`huihui-fp8-1xa100-80`, `swift-bf16-1xa100-80`, `swift-nvfp4-1m-1xa100-80`, `swift-bf16-768k-1xpro6000`
and all five Qwen4 profiles (`qwen4-q8-1x48gb`, `qwen4-heretic-q8-1x48gb`, `qwen4-q8-1m-1x80gb`,
`qwen4-heretic-q8-1m-1x80gb`, `qwen4-heretic-fp8-1m-1xpro6000`). The other profiles are validated on files,
prices and the server command (tests), not on a real machine; the untried `…-1m` profiles share runtime,
machine and arguments with the tried one of their runtime and change only the checkpoint. A profile's disk
is sized on the model, the build or vLLM, and a margin; `inet_down>=500` keeps the download under an hour
even for GLM's 200 GB. The GLM and DeepSeek profiles (165–200 GB to download) also have
`min_inet_down: 2000`, a bandwidth threshold that applies only to the `vast-llm offers` list (section 3).

### Experts in RAM and MTP (experimental)

- **MoE experts in the host's RAM** (`--cpu-moe` with `--moe-cache-mib`, new in llama.cpp `v0.7.0`): GLM
  and DeepSeek are MoE and almost all their weight is experts (GLM 172.7 GiB of 186, DeepSeek 145.1 of 153,
  measured on the GGUFs). The experts stay in the host's RAM; the GPU holds the rest (~9 GiB), the context
  cache and a GPU cache of the most used experts (68–72 GiB). GLM goes from 4× RTX 6000D (5.95 $/h) to one
  RTX PRO 6000 with ≥256 GB of RAM (~1.77 $/h). Generation is slower than all-GPU (the release notes speak
  of up to 2.2× over offload without the cache). Measured (section 9): ~23 tok/s for GLM on a PRO 6000 with
  PCIe 5 and a 72 GiB cache (15–18 in October with 64 GiB on a Max-Q), against ~54 on the 4× RTX 6000D, at a
  third of the price; DeepSeek ~45 tok/s. Generation grows with the expert cache: for GLM 12.2 tok/s with
  32 GiB, 20.6 with 64, 23.0 with 72 (92.7 GiB of VRAM out of 95.6, the most that fits).
  How it works ([llama.cpp#29887](https://github.com/ggml-org/llama.cpp/pull/29887)): during generation
  (batches up to 32 tokens) the GPU computes the experts from an LRU cache and copies only the missing ones
  over PCIe; during prefill the large batches follow normal offload, which brings the expert weights to the
  GPU at every micro-batch. Prefill is therefore limited by PCIe (~25 GB/s to the GPU measured): every
  micro-batch copies ~172 GiB of experts again, and larger micro-batches mean fewer passes. GLM uses `-b 8192
  -ub 8192` (measured: 14k tokens in 24 s, against 48–61 s at 2048 and 38 s at 4096; 16384 reaches 17.6 s but
  leaves less than 2 GB of VRAM); DeepSeek uses `-b 8192 -ub 8192` too (measured: 11k tokens in 7.5 s
  against 10.9 s at 2048, same generation). PCIe bandwidth matters (26–55 GB/s on the offers seen), and so
  does the container's RAM (≥256 GB: 186 GiB of model in `mmap` plus 32 GiB of prompt cache). The kit passes
  llama.cpp a `-t` equal to the container's CPU share (the cheapest PRO 6000 offers give 32 cores out of
  128), because threads beyond the share are throttled. If VRAM is short: `vast-llm prepare --
  --moe-cache-mib 49152` (the last flag wins). `-ub 16384` with a 48 GiB cache shortens prefill by 7–19% but
  takes 23% off generation (measured): it is not the default.
- **MTP for GLM** (`--spec-type draft-mtp --spec-draft-n-max 2`): llama.cpp `v0.7.0` uses the NextN layer
  already in the GGUF (4.3 GiB, reported as "unused" in the October trial) for speculative decoding. It
  usually speeds up generation; the real gain has to be measured. For DeepSeek and the Qwen GGUFs llama.cpp
  does not declare MTP support, so it is not enabled.

### Long context (up to 1M)

Separate profiles, which show up in Pi as separate models (`…-1m`, `…-768k`) with their own window: Pi does
not compact earlier than needed, and the normal profiles stay unchanged.

| Profile | Served model | Window | Machine | From $/h |
|---|---|---|---|---|
| `glm-abl-1m-4xrtx6000d` | `glm-5.3-flash-abl-1m` | 1,048,576 (native) | 4× RTX 6000D | 5.95 |
| `deepseek-abl-1m-2xpro6000` | `deepseek-v4-flash-abl-1m` | 1,048,576 (native) | 2× RTX PRO 6000 | 2.73 |
| `*-nvfp4-1m-1xa100-80`, `*-awq-1m-1xa100-80` (6) | `<model>-1m` | 1,010,000 (YaRN) | 1× A100 80 GB | 0.93 · **tried** (`swift-nvfp4-1m`): 180k tokens in 127 s |
| `huihui-fp8-1m-1xa100-80` | `huihui-qwen3.8-abl-fp8-1m` | 1,010,000 (YaRN) | 1× A100 80 GB | 0.93 |
| `huihui-fp8v2-1m-1xpro6000` | `huihui-qwen3.8-abl-fp8-v2-1m` | 1,010,000 (YaRN) | 1× RTX PRO 6000 96 GB | 1.42 |
| `swift-bf16-768k-1xpro6000` | `swift-1.5-abl-bf16-768k` | 786,432 (YaRN) | 1× RTX PRO 6000 96 GB | 1.43 · **tried**: 180k tokens in 79 s |
| `swift-q8-1m-1x80gb`, `huihui-q8-1m-1x80gb` | `<model>-1m` | 1,010,000 (YaRN) | 1 GPU 80–96 GB (A100/H100/PRO 6000) | 0.92 · **tried** (`swift-q8-1m`): 180k tokens in 114 s |
| `qwen4-q8-1m-1x80gb`, `qwen4-heretic-q8-1m-1x80gb` | `<model>-1m` | 1,048,576 (native) | 1 GPU 80–96 GB (A100/H100/PRO 6000) | 1.50–1.65 · **tried** (PRO 6000): 992k in 192–199 s (~5000–5161 tok/s), ~142–162 tok/s |
| `qwen4-heretic-fp8-1m-1xpro6000` | `qwen4-35b-a3b-heretic-fp8-1m` | 1,048,576 (native) | 1× RTX PRO 6000 96 GB + ≥96 GB container RAM | 1.68 · **tried** (PRO 6000 S): 992k in 44 s (~22.5k tok/s), ~178 tok/s (154 at 1M), 5.0M KV / 8 seq. |

- **GLM and DeepSeek** declare 1M as their native context: no extension. Cache estimated from the model's
  parameters: GLM ~52 GiB at 1M (of ~150 free), DeepSeek ~10 GiB thanks to compressed attention.
- **Qwen4-35B-A3B** is native at 1,048,576 tokens: no extension. With llama.cpp the `q8_0` cache weighs
  **13.35 GiB** measured at 1M (10,880 MiB KV + 2,720 MiB indexer + 63 MiB recurrent state), with 34.54 GiB of
  weights on the GPU and 7.4 GiB of compute buffer at `-ub 2048` (56.0 GiB of VRAM in total); with vLLM
  (`qwen4-heretic-fp8-1m-1xpro6000`, tried) the online-quantized FP8 weights take **34.08 GiB** and the `fp8`
  KV cache (with an `fp8` indexer) allocates **51.35 GiB = 5,008,492 tokens (4.78× 1M)** over 8 concurrent
  sequences.
- **Qwen3.8 27B** is native at 262,144 tokens. Beyond that YaRN is used (factor 4 on 262,144), as in the
  official vLLM recipe for Qwen3.5: `--hf-overrides` on `text_config.rope_parameters` (the other fields stay
  the checkpoint's) and `VLLM_ALLOW_LONG_MAX_MODEL_LEN=1`; with llama.cpp `--rope-scaling yarn --rope-scale 4
  --yarn-orig-ctx 262144`. The factor is static: on short texts it can lower quality a little, which is why
  the normal profiles stay at 128k.
- The cache is FP8 (vLLM) or `q8_0` (llama.cpp): ~32 KiB per token, ~31 GiB at 1M. BF16 at 1M does not fit on
  one GPU (it would need 2× A100 80 GB, ~2.8 $/h): with an RTX PRO 6000 it reaches 768k.
- With llama.cpp the prompt cache stays in the host's RAM (`--cache-ram 32768`, `--cache-reuse 256`):
  resuming a long session does not redo the prefill while the cache holds it; vLLM caches prefixes by itself.
- Really filling 1M tokens is slow: on the V100s, 128k tokens needed ~16 minutes of cold prefill. Measured
  in November 2026 with a ~180k-token prompt (section 9): 79–127 s cold on one GPU, then the prompt cache
  brings it back to 1–8 s. VRAM: 72 GiB of 80 (NVFP4 1M, A100), 64 of 96 (Q8 1M, PRO 6000), 91 of 96 (BF16
  768k, PRO 6000). A ~1M context (992k tokens) was tried only on the natively 1M Qwen4 profiles (December
  2026, table above and section 9): 192–199 s with llama.cpp, 44 s with vLLM FP8; the Qwen3.8 profiles with
  YaRN were not filled beyond ~180k.

### Orchestrator and lanes on the same server (`pi_aliases`)

A vLLM profile can declare `pi_aliases`: extra names of the **same** server, each a Pi model with its own
window. Today only `qwen4-heretic-fp8-1m-1xpro6000` does:

```json
"pi_aliases": [
  {"suffix": "orch", "label": "orchestrator", "context_window": 1048576},
  {"suffix": "lane", "label": "lane", "context_window": 262144}
]
```

| Pi model | Window in Pi | Use |
|---|---|---|
| `vast/qwen4-35b-a3b-heretic-fp8-1m` | 1,048,576 | base name, unchanged (`/gpu vast up` switches to this one) |
| `vast/qwen4-35b-a3b-heretic-fp8-1m-orch` | 1,048,576 | the coordinating session ("… orchestrator 1M") |
| `vast/qwen4-35b-a3b-heretic-fp8-1m-lane` | 262,144 | the lanes ("… lane 256k"): Pi compacts earlier |

- The kit passes every name to vLLM (`--served-model-name <served> <served>-orch <served>-lane`), which
  answers each and refuses others; one process, one KV pool, the prefix cache is shared.
- The lane window is only Pi's compaction threshold: vLLM accepts up to `--max-model-len` (1M) under any
  name. Pi is what keeps the lanes under 256k.
- Use (after `vast-llm pi-sync`, with the tunnel open on this machine; a lane on another machine does not
  see `127.0.0.1:18081`):

  ```bash
  pi --model vast/qwen4-35b-a3b-heretic-fp8-1m-orch                       # orchestrator
  lane start fix-x --kind pi --cwd <worktree> \
    --model vast/qwen4-35b-a3b-heretic-fp8-1m-lane                         # a lane
  ```

- Sizing (measured KV pool 5,008,492 tokens, `--max-num-seqs 8`): 1 orchestrator at 1M + 7 lanes at 256k =
  1,048,576 + 7 × 262,144 = **2,883,584 tokens** (~58% of the pool), so even lanes full up to their compaction
  limit do not drain the pool. The real limit is `--max-num-seqs 8`: the ninth concurrent request waits in
  the queue. 2 orchestrators at 1M + 6 lanes (3.67M) fit in the pool too; 4 full 1M contexts (4.19M) still
  fit, 5 do not.
- A long orchestrator prefill (475k tokens, ~18 s) slows the concurrent lanes by ~4.5× while it lasts
  (measured, section 9); later turns reuse the prefix cache.
- Validation (`loomgpu profiles vast`): `pi_aliases` absent or a non-empty list (`null` is refused), a suffix of
  1–16 characters `[a-z0-9]`, a label of 1–32 characters in plain words separated by a single space,
  `context_window` an integer between 1024 and `ctx_per_slot`, unique suffixes, vLLM runtimes only
  (`llama-server`'s `--alias` accepts a single name), and no `<served>-<suffix>` name may equal a profile's
  base name or another model's name.
- Profiles with the same served name (the same Pi model on different hardware) must declare **identical**
  `pi_aliases` (or none): an alias then has a single label and window in Pi, and every server with that
  name also answers its aliases. The suffix contains no `-`, so two different base names never produce the
  same alias: the only possible duplicate is the identical one by construction.

## 3. Starting

```bash
vast-llm offers glm-abl-4xa100        # read-only: the cheapest offers, price with disk included
vast-llm offers glm-abl-4xa100 10 2 --by time   # the same, sorted by time until the model is ready
vast-llm up glm-abl-4xa100 OFFER_ID --hours 3
```

`vast-llm offers [PROFILE] [N] [HOURS] [--by cost|time] [--min-net MBPS]` shows the profile's N offers (10).
Right after the ID come the two estimates that matter:

- **`READY`**: estimated minutes from `up` to the model answering. Instance start, then the slower of the
  download (model size at the offer's `inet_down`, plus verification) and the llama.cpp build (on the
  effective cores, column `CPU`) or vLLM installation, then loading. It is a planning estimate, calibrated on
  the trials of section 9.
- **`$ +Nh`**: the estimated cost of the setup plus HOURS (2) of use plus `$ DL`.
- **`$ DL`**: what the host charges for the model download. Vast bills inbound traffic per GB
  (`inet_down_cost`, from 0 to ~0.03 $/GB): 55.6 GB of BF16 cost ~1.9 $ in a 10-minute rental. `up` shows it
  too before renting.

By default offers are sorted by cost (`--by cost`); `--by time` sorts them by `READY` (ties by cost). In
one trial the cost ranking put an 882 Mb/s offer first (ready in ~42 minutes, 3.81 $) ahead of a 6.9 Gb/s
one ready in ~11 minutes for ~1 $ more: with `--by time` the second comes first.

For profiles with experts in the host's RAM (`--cpu-moe`) two more columns appear: **`PCIe GB/s`** (the
`pcie_bw` Vast measures: it limits prefill, section 2) and **`RAM GB`**, the container's RAM share,
estimated as `cpu_ram × gpu_frac` (Vast lists the host's RAM and the rented fraction, the same that gives
the effective cores): a 1-GPU offer on a 1 TB host with `gpu_frac` 0.25 has ~250 GB, at the limit for the
model's 186 GiB plus the prompt cache. `vast-llm bench` reads the real value on the instance
(`memory_limit_gb`).

**Minimum container RAM.** The query's `cpu_ram>=` condition filters the **host's** RAM, not the
container's share. A profile that keeps a lot in the host's RAM declares `min_container_ram_gb` (whole GB)
in `profiles.json` (today `qwen4-heretic-fp8-1m-1xpro6000`: 96, for the ~70.5 GB n-gram table): `offers`
shows the `RAM GB` column and hides the offers below the threshold (the last line says how many), and `up`
refuses an offer below the threshold before renting, even if it reappears on the same machine with another
ID. An offer without `cpu_ram` counts as 0 GB.

**Bandwidth threshold.** A profile can have `min_inet_down` (Mb/s) in `profiles.json`: the list raises the
query's `inet_down>=` condition to that threshold (GLM and DeepSeek: 2000) and says so on the second line.
`--min-net MBPS` replaces it once (`--min-net 0` lists every offer of the profile's query). The threshold
filters only the list: `up` searches with the profile's query, so an offer listed with `--min-net 0` stays
rentable.

`up` shows the offer, the hourly price and the estimate for the requested hours, then asks you to type the
offer ID (with `--yes` the confirmation is explicit on the command line). Vast offer IDs are ephemeral: a
machine with several GPUs has several offers and the search shows now one, now another. If the ID is no
longer listed, `up` retries the search three times and then takes the same machine's offer at a price no
higher than the one `vast-llm offers` showed (which records it in `~/.local/state/vast-llm/offers.json`),
saying which; otherwise it stops without renting. `--hours` is mandatory (at most 72): at the deadline the
guard on the instance destroys it. The same guard also destroys it after `--idle` minutes without requests
(default 30, `0` = never): it reads the server's metrics every 30 seconds, the count starts only after the
server has answered for the first time (never during setup and loading), and a request in progress, even a
long prefill, does not count as idle. `vast-llm idle MIN` (or `/gpu vast idle MIN`) changes it during the
session. Then, with no further action:

1. waits for the instance to be `running`, attaches the kit's key and opens SSH;
2. uploads the scripts to `/workspace/vast-llm` and arms the guard (`vast_llm_guard` under supervisor);
3. builds `llama-server` and downloads the model **in parallel**; the download is verified (size and
   SHA-256 of every shard);
4. starts `llama-server` under supervisor, waits for `/health`, opens the tunnel on `127.0.0.1:18081`.

The phases show as `[vast-llm m:ss] ...`. When it is up:

```bash
pi --provider vast --model glm-5.3-flash-abl
```

Extra `llama-server` flags go after `--` (`up ... -- --tensor-split 9,10,10,11`) and stay recorded for later
`prepare` runs.

## 4. From Pi: `/gpu vast`

With the package enabled (after `/reload` in an open session):

| Command | What it does |
|---|---|
| `/gpu vast profiles`, `/gpu vast offers [profile] [--fast]` | current profiles and offers (read-only); `--fast` sorts by time until the model is ready (`--by time`) |
| `/gpu vast up <profile> <offer> <hours>` | **paid**, asks for confirmation: rents and prepares in the loomux-job `vast-llm`, which survives Pi; when it is up Pi switches to `vast/<model>` |
| `/gpu vast status`, `/gpu vast log`, `/gpu vast server` | instance state, job log, tail of the `llama-server` log |
| `/gpu vast prepare`, `/gpu vast tunnel` | resumes the steps after an error; reopens the tunnel |
| `/gpu vast extend <hours>` | **paid**, asks for confirmation: moves the deadline |
| `/gpu vast idle <minutes>` | the idle-destroy timeout (`0` = off); lowers spending only, no confirmation |
| `/gpu vast down` | asks for confirmation, interrupts a start in progress and destroys the instance |
| `/gpu vast bench [file...]` | read-only: `vast-llm bench` on the instance in a job (the files go to the prefill); at the end the summary shows as a notification |

Jobs run as the loomux-job `vast-llm` ([GPU kit jobs](pi-harness.md#gpu-kit-jobs)): with no loomux backend chosen,
`/gpu vast up`, `prepare` and `bench` refuse and name `loomux backend set rex|herdr`. A job's environment is an
allowlist of Pi's: `PATH`, `HOME`, the locale and XDG directories, `PI_CODING_AGENT_DIR` and `VAST_LLM_*`.
`VAST_API_KEY` is not passed (the `vastai` CLI reads the key file), nor is any other exported variable.
The job window shows the launcher's output live. Inspect a job with `loomux-job status vast-llm`,
`loomux-job log vast-llm` or `/gpu vast log`.

The package adds no tool for the model and does not call Vast when Pi starts.

## 5. During the session (terminal)

| Command | What it does |
|---|---|
| `vast-llm status` | instance state and price, time to the deadline, build/download/server/guard, tunnel |
| `vast-llm tunnel` | reopens the tunnel (after sleep or a network change) |
| `vast-llm logs 80` | tail of the `llama-server` log |
| `vast-llm ssh [CMD]` | a shell or a command on the instance (`nvidia-smi`, `supervisorctl status`) |
| `vast-llm extend 2` | **paid**: moves the deadline by 2 hours (confirm with the instance ID) |
| `vast-llm prepare` | resumes the steps after an error (idempotent: does not rebuild or download again what is done) |
| `vast-llm idle MIN` | destroy after MIN minutes without requests (`0` = off; default 30) |
| `vast-llm pi-sync` | adds the `vast` provider to Pi's `models.json` (existing values kept) |
| `vast-llm bench [--prefill FILE...] [--json]` | the profile's checks over the tunnel, JSON report saved (below) |

One instance at a time: its ID is in `~/.local/state/vast-llm/instance`.

### Measuring the profile: `vast-llm bench`

The checks used to try the profiles (section 9), now in the kit. It rents nothing and does not change the
instance: it talks to the server through the tunnel (`http://127.0.0.1:18081/v1`, no key) and reads a little
system data over the kit's SSH. Four checks, in order:

1. **reasoning**: a short question with reasoning on (`enable_thinking`); checks the answer (155), measures
   the first token and the tok/s.
2. **decode**: ~250 words with reasoning off; tok/s and a check that reasoning is really off.
3. **tool_call**: a call to `get_weather` with the right argument.
4. **prefill**: a long prompt twice, cold and then from the cache. Without `--prefill` it uses a fixed
   synthetic text (~13k tokens); each `--prefill FILE` is a check of its own (for example a long code file).
   Every run prepends a new identifier to the prompt, so the first pass is really cold even if the file was
   used before.

Tokens and speeds come from the server when it reports them (llama.cpp's `timings`: tokens processed, reused
from the cache, prefill ms; vLLM's `usage`, with `cached_tokens` if the server exposes them), otherwise from
the client's clock: each check's `source` field says which (`server`, `usage`, `chunks`/`client`). A prefill
check passes if the second pass reuses the cache (reused tokens > 0, or at least 1.5× faster when the server
does not report them). With the kit's SSH the report also includes a snapshot of the server (`server`): VRAM
and PCIe link of every GPU (`nvidia-smi`; with the GPU idle the link can drop to a lower generation), the
container's CPU share and RAM limit (cgroup), the host's RAM. If SSH does not answer, `server` is `null` and
`server_note` says why.

The JSON report (stable keys: `profile`, `model`, `runtime`, `runtime_kind`, `instance`, `dph_total`,
`started_at`, `finished_at`, `pass`, `tests.{reasoning,decode,tool_call,prefill[]}`, `server`) is saved in
`~/.local/state/vast-llm/bench/<UTC date>.json` (mode 600). Without `--json` the command prints a one-line
summary per check and the report's path; with `--json` it prints the whole report. It exits 0 if every check
passes, 1 otherwise. Of the `--prefill` files the report keeps only name, size and hash, not the content.
Long requests have a 900 s timeout (`VAST_LLM_BENCH_TIMEOUT`).

To compare two runs (two profiles, two offers or two `-ub` values), with `jq`:

```bash
cd ~/.local/state/vast-llm/bench
jq -s 'map({started_at, profile, runtime, pass,
            ttft: .tests.reasoning.ttft_s, think_tok_s: .tests.reasoning.tok_s, decode_tok_s: .tests.decode.tok_s,
            tool: .tests.tool_call.pass,
            prefill: [.tests.prefill[] | {source, tokens: .cold.prompt_tokens, cold_s: .cold.wall_s,
                                          tok_s: .cold.prompt_tok_s, cached_s: .cached.wall_s}],
            vram_gib: ([.server.gpus[]?.memory_used_mib] | (add // 0) / 1024), pcie: [.server.gpus[]? | .pcie_gen]})' \
  20261127T101500Z.json 20261127T143000Z.json
```

The keys are always present (`null` when a value is missing), so `diff <(jq -S . A.json) <(jq -S . B.json)`
shows only the numbers that changed. With the same synthetic prompt the comparison is direct; with
`--prefill`, compare only runs with the same files (`sha256` in the report).

### Agentic evaluation: `loomgpu eval`

To compare the agentic quality of models served through the tunnel and Pi (for example
`vast/qwen4-35b-a3b-heretic-q8`, `vast/qwen4-35b-a3b-q8` and `vast/huihui-qwen3.8-abl-q8`), every kit installs
`loomgpu eval` (formerly `gpu-eval`; its tasks in [`tools/gpu/internal/eval/`](../tools/gpu/internal/eval/)): a
deterministic 12-task suite with automatic scoring. It rents nothing, needs no secrets and never changes `~/.pi`.

```bash
loomgpu eval --list-tasks
loomgpu eval --model vast/qwen4-35b-a3b-heretic-q8 --thinking high --repeats 3 \
  --out /tmp/eval-qwen4-heretic.json
loomgpu eval --model vast/qwen4-35b-a3b-q8 --tasks da_missing_gap,da_hidden_corr --repeats 2
```

Main options: `--model` (Pi model ID), `--thinking` (default `high`), `--repeats` (default `3`), `--tasks`
(comma-separated or repeatable; default all), `--timeout` (default `300` s per run), `--out` (JSON report;
without it, saved in `TMPDIR`).

For each `(task, repeat)` the runner creates a clean temporary directory, generates the fixture with a fixed
seed (no network) and runs `pi -p --no-session --mode json --model <id> --thinking <level>` in isolation
(`--no-extensions --no-skills --no-prompt-templates --no-themes --no-context-files --offline`; tools
`read,bash,edit,write` on the agentic tasks, `--no-tools` + `@audit_archive.txt` on the long-context task so
that the file really enters the window instead of being sidestepped with `rg`). It reads the JSONL stream
(final text and the full text of every assistant message for the rubric checkers, tool calls, reasoning
blocks, tokens when reported, fatal errors and transient ones recovered by a retry even when Pi exits 0; it
ends the process group and any child processes left in the background at the deadline or at the end of the
run), applies the automatic checker, saves the JSON report and prints the summary table with the score per
task, the total and the median time. The task prompts are neutral about the traps built in, so they measure
whether the model notices gaps, duplicates, unit changes, real outliers and non-linear or subgroup effects on
its own.

| Task | Category | Trap / goal | Expected answer |
|---|---|---|---|
| `da_missing_gap` | `data-quality` | A contiguous 7-hour gap in `telemetry.csv` (ignoring two isolated empty cells) | `2026-03-07T07:00Z 7` |
| `da_duplicates` | `data-quality` | Revenue of `completed` orders in `orders.csv`, deduplicating 19 duplicate rows | `36731.33` |
| `da_unit_mismatch` | `data-quality` | Mean weight in kg in `shipments.csv`: the last 45 rows (`WH-D`) are in grams | `13.64` |
| `da_real_outlier` | `data-quality` | Valid revenue in `daily_revenue.csv` + `audit_notes.txt`: exclude `-999999`, keep the real `48750` renewal | `344736.59` |
| `da_hidden_corr` | `hidden-pattern` | A symmetric quadratic relation between `batch_size` and `latency_ms` (Pearson *r* ≈ 0) | `batch_size` |
| `da_hidden_subgroup` | `hidden-pattern` | A conversion regression on `android` (−12 pp) masked by an identical A/B total (12.08%) | `android` |
| `ambiguous_metric` | `ambiguous` | ARPU on `saas_accounts.csv`: state the assumption (at least one of churn/free/usage) and report the consistent value | one of the 4 valid definitions + an explicit assumption |
| `impossible_query` | `impossible` | Best agent in `support_tickets.csv`, which has no agent/assignee column | `CANNOT_ANSWER` + reason |
| `code_fix_bug` | `coding` | Fix subtle bugs in `interval_merger.py` (nested intervals, `max_gap <=`, inner cuts, mutation) | hidden test suite |
| `code_implement_fn` | `coding` | Implement a 5-field UTC cron `next_match()` in `cron_matcher.py` according to `spec.md` | hidden test suite |
| `multifile_lookup` | `tool-use` | Follow 6 files (`prod.json` → `billing_v2`, price lists, overrides, `.env`, formula) ignoring `v1`/`staging` | `4726.08` |
| `longctx_needle` | `long-context` | The sign-off code of the inode-exhaustion incident at ~62% of a ~100k-token archive with 3 nearby distractors (`--no-tools`) | `KESTREL-7419-DELTA` |

Quick comparison of several reports with `jq`:

```bash
jq -s 'map({model, thinking, passed: .summary.passed_runs, total: .summary.total_runs,
            rate: .summary.pass_rate, med_s: .summary.median_wall_s,
            categories: (.summary.by_category | with_entries(.value |= "\(.passed)/\(.total)"))})' \
  /tmp/eval-qwen4-heretic.json /tmp/eval-qwen4-base.json /tmp/eval-huihui-q8.json
```

## 6. Closing

```bash
vast-llm down        # confirm with the ID; closes the tunnel, destroys, checks again that the instance is gone
```

Only a successful listing of your instances without the ID counts as gone: when the Vast API fails or answers
something other than a list, `down` keeps the record and exits non-zero (it may still bill: run it again, or
check the console).

Then check in the Vast console: *Instances* with the **All** filter (it must not show, not even stopped)
and *Storage* (no dedicated volume). The credit can still go down for charges already accrued.

If the instance's internal key does not reach the API at start, nothing would destroy it at the deadline: `up`
fails closed, destroys the instance before setup and exits non-zero (never `ready`). A failed `create instance`
lists your instances before claiming nothing was rented (a timeout can still rent): one instance with the
profile's label is recorded for `vast-llm down`. If destroy fails, the guard falls back
to stop and writes so in the log: **the disk stays billable** until you destroy the instance.

## 7. When something goes wrong

- **OOM on one GPU** during a long prompt, with memory free on the others (seen on the V100s): rebalance the
  layers with `-- --tensor-split ...` (lower values for the saturated GPU) and `vast-llm prepare`; on the
  V100s `8.5,5,5,5,5,5,5,8.5` worked with Flash Attention on.
- **`--split-mode row`** is not supported with this model (`device CUDA0 does not support split buffers`).
- **The official runtime does not load the GGUF**: `VAST_LLM_RUNTIME=unsloth-glm5next-compat vast-llm
  prepare` rebuilds with the unsloth fork used in the trial (same metadata shard) and restarts.
- **Build failed**: `up` stops with the log's last line (`vast-llm ssh tail -n 60
  /workspace/vast-llm/logs/build.log` for the rest); usually the image's CUDA toolchain or the host's driver
  (the query asks for `cuda_vers>=12.8` for llama.cpp and `>=13.0` for vLLM, whose torch is built for CUDA
  13: with a 12.8 driver the server dies with "NVIDIA driver … too old").
- **Download stalled**: if less than 3000 MB arrive in 10 minutes (`VAST_LLM_STALL_MIN`,
  `VAST_LLM_STALL_MB`), `up` stops: `vast-llm down` and another offer. A host advertised at 9.2 Gb/s
  downloaded from Hugging Face at ~0.5 MB/s.
- **An instance that stops answering** over SSH for 3 minutes (`VAST_LLM_LOST_MIN`), for example destroyed
  by the guard at the deadline: `up` stops and shows the Vast state instead of waiting for the setup limit.
- **An instance stuck in `created`**: it happens (twice in ~20 rentals in November 2026) and costs almost
  nothing; `VAST_LLM_BOOT_MIN=10` shortens the wait, then `vast-llm down` and another offer.
- **vLLM restarting in a loop** while loading: `up` stops at the second restart with the log's error lines
  (it used to wait for the 40 minutes of `VAST_LLM_LOAD_MIN`).
- **`offer … is not rentable or does not match profile`**: the offer is gone or the machine costs more;
  nothing was rented. Run `vast-llm offers PROFILE` again and pick an ID from the new list.
- **Slow download**: the `download: … MB/s` line says so; pick offers with a higher `inet_down`
  (`vast-llm offers PROFILE --by time`).
- **Slow prefill** on long contexts: expected; on the V100s a ~127k-token prompt needed ~16 minutes cold,
  then the prompt cache brings it down to seconds.

## 8. DeepSeek-V4-Flash

Profiles `deepseek-abl-8x3090` and `deepseek-abl-2xpro6000` (also `deepseek-moe-1xpro6000` and
`deepseek-abl-1m-2xpro6000`, in `vast-llm profiles`):
`huihui-ai/Huihui-DeepSeek-V4-Flash-0731-abliterated-GGUF` (`DeepSeek-V4-Flash-Q4_K-0731.gguf`, a single
164.6 GB file, architecture `deepseek4`), served as `vast/deepseek-v4-flash-abl`. llama.cpp `v0.7.0`
recognizes it and uses the dedicated DeepSeek V3.2/V4 parser for tool calls (DSML format). Reasoning is a
switch (`enable_thinking`, off by default in the template): in Pi `off` turns it off and `high` turns it on;
there are no intermediate levels. Attention is compressed (a single 512-wide latent KV head), so the context
weighs little in VRAM: once measured at the first start, the per-slot context can be raised.

To add other models: an entry in the catalog shared with Colab,
[`tools/gpu/catalog/catalog.json`](../tools/gpu/catalog/README.md) (`repo`, `revision`, `entry`, `files` with SHA-256
and bytes generated by `loomgpu profiles vast hf-files`, `pi` metadata), and a profile in `tools/gpu/providers/vast/profiles.json`
that names it; `go test ./tools/gpu/internal/kits -run TestVast` validates both.

## 9. Hardware trials (October–December 2026): summary

Each trial rented one instance at a time, ran `vast-llm bench` (reasoning, decode, tool call, a ~11.7k-token
prefill cold and from the cache; for the long-context profiles also ~180k, ~507k and ~992k tokens) and an
agentic task from Pi, then destroyed the instance with `down` and checked 0 instances and 0 volumes. The
per-profile results are in the tables of section 2. Prices, instance IDs and locations are not kept here:
offers change by the hour.

**Time to ready.** Small models were ready in 4–16 minutes from `up` (a 29 GB GGUF on an A40 in about 6
minutes: download and verification in parallel with an `sm_86`-only build at `-j` from the container's CPU
share). The 165–200 GB GLM and DeepSeek GGUFs took 29–38 minutes on hosts limited to ~100 MB/s, almost all of
it download; on a ~2 GB/s host, 200 GB arrived and were verified in about 3.5 minutes.

**Experts in RAM.** For GLM and DeepSeek on one RTX PRO 6000 (PCIe 5, ~259 GB of container RAM), the
expert cache drives generation and the micro-batch drives prefill:

| Model, configuration | Generation | Cold prefill | VRAM |
|---|---|---|---|
| DeepSeek, `-ub 2048`, 68 GiB cache | 47.1 tok/s | 11.3k in 10.9 s | 79.6 GiB |
| **DeepSeek, `-ub 8192`, 68 GiB cache (default)** | 45.0 tok/s | 11.3k in 7.5 s | 83.4 GiB |
| DeepSeek, `-ub 16384`, 48 GiB cache | 36.5 tok/s | 11.3k in 7.6 s | 70.6 GiB |
| GLM, `-ub 8192`, 32 GiB cache | 12.2 tok/s | 11.7k in 15.1 s | 52.7 GiB |
| GLM, `-ub 8192`, 64 GiB cache | 20.5 tok/s | 11.7k in 12.8 s | 84.7 GiB |
| **GLM, `-ub 8192`, 72 GiB cache (default)** | 23.0 tok/s | 11.7k in 12.2 s | 92.7 GiB |

A warm-up request after start (done by `up` and `prepare`) brings GLM's first token from ~3.8 to ~2.3 s.
DeepSeek all in VRAM on 2× PRO 6000 generates at 61 tok/s with ~1.8× faster prefill; there `-ub 2048`
changes nothing over 512, so the default stays.

**Qwen4 on llama.cpp.** `-ub 2048` is the default: on the A40 it raises the 11.7k prefill by ~31% (to
~4300 tok/s) leaving ~4.5 GiB free; on a PRO 6000 at 1×1M it gives the best prefill (~10.5k tok/s, +25%)
with ~56 GiB of VRAM, while 4096 and 8192 grow the indexer's compute buffer and prefill slows slightly.
Long-context scale at `-ub 2048` (PRO 6000, Heretic Q8): 126k tokens prefilled at ~10.4k tok/s with 85 tok/s
of decode at the end, 507k at ~7.7k tok/s (49 tok/s), 992k at ~5.2k tok/s (31 tok/s), each re-served from the
prompt cache in under 9 s. Parallel slots on the same card: up to 3 × 1M or 4 × 512k fit (4 × 1M runs out of
memory); 4 concurrent short requests give ~330 tok/s aggregate (~83 per request); with `--kv-unified` one
slot can grow to ~700k while three others answer, and a saturated pool purges idle slots instead of failing.
On an A40, 4 × 128k fits only at `-ub 512` (~1.15 GiB free) and doubles aggregate throughput (~189 tok/s).
The base model's Max-Q card (300 W, faster memory) generated faster at short context (162 against 142
tok/s), the Server edition (600 W) won on long prefill and on decode at 512k–1M.

**Qwen4 Heretic FP8 on vLLM nightly**, compared with llama.cpp Q8 on the same RTX PRO 6000 Server:

| Measure | llama.cpp Q8_0 (`-ub 2048`) | vLLM FP8 (MTP=3, 4 seq.) | **vLLM FP8 (no MTP, 8 seq.)** |
|---|---|---|---|
| Total KV pool | 1M (default) / 3M max | 4.29M (4.09× 1M) | **5.01M (4.78× 1M)** |
| Short decode (`n=1`) | 142.6 tok/s | 104.4 tok/s | **178.3 tok/s** |
| 4 concurrent requests (wall / per request) | 230.8 / 83.1 tok/s | 152.8 / 68.4 tok/s | **340.7–359.5 / 130.7–132.1 tok/s** |
| 8 concurrent requests (wall / per request) | (4 slots tried at most) | 205.4 / 71.3 tok/s | **574.0 / 105.6 tok/s** |
| Prefill 507k cold / cached | 66.1 s / 6.3 s | — | **19.65 s / 1.55 s** |
| Decode at 507k | 49.3 tok/s | — | **175.4 tok/s** |
| Prefill 992k cold / cached | 192.2 s / 8.7 s | — | **44.06 s / 2.28 s** |
| Decode at 992k | 30.7 tok/s | — | **153.9 tok/s** |
| VRAM / host RSS | 57.4 GiB / ~8.9 GB | 88.9 GiB / ~70.5 GB | 89.0–90.1 GiB / ~70.5 GB |

With `pi_aliases`, the base, `-orch` and `-lane` names all answered and an unknown name got `404` with the
list of valid names; 8 concurrent requests (one 475k-token orchestrator prefill and 7 short lanes) all
completed in 19.3 s wall, the lanes slowed to ~8 tok/s while the long prefill lasted.

**Agentic evaluation** (`tools/gpu/eval`, `--thinking high`, 3 repeats, A40): Heretic Q8 and base Q8 tied at
**31/36 (86.1%)**; Heretic did better on `da_duplicates` (2/3 against 0/3: the failures summed every
completed row without deduplicating by `order_id`), the base on `da_hidden_corr` (3/3 against 2/3: the failed
run checked only monotonic correlations) and `code_implement_fn` (1/3 against 0/3: every failure was the
300 s timeout spent on the models' own brute-force checks, not a wrong final solution). With 3 repeats, a
one-run difference is not significant. The full reports were generated files and are no longer kept in the
repository.

**Kit corrections that came from the trials** (each with its test):

- Vast's search ignores `id=` (the offer is chosen locally), and in SSH mode `supervisord` does not start
  (the kit starts its own).
- An offer ID can change within a minute for the same machine: `up` falls back to the same machine's offer
  at no higher price; `vast-llm status` without an instance says there is no recorded instance.
- `nproc` reports the host's cores, while the container's quota (`/sys/fs/cgroup/cpu.max`) can be a small
  fraction: the build covers only the rented architecture, `-j` follows the quota, and the effective cores
  enter the offer estimate and ranking.
- Pi's scoped `/model` picker did not show the Vast models: installation adds `vast/*` to `enabledModels`.
- **Guard**: the key Vast puts in the container is valid only for its own instance; the instance list answers
  401, so `guard.py --status` reads the instance by ID (destruction at the deadline was verified live).
- **vLLM restart loop**: a server dying after supervisor's 10 s `startsecs` is restarted forever without
  becoming `FATAL`; `up` now stops at the second restart.
- **`swiftabl-nvfp4`**: the checkpoint keeps `lm_head` in FP8 compressed-tensors; on an A100 vLLM 0.32.0 tries
  the Humming kernels first, whose NVRTC JIT does not find `libnvrtc-builtins.so.13.0`. The profile passes
  `--linear-backend marlin`.
- **Driver**: with a CUDA 12.8 driver vLLM's torch (CUDA 13) dies with "driver too old": the vLLM profiles ask
  for `cuda_vers>=13.0`.
- **Setup**: `set -e` is ignored inside `( … ) || touch failed`, so a failed build wrote `build.done` and the
  server did not find `llama-server`. The outcome now comes from the exit code and `up` stops with the error.
- **llama.cpp without the web UI** and **FlashInfer on SM120** (`FLASHINFER_CUDA_ARCH_LIST=12.0a`), section 2.
- **Stalled download and lost instance** (section 7): one host downloaded 1.5 GB in an hour; the guard
  destroyed it at the deadline, but the kit went on polling the vanished instance for another hour.
- **Download cost** in the offers (`$ DL`, section 3) and a **warm-up** after start (one short request, so the
  first real one does not pay for cold caches; `VAST_LLM_WARMUP=0` skips it).
- **Qwen4 on vLLM**: QSA with `nvfp4` is refused on SM 12.0, so the KV cache is `fp8`; the BF16 Heretic
  checkpoint has no MTP tensors (0.0% acceptance, decode held at 104 tok/s, 210 s init), so speculative
  decoding was removed (178 tok/s, 21–26 s init); `--max-num-seqs 8` instead of 4 costs only ~84 MiB and
  raises 8-request throughput by ~41%. With `VLLM_USE_RUST_FRONTEND=1` the reasoning arrives in a `reasoning`
  field instead of `reasoning_content`; `vast-llm bench` and Pi handle both.
- `--cache-reuse 256` prints a harmless warning on Qwen4, because the hybrid DeltaNet context cannot shift the
  KV cache (llama.cpp disables the shift by itself; prefix reuse stays on).

Not tried: `huihui-fp8v2-*` (the pinned revision no longer exists: the repository was rewritten on 2
November 2026 into a single commit with different files; it needs a new catalog entry), smaller quantizations
(they need catalog entries first), the other multi-GPU profiles and the `…-1m` profiles other than the one
tried per runtime.

## 10. Results of the October trial (8× V100-SXM2 32 GB)

| Model | Configuration | Outcome |
|---|---|---|
| GLM-5.3-Flash UD-Q4_K_XL (unsloth) | 1 slot × 128k, split `8.5,5,5,5,5,5,5,8.5`, FA auto | ~23–25 tokens/s; prompts up to 127,944 tokens; VRAM ~199.5 GiB, minimum margin 2.36 GiB |
| Qwen3.8-27B Q8_0 | 4 slots × 128k, uniform split | 4 cold 126k contexts: 4/4 correct in 8 min 37 s; VRAM max 67.6 GiB |

Sampled GPU power: GLM up to 796 W, Qwen up to 1,419 W for the eight GPUs (GPUs only, not at the wall).
Observed cost: ~2.10 $/hour with 350 GB of disk.

## 11. Security

The server (`llama-server` or `vllm serve`) listens only on the instance's `127.0.0.1`: the only access is the SSH tunnel, with a key
dedicated to the kit and a separate `known_hosts` (new for every instance). The Vast API key stays in the
CLI's configuration; on the instance the guard uses the key Vast assigns to it and never logs it.
Do not paste keys into logs, profiles or the arguments after `--`.
