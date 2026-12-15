# Pi Colab

Local, opt-in Pi package. `/colab` and `/candor` retain the local CLI behavior and `~/.config/colab-llm`, `~/.local/state/colab-llm`, and `~/.local/bin/colab-llm` paths. Package import never logs in or allocates a GPU. Long operations run as the mux-job `colab-<session>` (pi-gpu's `gpu-job.ts`: a Rex window or Herdr tab that survives Pi; with no mux backend chosen they refuse and name `mux backend set rex|herdr`), with an allowlist of Pi's environment, never its other secrets (docs/pi-harness.md, GPU kit jobs). A recorded local job may be reattached on session start. Paid operations and status retain their confirmations. No model-callable tools.

The portable Pi baseline lists the `pi-gpu` package with `extensions: []`. Enable this extension alone by installing the optional `colab-llm` component, or by adding `colab/index.ts` to the `extensions` filter of the `./packages/pi-gpu` entry after local setup. Do not enable alongside a legacy `extensions/colab.ts`.
