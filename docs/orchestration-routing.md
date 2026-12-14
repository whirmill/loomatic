# Orchestration routing: roles to harness and model

> **Status:** routing by role through a machine-local table, for [root-only orchestration](orchestration.md).
> Explicit user choices always override the table; nothing switches models, providers, or harnesses automatically
> except `lane start --role` to a subscription fallback the user declared in the table, always reported.

Which harness, model and effort a lane runs is the user's choice, not this repository's. Each machine keeps
its own choice in a routing table, and `lane start --role <role>` reads it, so briefs, skills and contracts
name roles and never models.

## The routing table

- **Where:** `${XDG_CONFIG_HOME:-~/.config}/mux/routing.toml`, machine-local and never committed.
  [`config/routing.example.toml`](../config/routing.example.toml) documents it and is a neutral starting
  point (every role on its harness's default model, the Pi routes with a `<provider>/<model>` placeholder, a
  fallback only as a commented example): copy it there and set your routes.
- **Shape:** one `[roles.<role>]` table per role, with `kind` (`agy`, `claude`, `codex` or `pi`) and optional
  `model` and `effort`, and at most one `[roles.<role>.fallback]` with the same keys
  ([declared fallback](#declared-fallback-and-quota-markers)). The roles are `writer`, `review`, `ops`,
  `harness-verify` and `test-author` (below); `test-author` alone is an ordered list of candidates
  ([test-author routing](#test-author-routing-relative-to-the-implementers-vendor)).
- **Use:** `lane start <name> --role <role> --cwd <repo> --wt-branch <type>/<slug>` passes the route as
  `--kind`, `--model` and `--effort` and prints `role <role>: <kind> / <model> / <effort> (from <table>)`.
  Explicit `--model` and `--effort` win over the table and pin that route (no automatic fallback); an explicit
  `--kind` must be the role's own (its model and effort belong to that kind).
- **Refused before anything is created:** an unknown role, a missing table or entry, a key other than `kind`,
  `model`, `effort` and one `fallback` table (an alternative, a list, a fallback of a fallback), a `pi` route
  without a model (Pi's login check needs one) and `xhigh` or `max` effort in the table. An explicit `--effort` on the command line stays the
  user's own decision.
- **Only the declared fallback:** a role has one route and at most one fallback the user declared. Beyond the
  [fallback rules](#declared-fallback-and-quota-markers), a failed harness, login, model or quota fails the
  start as it would with the same explicit flags; nothing picks another role's route, model, provider or
  effort (see [failure](#provider-or-model-failure-stop-and-ask)).
- Roles without a route (a researcher, a one-off) start with explicit `--kind/--model/--effort`.
- Always check the `model:` line `lane start` prints before running `lane brief` and `lane send`.

## Roles

| Role | What the lane does |
|---|---|
| `writer` | implementation: code and docs in its own worktree, within the brief's write scope; a behavioral change's tests come from a `test-author` lane (only declared mechanical re-pins or spec-change edits, in test-only commits) |
| `review` | a read-only review in its own pinned worktree (`--read-only`, `--wt-branch review/<slug> --base <sha>`; a branch someone else wrote: at the default branch, read with `git diff`/`show`) |
| `ops` | operations and observation: gates, suite reruns, read-only checks, benchmarks, cleanup surveys, failure triage; it reports evidence and never decides |
| `harness-verify` | runs that must exercise the Pi harness itself |
| `test-author` | the tests of a behavioral change, kill-checked, in its implementer's worktree, one writer at a time; on another vendor than the implementer's ([test-author routing](#test-author-routing-relative-to-the-implementers-vendor)) |

The coordinator is the root the user starts directly, not a lane: its harness and model are the user's
session, and the root contract's first paragraph names them (rendered from the machine's
[profile](../config/profile.example.toml)).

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

# Pi harness verification (the plan may name another model: an explicit --model wins)
lane start <slug> --role harness-verify --cwd <repo> --wt-branch <type>/<slug>

# Test author, before the implementer (or after it, post-impl), in the same worktree, one writer at a time
lane start tests-<slug> --role test-author --implementer-role writer --cwd <repo> --wt-branch <type>/<slug>
lane start tests-<slug> --role test-author --implementer <slug> --cwd <repo> --wt-branch <type>/<slug>  # post-impl
lane start tests-<slug> --role test-author --implementer-vendor anthropic --cwd <repo> --wt-branch <type>/<slug>
lane brief tests-<slug> --task <tests-task.md> --writes "test files only" --skill implementation --check "<cmd>"
```

Harness notes (`lane start --help`):

- `--effort` translates to `--effort` (`claude`, `agy`), `-c model_reasoning_effort=` (`codex`) and
  `--thinking` (`pi`). agy model IDs can carry the effort (`agy models` lists them): leave `effort` out there.
- `--model` is required for `--kind pi` (`pi auth check --model <MODEL> --json --no-refresh`).
- A Codex lane in a checkout Codex does not trust yet gets that trust for its session only (`-c
  projects={...}`, never saved), so its folder-trust dialog does not come, when this machine's Claude trusts a
  checkout of the same repository: the rule Claude's trust dialog is answered under, and agy lanes get the same
  session trust ([orchestration](orchestration.md#coordination-procedure-and-limits)). If the dialog comes anyway
  it is answered under that rule; without the rule `lane start` exits 3 on it. `close` forgets only a trust Codex
  saved because the lane's start stopped on that dialog.

## Operations lanes

An `ops` lane is the coordinator's operator and observer: it runs the exact commands its brief names and
reports verifiable evidence (command, head SHA, exit code, log path, verbatim failures); it never decides and
never changes shared state.

- **Yes:** merge gates under `lane-heavy` as a mux-job (`check_all.py --changed --runtime-only` per pull request,
  the full `check_all.py --changed` on the default branch after a batch), suite reruns,
  read-only post-merge checks on every machine, benchmarks, cleanup *surveys* (candidates with evidence),
  gate-log triage (a "flake" verdict counts only after the coordinator confirms it), follow-up issue *drafts*
  in the result file (the coordinator files them).
- **Bounded development only on request:** test infrastructure (fixtures, fakes, a flaky test's repair) and
  docs with acceptance criteria and a check command in the brief; never the tests of a behavioral change,
  which are a `test-author` lane's.
- **No:** active operations (`$HOME` syncs, `bootstrap.py install`, service start/stop, removing worktrees or
  jobs, Docker, kube); watching lanes (the coordinator's `lane watch` does it); contracts, skills, hooks, the
  authority guard, trust/auth code, product logic, supply-chain pins; merge, ready, finish, force, any
  `--allow` capability.
- **Mechanics:** one-shot lanes closed after their report; long commands as `mux-job run` plus one blocking
  `mux-job wait`, never polling; stop with `RESULT: BLOCKED <reason>` when the task needs a decision, more
  than the allowed files, or an unexpected host/git state.

## Cross-vendor review rule

- A review never runs on the writer's vendor: route `review` to another vendor than `writer`, and review
  work written by the `review` route's vendor with an explicit `--kind/--model` of another vendor.
- Every review runs `--read-only` in its own pinned Worktrunk worktree (`--wt-branch review/<slug> --base
  <commit-sha>`), reading the diff, tests, and acceptance criteria, never the writer's transcript. A branch
  someone else wrote is reviewed from a default-branch worktree and read with `git diff`/`show`, never
  checked out or run ([fresh main](orchestration.md)).

## Test-author routing: relative to the implementer's vendor

The tests of a behavioral code change come from a `test-author` lane of another model vendor than the
implementer's ([principle 13](principles.md#13-independent-test-authoring), [procedure](orchestration.md#independent-test-authoring)).
Which vendor that is depends on who implemented, so the role is an ordered list of candidates instead of one
route:

```toml
[[roles.test-author]]          # first candidate
kind = "agy"
model = "gemini-<model>"
[roles.test-author.fallback]   # this candidate's own declared fallback (optional, one)
kind = "pi"
model = "google-ai-ultra/<model>"

[[roles.test-author]]          # second candidate
kind = "claude"
effort = "high"
```

- **Vendor of a route:** `claude` is anthropic and `codex` openai whatever the model; `agy` by its model ID or
  display name (`gemini-*` or `Gemini ...` google, `claude-*` or `Claude ...` anthropic; no model: unknown, as
  agy hosts both); `pi` by the provider of `<provider>/<model>` (`google-ai-ultra`
  google, `openai-codex` and `openai` openai, `anthropic` anthropic;
  `openrouter/<vendor>/<model>` or `openrouter-alt/<vendor>/<model>` by `<vendor>`: `anthropic`, `google` or `openai`, any other unknown). A candidate or a candidate's fallback of
  no known vendor refuses the table (`routing.vendor()` in `mux/lib/mux_lane/routing.py`).
- **The implementer's vendor:** test first, before the implementer lane exists, `--implementer-role <role>`
  (usually `writer`) takes the vendor of that role's route in this table (its primary); a missing role, a
  candidate role or a route of no known vendor refuses the start. Post-impl, `--implementer <lane>` reads that
  lane's start record (`kind`, `model`), else its last `start` event (`lane history`; the event carries the
  model since this role exists), so a closed implementer still counts; `--implementer-vendor
  anthropic|google|openai` names it without a lane (a coordinator's own direct fix: the coordinator's vendor).
  The three exclude each other; without one, `--role test-author` refuses.
- **The pick:** the first candidate of another vendor. `start` prints the route line and then
  `VENDORS: role test-author: implementer <v> (<source>) -> test-author <v>`, and keeps the pair in the start
  record (`vendors`) and its start event.
- **Same vendor fails closed:** when no candidate is of another vendor the start is refused, unless
  `--same-vendor-approved` records the owner's approval (then the first candidate runs, and the `VENDORS:`
  line says `SAME VENDOR`; record the approval in the PR's `Same-vendor-approval:` line). A chosen candidate's
  fallback of the implementer's vendor is dropped the same way.
- **No alternatives:** the list is a choice by vendor, not a set of routes to try. A candidate that fails
  (login, quota) takes only its own declared fallback under the [fallback rules](#declared-fallback-and-quota-markers);
  it is never replaced by the next candidate. `--kind` and `--model` are refused with this role (start without
  `--role` for an explicit route, and record both vendors in the PR); `--effort` pins as for any role.
- **The implementer after it:** the start record and event keep the test author's `--wt-branch`. A later
  `lane start ... --wt-branch <that branch>` of any other role (or none) is refused when the route it takes,
  the declared fallback included, is of the recorded test author's vendor or of no known vendor, unless
  `--same-vendor-approved` records the owner's approval (record it in the PR).
- **Quota:** `lane quota mark test-author` is refused (several routes): mark the candidate's route key. A
  failed test-author lane's recovery line repeats its `--implementer-vendor` and `--wt-branch`, and offers
  no fallback that the pick dropped (of the implementer's vendor, without approval).

## Accounts and quota

- **Official-client subscription boundary (hard rule):** a subscription runs only in its vendor's official CLI
  (Claude in Claude Code, ChatGPT in Codex CLI, Google in Antigravity CLI). Never reuse subscription OAuth in
  Pi or other third-party clients: Pi signs in only to the subscription providers it supports itself
  (`google-ai-ultra`, `openai-codex`: [Pi harness](pi-harness.md)), and otherwise runs on pay-per-use providers.
- The coordinator and lanes on the same subscription share its quota. The first lever when a quota runs low
  is routing more small tasks to another role or harness, always as an explicit per-task choice (or a table
  edit), never automatically; the one automatic step is a role's declared fallback at `lane start`.
- Never enable API billing, extra usage, fast mode, Pay As You Go, or AI credits to get past a quota wall.

## Provider or model failure: stop and ask

When any provider, harness, or quota fails (`lane start` login preflight error, HTTP 401/402/403/429/5xx,
unavailable model, or quota banner):

1. **Never fall back automatically:** not to another provider for the same model, not to another harness, not
   to another model of the same vendor, not to another effort, and not to another role's route. The one
   exception is a new `lane start --role` taking the role's
   [declared fallback](#declared-fallback-and-quota-markers); a running lane is never moved.
2. **Inside a lane:** record the exact error and progress in the result file and end with
   `RESULT: BLOCKED <reason>`.
3. **In the coordinator:** ask the user with the harness's question tool (retry after cooldown, approve an
   explicit alternate model/provider for this lane, or pause) and wait for explicit approval.
4. **If the coordinator hits quota:** follow
   [Promoting a lane to coordinator](orchestration.md#promoting-a-lane-to-coordinator); never promote
   a live lane in place.

## Declared fallback and quota markers

A role may declare one fallback route; the user's table entry is the standing decision that lets
`lane start --role` take it, always reported. For example a review route on Pi with a subscription
provider, falling back to Antigravity on its own subscription (the commented example in
[`config/routing.example.toml`](../config/routing.example.toml)):

```toml
[roles.review]
kind = "pi"
model = "<provider>/<model>"   # a subscription provider (PI_SUBSCRIPTIONS)
effort = "high"

[roles.review.fallback]
kind = "agy"
model = "<model>"   # agy model IDs carry the effort
```

- **What a fallback may be:** a route like the primary (`kind`, `model`, `effort`, the same checks), one level
  only, never identical to the primary; a Pi fallback is `<provider>/<model>` (no space) with a subscription
  provider, `google-ai-ultra` or `openai-codex` (`PI_SUBSCRIPTIONS` in `routing.py`), and any other provider
  (OpenRouter, Anthropic, OpenAI, the Gemini API, a `models.json` one) is refused.
  Whether a `claude`, `codex` or `agy` fallback stays on its subscription is that CLI's own setting: keep API
  billing, extra usage and AI credits off there.
- **When `start` takes it:** only when the primary's login check answers that it is not logged in (Pi's
  `pi auth check` exit 1 with JSON status `not_ready`, Claude's `loggedIn: false` or `Not logged in`, Codex's
  `Not logged in`, agy's `You are not logged into Antigravity` or no model, each with exit 0 or 1; never a
  missing CLI, a timeout, a signal, a usage error, a crash, a network error, Pi's invalid model or a missing
  cwd), or when an unexpired quota marker names the primary, or with
  `--fallback`. On `--machine` both checks run there: the fallback gets its own remote preflight. It prints
  `FALLBACK: role <role>: <primary> -> <fallback>: <reason>` once the fallback's own login check passed, then
  the fallback's route line, and records the
  primary and the reason in the start record, the start event (`lane history`), `lane status` and
  `lane result`. If the fallback fails too, the start stops with both reasons.
- **Flags:** `--fallback` forces the declared fallback as it is (no `--kind`, `--model` or `--effort`);
  `--no-fallback` forbids it; explicit `--model`/`--effort` pin the primary. Both flags need `--role`, exclude
  each other and are refused with `--resume`, which never switches harness (`lane resume` keeps the route the
  lane ran on).
- **Quota markers:** `<state dir>/.quota/` on the coordinator's machine (`lane quota` lists them), keyed by
  kind and model (`pi/<provider>/<model>`) and valid for every machine started from that
  coordinator. Only `lane wait` and `lane watch` write one, when a lane fails and its harness's structured
  error is a quota error: Pi's own message on Rex (OSC 7501 `state=error`), matched against Pi 1.9.1's
  usage-limit texts (the Google AI Ultra allowance, the ChatGPT limit of `openai-codex` ("You have hit your
  ChatGPT usage limit"), Z.ai plan limits, `insufficient_quota`, `quota exceeded`; never a per-minute or
  per-second limit). Never from pane text, never by `lane status`; a Pi lane started without `--model` sets
  none (no role's route names it). A marker expires at the reset time the message gives (`Resets in 5h 18m`,
  `Try again in ~42 min`), clamped to 5 min..24 h, else after `LANE_QUOTA_HOURS` (default 2) hours, clamped
  the same way. Herdr's Pi reports no structured error: there, and for any other case,
  `lane quota mark <role|key> [--hours N]` sets one by hand and `lane quota clear [<role|key>]` lifts it
  (both refused inside a lane).
- **Recovery, never automatic:** the failed wait or watch prints it: `lane close <name>`, then
  `lane start <name> --role <role> --fallback --cwd <its worktree>` with its `--machine` and `--allow`, then
  `lane send <name> --until-file <its result file> '<its kickoff prompt>'`, which resends the brief it already
  has. Later starts of that role take the fallback by themselves while the marker holds. A lane that already
  ran on its role's fallback, or whose role declares none, gets no such steps: there is no other declared
  route, so the outcome says so and the next route is the coordinator's choice.
