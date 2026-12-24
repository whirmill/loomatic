## Processes

Rex or Herdr, one per machine, owns terminals and notifications; no nested tmux. Owned panes get
explicit IDs, never focus; never attach to, type into or close a terminal you do not own, the
user's included. Persistent services use `loomux-service`; report ones left running and how to
stop them. In Rex/Herdr launch long checks (CI watches, `forge-task finish`, full suites, heavy
builds) with `loomux-job run`, servers and watchers with `loomux-service start`; harness
background mode only waits. Databases: only Docker on 127.0.0.1 via `docker exec`, removed
unless kept. Never kill shared sessions or processes by name, or stop/restart Herdr or Rex. Wait
on a `loomux-job` or a lane (`lane send`/`wait`/`watch`)
