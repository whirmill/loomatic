# Pi Vast

Local, opt-in Pi package. `/vast` drives the `vast-llm` launcher (`~/.local/bin/vast-llm`, kit in `~/.local/share/vast-llm`, state in `~/.local/state/vast-llm`). Package import never calls Vast or rents anything. A recorded local job may be reattached on session start; it reports its outcome and never changes the model (only a successful `/vast up` in this session switches to the started model). Renting (`up`), extending and destroying ask for confirmation. `/vast offers [profile] [--fast]` lists offers (`--fast` ranks them by time to ready); `/vast bench [file...]` runs the read-only `vast-llm bench` as a job and shows its summary when it ends. No model-callable tools.

The portable Pi baseline lists this package with `extensions: []`. Enable it by installing the optional `vast-llm` component (see docs/vast-llm.md).
