"""The lane authority guard's code, behind its entry point and facade mux/lib/lane_authority.py (installed as
~/.local/lib/mux/lane_authority.py, with this package beside it), which loads it by path and re-exports every name.

Modules, each importing only the ones before it:
  base        capabilities, Refusal, Uncheckable and the limits and messages of the readings
  lexer       shell text split into simple commands, the backgrounding `&` found
  words       assignments and the two readings of a word's unquoted expansions
  wrappers    shells, the scripts they run, and the program a wrapper runs
  git_args    git push options and refspecs, git configuration and the command lines git runs
  kubeconfig  the YAML the guard reads (gh's alias scalars, kubeconfigs)
  forges      gh and glab argvs, merge endpoints, ref writes and alias lists
  grants      delegated authority grants: their records, the never-grantable set, a record's grant and expiry
  lanes       the lane's capabilities and grant scope from its records, and the record bound to the caller
              (exec_lane)
  exec_env    the lane's exec-time environment (shims, pre-push hook) for a harness or a service
  guard_git   Guard's git push rules (GitRules)
  guard_exec  Guard's exec-time readings (ExecReadings)
  scope       where a delegated grant's capabilities hold (GrantScope)
  guard       Guard: one reading of shell text or of a real argv
  reasons     refusal_reason, the coordinator's `&` rule and the refusal messages
  cli         the hook adapters and exec-time entry points lane_authority.py runs
"""
