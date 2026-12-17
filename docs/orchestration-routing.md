# Orchestration routing: roles to harness and model

> **Status:** routing by role through a machine-local table, for [root-only orchestration](orchestration.md).
> Explicit user choices always override the table; nothing switches models, providers, or harnesses automatically
> except `lane start --role` along a route chain the user declared in the table (a metered entry only when listed),
> always reported.

Which harness, model and effort a lane runs is the user's choice, not this repository's. Each machine keeps
its own choice in a routing table, and `lane start --role <role>` reads it, so briefs, skills and contracts
name roles and never models.

## The routing table

- **Where:** `${XDG_CONFIG_HOME:-~/.config}/mux/routing.toml`, machine-local and never committed.
  [`tools/mux/routing.example.toml`](../tools/mux/routing.example.toml) documents it and is a neutral starting
  point (every role on its harness's default model, the Pi routes with a `<provider>/<model>` placeholder, a
  route chain only as a commented example): copy it there and set your routes.
- **Shape:** per role either one `[roles.<role>]` table, with `kind` (`agy`, `claude`, `codex` or `pi`) and optional
  `model` and `effort`, or an ordered route chain, `[[roles.<role>.routes]]`, each entry with the same keys
  ([route chain](#route-chain-and-quota-markers)). The roles are `writer`, `review` and `ops` (below).
- **Use:** `lane start <name> --role <role> --cwd <repo> --wt-branch <type>/<slug>` passes the route as
  `--kind`, `--model` and `--effort` and prints `role <role>: <kind> / <model> / <effort> (from <table>)`.
  Explicit `--model` and `--effort` win over the table and pin entry 1 (no walk along the chain); an explicit
  `--kind` must be the role's own (its model and effort belong to that kind). `lane route [<role>] [--json]` shows
  each chain read-only.
- **Refused before anything is created:** an unknown or retired role, a missing table or entry, a key other than `kind`,
  `model` and `effort` in a route (an alternative, a nested route), a role mixing both shapes, an empty chain, more
  than 6 entries or two identical ones, a `pi` route without a model (Pi's login check needs one), an unlisted
  metered fallback entry ([billing settings](#billing-settings)) and an effort above the table's `max_effort`, in
  the table or on the command line.
- **Only the declared chain:** beyond the [chain rules](#route-chain-and-quota-markers), a failed harness, login,
  model or quota fails the start as it would with the same explicit flags; nothing picks another role's route,
  model, provider or effort (see [failure](#provider-or-model-failure-stop-and-ask)).
- Roles without a route (a researcher, a one-off) start with explicit `--kind/--model/--effort`.
- Always check the `model:` line `lane start` prints before running `lane brief` and `lane send`.

## Billing settings

Every policy limit on what a lane may spend is a setting, with prudent defaults; raising one is the user's
decision on that machine. They live in two places.

**Lane routes: `[billing]` in the routing table** (the same machine-local `routing.toml`):

```toml
[billing]
metered = "deny"      # "deny" (default), "listed" or "allow"
max_effort = "high"   # default high

[[billing.listed]]    # with metered = "listed": one approved metered route per entry
role = "review"
provider = "<provider>"
model = "<model>"
```

- **Metered route:** a Pi provider outside `PI_SUBSCRIPTIONS` (`google-ai-ultra`, `openai-codex`) is billed per
  use, an aggregator such as OpenRouter always. A `claude`, `codex` or `agy` route runs on its CLI's subscription
  login (the harness billing defaults below).
- **One validator** (`routing.check_billing`) checks every attempted route of `lane start` before its login check:
  each chain entry the walk reaches, explicit `--kind/--model/--effort` and `--resume` alike, and the same
  defaults apply without a table. Refused, with nothing created and no login run here or on another machine:
  - a Pi `--model` without `<provider>/<model>` (Pi would pick its own default: ambiguous), and a resumed Pi
    session without one (unresolvable);
  - an `--effort`, a table effort or a Pi `--model <provider>/<model>:<thinking>` suffix above `max_effort`, or
    an effort no harness knows;
  - a metered route unless `metered` allows it: `deny` refuses every one; `listed` allows only a
    `[[billing.listed]]` route started by that role from the table (the same provider with another role, model,
    an explicit `--model` or `--effort`, a resume or a start without `--role` is refused); `allow` allows them
    all, printing a `billing:` line.

  With `--machine` the route the walk reaches here is forwarded and checked there, against that machine's
  `[billing]` ([machines](orchestration-machines.md)).
- **Metered fallback entries:** a chain entry after the first that is metered must be in `[[billing.listed]]` for
  its role, whatever `metered` says, or the table is refused when it loads (the listing is your consent to that
  route being taken by itself; `metered = "deny"` still refuses it when a start reaches it, and stops the start).
  `PI_SUBSCRIPTIONS` no longer limits a fallback to a subscription provider.
- **Credit limits:** set a credit limit on every metered provider key you use (OpenRouter and other providers
  offer one per key), so a listed or allowed route cannot spend more than you decided.

**Harness billing defaults: installed, overridable.** The installer writes them into each harness's settings:
Claude Code's effort cap (`maxEffortLevel: "high"`), fast mode off, the subscription login
(`forceLoginMethod: "claudeai"`), no native fallback model (`fallbackModel: []`) and blanked API credential
variables (`ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_BASE_URL`, the Bedrock, Vertex and Foundry
switches); Antigravity's AI credits off (`useG1Credits: false`); Codex's ChatGPT login
(`forced_login_method = "chatgpt"`). A machine that decides otherwise overrides them machine-locally:

- Claude Code and Antigravity: `~/.config/loomatic/billing.local.toml` (an
  [overlay](bootstrap.md) target), read only by the installer's mergers, never by a harness:

  ```toml
  [claude]
  maxEffortLevel = "xhigh"   # low, medium, high, xhigh or max
  fastMode = false
  forceLoginMethod = "claudeai"
  fallbackModel = []

  [claude.env]               # true: blanked (default); false: left to the environment
  ANTHROPIC_API_KEY = true

  [antigravity]
  useG1Credits = false
  ```

  Only these billing settings are taken; any other key or value (a permission, a hook, a credential value) is
  refused before anything is written. A credential never goes in this file: `[claude.env]` only says whether
  the installer blanks the variable.
- Codex: `~/.codex/config.local.toml`, as before.

The override wins over the baseline inside each merger; root-only orchestration does not move: Claude's
`Agent` denial and native memories off, Codex's `multi_agent`, `multi_agent_v2` and memories off are applied
last, and a conflicting value in `config.local.toml` is reported as not applied. Every overridden default is
reported in the install log and in `bootstrap.py doctor` (`billing`).

## Roles

| Role | What the lane does |
|---|---|
| `writer` | implementation: code, docs and the tests of its change in its own worktree, within the brief's write scope ([tests and review](orchestration.md#tests-and-review)) |
| `review` | a read-only review in its own pinned worktree (`--read-only`, `--wt-branch review/<slug> --base <sha>`; a branch someone else wrote: at the default branch, read with `git diff`/`show`) |
| `ops` | operations and observation: gates, suite reruns, read-only checks, benchmarks, cleanup surveys, failure triage; it reports evidence and never decides |

The coordinator is the root the user starts directly, not a lane: its harness and model are the user's
session, and the root contract's first paragraph names them (rendered from the machine's
[profile](../contracts/profile.example.toml)).

## Commands per role

```sh
# Implementation writer
lane start <slug> --role writer --cwd <repo> --wt-branch <type>/<slug>
lane brief <slug> --task <task.md> --writes <scope> --skill implementation --check "<cmd>"
lane send <slug> --brief --timeout-min 45

# Read-only review of a pinned commit
lane start review-<slug> --role review --cwd <repo> --wt-branch review/<slug> --base <commit-sha>
lane brief review-<slug> --task <review-task.md> --read-only --skill review
lane send review-<slug> --brief --timeout-min 30

# Operations lane (read-only by default; --writes only for bounded development on request)
lane start <slug> --role ops --cwd <repo> --wt-branch <type>/<slug>
lane brief <slug> --task <task.md> --read-only --check "<cmd>"
lane send <slug> --brief --timeout-min 30

# Pi harness verification: no role, the plan names the route
lane start <slug> --kind pi --model <provider>/<model> --effort <effort> --cwd <repo> --wt-branch <type>/<slug>
```

Harness notes (`lane start --help`):

- `--effort` translates to `--effort` (`claude`, `agy`), `-c model_reasoning_effort=` (`codex`) and
  `--thinking` (`pi`). agy model IDs can carry the effort (`agy models` lists them): leave `effort` out there.
- `--model <provider>/<model>` is required for `--kind pi` (`pi auth check --model <MODEL> --json --no-refresh`;
  [billing settings](#billing-settings)).
- Folder trust for Codex and agy lanes follows one rule, answered or pre-empted for the session only: [workspace
  trust](orchestration-coordination.md#startup-steps).

## Operations lanes

An `ops` lane is the coordinator's operator and observer: it runs the exact commands its brief names and
reports verifiable evidence (command, head SHA, exit code, log path, verbatim failures); it never decides and
never changes shared state.

- **Yes:** merge gates under `lane-heavy` as a mux-job (each reached unit's tests and `tests/repo` per feature pull
  request into `develop`, `installer/sync.py verify --changed` on a promotion pull request and on the default branch
  after a promotion), suite reruns,
  read-only post-merge checks on every machine, benchmarks, cleanup *surveys* (candidates with evidence),
  gate-log triage (a "flake" verdict counts only after the coordinator confirms it), follow-up issue *drafts*
  in the result file (the coordinator files them).
- **Bounded development only on request:** test infrastructure (fixtures, fakes, a flaky test's repair) and
  docs with acceptance criteria and a check command in the brief; never the tests of a behavioral change,
  which are its implementer's.
- **No:** active operations (`$HOME` syncs, `bootstrap.py install`, service start/stop, removing worktrees or
  jobs, Docker, kube); watching lanes (the coordinator's `lane watch` does it); contracts, skills, hooks, the
  trust/auth code, product logic, supply-chain pins; merge, ready, finish, force.
- **Mechanics:** one-shot lanes closed after their report; long commands as `mux-job run` plus one blocking
  `mux-job wait`, never polling; stop with `RESULT: BLOCKED <reason>` when the task needs a decision, more
  than the allowed files, or an unexpected host/git state.

## Cross-vendor review rule

- A review never runs on the writer's vendor: route `review` to another vendor than `writer`, and review
  work written by the `review` route's vendor with an explicit `--kind/--model` of another vendor.
- Every review runs `--read-only` in its own pinned Worktrunk worktree (`--wt-branch review/<slug> --base
  <commit-sha>`), reading the diff, tests, and acceptance criteria, never the writer's transcript. A branch someone else
  wrote is reviewed from a default-branch worktree and read as data, never checked out or run
  ([read-only review worktrees](orchestration-coordination.md#startup-steps)).

## Accounts and quota

- **Official-client subscription boundary (hard rule):** a subscription runs only in its vendor's official CLI
  (Claude in Claude Code, ChatGPT in Codex CLI, Google in Antigravity CLI). Never reuse subscription OAuth in
  Pi or other third-party clients: Pi signs in only to the subscription providers it supports itself
  (`google-ai-ultra`, `openai-codex`: [Pi harness](pi-harness.md)), and otherwise runs on pay-per-use providers.
- The coordinator and lanes on the same subscription share its quota. The first lever when a quota runs low
  is routing more small tasks to another role or harness, always as an explicit per-task choice (or a table
  edit), never automatically; the one automatic step is the walk along a role's declared chain at `lane start`.
- Never enable API billing, extra usage, fast mode, Pay As You Go, or AI credits to get past a quota wall.

## Provider or model failure: stop and ask

When any provider, harness, or quota fails (`lane start` login preflight error, HTTP 401/402/403/429/5xx,
unavailable model, or quota banner):

1. **Never fall back automatically:** not to another provider for the same model, not to another harness, not
   to another model of the same vendor, not to another effort, and not to another role's route. The one
   exception is a new `lane start --role` walking the role's
   [declared route chain](#route-chain-and-quota-markers) (a start whose harness comes up on its quota error
   before any prompt included); a running lane is never moved. A lane that failed on its quota after its first
   prompt is restarted only by the coordinator's `lane reroute <name>`.
2. **Inside a lane:** record the exact error and progress in the result file and end with
   `RESULT: BLOCKED <reason>`.
3. **In the coordinator:** ask the user with the harness's question tool (retry after cooldown, approve an
   explicit alternate model/provider for this lane, or pause) and wait for explicit approval.
4. **If the coordinator hits quota:** follow
   [Promoting a lane to coordinator](orchestration.md#promoting-a-lane-to-coordinator); never promote
   a live lane in place.

## Route chain and quota markers

A role may declare an ordered route chain; the user's table entry is the standing decision that lets
`lane start --role` walk it, always reported. Entry 1 is the primary, the others the declared fallbacks, in order.
For example a review on Antigravity first, then Pi on a subscription provider, then a listed pay-per-use route
(the commented example in [`tools/mux/routing.example.toml`](../tools/mux/routing.example.toml) is a shorter one):

```toml
[billing]
metered = "listed"

[[billing.listed]]          # the consent for the metered entry below
role = "review"
provider = "<provider>"
model = "<model>"

[[roles.review.routes]]
kind = "agy"
model = "<model>"           # agy model IDs carry the effort

[[roles.review.routes]]
kind = "pi"
model = "google-ai-ultra/<model>"
effort = "high"

[[roles.review.routes]]
kind = "pi"
model = "<provider>/<model>"   # metered: refused unless listed for review
effort = "high"
```

- **What a chain may hold:** 1 to 6 routes (`kind`, `model`, `effort`, the same checks as one route), never two
  identical; a role is either one `[roles.<role>]` route (a chain of one) or a chain, never both. A Pi fallback
  entry is `<provider>/<model>` (no space); a metered one (a provider outside `PI_SUBSCRIPTIONS`: OpenRouter,
  Anthropic, OpenAI, the Gemini API, a `models.json` one) must be in `[[billing.listed]]` for that role
  ([billing settings](#billing-settings)). Whether a `claude`, `codex` or `agy` entry stays on its subscription is
  that CLI's own setting: keep API billing, extra usage and AI credits off there.
- **Transition:** the former single fallback, `[roles.<role>]` with one `[roles.<role>.fallback]`, is read for this
  release as a chain of two, with a deprecation warning on every command that reads the table; the next stage
  removes it. Move both routes to `[[roles.<role>.routes]]`, the primary first.
- **The walk:** `start` takes entry 1 unless an unexpired quota marker names it, its login check answers that it
  is not logged in (Pi's `pi auth check` exit 1 with JSON status `not_ready`, Claude's `loggedIn: false` or
  `Not logged in`, Codex's `Not logged in`, agy's `You are not logged into Antigravity` or no model, each with exit
  0 or 1), or its harness comes up on its own quota or credit error before any prompt (below); then entry 2, and
  so on. Anything else stops the start: a billing refusal (an entry is never skipped
  for its billing), a missing CLI, a timeout, a signal, a usage error, a crash, a network error, Pi's invalid model
  or a missing cwd; so does every entry skipped, naming each reason. On `--machine` the walk runs here and each
  entry it reaches gets its own billing and login check there. A start on any entry but 1 prints one
  `FALLBACK: role <role>: <entry 1> -> route <k>/<n> <route>: skipped <route> (<reason>); ...` line once that
  entry's lane runs (an entry rolled back on its startup quota error prints none of these lines), then the
  `billing:` line of a metered entry and the route line (on `--machine` the target's `billing:` line is relayed
  as it prints it, so it comes before the other two), and records `route`
  (`index`, `of`, every skip with its reason) in the start record, `lane status` and `lane result`.
- **A quota error at startup:** a harness that shows its quota or credit error before any prompt is sent (Rex: its
  program status `error` during `start`'s readiness wait, or its error line on the screen `start` called ready;
  Herdr: its first screen, read once after `herdr agent start`), matched as a marker is (`quota.DETECTORS`), rolls
  the start back: its pane is closed, its start record and reservation removed, a `--wt-branch` worktree kept. The
  route's marker is set (source `start`). In an auto walk the start goes on to the next entry inside the same
  `lane start` (the skip reads `startup quota error: ...`; the worktree is reused); a pinned start (`--route N`,
  `--no-fallback`, explicit flags), a start without `--role` or one with no entry left stops, with the marker set.
  On `--machine` the target rolls back and its marker comes back to the coordinator's machine in the trailer,
  where the walk goes on. Any other error on that first screen leaves the lane running, as before. No prompt was
  sent, so no running lane is moved.
- **Flags:** `--route N` starts entry N as it is (no `--kind`, `--model` or `--effort`; a marker on it is only
  warned about); `--no-fallback`, explicit `--model`/`--effort` and `--resume` pin entry 1. `--route` and
  `--no-fallback` need `--role`, exclude each other and are refused with `--resume`, which never switches harness.
  `--fallback` is retired and refused, naming `--route N`.
- **`lane route [<role>] [--json]`:** read-only. Each entry with its billing verdict (subscription, metered and
  allowed, or refused with the reason), its active quota marker and whether a start now could take it, then the
  entry a start would take now, or why it would stop. Logins are not checked there.
- **Quota markers:** `<state dir>/.quota/` on the coordinator's machine (`lane quota` lists them), keyed by
  kind and model (`pi/<provider>/<model>`) and valid for every machine started from that
  coordinator. Only `lane wait` and `lane watch` write one, when a lane fails and the very error that failed
  it is a quota error of its own harness (and `lane start`, on such an error before any prompt: above) (`quota.DETECTORS`, issue #221; how each text was verified is written
  beside it: agy's banner, OpenRouter's 402 and the Google AI Ultra allowance on a captured live sample, Pi's other
  texts from its installed source, Codex's and Claude's only from the strings in their installed binaries, never a
  captured live screen):
  - **structured:** Pi's own message on Rex (OSC 7501 `state=error`), matched against Pi 1.9.1's usage-limit
    texts (the Google AI Ultra allowance, monthly or daily; the ChatGPT limit of `openai-codex` ("You have hit
    your ChatGPT usage limit"); OpenCode and Z.ai plan limits; `insufficient_quota`; `quota exceeded`) and
    OpenRouter's credit refusal (`402`, "requires more credits", "Insufficient credits");
  - **screen:** the harness error line (`config.ERROR_LINE`) on the last lines of its screen that made the lane
    FAILED, which must start with the harness's glyph: agy's `⚠ Individual quota reached`, Codex's
    `■ You’ve hit your usage limit`, Claude's `⎿ You've hit your limit` / `⎿ You've hit your usage limit` /
    `⎿ Usage limit reached`.

  Never the lane's prose or the indented lines of its tools' output (one known residual: Claude Code shows a tool
  result's first line after the same `⎿`, so a tool whose first output line starts with Claude's text, on the last
  lines of a settled screen, sets a marker; the lane is FAILED anyway, the marker only moves the next `--role`
  start past that route along the declared chain with a `FALLBACK:` line, and `lane quota clear claude` lifts it:
  [principles](principles.md#4-your-subscriptions-no-surprise-bills-no-silent-fallback)), never a per-minute or
  per-second limit (a throttle), never by `lane status`; a Pi lane started without `--model` sets none (no role's
  route names it). A marker holds until the reset time
  the message gives (`Resets in 5h 18m`, `Resets in 34h46m5s`, `Try again in ~42 min`), exactly, within
  5 min..35 days; without one, for its class: `window` 5 h (`LANE_QUOTA_HOURS` sets it), `monthly` 24 h,
  `credit` until `lane quota clear` (topping a key up is yours). It records where it came from (`wait` or
  `watch`, `structured` or `screen`) and the exact line, which `lane quota` lists. Every entry of a chain is
  skipped on its own unexpired marker (`--route N` starts a marked entry anyway, with a warning). Herdr's Pi reports no structured error: there, and for any other case,
  `lane quota mark <role|key> [--hours N | --until <ISO time> | --until-cleared]` sets one by hand (`--hours` up
  to 840, 35 days) and `lane quota clear [<role|key>]` lifts it.
- **Recovery, never automatic:** the failed wait or watch names one command, `lane reroute <name>`, which the
  coordinator runs. It needs the lane's last outcome since its start to be a recorded quota or credit failure
  (the assignment record's `failure` with its `quota`, which a wait or watch wrote once it delivered it; a lane on
  another machine's is read there), else `--reason TEXT`, and a lane started with
  `--role`; it is refused before anything is closed when its role's chain has no entry after the failed one or
  every entry after it has an unexpired quota marker, and it never moves a running lane (a working one is refused, as is one `lane close` refuses). It closes the lane (a
  FAILED lane is settled: no `--force`), starts the same name with the same `--role`, `--cwd`, `--wt-branch` and
  `--machine`, walking the chain from the entry after the failed one (`FALLBACK:` names the skips; `--route N`
  takes entry N as it is), and resends its existing brief (`lane send <name> --brief`) with a note that the previous
  lane stopped on its quota; a writer (its brief's `--writes`) is told its worktree and branch are kept as they were
  and to run `git status` first. The new start record keeps the brief and that note (`brief_note`; on `--machine` the
  target's record too), so `lane send <name> --brief` and a later `lane reroute` find it; a new `lane brief` drops
  the note. The brief's result file must not be there yet (a wait judges it by its content alone, #234 B9): one the
  stopped lane wrote is refused before anything is closed (a lane on another machine: its send is refused there,
  exit 2); read it and move it aside first. The send arms no wait: arm the `lane wait` it prints.
  A restart that stops on a startup dialog or sign-in (exit 3) runs on the new route: handle that, then send its
  brief (`lane send <name> --brief`), as the error says. A lane without a brief is restarted only (send its prompt yourself). Later starts of that role skip the marked route by themselves while the
  marker holds. A lane that ran on its chain's last entry, or whose role declares one route, gets no such
  command: there is no further declared route, so the outcome says so and the next route is the coordinator's
  choice (with the table unreadable here, the start record's `route` tells the last entry). A role removed from
  the table since the start gets no restart either (`--role` would refuse it), only explicit flags or the reset; an
  unreadable table puts its error and `lane route <role>` before the command, which works once it is fixed.
