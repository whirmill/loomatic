# Lane authority

The full rules behind [lane authority](orchestration.md#lane-authority) in the orchestration runbook. The
guard is `~/.local/lib/mux/lane_authority.py` (repository: `mux/lib/lane_authority.py`), the entry point the
hooks, shims and pre-push hook run, with its code in the `lane_auth` package beside it
(`mux/lib/lane_auth/__init__.py` lists the modules).

## What is enforced, and how

What a lane may do is enforced, not only written in its brief,
in two layers that share one capability map (`mux/lib/lane_authority.py`): the
harness hooks read the shell text before it runs, and the exec-time guard
([below](#exec-time-guard)) checks the real argv of `git`, `gh`, `glab`, `kubectl`
and `helm` and git's own data for each push, in every process the lane starts
(its service windows and `direnv exec` children included). Both are friction against mistakes,
not a security boundary, and the brief remains the authority. The strongest
guarantee is a credential the lane does not have: a lane whose GitHub token or
kube credentials lack merge, push or production rights cannot use them, however
the command is spelled. Credentials and logins belong to the user; nothing here
changes them. Database clients are deliberately not guarded: production data writes need
explicit authority from the user, the brief or the project's instructions (the
root contract), whichever client, ORM, migration tool or script makes them;
`kube-production` already refuses `kubectl exec` and `port-forward` on a
production context, and a read-only database role is the control that holds. A lane's pane environment carries `LOOMATIC_LANE=<name>` and
`LOOMATIC_LANE_ALLOW=<cap,...>`, set by `lane start --allow cap1,cap2`.
A lane started before the project was renamed from dotfiles carried
`DOTFILES_LANE*` and `hook.dotfiles-lane-guard.*` instead: the guard reads no
name, capability or interpreter from them any more and counts them as the mark
of a lane whose name is gone (no capability), its former hook is never the
lane's pre-push check, and the harness hooks test `LOOMATIC_LANE` alone, so such
a lane is refused at exec time rather than served as a root; start it again.
In a session lane start never touched (a coordinator: no
`LOOMATIC_LANE`, no shims, no lane hook), nothing below changes anything.
`lane allow <lane> +cap -cap` changes a running lane's capabilities:
the lane's start record (and, for a remote lane, its mirror
record there) gets the new `allow` with `allow_changed` and a short history.
The text guard and `forge-task` read the lane's record on that machine as the
exec-time guard finds it, without its multiplexer binding (they
are friction): the records whose `pane_id` is the caller's `HERDR_PANE_ID` (a
Rex lane's block: `REX_BLOCK`), else the lane's own record by name
(`LOOMATIC_LANE`); a remote lane's start record never counts, a record holds
whether or not `allow` changed it, and several give what all of them allow.
`LOOMATIC_LANE_ALLOW` holds only where no such record exists. The exec-time
guard goes further: it runs only where a lane put it, so it always checks, and
only the lane's own record on that machine grants anything (its `allow` list, whether
or not `allow` changed it: the start record of a local lane, the mirror of a
lane started elsewhere, in `${XDG_STATE_HOME:-$HOME/.local/state}/lane`).
The environment only picks which records to try (`HERDR_PANE_ID`/`REX_BLOCK`,
`LOOMATIC_LANE`); a record counts only when the multiplexer running its own
pane reports that pane's root process (Rex `block call process`: the lane
runner, which later execs the lane's shell; Herdr `pane process-info`: the
pane's shell) as the checking process or one of its ancestors. The guard asks
only the multiplexer the record names: lane start (a local lane)
and the lane machine's `record` op (a mirror) write a `multiplexer` object,
`{"program": <absolute rex/herdr path>, "server": <Rex endpoint or Herdr
socket>, "session": <Herdr session>}`, resolved by the record's writer (the
peer resolves its own and replaces any it is sent, so the remote protocol is
unchanged), and the guard runs that program at that server (`rex -S`, Herdr's
`HERDR_SOCKET_PATH`, never `--session`) with the caller's `REX_*`/`HERDR_*`
variables removed; a null route (the writer found no multiplexer; lane start
then warns when the lane has capabilities) binds nothing. A record without the
object (legacy path: written before records named their multiplexer, by a lane still
open across the upgrade, or a mirror written by an older peer) keeps the former route, `rex`/
`herdr` on the caller's PATH with its environment and the record's Herdr
session, until the lane is started again. An unprivileged
process can leave its process tree (`setsid`, a double fork) but never join
another one, so a spoofed `REX_BLOCK`/`HERDR_PANE_ID` or `LOOMATIC_LANE` picks
a sibling lane's record but never its authority, and several records bound to
the same pane give only what all of them allow. No bound record (none found, a
state directory hidden with `XDG_STATE_HOME`/`HOME`, a process outside its
lane's tree such as a `mux-job` or a daemonized one, no answer from the
multiplexer) means no capability, never `LOOMATIC_LANE_ALLOW`. A command that
needs no capability never asks the multiplexer. What a lane can still forge
needs a file or program of its own: an edited record (its own, or one in a
state directory it points `XDG_STATE_HOME` at), a recorded multiplexer program
or socket it replaces (same user: no OS-level separation), a fake `rex`/`herdr`
first on its PATH or a fake server behind the multiplexer's socket variables
for a legacy record only, or commands typed into a privileged sibling's pane (`rex send`, `herdr pane
send-text`) or a `ptrace` of it. Like everything here it is friction, and the
refusal text says not to work around it.

| Capability | Refused without it, inside a lane |
| --- | --- |
| `merge` | `gh pr merge`, `glab mr merge` (its subcommand found past flags, as cobra finds it: `glab mr -R o/r merge`; alias `accept`), `glab api -X PUT …/merge_requests/N/merge`, `gh api -X PUT …/pulls/N/merge` (however pflag spells the method: `-X=PUT`, `-iXPUT`, `--method put`; a query string or fragment after `merge` too; the path percent-decoded and read both as written and with `//`, `.` and `..` resolved), a GraphQL merge through `gh api` or `glab api` (a field naming `mergePullRequest`, `enablePullRequestAutoMerge`, `enqueuePullRequest`, `mergeBranch` or `mergeRequestAccept`, or a `graphql` call whose query the guard cannot read: `query=@FILE`, `--input`), and a `git push` to the owning remote's default branch: `HEAD:main`, `main`, `+main`, `refs/heads/main`, a deletion, `--all`/`--mirror`, or a plain `git push` whose upstream is the default branch (or run on it). The default branch is `<owning>/HEAD`, else `default_branch` in the forge policy, else `main`; other branches push freely. The forge policy is `.agents/forge.toml` on `origin`'s default branch as last fetched (`origin/HEAD`, else `origin/main`), as forge-task reads it, never the lane's worktree copy; only a repository with neither ref reads its worktree's file; a policy that is not valid TOML refuses the push unless the lane holds both `merge` and `push-mirror` |
| `forge-ready` | `forge-task ready` (`python3 …/forge_task.py ready`) |
| `forge-finish` | `forge-task finish` |
| `push-mirror` | `git push` to a remote other than the owning one (`remote` in the forge policy, read as the `merge` row says (the repository's own, never the current directory's or `--work-tree`'s); else `origin`), by name, URL or the branch's default push remote (a positional repository wins over `--repo`, as in git), and a push with `-c remote.*.url`/`remote.*.pushurl`/`url.*.insteadOf`/`url.*.pushInsteadOf`; at exec time the URL git resolved for the push must be one of the owning remote's fetch or push URLs, read without the command's own `-c` settings |
| `delete-merged` | `git push --delete`/`-d` (or `:branch`) to the owning remote of branches whose tip is an ancestor of the owning default branch (`<owning>/<branch>` as fetched on the command line; at exec time the pre-push hook judges git's own remote tip), none of them the default branch, `HEAD` or in `[authority] protected_branches`, all read from the owning remote's default branch as fetched (none fetched: nothing counts as merged); anything else it cannot establish needs `push-force`, which holds `delete-merged` too. Never a forge API call: see `push-force` |
| `push-force` | Every ref deletion or rewrite through a forge API, under every capability set (the guard never judges one merged: it has no remote tip to compare and no compare-and-swap): `gh api` with a DELETE, PATCH or PUT method (any spelling: `-X`, `-XDELETE`, `-iXDELETE`, `--method`) on a path naming `git/refs` (percent-decoded, as written and normalised), `glab api` DELETE on `repository/branches`, `merged_branches` or `tags` (its `--placeholder` values filled in, any other placeholder matching any name), a GraphQL `deleteRef`, `updateRef` or `updateRefs` in a field, or a `graphql` call whose query the guard cannot read; whatever the host or repository variables (`GH_HOST`, `GITLAB_HOST`, `GITLAB_REPO`) and however the program is named (an absolute path too, read by the text guard; the shims cover `gh`/`glab` on PATH). A force push or a remote branch deletion to any remote, the lane's own branch included: `--force`/`-f`, `--force-with-lease`, `--force-if-includes`, `--mirror`, `--prune`, `--delete`/`-d` (and any abbreviation git accepts: `--del`, `--force-w`, …), a `+refspec`, a `:ref` deletion; at exec time also any update git sees as no fast-forward. Grant it with `lane start --allow push-force` or `lane allow <lane> +push-force` (force push and branch deletion need separate authority) |
| *(every push capability)* | A push that would skip the lane's pre-push check: `git push --no-verify` (or an abbreviation: `--no-veri`), `-c hook.…`/`include.…`/`includeIf.…` or `--config-env` of one on a push, `GIT_CONFIG_PARAMETERS`/`GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_n`/`GIT_CONFIG_GLOBAL`/`GIT_CONFIG_SYSTEM` before a push, `git send-pack`/`http-push`; at exec time also a push whose lane hook git would not run with exactly the command lane start gave it (disabled, replaced or removed, in any configuration), or when `git hook list` fails or times out. A long `git push` option the guard does not know is refused as unreadable. Refused naming the first push capability (`push-mirror`, `merge`, `push-force`) the lane lacks |
| `kube-production` | `kubectl`/`helm` against a context or cluster whose name contains `prod`: `--context`, `--kube-context`, `--cluster`, `--kubeconfig`, `KUBECONFIG`, `HELM_KUBECONTEXT`, else the kubeconfig's `current-context` (block or flow YAML, or JSON; a flow value in its contexts the guard cannot read refuses the command); local subcommands (`kubectl config`, `helm template`, `helm repo`, …) and `-h`/`--help` pass, but not `-h` after `--` or after a flag the guard does not know (it may be that flag's value), nor a local-looking subcommand after such a flag |
| *(a delegated grant's scope)* | A capability a lane holds through a [delegated grant](orchestration.md#delegated-grants) holds only while the grant stands and the record's `expires` is ahead, and only in the repository the command acts on when that is one the guard resolves, the grant's own for a grant bound to a path (its worktrees included), and its `[authority] never_delegate` (from the owning remote's default branch as fetched: none fetched, nothing holds) does not name it; a command naming another repository or host (`gh`/`glab -R`, `GH_REPO`, `GH_HOST`, `GITLAB_REPO`, `forge-task -R`, an API path's `repos/O/R` or `projects/P`, a GraphQL call) holds nothing unless it is that repository's own `repo`. Text guard, exec-time shims, pre-push hook and forge-task alike (`lane_auth/scope.py`) |
| *(always refused, coordinators too)* | Shell backgrounding `&` at the top level or nested (`sh -c`, `eval`, `$(…)`, backticks, `<(…)`), distinguished by the lexer from `&&`, `|&`, `&>`, `&>>`, `>&N`, `<&N`, `>&-`, `<&-`, `;&`, quotes, escapes, comments and heredocs. Refused with per-harness guidance (`mux-job`, `mux-service` and the harness's wait mechanism) in lanes and in coordinator root sessions alike. A coordinator (`LOOMATIC_LANE` unset) gets this rule alone: no capability is checked, and text the guard cannot read, or a guard error, is allowed rather than refused. |

One policy, `~/.local/lib/mux/lane_authority.py` (mux component,
`mux/lib/lane_authority.py`, its code in the `lane_auth` package beside it; the shim at the former
`~/.local/lib/herdr/lane_authority.py` is retired by fingerprint), parses the shell text: env prefixes, `&&`/`;`/`|`
chains, reserved words (`{ …; }`, `if …; then …; fi`), wrappers (`env` with `-S`, `exec`, `command`, `nice`, `sudo`, `timeout`/`gtimeout`,
`time`, `stdbuf`, zsh's `noglob`, `nocorrect` and `-`, `busybox`, `lane-heavy`, `safe-run`, `uv run`,
the command after `--` of `mux-job run` and of `mux-service`/`herdr-service start` (and its
hidden `run`), with their `--cwd`; `sudo -D` and `uv --directory`, which run the command in
that directory; `safe-run` up to its first other word, as `pi/bin/safe-run`
reads it; `direnv exec`, which takes no options and runs `DIR
COMMAND…` or, when the path is not a directory, the path itself: both readings are checked,
except when the path is an existing directory named literally (not starting with `~`), the line
is that one command at the top level and no wrapper changes its directory (`--cwd`, `env -C`,
`sudo -D`, `uv --directory`), so a directory named after a tool, shell or wrapper (`direnv exec ./helm helm
template x ./chart`) is only a directory there; elsewhere write it with a trailing slash
(`./helm/`); `direnv edit`, whose `$EDITOR` runs as a bash command line), `trap`,
`bash -c`, `eval`, `$(…)`, `cd`, `git -C`, `--git-dir`/`--work-tree`, `GIT_DIR`/`GIT_WORK_TREE`;
quoted text, heredoc bodies, `case` patterns and `(( … ))` arithmetic are
not commands. Each word keeps its quote state: quoted text is one word, single
quotes expand nothing and `$'…'` is decoded. An unquoted expansion is read both
as zsh leaves it (whole) and as bash does (split on spaces, dropped when empty,
and a word made only of expansions the guard cannot resolve, `$1`, `${X:-}`,
`"$@"` or `$(…)`, dropped), so it cannot shift the words after it.
`export`, `declare`, `typeset`, `local`, `readonly` and `unset` change the
variables it reads; a value it cannot know (`read`, `printf -v`, `mapfile`,
`getopts`, `declare -n`/`-l`/`-u`/`-i`/`-a`, or two readings that disagree) is
an expansion it cannot resolve. It fails closed: what it cannot read with certainty is
refused, whatever the lane holds, never allowed: unbalanced quotes or an
unclosed substitution, more than 8 nested shell readings (`sh -c`, `eval`,
`$(…)`) or more than its check budget, a wrapper option outside that wrapper's
grammar, a non-POSIX shell (csh, tcsh, fish, …) given arguments, a program
word it cannot resolve (an unset variable, `$(…)`, a glob: `$UNSET glab mr
merge 1`) or an empty one (`"" glab …`), a `DIRENV_BASH` it does not read as bash,
an operator or extglob among `case` patterns or a `case` left open, words after
`(( … ))`, a NUL in `$'…'`, and an error while reading
the command. A `git push` in a directory it cannot resolve (a `--cwd`, `cd`,
`git -C`, `sudo -D` or `uv --directory` with an expansion, a glob or a `~` whose
HOME the line changes, one that is not a directory when checked, a directory
that depends on how bash and zsh split an expansion, a `--git-dir`, `--work-tree`,
`GIT_DIR` or `GIT_WORK_TREE` that is no existing directory (a `.git` file for the
git directory), and anything under `herdr-service --machine`, where no `cd`,
`git -C` or `env -C` resolves) needs both
`push-mirror` and `merge`: the guard cannot tell its remote or default branch
(a pre-check: the service window runs it with the lane's pre-push hook anyway,
[below](#exec-time-guard)). Without
them, run the push as its own command from the checkout or with a literal path
(`git -C /path/to/checkout push`), not after `cd "$(git rev-parse --show-toplevel)"`
or a `cd` into a directory the same line creates. An unquoted `$(…)` given as an
option value (`--cwd $(pwd)`) is refused where its grammar then misses the value
(bash may drop it): quote it (`"$(pwd)"`). Not read by the text guard, and
covered at exec time instead (the shims and the pre-push hook run wherever the
lane's commands run, its service windows and `direnv exec` children included):
a `cd` in a subshell, `$(…)`, pipeline, function body or branch that
may not run (`(cd /tmp)`, `X=$(cd /tmp)`, `false && cd /tmp`, `f() { cd /tmp; }`)
moves the directory the guard reads as if it ran; `pushd`/`popd` are not read;
`CDPATH` is not applied to a relative `cd`; zsh's two-word `cd old new`; an
unresolved unquoted expansion that splits into several words (`$1` or `$(…)`
holding `mr merge`), `${X:-word}` whose word is not literal and the other
parameter operators (`${X/a/b}`, `${X#p}`, `${X:0:2}`, `${X^^}`); arrays, namerefs
and variables a sourced file sets; and, for dash, which runs `((cmd))` as two
subshells, a body the guard cannot read (a gated command there is refused). Shells are recognized by name family (`sh`, `bash`
and `rbash`, `dash`, `zsh`, `ksh`, `mksh`/`pdksh`/`oksh`, …, with only a version
or packaging suffix such as `zsh-5.9.2`, `zsh-static`, `bash5`, `ksh93`, so
tools and scripts named after a shell such as `bashunit`, `es-check` or
`rc_check.py` are not shells) and by the file a path or
`PATH` entry resolves to (`./mysh` linking to zsh). The `sh`/`bash`/`dash` option grammars find the `-c` script after
any options: an option word outside a shell's grammar makes
every later word a candidate script. zsh, ksh and the other POSIX-family shells are not
modelled: every word after the shell name is a candidate script, alone and
followed by the words after it (ksh93 runs a first argument that is not a file
as the command line `argv[i] + ' "$@"'`, so a word that leaves a quote open there is refused).
Accepted false refusals, only for commands the prefilter below sends to the guard: a gated or `&`
argument word of zsh or ksh that is not the script (`zsh -c 'echo ok' 'gh pr merge 1'`), such
an argument with an unbalanced quote (`zsh script.zsh "don't"`), a zsh or ksh command with about
500 words, deep nesting, an unlisted wrapper option (`nice --adj 5`), an `env -S` string with
`\`, `$` or `#`, a non-POSIX shell with arguments, and a syntax error. Copies or hard links of a
shell under another name, and launchers that run their arguments (`xargs`, `find -exec`, other
interpreters), are not recognized. Its refusal names the capability and says to ask the
coordinator, who runs the step or restarts the lane with `--allow <cap>` (or,
for background `&`, gives per-harness guidance to use `mux-job` / `mux-service`).
`python3 ~/.local/lib/mux/lane_authority.py check <command…>` shows the verdict
for the current environment. Each harness calls it through a two-tier
prefilter — tier 1 literal keywords (`*push*|*send-pack*|*merge*|*accept*|*forge*task*|*kubectl*|*helm*`,
then the forge API calls `*gh*api*|*glab*api*`, which may delete or rewrite a ref without any of those keywords,
an absolute-path `gh` or `glab` included, plus `*\\u0026*` in the Claude Code and Codex hooks), inside a lane only; then, for lanes and
coordinators alike, tier 2 `*\&*` filtered by `grep -qE '(^|[^&><|;])&([^&>]|$)'` (or JS regex
in Pi; the Antigravity hook first decodes Go `encoding/json`'s `\u0026`, `\u003c` and `\u003e` with
`sed`) so `&&`, `2>&1`, `>&`, `<&`, `&>`, `|&` and `;&` skip without spawning
`python3` — skips commands that cannot match a guarded rule. A coordinator therefore spawns
`python3` only for a payload holding a backgrounding `&` candidate, and the guard reads
`LOOMATIC_LANE` itself to apply every rule (a lane) or the `&` rule alone (a coordinator) (accepted gaps:
shell indirection or quoting such as `X=pu; git ${X}sh` passes the prefilter,
documented in `mux/lib/lane_authority.py`). A lane command the guard fails to read is refused, and so is,
inside a lane, a command the prefilter sends to a guard that cannot decide: a payload the hook cannot read, the
guard file missing, a guard that cannot start, crashes, exits non-zero, exits without confirming it decided (the
shell hooks run it `--framed`: its answer must end with `loomatic-guard-decided`, and a deny is passed on only once
the recorded Python parsed it as exactly the guard's decision and printed it again) or answers anything but its
decision, a hook payload that is not JSON or names no command, or a check past the guard's own 12 s deadline
(`GUARD_DEADLINE_S`, below the hooks' 15 s timeout). The prefilter's `grep` and `sed` run with `LC_ALL=C`, and
inside a lane one that fails sends the command to the guard instead of skipping it. Each refusal is one line naming the cause and the fix (reinstall with the bootstrap). A
coordinator gets the neutral answer in each of these cases (exit 0 or the guard's own status, `ask`, or no
block), so it is never locked out:

- **Claude Code:** a PreToolUse hook on `Bash` in `~/.claude/settings.json`
  (claude component). Verified live with Claude Code 2.1.332: under
  `bypassPermissions` both a PreToolUse deny and `permissions.deny` still block,
  and the hook's deny beats an `allow` rule, so the managed `Bash(gh pr merge *)`
  allow stays for coordinators.
- **Codex:** the same PreToolUse hook on `Bash` in `~/.codex/hooks.json`
  (orchestration component). Codex reports `shell`, `shell_command` and
  `exec_command` as `Bash` and accepts the same deny output. The hook carries
  `"onFailure": "block"` (Codex 0.173+, a per-handler key of a command hook):
  a guard that crashes, exits non-zero or times out inside a lane denies the
  command instead of letting it run, and in a coordinator likewise for a backgrounding `&`
  candidate; any other coordinator command exits 0 at once. Claude Code treats
  a hook that crashes as a non-blocking error, so the hook command itself turns
  a failed guard into exit 2 inside a lane; a hook Claude Code kills at its
  timeout still lets the command run, which the guard's 12 s deadline prevents
  short of an interpreter hanging before it starts.
  Lanes run with `--dangerously-bypass-hook-trust`, so the hook runs without a
  trust prompt; an interactive Codex asks once to trust it, and again whenever
  its definition changes (adding `onFailure` changed its hash). `execpolicy`
  rules cannot read the environment, so they cannot tell a lane from a coordinator.
- **Antigravity:** the `loomatic-lane-authority` group, PreToolUse on
  `run_command`, answering `{"decision":"deny",…}` or `{"decision":"ask"}`.
  The hook always exits 0 with an explicit decision: since agy 1.5.25 a user
  hook that exits non-zero, times out or answers no valid decision fails open
  (agy's bundled hooks docs), so a hook agy kills at its timeout lets the
  command run (docs/principles.md, principle 6, "Still open"). `ask` defers to
  its own permission flow, so lanes under `--dangerously-skip-permissions`
  still run allowed commands. The command is
  read from `toolCall.args.CommandLine` (any `CommandLine`/`command` key).
- **Pi:** `lane-authority.ts` in the local `loomatic-core` package applies the
  same two-tier prefilter (JS regexes) and invokes the guard asynchronously (`spawn`) in its
  `tool_call` handler to block a `bash` tool call with the guard's reason. Pi's
  user `!` commands are the user's own and are not checked.

Every one of them runs the guard on the interpreter the bootstrap records
(`~/.local/lib/loomatic/python3`, `HOOK_PYTHON` in `scripts/harness_config.py`),
never on the `python3` first on `PATH` (3.9 on macOS, too old for the
guard, and Claude Code treats a crashed hook as a non-blocking error). Without it
a command the prefilter sends to the guard fails closed with one line naming the
fix: Claude Code and Codex get exit 2 with it on stderr (a refusal), Antigravity
a `deny` decision carrying it, Pi a block; a directory or a file without the
executable bit at the link counts as missing. Outside a lane (a root session)
every hook answers neutrally when the link is unusable, a backgrounding `&` candidate
included, so the coordinator is never locked out; the line names the command that records the link again (see
the README's bootstrap section). Changing that command once changed each hook's
definition, so an interactive Codex asks once more to trust it.

One more gate does not depend on the harness: `forge-task ready|finish`
refuses inside a lane without `forge-ready` or `forge-finish`, before any
forge call.

## Exec-time guard

The text guard cannot be complete: shell text is too expressive (several
review rounds still left gaps open). The exec-time guard enforces the same
capabilities where the commands execute, inside lanes only:

- **Shims.** `mux/lib/mux_lane/shims` (installed with the lane engine as
  `~/.local/lib/mux/mux_lane/shims`) holds `git`, `gh`, `glab`, `kubectl`,
  `helm` and `direnv`, one script (`lane-shim.sh`) under six names. Lane start puts that directory
  first on PATH and names it in `LOOMATIC_LANE_SHIMS`: the Herdr pane through
  the `lane-env` line, the Rex lane runner before it runs the harness, on this
  machine or a `--machine` one (the guard installed there). Login and
  interactive zsh rebuild PATH (macOS `path_helper`, `brew shellenv`,
  `env.zsh`), Codex runs `zsh -lc` and Claude Code's Bash tool pins the PATH of
  a login interactive zsh in its snapshot, so the managed zsh startup
  (`env.zsh` and the end of `.zshrc`) puts `$LOOMATIC_LANE_SHIMS` first again
  whenever it is set (only lane start sets it, so also with `LOOMATIC_LANE`
  removed), and does nothing outside a lane. A shim finds the real program as
  the first one on PATH outside any directory holding `lane-shim.sh` (never
  itself or another copy, wherever PATH puts them). Only a lane has a shim on
  PATH, so a shim always checks, whatever `LOOMATIC_LANE` says (`env -u
  LOOMATIC_LANE`, `env -i PATH="$PATH"`): a `git` builtin that never pushes
  and runs no command line execs at once in the shell script, unless git is
  told to run a command line of this invocation's own (`-c`/`--config-env`,
  `GIT_CONFIG_PARAMETERS`, a `GIT_CONFIG_COUNT` pair other than the lane
  hook's own, key and value (event `pre-push`, command `<the Python the shim
  runs the guard on: $LOOMATIC_LANE_PYTHON> -I -B
  <the guard beside the shim> pre-push`, enabled `true`, as lane start writes
  them; the guard likewise takes a hook command only on its own interpreter,
  never on whatever the variable names),
  `GIT_ALLOW_PROTOCOL`, `GIT_EXTERNAL_DIFF`, `GIT_SSH_COMMAND`, `GIT_SSH`,
  `GIT_PROXY_COMMAND`, or an editor, pager or askpass variable other than a
  plain `true`, `cat`, `less`, `more`, `vi`, `vim`, `nvim` or `nano`); `push`,
  `send-pack`, `rebase`, `difftool`, `submodule`, `bisect`, aliases, other
  subcommands and every `gh`, `glab`, `kubectl` and `helm` call go to
  `lane_authority.py exec`, which applies the guard's own rules to the real
  argv (gh, glab and git aliases expanded as they expand them, one or two words
  after gh's own flags, glab's first word when it is no glab command, a
  dash-prefixed one included (`glab alias set -- -x 'mr merge'` makes `glab -x`
  one; `glab alias list`, a `!` shell alias read as the command line it
  runs), a shell alias's `$@`/`$*`/`$1`… and their POSIX
  forms (`${1:-word}`, `${1-word}`, `${1:+word}`, `${@:2}`) replaced by its
  arguments; the command lines of `rebase --exec`/`-x` and `difftool
  --extcmd`/`-x`, read with the subcommand's own git 2.56 option table
  (clusters such as `-qx`, attached and separate values, abbreviations
  rebase accepts; an unknown or ambiguous option, or a separate value that
  reads as an option such as `-X -x` or `--onto --`, is refused), of
  `submodule foreach` and `bisect run`, of
  a command-running git setting given for this command (`diff.external`,
  `core.fsmonitor`, `core.sshCommand`, `core.pager`, `pager.*`, editors,
  `credential.helper`, `diff.*.command`/`textconv`, `merge.*.driver`,
  `filter.*`, `difftool.*.cmd`/`mergetool.*.cmd`, `gpg.*program`,
  `remote.*.uploadpack`/`receivepack`, every `hook.*` key of git's
  config-based hooks except the lane hook's own key and value, …) and of the
  variables above, read by the text guard; the `ext::` transport allowed for
  this command (`protocol.ext.allow` or `protocol.allow` other than `never`,
  `GIT_ALLOW_PROTOCOL` naming `ext`) is refused) and execs the program or
  prints the refusal (exit 1). An
  alias, setting or command line it cannot read is refused (fail closed).
  `glab api` is read with its own flag table (booleans `-i`/`--include`,
  `--paginate`, `--silent`; every argument after `--`; `-X`/`--method`
  anywhere, any PUT counting): a PUT whose endpoint, with its `--placeholder`
  names filled in, percent-decoded and read both as written and with `//`,
  `.` and `..` resolved, names `…/merge_requests/<iid>/merge` needs `merge`,
  a segment holding another placeholder (`:branch`, `:id`, an unfilled
  name) matching any name.
- **Isolated Python.** Every exec-time entry point (the shims' `exec` and
  `direnv`, the pre-push hook, `direnv-child`) runs the guard as
  `$LOOMATIC_LANE_PYTHON -I -B`: isolated mode ignores `PYTHONPATH`,
  `PYTHONUSERBASE`, `PYTHONHOME` and `PYTHONSTARTUP` and puts neither the user
  site nor the script's directory on `sys.path`, so no `sitecustomize.py` or
  `usercustomize.py` of the caller's (or of an `.envrc`) runs before the
  guard. The hook commands (Claude Code, Codex, Antigravity) and Pi's bridge
  run it with `-I` too (issue #118), so an inherited `PYTHONPYCACHEPREFIX`
  cannot point it at forged bytecode either; a sync replaces the hook
  commands an earlier one wrote without it. The guard reads its `lane_auth`
  package's sources and pyc files only when they are regular files (a FIFO
  planted there would block the import past the guard's deadline: refused,
  so the hook fails closed), and a module import of `lane_authority.py`
  (the Rex lane runner, `mux-service`) reads it from source when its pyc is
  unreadable, as the entry does for the package.
  The shim adds a few milliseconds per call (about 4 ms on `git rev-parse
  --git-dir`, git 2.56, median of 50); a coordinator has no shim and pays nothing.
- **Pre-push hook.** A shim alone does not cover pushes: git puts its own
  `libexec/git-core` (which holds a `git`) first on PATH for what it runs, so a
  shell alias, `rebase --exec` or `submodule foreach` reaches the real git, and
  an absolute path skips PATH. Lane start therefore adds a config-based
  pre-push hook (`hook.loomatic-lane-guard.event`/`.command`/`.enabled=true`)
  through `GIT_CONFIG_COUNT`/`GIT_CONFIG_KEY_n`/`GIT_CONFIG_VALUE_n`, after the
  settings already there (none is replaced; git keeps the last value of a key,
  so an earlier `enabled=false` or another command loses), reading the count as
  git does (`strtoul`: ` 0` and `+0` are 0; a count git refuses, or pairs
  that stop short, make git die, and are left alone); when
  `GIT_CONFIG_PARAMETERS` is set, which git reads after those pairs, its
  command and `enabled=true` end it too. git runs it, beside the repository's own
  pre-push hook, for every push from the lane however it is started, with
  git's own remote, URL and resolved ref updates: another remote needs
  `push-mirror` (the URL git resolved, `pushurl`, `insteadOf` and
  `pushInsteadOf` applied, must be one of the owning remote's own, read
  without the command's `-c` settings), the owning remote's default branch
  `merge`, a deletion or an update that is not a fast-forward `push-force`; a
  push into the same repository (`git push .`) is local. No repository or
  global git configuration changes. The `git` shim refuses what would skip it
  (see the table) and asks git itself (`git hook list pre-push`, `git config`)
  whether the hook would run with exactly the command lane start gave it; only
  a git without `git hook list` leaves the command-line rules as the
  exec-time check, and any other error or a timeout refuses.
- **Service windows.** A `mux-service`/`herdr-service` window runs its command
  through the service's runner in the multiplexer's environment, not the
  lane's. A start from a lane (`LOOMATIC_LANE`, or with it removed: a local
  lane record naming the caller's `REX_BLOCK`/`HERDR_PANE_ID`,
  `LOOMATIC_LANE_SHIMS`, `LOOMATIC_LANE_PYTHON`, `LOOMATIC_LANE_GENERATION`,
  a PATH entry holding `lane-shim.sh` or any key of the lane's hook in
  `GIT_CONFIG_KEY_n`) records the lane (`lane`: its name, or `(unnamed)` when
  it is gone) in the service record, and the runner (Rex `run`; Herdr's `run`,
  typed in the pane) gives the command, on every run and respawn, the lane's
  `LOOMATIC_LANE` (never empty), an empty `LOOMATIC_LANE_ALLOW`,
  `LOOMATIC_LANE_SERVICE=1`, its shims first on PATH and its
  pre-push hook (`lane_authority.service_env`, from the guard installed on
  that machine; on Rex the login shell left in the window afterwards keeps
  them too). The start is refused when that guard cannot be set up (no
  `lane_authority.py` beside `mux_shared.py`, a shim missing, Python older
  than 3.11), and a runner that cannot set it up does not run the command
  (exit 126). `restart` keeps the recorded lane; a lane restarting any
  service gives it its own. With `herdr-service --machine` (Rex has none)
  (given as `--machine` or any abbreviation argparse accepts: `--m`,
  `--mac=`) the lane goes to the other machine's `herdr-service` as the hidden
  `--lane-guard=<name>` option on `start` and `restart` (a `--lane-allow`
  an older caller sends is ignored): that one records it and sets the guard up
  from its own
  installation, refusing the start when it cannot, and an older one, which
  does not know the options, refuses the start (argparse). A service window
  is outside the lane's process tree, so its commands hold no capability
  (like a `mux-job`): a gated step in a service is refused there whatever the
  lane holds, and belongs in the lane itself. No caller's allow list is
  trusted or forwarded; `lane allow` (and every other coordinator command)
  refuses inside the window, as `forge-task ready|finish` does
  (`LOOMATIC_LANE_SERVICE`).
- **`direnv exec`.** `direnv exec DIR COMMAND…` runs COMMAND in the
  environment DIR's `.envrc` builds, whose PATH may put its own entries (a
  `git` or `gh` of its own) before the shims, and may drop the hook's
  `GIT_CONFIG_*` pair. The `direnv` shim (`lane_authority.py direnv`) makes
  direnv run the guard's `direnv-child` instead, with the lane's Python, which
  puts the shims first and the pre-push hook back (`lane_exec_env`, never a
  second pair) in that environment, drops the bash functions it exports under a
  shim's name (`export -f gh`: `BASH_FUNC_gh%%`, which a bash child would run
  before PATH) and execs COMMAND found on the new PATH, as
  direnv would; given a path that is no directory (`direnv exec FILE ARGS…`,
  cleaned as direnv's `filepath.Clean`), it runs FILE through `direnv-child`
  with the `.envrc` of FILE's directory, as direnv does. Other direnv calls
  run unchanged: `direnv edit`'s `$EDITOR` runs in the caller's own
  environment, shims first.

Covered at exec time, whatever the text guard reads: every known text gap
(`eval --`, `time` before `!`, `{`,
`while` or `repeat`, `coproc`, double-quote lexer desyncs, unquoted heredoc
bodies, `emulate sh -c`),
nested shells and launchers (`eval`, `sh -c`, `bash -c`, `zsh -c`, `xargs`,
`find -exec`, `env`, `nohup`, `timeout`), shell indirection such as
`X=pu; git ${X}sh`, git, gh or glab aliases (shell aliases that run their
arguments too), the second review of PR #41's text-guard bypasses (a `cd` in a
subshell, pipeline, branch or function, `pushd` and `CDPATH`, `uv --directory`,
a `--git-dir`/`GIT_DIR` the text guard cannot resolve, an
unresolved or elided expansion before the subcommand: `gh $1 pr merge`, `glab
${UNSET:-} mr merge`, `env -u "$A" $B gh …`) where they reach a shimmed
program or a push, in the lane, in its service windows and under `direnv exec`
(`scripts/test_lane_exec_guard.py`, `ServiceAndDirenvTests`), a `gh api` method hidden behind another flag's value
(`-X PUT -t --method=GET`), command lines git runs for `-c`/`--config-env`/
`GIT_CONFIG_*` settings or its command variables, and a lane that removes
`LOOMATIC_LANE`, rewrites `LOOMATIC_LANE_ALLOW`, hides its state directory
(`XDG_STATE_HOME`, `HOME`) or names a sibling lane's pane or name.

Not enforced at exec time, and why (each is friction the text guard may
still catch when the text names it literally):

- A program started by absolute or relative path (`/opt/homebrew/bin/gh pr
  merge`, `/usr/bin/kubectl`, `direnv exec ./glab mr merge 1` run where
  `./glab` is the program, an `$EDITOR` naming one) or with PATH replaced
  (`sudo`'s `secure_path`, `env -P`, a login `bash -l`, a PATH without the
  shims, an `eval "$(direnv export bash)"`, a shell startup file such as
  `BASH_ENV` that an `.envrc` sets, an exported bash function under another
  name that runs a program by path), and a `direnv` started by path (no shim
  rewrites its `exec`): it skips the shims. A push
  stays covered by the pre-push hook, but not one that also skips the hook:
  `/usr/bin/git push --no-verify`, `env -u GIT_CONFIG_COUNT /usr/bin/git push`,
  and `git send-pack`/`http-push` by absolute path (they never run a pre-push
  hook; the text guard still refuses them when the command names them: its
  prefilter matches `send-pack`, and `http-push` through `push`).
- `--no-verify` given to a git that git itself runs (git-core first on its
  PATH): a shell alias, `rebase --exec`, `difftool -x`, `submodule foreach`,
  `bisect run` or a command-running setting whose command line hides it from
  the text guard (a script file, or indirection the text guard cannot
  expand: a shell alias's parameter expansion whose word holds a quote, brace
  or `$`, `${10}`, `shift`, `set --`, a variable it assigns), and command
  lines git runs that the exec check does not read:
  command-running settings written to a configuration file (`git config
  diff.external …`, `hook.<name>.command` or `protocol.ext.allow` in the
  repository, `GIT_CONFIG_GLOBAL`, an `include.path`),
  repository hooks and `core.hooksPath`, command-running options of other
  subcommands (`fetch`/`clone`/`ls-remote --upload-pack`, `archive --exec`,
  `grep -O`, `filter-branch --*-filter`, `send-email --*-cmd`), and an editor
  or pager that is an interpreter given a file the lane wrote (`GIT_EDITOR=sh
  git commit -e`).
- A lane that edits a lane record (its own, or one in a state directory it
  names with `XDG_STATE_HOME`) or replaces the multiplexer program or socket a
  record names (both belong to the same user: open without OS-level
  separation), puts a fake `rex`/`herdr` first on PATH or behind the
  multiplexer's socket variables against a legacy record (one without a
  `multiplexer` route, written by an older lane start: closed for every lane
  started since), types into a privileged
  sibling's pane or traces it, points the variable the shim runs the guard on
  (`LOOMATIC_LANE_PYTHON`) at another program
  (isolated mode covers the interpreter's environment, not a different
  interpreter; the variable alone never makes a hook the guard), or
  rewrites the repository's own configuration
  (`remote.origin.url`, a persistent `pushurl`, the remote-tracking ref the
  forge policy is read from, `git update-ref refs/remotes/origin/…`, or
  `.agents/forge.toml` in a worktree with no such ref) or the user's (`GIT_CONFIG_GLOBAL`, `HOME`). A command the lane
  runs outside its own process tree (a `mux-job`, a daemon) holds no
  capability at all (fail closed).
- A service started without any lane marker (`env -i mux-service start …`,
  or PATH, every `LOOMATIC_LANE*`, the hook's keys and the pane variables all
  removed) is a coordinator's
  (the text guard still reads a literal one), as is a lane's direct `ssh` to
  another machine; a service record the lane edits (its `lane` removed before
  a respawn, the same class as an edited lane record); the shell a service
  pane keeps after a coordinator's service (a lane service's post-exit shell
  carries the lane's guard, on Rex and Herdr alike; the lane guard refuses
  `herdr-service`'s hidden `shell` action on purpose, a shell it cannot see);
  and what an `.envrc`
  itself runs while direnv loads it (a script the lane wrote).
- gh or glab extensions and other forge clients: only credentials stop them.
- `forge-task ready|finish` is enforced by forge-task itself, before any forge
  call; it has no shim: it runs by path through Python (`python3
  …/forge_task.py`, no `forge-task` command on PATH), which a PATH shim never
  sees. `python3 ~/.local/lib/mux/lane_authority.py exec …`,
`pre-push`, `lane-env`, `direnv` and `direnv-child` are its entry points; `scripts/test_lane_exec_guard.py`
tests them with fake programs.
