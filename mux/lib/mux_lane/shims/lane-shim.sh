# shellcheck shell=sh
# The exec-time lane authority guard, sourced by the git, gh, glab, kubectl, helm and direnv shims in this
# directory. `lane start` puts this directory first on PATH only inside a delegated lane (LOOMATIC_LANE set;
# LOOMATIC_LANE_SHIMS names it, and the managed zsh startup keeps it first); a coordinator never has it. So a shim
# that runs is a lane's, whatever LOOMATIC_LANE now says (`env -u LOOMATIC_LANE`, `env -i` still check).
#
# 1. The real program: the first NAME on PATH outside any directory holding this file, so neither this shim
#    nor another copy of it, wherever PATH puts them and however often.
# 2. A git subcommand that needs no capability (a builtin that never pushes and runs no command line): exec it
#    at once (no Python), unless git is told to run a command line of this invocation's own (-c/--config-env,
#    GIT_CONFIG_PARAMETERS, a GIT_CONFIG_COUNT pair other than the lane hook's own key and value,
#    GIT_ALLOW_PROTOCOL, or a command variable such as GIT_EXTERNAL_DIFF or an editor or pager other than a
#    plain known one): its own git runs past PATH.
# 3. direnv: lane_authority.py `direnv` runs `direnv exec`'s command through `direnv-child`, which puts this
#    directory first on PATH again in the environment the .envrc built (any other direnv call runs unchanged).
# 4. Otherwise mux/lib/lane_authority.py `exec` checks the real argv against the same capability map as the
#    text guard (the allow list of the lane's own record, bound to this process tree; none: no capability) and
#    execs the real program, or prints the refusal and exits 1. Friction against mistakes, not a security
#    boundary.
_lane_name=${0##*/}
_lane_real=
_lane_ifs=$IFS
IFS=:
set -f
for _lane_entry in $PATH; do
  [ -n "$_lane_entry" ] || continue
  [ -f "$_lane_entry/lane-shim.sh" ] && continue
  if [ -f "$_lane_entry/$_lane_name" ] && [ -x "$_lane_entry/$_lane_name" ]; then
    _lane_real=$_lane_entry/$_lane_name
    break
  fi
done
set +f
IFS=$_lane_ifs
if [ -z "$_lane_real" ]; then
  echo "$_lane_name: command not found (the lane shim found no real $_lane_name on PATH)" >&2
  exit 127
fi
# The one Python the guard runs on, chosen once: the lane's (LOOMATIC_LANE_PYTHON, honored below only when it is
# the recorded interpreter itself), else the one the Loomatic bootstrap recorded, never a python3 on PATH that may be
# too old. The git fast path below takes
# the lane hook's command only with this same interpreter, as the guard takes it only with its own
# (lane_hook_commands): a hook on another interpreter is never the guard (security review of PR #160, B1).
_lane_python=${LOOMATIC_LANE_PYTHON:-$HOME/.local/lib/loomatic/python3}
if [ "$_lane_name" = git ]; then
  _lane_skip=
  _lane_sub=
  _lane_check=
  for _lane_arg; do
    if [ -n "$_lane_skip" ]; then
      _lane_skip=
      continue
    fi
    case $_lane_arg in
      -c | --config-env) _lane_skip=1 _lane_check=1 ;;
      --config-env=*) _lane_check=1 ;;
      -C | --git-dir | --work-tree | --namespace | --attr-source) _lane_skip=1 ;;
      -*) ;;
      *)
        _lane_sub=$_lane_arg
        break
        ;;
    esac
  done
  # A command line git would run for this invocation: the check reads it.
  # GIT_ALLOW_PROTOCOL may allow the ext:: transport, which runs a command line (final check R3-3).
  if [ -n "${GIT_CONFIG_PARAMETERS-}${GIT_EXTERNAL_DIFF-}${GIT_SSH_COMMAND-}${GIT_SSH-}${GIT_PROXY_COMMAND-}${GIT_ALLOW_PROTOCOL-}" ]; then
    _lane_check=1
  fi
  for _lane_arg in "${GIT_PAGER-}" "${GIT_EDITOR-}" "${GIT_SEQUENCE_EDITOR-}" "${GIT_ASKPASS-}" "${SSH_ASKPASS-}" \
    "${EDITOR-}" "${VISUAL-}" "${PAGER-}"; do
    case ${_lane_arg##*/} in
      "" | true | false | : | cat | less | more | vi | vim | nvim | nano) ;;
      *) _lane_check=1 ;;
    esac
    case $_lane_arg in *[!A-Za-z0-9_./:-]*) _lane_check=1 ;; esac
  done
  case ${GIT_CONFIG_COUNT-} in
    "" | *[!0-9]*) [ -z "${GIT_CONFIG_COUNT-}" ] || _lane_check=1 ;;
    *)
      if [ "${#GIT_CONFIG_COUNT}" -gt 2 ]; then
        _lane_check=1
      else
        # Only the lane's own hook entries, key and value as lane_exec_env writes them, stay on the fast path
        # (final check R3-2): its event is pre-push, its command runs this guard (the file the shim's own
        # check runs, written as lane_exec_env writes it: the Python this shim runs the check on, chosen above,
        # isolated (-I -B), and the path beside the shims) and it is enabled. The hook is loomatic-lane-guard;
        # anything else (another value, key case or hook, such as the former hook of a lane started before the
        # rename) goes to the check.
        _lane_dir=${0%/*}
        _lane_hook="$_lane_python -I -B ${_lane_dir%/mux_lane/shims}/lane_authority.py pre-push"
        _lane_index=0
        _lane_val=
        while [ "$_lane_index" -lt "$GIT_CONFIG_COUNT" ]; do
          eval "_lane_arg=\${GIT_CONFIG_KEY_$_lane_index-} _lane_val=\${GIT_CONFIG_VALUE_$_lane_index-}"
          case $_lane_arg in
            hook.loomatic-lane-guard.event)
              [ "$_lane_val" = pre-push ] || _lane_check=1
              ;;
            hook.loomatic-lane-guard.command)
              [ "$_lane_val" = "$_lane_hook" ] || _lane_check=1
              ;;
            hook.loomatic-lane-guard.enabled)
              [ "$_lane_val" = true ] || _lane_check=1
              ;;
            *) _lane_check=1 ;;
          esac
          _lane_index=$((_lane_index + 1))
        done
      fi
      ;;
  esac
  # Builtins that never push (an alias cannot shadow a builtin): no capability, no Python. push, send-pack,
  # http-push, aliases, rebase/difftool/submodule/bisect (--exec, --extcmd, foreach and run hand a shell its own
  # git) and other commands go to the check.
  [ -n "$_lane_check" ] && _lane_sub=-
  case $_lane_sub in
    "" | add | am | annotate | apply | archive | blame | branch | bundle | cat-file | check-attr | \
      check-ignore | check-ref-format | checkout | cherry | cherry-pick | clean | clone | column | commit | \
      commit-tree | config | count-objects | credential | describe | diff | diff-files | diff-index | diff-tree | \
      fetch | fetch-pack | for-each-ref | format-patch | fsck | gc | grep | hash-object | help | hook | \
      index-pack | init | interpret-trailers | log | ls-files | ls-remote | ls-tree | maintenance | merge | \
      merge-base | merge-file | merge-tree | mktree | mv | name-rev | notes | pack-objects | pack-refs | \
      prune | pull | range-diff | read-tree | reflog | remote | repack | replace | rerere | reset | \
      restore | rev-list | rev-parse | revert | rm | shortlog | show | show-ref | sparse-checkout | stash | \
      status | stripspace | switch | symbolic-ref | tag | unpack-objects | update-index | \
      update-ref | var | verify-commit | verify-tag | version | whatchanged | worktree | write-tree)
      exec "$_lane_real" "$@"
      ;;
  esac
fi
# None usable refuses (exit 2). Isolated (-I): no PYTHONPATH, PYTHONUSERBASE or PYTHONHOME of the caller's, so no
# sitecustomize or usercustomize runs first.
if [ ! -f "$_lane_python" ] || [ ! -x "$_lane_python" ]; then
  printf '%s\n' "$_lane_name: lane guard: no Python 3.11+ at $_lane_python: rerun the Loomatic bootstrap with Python 3.11+" >&2
  exit 2
fi
# LOOMATIC_LANE_PYTHON counts only when it is the very interpreter the bootstrap recorded (the same file, through
# any link): the lane's environment is the lane's to change, so a wrapper named there would run the real program
# without the guard (system review carbon-b F1). Anything else refuses (exit 2), never falls back to running it.
if [ -n "${LOOMATIC_LANE_PYTHON-}" ] && ! [ "$_lane_python" -ef "$HOME/.local/lib/loomatic/python3" ]; then
  printf '%s\n' "$_lane_name: lane guard: LOOMATIC_LANE_PYTHON ($_lane_python) is not the interpreter the Loomatic bootstrap recorded at $HOME/.local/lib/loomatic/python3, so the guard does not run on it (fail closed): start the lane again" >&2
  exit 2
fi
# direnv: `exec` runs the guard's direnv-child in the environment the .envrc built, which puts this directory
# first on PATH again before it execs the command (lane_authority.py direnv); any other direnv call runs unchanged.
if [ "$_lane_name" = direnv ]; then
  exec "$_lane_python" -I -B "${0%/*}/../../lane_authority.py" direnv "$_lane_python" "$_lane_real" "$@"
fi
exec "$_lane_python" -I -B "${0%/*}/../../lane_authority.py" exec "$_lane_name" "$_lane_real" "$@"
