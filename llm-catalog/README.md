# LLM catalog

`catalog.json` defines each model checkpoint once for the three GPU kits, `colab-qwen`, `vast-llm` and
`azure-llm` (which serves the vast-llm profiles): Hugging
Face repo, pinned revision, files with size and SHA-256, the entry file and the Pi metadata. Profiles in
`colab-qwen/profiles.json` and `vast-llm/profiles.json` reference a model by its key (`"model": "<key>"`);
the kit adds what is specific to it (GPU, runtime, server flags, Pi name or suffix).

Each opt-in bootstrap component installs a copy next to the shared loader (`colab-qwen/lib/colab_profiles.py`):
`~/.local/share/colab-qwen/catalog.json`, `~/.local/share/vast-llm/catalog.json` and
`~/.local/share/azure-llm/catalog.json`. `LLM_CATALOG` points every kit at another file. Colab profiles written with `repo` and `pi` in full keep working.

Adding a model: list its files at a pinned revision with

```bash
python3 -I vast-llm/lib/vast_profiles.py hf-files ORG/REPO <40-hex revision> [GLOB...]
```

(Hub SHA-256 for LFS files; small files are downloaded and hashed), add the entry here with its `pi` block,
then a profile in the kit that serves it. `scripts/test_vast_llm.py`, `scripts/test_colab_qwen.py` and
`scripts/test_azure_llm.py` validate the result; every catalog model must be used by at least one profile.
