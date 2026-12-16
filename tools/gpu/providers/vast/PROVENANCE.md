# vast-llm: provenance and maintenance

Derived from a Vast.ai trial on 11 October 2026 (one 8× Tesla V100-SXM2 32 GiB instance),
run with Codex in a local working folder. The source is not a Git repository: these SHA-256
identify the files examined, not a verified origin. Nothing was rented for this import and no
machine state was copied.

| Original file examined (`outputs/`) | SHA-256 |
|---|---|
| `runbook-vast-v100-llm.md` | `9da3c0f1c8ae0d4e96abaa12d66af3e3e857e43ac32ac258601a0b008f5e14b1` |
| `prova-glm-vast.md` | `7f2739bf3078322f0c1aac7c1f6ac452def5227b5a98711324cdf790796cc8f9` |
| `benchmark-qwen-vast.md` | `5a8a6f8da18aea47751dbf8d4c6c5552d007eb0ee6489b2b0f6a2dc3c1b29022` |
| `chiusura-prova-vast.md` | `ce8c4b7e4343dd6bedd6433b97db5f35b5ec52a75c95b9c4e4435f282c4671f8` |
| `vast-v100-esperimento.zip` (full package) | `420ad8393024b4b0851fbc619a5e3643536f79bbe59218c9eb5f3f1953badfc7` |
| `vast-v100-runbook/build-runtime.sh` | `0038bfe90378f5892ecf20a0e5e9e84515efb7ac584464f9eab22c2511248034` |
| `vast-v100-runbook/download-glm.sh` | `e8e65a1d3e6e1c412e842fbc0a2440455a6eb7e74ea2fc9c4f9fe7c01ead7a1f` |
| `vast-v100-runbook/start-glm-server.sh` | `a379e1dae66d4520f57de0139f1cda3be9d56a8ea1e6830a3c1726cf7c7f82b9` |
| `vast-v100-runbook/start-qwen-server.sh` | `5e083863919a8a8d7ab527bab82c5c3c3193b0d66ccbd46241caf365cd1d61d6` |
| `vast-v100-runbook/connect-pi.sh` | `9fa7dbc33a33da55eaab04e58b51ed83fe1a9f51eb2ea46d7b69622495031a3a` |
| `vast-v100-runbook/destroy-at-deadline.py` | `678bac3e75f06df955580dc7b800e9e4528651960a03dadb39043ce03748f0de` |
| `vast-v100-runbook/glm-model-manifest.json` | `9f34f7ccd0c0108b3e3b62709dc5379d3a387c6912e4d510dd83071876727bed` |
| `vast-v100-runbook/hardware-runtime-manifest.json` | `e57e6dc3ec5b5b90b28108ad47d27778b13fdaa3e5e5357a9a335164e2a82755` |
| `vast-v100-runbook/gpu-topology.txt` | `bbe5e7ea1cb31e8d4bd66f8cea397306bc167e5fe442e45ce3efc32a04b72fa1` |

The original package's `SHA256SUMS` was verified again before the import.

## What is included or adapted

- `build-runtime.sh` → `remote/setup.sh`: the same static CUDA build of `llama-server`, but the commit
  and CUDA architecture come from the profile, and build and download run in parallel with idempotent markers.
- `download-glm.sh` + `glm-model-manifest.json` → `remote/fetch.py` + the shared `tools/gpu/catalog/catalog.json`:
  the same per-file size and SHA-256 check, on a pinned revision, hashing in parallel.
- `start-glm-server.sh` → `remote/serve.sh` + the profiles' `server_args`: the same flags (layer split,
  batch 512, Flash Attention auto, `--jinja`, reasoning `deepseek`/low), bound to loopback only.
- `destroy-at-deadline.py` → `remote/guard.py` + `remote/arm-guard.sh`: destroys the exact ID at the
  deadline, falls back to stop and says the disk stays billable; standard library only, deadline read
  from a file (for `vast-llm extend`), key never printed.
- `connect-pi.sh` → `vast-llm tunnel` and `vast-llm pi-sync`: a loopback `-L` tunnel, and the Pi
  provider added without touching the others (merge shared with colab-llm).
- `/gpu vast` in Pi (`pi-packages/pi-gpu`, formerly `/vast` in its own extension) and the opt-in `vast-llm` bootstrap component follow
  the colab-llm pattern; they did not exist in the trial.
- Renting, manual from the console in the trial, is automated with the official CLI
  `vastai==1.8.3` (isolated with `uvx`), always with an explicit offer ID, deadline and confirmation.

## What changes from the trial

- Model: `huihui-ai/Huihui-GLM-5.3-Flash-abliterated-GGUF` (UD-Q4_K_XL, layers 15–35 abliterated)
  instead of `unsloth/GLM-5.3-Flash-GGUF`. Shard 1 (metadata only) has the same SHA-256
  (`b59c0300…`) loaded in the trial; shards 2–6 differ by the abliterated weights.
- Default runtime: official llama.cpp `v0.7.0` (commit `620d2225…`, 15 October 2026), which
  supports `glm5-next` and `deepseek4` and still builds for Volta with CUDA 12. The trial's unsloth
  fork (`bec21644…`) stays selectable: `VAST_LLM_RUNTIME=unsloth-glm5next-compat`.
- Hardware: profiles chosen on Vast offer prices of late October 2026 (4× RTX 6000D, 8× 4090 48 GB,
  4× A100 80 GB for GLM; 8× 3090 and 2× RTX PRO 6000 for DeepSeek; one GPU for the Qwen models) instead of the V100s.
- vLLM runtime `0.32.0` for the Qwen safetensors (NVFP4, AWQ, FP8, BF16): the version, the uv install and
  the arguments (`qwen3`, `qwen3_coder`, MTP) come from the colab-llm kit, not from the trial. The trial's
  Qwen preset (unsloth Q8_0, 4 slots) is replaced by the downloaded abliterated Q8 GGUFs.

## What is excluded

The temporary SSH key, API key, `known_hosts`, the old instance's hosts and ports, Pi sessions and
receipts, the benchmark's unpublished source, raw JSONL data, historical reports,
`benchmark-pi.py` and `read-subagent.template.ts` (they depend on the
`pi-subagent` package, retired here: delegation is root-only through Rex or Herdr),
`benchmark-context.py` and `resource-history.py` (not needed to start and use the models;
recoverable from the zip package above).

## Reproducibility limits

The image `vastai/base-image:cuda-12.8.1-cudnn-devel-ubuntu22.04` is pinned by tag, not by digest.
The llama.cpp commit and the model revision are immutable; the rebuilt binary can differ
byte for byte. At import time the A100 profiles and the combination of llama.cpp `v0.7.0` with this GGUF
had not been tried on real hardware; later hardware trials are summarised in
[docs/vast-llm.md](../docs/vast-llm.md), section 9.
Runbook: [docs/vast-llm.md](../docs/vast-llm.md).
