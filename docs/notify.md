# Root notifications (mux notify)

When a root session (a coordinator, or any root that never delegated) asks you a
question, the root notifier can send it to an [ntfy](https://docs.ntfy.sh/) topic,
so it reaches your phone or any other ntfy client. Delegated lanes never notify.
You answer in the session itself: open Rex (or Herdr) and look for the session the
notification names. Away from the desk, do it from the phone with the Rex mobile
app, or with an SSH client (for example Termius) on the machine running Herdr.
ntfy only notifies: answering from the notification is out of scope. Configure an
ntfy server and client that you control; any ntfy server works.

The notifier is `~/.local/lib/mux/mux_notify.py` (mux component,
source `mux/lib/mux_notify.py`); its commands are `mux notify ...`.

## Switch on and off

```sh
mux notify on --server https://ntfy.example.org --topic my-roots   # first time; later just: mux notify on
mux notify test      # one test message now, waiting for the server's answer
mux notify status    # on/off, server host, topic (masked), token found or not, last error (--json too)
mux notify off       # keeps the settings
```

It is off by default and per machine: nothing is sent until `mux notify on`
writes `enabled = true`. `on`, `off` and `test` refuse to run in a lane
(`LOOMATIC_LANE` or another variable lane start sets, a former lane's `DOTFILES_LANE*`, the lane's shims on
PATH or its pre-push hook keys, or a lane record naming the caller's pane); `status` works anywhere. `test` works while off, to try a new
server.

## Configuration

`${XDG_CONFIG_HOME:-~/.config}/mux/notify.toml`, machine-local (mode 600, never
committed), written by `mux notify on` and editable by hand:

| Key | Meaning |
|---|---|
| `enabled` | `true` forwards questions (the hooks read only this line before starting Python) |
| `server` | the ntfy server's URL; there is no default |
| `topic` | the topic (letters, digits, `-`, `_`); on a server without access control it is the only secret |
| `token_env` | the name of the variable holding the access token (default `NTFY_TOKEN`) |
| `priority` | ntfy priority 1-5 (default 4, shown at once on a phone) |

The token is never in this file. Export it in `~/.config/zsh/secrets.zsh`
(`export NTFY_TOKEN='tk_...'`; the name is in `secrets.zsh.example` as optional).
The notifier reads the variable from its environment, else the literal value of
that `export` line (nothing is evaluated), and sends it only as
`Authorization: Bearer`. `on` warns when a plain `http://` server is not on the
loopback.

## What is sent

Title: the harness, the project and the kind (`Claude Code root in loomatic asks`,
`... needs your permission`, `... is waiting for you`). Body: where it runs (the Rex
session and window label and the host, e.g. `Rex loomatic / main on mac`), then the
question and its option labels, at most 1200 characters. Nothing else: no option
descriptions or previews, tool output, file contents, paths beyond the project's
name, or environment.

| Harness | Hook (installed by the harness's own component) | Sent when |
|---|---|---|
| Claude Code | `~/.claude/settings.json`: PreToolUse on `AskUserQuestion`, Notification on `permission_prompt` | a question; a permission prompt |
| Codex | `~/.codex/config.toml`: `notify` (turn end) | the turn's last message ends on a question (`?`) |
| Pi | `loomatic-core` package: `root-notify.ts` on `ask_user_question` | a question |
| Antigravity | `~/.gemini/config/hooks.json`: group `loomatic-root-notify`, PreToolUse on `ask_question` (always answers the neutral `ask`) | a question |

Every hook returns at once in a lane, without the notifier installed, or while
off (a shell test and one `grep`, no Python). Otherwise it hands the message to
a detached sender and returns: the harness never waits on the network. The sender
posts once with a 5 s timeout; a failure is written to
`${XDG_STATE_HOME:-~/.local/state}/mux-notify/errors.log` once per distinct error
(until a send succeeds) and never shown in the session. A `notify` set in
`~/.codex/config.local.toml` replaces Codex's. The hooks start the notifier on
the interpreter the bootstrap records for every managed hook
(`~/.local/lib/loomatic/python3`), never the first `python3` on `PATH` (macOS's
`/usr/bin/python3` is 3.9, without the `tomllib` the notifier needs). Without a
usable one nothing is sent and nothing is logged: rerun the bootstrap install to
record it.

## No fallback for prompts without a hook

Only the hooks above send. A prompt no hook covers reaches you through the
multiplexer's own notifications (Rex's Program Activity, Herdr's in-app toasts),
not through ntfy. The Rex fallback that once sent a generic "is waiting for you"
for such a prompt ran in the retired Rex lane guard and is gone with it
([lane guard on Rex](mux.md#lane-guard-on-rex)); a `fallback_s` key left in an
older `notify.toml` is ignored and dropped on the next save.

## Privacy

The question text leaves the machine for the server you configured, and through
it any client subscribed to the topic. Use your own server with access control and
a token; on a public server, treat the topic as a password. The notifier sends
nothing else, stores no message, and `mux notify status` and the machine report
(`check_machines.py`: `notify on (host)` or `notify off`) show the server's host
only.

## Checks

`scripts/test_mux_notify.py` (the command, each harness's hook as installed, lanes
silent, the detached sender, errors once, text bound),
and `scripts/test_pi_root_notify.mjs` (Pi's bridge), both against a fake ntfy
server on 127.0.0.1 with a temporary home.
