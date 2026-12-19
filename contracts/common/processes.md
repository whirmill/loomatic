## Processes

Rex or Herdr, one per machine, owns terminals and notifications; no nested tmux. Owned
panes get explicit IDs and never take focus; never attach to, type into
or close a terminal you do not own, the user's included. Persistent services
use `loomux-service`; report any left running
with its stop command. In Rex/Herdr run long waits/checks (CI watches,
`forge-task finish`, full suites, heavy builds) via `loomux-job run`.
Databases run only in Docker on 127.0.0.1 via `docker exec`, removed unless kept. Never kill
shared sessions or processes by name, nor stop or restart Herdr or Rex. Wait
on a `loomux-job` or a lane (`lane send`/`wait`)
