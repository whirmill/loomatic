# Pi GPU kits

Local, opt-in Pi package with the three GPU kits' extensions, each with its own README: `/colab`
([colab/](colab/README.md), the `colab-llm` component), `/vast` ([vast/](vast/README.md), `vast-llm`) and `/azure`
([azure/](azure/README.md), `azure-llm`), and `gpu-job.ts`, the mux-job runner they share (not an extension; each kit
imports it by relative path).

The portable Pi baseline lists the package inactive, `{"source": "./packages/pi-gpu", "extensions": []}`. Installing a
kit's component enables that kit's extension alone by adding its path (`colab/index.ts`, `vast/index.ts`,
`azure/index.ts`) to the entry's `extensions` filter, so a home with one kit loads only its command; a Pi sync keeps
the filter as it is. Every kit's component installs the whole package.

Until #174 each kit was its own package (`./packages/pi-colab`, `./packages/pi-vast`, `./packages/pi-azure`, with the
runner in `pi-gpu-common`): a sync maps an exact former entry to this filter (an active kit stays active) and drops
it; the former directories are inert and listed for manual removal in docs/bootstrap.md (Legacy cleanup).

`test/` holds the Python-driven tests (installer and kit planners in `tools/gpu`: `"loomatic": {"uses": [...]}` in
`package.json`); the Pi SDK probes `check_colab_llm.mjs` and `check_vast_llm.mjs` stay with the installer checks.
