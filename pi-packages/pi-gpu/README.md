# Pi GPU kits

Local, opt-in Pi package: one command, `/gpu <provider> <command>`, over the GPU kits installed on this machine,
`colab` (the `colab-llm` component, docs/colab-llm.md), `vast` (`vast-llm`, docs/vast-llm.md) and `azure`
(`azure-llm`, docs/azure-llm.md), and `gpu-job.ts`, its loomux-job runner (not an extension; `index.ts` imports it by
relative path). Package import never logs in, calls a provider or rents anything. No model-callable tools.

The provider logic is the kits' provider interface, `loomgpu provider` (`tools/gpu/cmd/loomgpu`, #334, which every kit
component builds into `~/.local/bin`; no TypeScript port; for one release the extension runs the former
`~/.local/bin/gpu-provider` where `loomgpu` is not there): `describe` lists the installed providers, so a home with
one kit offers exactly its provider; `plan`
turns `/gpu <provider> <args>` into one action, which `index.ts` runs: a confirmation, a loomux-job, a launcher call or
the job's log. The billing guards hold for every provider: provisioning and extending (Colab `start`/`up`/`load`, Vast
and Azure `up` and `extend`) ask for confirmation, a deadline is required and capped (Vast 72 h, Azure 23 h: Azure's
daily auto-shutdown backstop would wrap beyond), and destroying asks too (Vast `down` destroys the instance and its
disk, Azure `down` deletes the resource group and runs as a job); Colab `stop`, which only ends spending, and `idle`
need none. Colab's `status` asks before it queries Colab (the CLI may ask for a Google login).

Long operations run as the provider's loomux-job (`colab-<session>`, `vast-llm`, `azure-llm`: a Rex window or Herdr tab
that survives Pi; with no loomux backend chosen they refuse and name `loomux backend set rex|herdr`), with an allowlist of
Pi's environment, never its other secrets (docs/pi-harness.md, GPU kit jobs). A recorded local job is reattached on
session start; it reports its outcome and never changes the model (only a successful start in this session switches to
the started model). `/gpu vast offers [profile] [--fast]`, `/gpu azure offers|quota [profile]` and
`/gpu <vast|azure> bench [file...]` are read-only (the bench runs as a job and shows its summary when it ends). With the
Colab kit, `/candor [show | edit | on | off]` manages the prompt appended while a `colab` model is active.

The portable Pi baseline lists the package inactive, `{"source": "./packages/pi-gpu", "extensions": []}`. Installing a
kit's component installs the whole package and enables its one extension by adding `index.ts` to that entry's
`extensions` filter; a Pi sync keeps the filter as it is. Until #227 each kit had its own extension (`colab/index.ts`,
`vast/index.ts`, `azure/index.ts`, with `/colab`, `/vast` and `/azure`): a kit's sync drops those paths from the filter
and removes their unmodified installed files.

`test/` holds the runner's Python-driven test (the job's shell on a pipe; under loomux-job's runner it is
tools/loomux/internal/job's Go test: `"loomatic": {"uses":
[...]}` in `package.json`); the one-kit-home checks are Go, with the kits' (`go test ./tools/gpu/internal/kits -run
TestOneKit`), and the Pi SDK probe `check_gpu_kits.mjs` stays with the installer checks.
