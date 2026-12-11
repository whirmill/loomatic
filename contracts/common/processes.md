## Processes

Rex or Herdr owns terminals and notifications; no nested tmux. Keep
user focus: owned panes get explicit IDs, no focus; never attach to, type into
or close a terminal you do not own, the user's included. Persistent services
use `mux-service` (`--help`; `herdr-service` on Herdr); report any left running
with its stop command. In Rex/Herdr run long waits/checks (CI watches,
`forge-task finish`, full suites, heavy builds) via
`mux-job run`, then `job_wait` (Pi), `mux-job wait` (Codex) or
background `mux-job wait --foreground`. Databases (Redis/Valkey, PostgreSQL, MinIO...) run only
in Docker on 127.0.0.1 via `docker exec`, removed unless kept. Never kill
shared sessions or processes by name, nor stop or restart Herdr or Rex. CI:
point-in-time reads or one bounded watch per item (beside a lane wait), never a
watch plus polling of the same thing.
