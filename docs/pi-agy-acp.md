# Antigravity through Pi: pi-agy-acp

`pi-agy-acp` (#648, `pi-packages/pi-agy-acp`) lets Pi drive Antigravity through agy's Agent Client Protocol server,
`agy acp --stdio`: a Pi session or lane on `--model agy-acp/<agy model id>` runs agy's agent loop, tools and login
with Pi as the front end. `--kind agy` stays supported beside it (owner, 2027-01-01: an adopter may prefer Antigravity's
own CLI).

It is Loomatic's first-party ACP client, which the owner decided is no API bridge
([principle 3](principles.md#3-root-sessions-only-rex-and-herdr-are-peers), 2026-12-31): the unmodified `agy` binary
runs as a child process on stdio, on its own login; Pi sends the turn's prompt and shows what agy streams back. No
model is proxied, no token or credential is read, no port is opened. A model proxy (Pi's tools offered to agy's model)
stays banned.

## Install

The Pi component installs the package into `${PI_CODING_AGENT_DIR:-~/.pi/agent}/packages/pi-agy-acp` and lists it in
the Pi baseline's `packages`, enabled: it registers the provider and starts nothing until an `agy-acp` model takes a
turn. It needs the antigravity component's pinned `agy` and the mux component's `loomux` (the lane guard). It registers
the models a start names (`--model agy-acp/<id>`, or `--provider agy-acp --model <id>`) and those of
`PI_AGY_ACP_MODELS` (comma-separated), so `/model` offers only those; the ID is one `agy models` lists, its effort
included (`gemini-4-neon-high`), and these models take no Pi thinking level. A Pi session resumed by hand without
`--model` (`pi --continue`, `--resume`, `--session`) registers none, so Pi cannot restore its `agy-acp` model and falls
back to its default: pass `--model agy-acp/<id>` (or set `PI_AGY_ACP_MODELS`). `lane start --resume` always passes the
route's `--model`.

## The login

There is one login, agy's own Google sign-in, and it belongs to the user: Loomatic never signs in, reads or copies it.
`agy acp` runs on a private `--gemini-dir` (below), not on `~/.gemini`, but agy keeps its credential outside that
directory: on macOS in the system keychain, on Linux without a reachable keyring in
`~/.config/antigravity/plugin-secrets.json` ([Antigravity](antigravity.md#linux-sign-in-for-headless-use)). A probe on
macOS (2026-12-30, the harness study for #648) found the keychain login held under a private dir; on Linux it is
expected to hold the same way (not yet exercised by a real lane: see the open points below). So a machine where `agy models` works needs no new login.

If a turn fails with `Authentication required: agy is not signed in for pi-agy-acp's private dir`, the user signs in
once on that machine, in a terminal (`<dir>` is the private dir the message names):

```sh
agy acp --gemini-dir <dir> --login                               # macOS, or a Linux desktop session
env -u DBUS_SESSION_BUS_ADDRESS agy acp --gemini-dir <dir> --login # Linux over SSH: agy's file store
```

## How a turn runs

- One `agy acp --stdio --gemini-dir <dir> --include-default-customizations=false` per Pi process, in its own process
  group, started on the first turn in Pi's working directory with Pi's environment (a lane's `LOOMATIC_LANE` included),
  no MCP server, and client capabilities without file system or terminal (agy uses its own tools). The package owns that
  process group from the spawn on, an agy still initializing included: ending it sends SIGTERM to the whole group and
  SIGKILL after 3 s to whatever is left, even when agy itself exited first and a command of its own ignored SIGTERM.
  Every group being ended stays owned until it is gone, an agy that exited by itself included: the turn it ended, and a
  session ending (`session_shutdown`), wait for that; Pi's own exit kills every such group at once.
- Each Pi turn is one `session/prompt`. agy's text and thinking stream into Pi; each agy step shows as
  a tool card ([below](#agys-steps)): display only, nothing runs twice and no tool call reaches Pi.
- The agy session ID is the assistant message's `responseId` (`agy-acp:<id>`), saved in Pi's session file, once the
  turn's prompt has reached agy; a turn that fails before that names it `agy-acp-pending:<id>`, so the next turn
  resumes that session and still sends everything agy has not received (the failed turn's messages included). A later
  turn goes on in the same session; a restarted Pi, or a resumed Pi session (`lane start --resume` included), resumes
  it with `session/resume` in a new `agy acp`. The first turn, or a conversation begun on another model, opens
  `session/new` with part of Pi's system prompt appended to agy's ([below](#what-agy-gets-of-pis-system-prompt)) and the
  earlier transcript as text. A switch to another model and back sends what agy
  has not seen (the other model's answers, its tool calls and their results, in order, as text: already run, never run
  again) before the new user message, into the resumed session. If agy no longer has the session (not found, or no
  resume at all), a new session starts with the transcript as text, and the turn says so; any other resume error fails
  the turn, and the next turn tries the resume again.
- The model is set with `session/set_model` (or the `model` session config option when agy has no such method).
- Cancelling (Esc in Pi, `lane` interrupting a turn) sends `session/cancel`; when the turn has not ended 10 s later,
  the process group is ended (the turn ends once it is gone) and the next turn resumes the session in a new one. A turn
  with no update from agy for `PI_AGY_ACP_STALL_S` seconds (default 1800) is cancelled the same way and fails. The
  turn's setup (agy's start and `initialize`, `session/new` or `session/resume`, the model) is under the same cancel
  and limit: a cancel, a setup agy does not answer within the limit, or a failed setup ends agy before the turn ends
  (an `initialize` refused for the login names the sign-in below).
- agy's own error is the turn's error message (its quota message too), so lane's quota detector reads it (below). agy
  reports a model request that failed after its own retries as text, a last line `⚠ <STATUS> (code <n>): <message>`,
  and ends the turn normally (`end_turn`): a turn that ends with such a line fails with it, never counts as done. Only
  agy's exact forms count: a Google API status with its HTTP code, or the whole quota banner (`⚠ Individual quota
  reached. Please upgrade your subscription to increase your limits. Resets in 5h34m51s.`), on a line of its own with
  a line end before and after it and no later text, step or thought. Known limit: ACP gives no other sign of the
  failure, so an answer that ends by quoting such a line exactly, its line end included, fails too; and an error agy
  words in another way still counts as an answer. In a lane, pi-loomatic-core then writes the
  [failure record](orchestration.md#more-openai-subscriptions-on-pi-644) with agy's status as its code:
  `RESOURCE_EXHAUSTED` is a throttle, so it sets no quota marker and holds no route.
- Pi's own compaction is cancelled while an `agy-acp` model is active (agy compacts its own conversation), and Pi's
  idle cache warming is never sent.
- Permission requests agy still makes (the lane guard's `ask` and agy's own prompts): in a delegated lane the first
  allow option, as `--kind agy` lanes run with `--dangerously-skip-permissions` (the guards below judged first);
  outside a lane the user picks in Pi; with no UI (print or RPC mode), the first reject option.

## agy's steps

agy runs its own tools, so Pi gets no tool call: each step is one text block of the assistant message, where agy began
it (#704, `pi-packages/pi-agy-acp/steps.ts`), its result added there when the step ends, whatever came meanwhile:

````text
› execute: ls /nonexistent-x
```text
ls: /nonexistent-x: No such file or directory
```
› failed (exit code 1): execute: ls /nonexistent-x
````

pi-render draws such a block as its tool rows (`⏺ Bash(ls /nonexistent-x)`, output or diff, failure in red) through Pi's
display-only Markdown transformer (`pi-packages/pi-render/src/agy-steps.ts`; the two files change together). The
message, the session file and a handoff to another model keep the text, so a resumed session draws the same cards, and
print mode, an HTML export or a Pi without pi-render shows the text. `lane read` reads the pane, so it sees the cards.

What agy sends (1.6.1, recorded 2027-01-01) and what is kept:

| ACP field | Shown |
|---|---|
| `kind`, `title` | the first line; for `read`, `edit` and `delete` the path (`rawInput.Path`, else `locations`), relative inside the working directory |
| `content` text, else `rawOutput` | the output without agy's `Command exited with code ...` frame, 20 lines of at most 300 characters (a failed step's last 20); a read only its line count |
| `content` diff (`oldText`, `newText`) | Pi's own line diff, at most 60 lines; files over 512 K characters together are not compared |
| `status` `failed`, or `rawOutput.exit_code` not 0 | the failed line: agy reports a command that ran and failed as `completed` |

Limits: a card cannot expand (Pi gives a transformer neither the expand toggle nor a redraw, so `ctrl+o` does nothing on
it and its code has no syntax colours); a card hides output beyond 4 lines, and the session file what is cut above. An
answer block that is exactly one step in this form is drawn as a card even if the model wrote it as prose.

Rejected: a tool call in the stream (Pi's agent loop runs every one it gets); custom entries or messages with a renderer
(Pi puts them before the whole streaming message, or after the turn, so never between agy's texts).

## What agy gets of Pi's system prompt

Pi keeps its system prompt as named sections. The package appends to agy's own prompt
(`_meta.antigravity.systemPrompt.append`, at `session/new` and `session/resume` alike) only those agy can use, verbatim
and in Pi's order: `project_context` (the Pi contract and the repository's context files), `skills`, `model`, `cwd`
and `engram_memory` (an extension's section comes after Pi's own; owner decision, 2027-01-01, #648). Pi's own `preamble`, `tools`, `rules` and `docs` are never sent:
they describe Pi's tools and Pi's documentation, which agy does not have. This only leaves text out: nothing is added or
reworded, and the client still names itself `pi-agy-acp`.

Every other section is left out too, a new one of Pi's or an extension's included, until it is added to
`PROMPT_SECTIONS` (`provider.ts`). That covers `addendum` (Pi's `--append-system-prompt` and `APPEND_SYSTEM.md`) and
text outside the sections; a prompt an extension forces as one text has no sections, so nothing of it is appended.
Loomatic uses neither.

## The private dir and its guards

`PI_AGY_ACP_GEMINI_DIR`, else `${XDG_STATE_HOME:-~/.local/state}/pi-agy-acp/gemini` (mode 0700; agy keeps this
integration's conversations there, apart from `~/.gemini`'s). With `--include-default-customizations=false` it gets no
`~/.gemini` contract, skills or hooks. Before each start the package merges, keeping every other key and group:

| File | Contents |
|---|---|
| `antigravity-cli/settings.json` | `useG1Credits: false`: no Google AI credits ([principle 4](principles.md#4-your-subscriptions-no-surprise-bills-no-silent-fallback)) |
| `config/hooks.json` | `loomatic-root-only`: PreToolUse on agy's native subagents, swarm and workflows, always denied (the antigravity component's matcher and answer, [root-only](antigravity.md#root-only)); `loomatic-lane-guard`: PreToolUse on `run_command`, in a delegated lane a command naming git or holding an `&` goes to `~/.local/bin/loomux --as=bg-guard agy` ([the lane guard](loomux.md#the-lane-guard)), denied when that binary is missing or gives no answer; outside a lane, or any other command, `ask` |

A file there that is not a JSON object stops the start and is left as it is (fail closed). The guards rest on agy's
PreToolUse hooks, not on permission requests: agy asks none for its subagent tools. agy fails a user hook open on a
crash or timeout ([Antigravity](antigravity.md#lane-authority)), so, as for `--kind agy`, they are friction against a
confused agent, not a boundary.

## Lanes and routing

A route `kind = "pi"`, `model = "agy-acp/<agy model id>"` in the routing table (or `lane start --kind pi --model
agy-acp/<id>`):

- **Billing**: `agy-acp` is a subscription provider (`AgyACPProvider` in `PISubscriptions`,
  `tools/loomux/internal/lane/routing.go`), never metered: agy's own login, with `useG1Credits: false`.
- **Vendor**: told by the model's family as for any route (`gemini-*` google, `claude-*` anthropic).
- **Login check** (`lane start`, where the lane runs): the package installed in Pi's agent dir, then agy's own `agy
  models`, which must list the route's model (its logged-out answer is a login failure, as for `--kind agy`).
- **Quota**: a turn failing with agy's `Individual quota reached` is a Pi structured quota error; its structured source
  is agy's, `agy usage --json` for the route's agy model, and its group's limits are set on every agy and
  `agy-acp` route of that group in the table (the same agy and login: [orchestration](orchestration.md)).

## Pilot

The first pilot stopped on 2027-01-01 (agy 1.6.1, `gemini-4-neon-high`, #648): with Pi's whole system prompt appended,
the provider answered `429 RESOURCE_EXHAUSTED` to every request, with quota available. Two probes that day, one-line
prompts on fresh private dirs with the same login and settings, changed only the appended text:

| Appended | Result |
|---|---|
| nothing | answered |
| 30 KB of neutral text | answered |
| Pi's whole prompt, or its preamble alone | 429 |
| all but the preamble (Pi's tools, rules and docs kept) | 429, twice |
| `project_context`, `skills`, `engram_memory`, `model`, `cwd` (27.5 KB) | answered, twice |
| `project_context`, `engram_memory`, `cwd` | answered, twice |

So neither the size nor naming Pi is the cause (the accepted sections name it 28 times): our reading is that the provider
recognises Pi's own default prompt text. The server gives no reason beyond the 429, and which of tools, rules and docs
triggers it was not isolated. The owner then decided that agy gets only the sections it can use
([above](#what-agy-gets-of-pis-system-prompt)), which replaces the coordinator's earlier decision to send no reduced
prompt. The answers do not show that Google permits the setup; if the provider refuses these sections too, the route
stays off: text is never reworded, and the client's identity never changed, to get past a refusal.

The re-run with these sections passed (owner, 2027-01-01, #692): real review lanes on `agy-acp/gemini-4-neon-high` on
macOS completed without a 429. The directed scenarios first planned (long turns, cancellation and resume, a message
during a turn, a resume more than 24 h later, a guard denial on each machine, Linux included) were not all run; these
points stay open and are watched in real use:

- A message sent during a turn waits in Pi until the turn ends (Pi's provider contract gives the provider no message
  mid-turn), then goes as the next prompt; agy's own steering by a second `session/prompt` is not used.
- That the model IDs agy's ACP server accepts are the IDs `agy models` lists, and the text of agy's quota error under
  ACP (no reset template is recorded for it yet: until one is, the reset comes from `agy usage --json`, else the route
  holds until cleared).
- agy's `ask_question` under ACP (this client answers agy's own requests other than permission requests with "method
  not found"); agy's `--agent` allowlist (a static agent without subagent tools) is not used.
- The login under the private dir on Linux (above).

`--kind agy` stays supported beside this client.

## Tests

`pi-packages/pi-agy-acp/test/test_pi_agy_acp.mjs` (`node --test`, hermetic: a fake ACP server,
`test/fake-agy.mjs`; never the real agy, never a login), `pi-packages/pi-render/test/test_pi_render.mjs` (the cards) and `tools/loomux/internal/lane/agyacp_test.go` (billing, the
login check, quota detection, source and sharing).
