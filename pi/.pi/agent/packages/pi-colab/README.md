# Pi Colab

Local, opt-in Pi package. `/colab` and `/candor` retain the local CLI behavior and `~/.config/colab-qwen`, `~/.local/state/colab-qwen`, and `~/.local/bin/colab-llm` paths. Package import never logs in or allocates a GPU. A recorded local job may be reattached on session start. Paid operations and status retain their confirmations. No model-callable tools.

The portable Pi baseline lists this package with `extensions: []`. Enable it explicitly by installing the optional `colab-qwen` component or changing this package entry to `"./packages/pi-colab"` after local setup. Do not enable alongside a legacy `extensions/colab.ts`.
