"""Where a delegated grant's capabilities hold (#116, PR #135 review): the guard's scope rules (GrantScope, a mixin
of Guard).

A lane whose records carry a delegated grant (lane_auth/grants.py record_scope) holds those capabilities only in a
repository where the grant and the repository both allow them, judged when the command runs (the text guard, the
exec-time shims and pre-push hook, and forge-task's own mirror of these rules, forge/lanes.py):

- the repository the command acts on is one the guard resolves (a directory it cannot resolve, another machine
  or no repository: nothing holds there);
- a grant bound to a repository (`repo` a path) holds in that repository only, its linked worktrees included
  (the same common git directory);
- the repository's `[authority] never_delegate` (GitRules.authority_policy: its owning remote's default branch as
  fetched, never the worktree's file) does not name the capability; no such ref fetched, or a policy that cannot be
  read: nothing holds there (fail closed);
- a command naming a repository of its own (gh -R/--repo or GH_REPO, glab -R/--repo or GITLAB_REPO, forge-task
  -R, an api endpoint's repos/<owner>/<repo> or projects/<project>, another forge host through GH_HOST or
  GITLAB_HOST) names the repository's own `repo`, else nothing holds (it cannot read that repository's policy).

A lane without a grant on its records (scope None) is not narrowed here: its records alone decide, as before.
"""
from __future__ import annotations

import os
import subprocess

from .base import GIT_TIMEOUT, Refusal
from .guard_git import PolicyError

# Variables that make gh or glab act on another repository or host than the one the command runs in.
GH_TARGET_VARS = ("GH_REPO", "GH_HOST")
GLAB_TARGET_VARS = ("GITLAB_REPO", "GL_REPO", "GITLAB_HOST", "GL_HOST", "GITLAB_URI")


def never_delegated(config: dict) -> set[str] | None:
    """The policy's `[authority] never_delegate`, lowercased; None when malformed (every capability: fail closed)."""
    authority = config.get("authority", {})
    names = authority.get("never_delegate", []) if isinstance(authority, dict) else None
    if not isinstance(names, list) or not all(isinstance(name, str) for name in names):
        return None
    return {name.strip().lower() for name in names}


class GrantScope:
    """The scope rules of Guard (its __init__ sets self.scope: None for a lane without a delegated grant, else the
    repository of each grant on its records, "*" for any)."""

    scope: tuple[str, ...] | None

    def here(self) -> str | None:
        """The directory the command being read runs in, None when the guard cannot resolve it."""
        return None if self.unresolved or self.remote else self.cwd  # type: ignore[attr-defined]

    def scoped(self, refusal: Refusal | None, where: str | None, target: str | None = None) -> Refusal | None:
        """The refusal as this lane meets it in `where`: unchanged when the lane does not hold its capability, has no
        grant to narrow it, or holds it there; else the same refusal with why it does not hold there (Refusal.scope).
        `target`: the repository the command names of its own ("" one the guard cannot read), None for none."""
        if (refusal is None or refusal.capability is None or refusal.scope
                or refusal.capability not in self.allowed or self.scope is None):  # type: ignore[attr-defined]
            return refusal
        why = self.out_of_scope(refusal.capability, where, target)
        return Refusal(refusal.capability, refusal.what, why) if why else refusal

    def out_of_scope(self, capability: str, where: str | None, target: str | None) -> str | None:
        """Why the lane's delegated grant does not let it use `capability` in `where` (module docstring), or None."""
        if where is None or not os.path.isdir(where):
            return "it runs in a directory the guard cannot resolve, where a delegated grant holds nothing"
        common = self.common_dir(where, own=False)
        if common is None:
            return f"{where} is no repository, where a delegated grant holds nothing"
        for repo in self.scope or ():
            if repo != "*" and (not repo or self.common_dir(repo, own=True) != common):
                return f"its delegated grant holds only in {repo or 'a repository it cannot read'}"
        try:
            policy = self.authority_policy(where)  # type: ignore[attr-defined]
        except PolicyError as error:
            return f"the repository's authority policy cannot be read ({error}), so a delegated grant holds nothing"
        if policy is None:
            return ("the repository's authority policy is not fetched (no refs/remotes/origin/HEAD or main), so a "
                    "delegated grant holds nothing there")
        never = never_delegated(policy)
        if never is None or capability in never:
            return f"{capability} is never delegated in that repository ([authority] never_delegate)"
        if target is not None:
            repo = policy.get("repo")
            if not target or not isinstance(repo, str) or repo.strip().lower() != target.strip().lower():
                return (f"it names another repository or host ({target or 'one the guard cannot read'}) than the one "
                        f"it runs in ({repo if isinstance(repo, str) else 'no repo in its policy'})")
        return None

    def common_dir(self, path: str, *, own: bool) -> str | None:
        """The common git directory of the repository at `path` (shared by its worktrees), resolved; None outside
        one. `own`: that path's own repository (a grant's), read without the command's git options or GIT_*
        variables; else the repository the command acts on there (its --git-dir, GIT_DIR and the like applied)."""
        if own:
            environ = {key: value for key, value in self.environ.items()  # type: ignore[attr-defined]
                       if not key.startswith("GIT_")}
            argv = [self.git_program, "-C", path]  # type: ignore[attr-defined]
        else:
            environ = {**self.environ, **self.git_env}  # type: ignore[attr-defined]
            argv = [self.git_program, "-C", path, *self.repo_options]  # type: ignore[attr-defined]
        try:
            done = subprocess.run([*argv, "rev-parse", "--path-format=absolute", "--git-common-dir"],
                                  capture_output=True, text=True, timeout=GIT_TIMEOUT, check=False,
                                  stdin=subprocess.DEVNULL, env=environ)
        except (OSError, subprocess.SubprocessError):
            return None
        out = done.stdout.strip()
        return os.path.realpath(out) if done.returncode == 0 and out else None

    def named_target(self, values: list[str], env: dict[str, str] | None, names: tuple[str, ...]) -> str | None:
        """The repository or host a gh, glab or forge-task command names of its own: its flag values, else the first of
        `names` set by the line or the environment (a host variable: "" as a repository the guard cannot read)."""
        if values:
            return values[0] if len(set(values)) == 1 else ""
        variables = {**getattr(self, "variables", {}), **(env or {})}
        for name in names:
            if variables.get(name):
                return variables[name] if name.endswith("_REPO") else ""
        return None
