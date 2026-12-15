# Colab: provenance and maintenance

The kit was named colab-qwen until 2026-12 (component, directories and jobs); it is colab-llm now.

A selective import of a local, first-party kit by the repository's author: it is
first-party code under the repository's licence, with no third-party notice.
The source was not a Git repository and carried no release identifier: these
SHA-256 identify the snapshot examined (not a verified origin). The original
installer was not run, and no state was imported from the machine.

| Original file examined | Original SHA-256 |
|---|---|
| `README.md` | `dc31ffbb1e6598d66f6e19ca74b7d61fba5eeb3ffdd88ea7c0d38e03c180ddeb` |
| `colab-llm` | `2d5b6b61dc7f362beff87531bbcbc633e3058dbf6d34e235e387cfe32d1cd4bc` |
| `profiles.json` | `772b5c7a79f7dec01040af5a4c9e77245ace276cfc51742fe710d24ace99b62d` |
| `ssh_config` | `482063a4893b410e912854452f259a63ef87a069a8f3400516006fdcdfe94a7b` |
| `system-append.md` | `2cac917b643c9ba731cdb9b56956b82518727605b98d10258cad78df5a4fa61f` |
| `lib/profiles.py` | `42e3851d73bed78bfbd5c368e5ed07fd2d9a82ba0ea7ce044230a8ebcadcb627` |
| `lib/proxy.sh` | `98d82bd2b26bfce7796197bb479102de3db24d06f40f899794f4949015232198` |
| `lib/hfsize.py` | `e1e3606939164a2518af86e5d031637b3536d8759437de53418ab3fecf766294` |
| `pi/colab.ts` | `b456902143488825506b9982ca57371b0c184c30a38fd6a51fc68bc2eb9cd85a` |
| `remote/setup.sh` | `8f9a5742a6050cf8501a1e3aac106530c307aab010e0d55b2554c88aee1ff0c8` |
| `remote/serve.sh` | `d3532008072fa32d7f1ddb4cc08ea0e85ed3cd3ad9805a3cb688f5d581dae6a2` |
| `remote/probe.sh` | `8467337f1d2c909bf4276da60b73e5959fb728e0272889a7b582e08888a49bac` |
| `remote/cache.sh` | `a21f89728bee8a233662036190f1a69053426c3838f113ff71a0938624b15279` |

## What is included or adapted

- The launcher, profiles, prompt, Hugging Face size helper, proxy and the four
  remote scripts the start/load/stop path needs; the remote scripts stay Linux/Colab.
- `lib/profiles.py` is replaced by `lib/colab_profiles.py`, shared with the
  bootstrap: validation, private atomic writes and an additive Pi merge.
- The installer is replaced by the opt-in component in the existing Python
  bootstrap: allowlist, real files, hash receipts and rollback; personal seeds are
  never overwritten.
- The extension is rewritten to use separate paths and tmux jobs, with no Colab
  call or login at startup and no automatic allocation when a model is chosen.
  Paid operations ask for confirmation; stop does not depend on the cache.
- Error traps never print arguments; the key is created only by `init-key`; the
  proxy guards against the CLI's auto-create behaviour; SSH is isolated.
- Support and documentation cover macOS and Linux only.

## What is excluded

The old `install.sh` is neither shipped nor run. Not imported: `cache/`
(A100/T4), binary archives, keys, tokens, logs, sockets, sessions, models, the
friend kit, benchmarks/bake-offs and Tailscale sharing; the integration does not
need them. There are no symlinks or operational dependencies on the original
location. The kit had no licence of its own: being the repository author's, it
follows the repository's licence.

## Dependencies and reproducibility limits

- Pi, Node and uv: versions maintained by the repository, not duplicated here.
- CLI `google-colab-cli==0.7.5`, a manual isolated install with uv/Python 3.13.
  API and flags compared with the upstream tag v0.7.5, commit
  `006ff96ac2d0e4dcfb702467a76493d687929be8` of
  <https://github.com/googlecolab/google-colab-cli> (the PyPI metadata also
  declares Python >=3.12). At import time no login and no real session were run
  (a later live A100 run is recorded in docs/colab-llm.md, section 4).
- vLLM 0.32.0 on the VM, as in the kit; no vLLM on the local computer.
- The CLI and vLLM have top-level pins, not locks of their transitive dependencies.
  The Colab image is not immutable, and the Hugging Face weights are pinned only by
  the revision a shipped profile's catalog model names (tools/gpu/catalog/catalog.json;
  no per-file SHA-256 check on the VM): a checkout reproduces the installed files but
  not a bit-for-bit GPU environment.

To update, review the sources and pins explicitly and rerun the tests; never fetch
or run a new copy of the kit automatically.
Full runbook: [docs/colab-llm.md](../docs/colab-llm.md).
