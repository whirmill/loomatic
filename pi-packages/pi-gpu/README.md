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
runner in `pi-gpu-common`): the former entries and directories are removed by hand (docs/cleanup.md), and a kit that
was active is enabled again through its component, which adds its extension to this filter.

`test/` holds the Python-driven tests (installer and kit planners in `tools/gpu`: `"loomatic": {"uses": [...]}` in
`package.json`); the Pi SDK probes `check_colab_llm.mjs` and `check_vast_llm.mjs` stay with the installer checks.
