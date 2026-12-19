# LLM catalog

`catalog.json` defines each model checkpoint once for the three GPU kits, `colab-llm`, `vast-llm` and
`azure-llm` (which serves the vast-llm profiles): Hugging
Face repo, pinned revision, files with size and SHA-256, the entry file and the Pi metadata. Profiles in
`providers/colab/profiles.json` and `providers/vast/profiles.json` (in `tools/gpu`) reference a model by its key (`"model": "<key>"`);
the kit adds what is specific to it (GPU, runtime, server flags, Pi name or suffix).

Each opt-in bootstrap component installs a copy in its kit, which its Go profiles command reads (the generic layer):
`~/.local/share/colab-llm/catalog.json`, `~/.local/share/vast-llm/catalog.json` and
`~/.local/share/azure-llm/catalog.json`. `LLM_CATALOG` points every kit at another file. Colab profiles written with `repo` and `pi` in full keep working.

Adding a model: list its files at a pinned revision with

```bash
loomgpu profiles vast hf-files ORG/REPO <40-hex revision> [GLOB...]   # or: go run ./tools/gpu/cmd/loomgpu profiles vast hf-files ...
```

(Hub SHA-256 for LFS files; small files are downloaded and hashed), add the entry here with its `pi` block,
then a profile in the kit that serves it. `go test ./tools/gpu/internal/kits` (the Vast, Colab and Azure suites)
validates the result; every catalog model must be used by at least one profile.
