"""Guard's git push rules (GitRules): the push a git command line makes, the remote it reaches and the capability
it needs, from the repository the command runs in.
"""
from __future__ import annotations

import os
import subprocess
from collections.abc import Iterator
from pathlib import Path

from .base import GIT_TIMEOUT, PUSH_CAPABILITIES, Refusal
from .git_args import GIT_CONFIG_ENV, GIT_CONFIG_ENV_PAIRS, Push, ZERO_OID, normalize, parse_push


# Where the guard reads the repository's forge policy: the owning remote's default branch as last fetched, never the
# lane's writable worktree when that branch is here (system review carbon-b F2, as forge-task reads it, #183).
POLICY_FILE = ".agents/forge.toml"
POLICY_REMOTE = "origin"
POLICY_REFS = (f"refs/remotes/{POLICY_REMOTE}/HEAD", f"refs/remotes/{POLICY_REMOTE}/main")


class PolicyError(Exception):
    """The repository's forge policy cannot be read (not valid TOML): every push that needs it is refused."""


def protected_branches(config: dict) -> set[str] | _Everything:
    """The policy's `[authority] protected_branches`: never deleted with delete-merged. A malformed table or list
    protects every branch (fail closed)."""
    authority = config.get("authority", {})
    names = authority.get("protected_branches", []) if isinstance(authority, dict) else None
    if not isinstance(names, list) or not all(isinstance(name, str) for name in names):
        return _Everything()
    return set(names)


class _Everything:
    """A protected-branch set holding every name (a malformed policy)."""

    def __contains__(self, item: object) -> bool:
        return True


def deleted_branches(push: Push) -> list[tuple[str, bool]] | None:
    """The branches a push only deletes, as (name, written without refs/heads/): `--delete` with plain names, or
    `:dst` refspecs. None when it forces anything else (--force, --force-with-lease, --force-if-includes, --mirror,
    --prune, a +refspec), pushes every branch or tag, or deletes a ref that is no branch (refs/tags/..., HEAD)."""
    if push.flags & {"--force", "--force-with-lease", "--force-if-includes", "--mirror", "--prune", "--all",
                     "--branches", "--tags"}:
        return None
    if any(spec.startswith("+") for spec in push.refspecs):
        return None
    if "--delete" in push.flags:
        if any(":" in spec for spec in push.refspecs):
            return None
        targets = list(push.refspecs)
    else:
        targets = [spec[1:] for spec in push.refspecs if spec.startswith(":")]
    if not targets:
        return None
    deleted: list[tuple[str, bool]] = []
    for target in targets:
        if target.startswith("refs/heads/"):
            deleted.append((target[len("refs/heads/"):], False))
        elif target.startswith("refs/") or target in ("", "HEAD", "@") or target.startswith("-"):
            return None
        else:
            deleted.append((target, True))
    return deleted


class GitRules:
    """Guard's git push rules (a mixin of Guard, whose __init__ sets the state they read)."""

    # ---------------------------------------------------------------- git push

    def run_git(self, cwd: str, *args: str, environ: dict[str, str] | None = None) -> str | None:
        try:
            result = subprocess.run([self.git_program, "-C", cwd, *self.repo_options, *args], capture_output=True,
                                    text=True, timeout=GIT_TIMEOUT, check=False,
                                    env={**(self.environ if environ is None else environ), **self.git_env})
        except (OSError, subprocess.SubprocessError):
            return None
        return result.stdout.strip() if result.returncode == 0 else None

    def git_globals(self, args: list[str], env: dict[str, str] | None = None
                    ) -> tuple[str | None, list[str], int, list[str], bool]:
        """git's own options before its subcommand: (the directory it runs in, None when the guard cannot resolve
        it, its `-c`/`--config-env` settings, the subcommand's index, its --git-dir/--work-tree as absolute
        options, whether one of those is no existing directory (a .git file for --git-dir) from there)."""
        cwd: str | None = None if self.unresolved else self.cwd
        configs: list[str] = []
        repository: list[str] = []
        named: list[tuple[str, str]] = []
        index = 0
        while index < len(args) and args[index].startswith("-"):
            word = args[index]
            name, has_value, value = word.partition("=")
            if word == "-C" and index + 1 < len(args):
                cwd = self.directory(cwd, args[index + 1], env)
                index += 2
            elif word in ("-c", "--config-env") and index + 1 < len(args):
                configs.append(args[index + 1])
                index += 2
            elif name == "--config-env" and has_value:
                configs.append(value)
                index += 1
            elif name in ("--git-dir", "--work-tree") and (has_value or index + 1 < len(args)):
                named.append((name, value if has_value else args[index + 1]))
                index += 1 if has_value else 2
            elif word in ("--namespace", "--attr-source", "--exec-path") and index + 1 < len(args):
                index += 2 if word != "--exec-path" else 1  # --exec-path alone prints it
            else:
                index += 1
        for name, path in named:  # relative to the directory git ends up in (after every -C)
            resolved = None if cwd is None else self.directory(cwd, path, env, file_ok=name == "--git-dir")
            if resolved is None:
                return cwd, configs, index, repository, True
            repository.append(f"{name}={resolved}")
        return cwd, configs, index, repository, False

    def line_env(self, env: dict[str, str]) -> dict[str, str | None]:
        """The environment this line gives the command beyond the guard's own: its prefix assignments, and the
        variables the line set (export, X=...) or removed (unset: None) before it."""
        changed: dict[str, str | None] = {key: self.variables.get(key) for key in set(self.variables) | set(self.environ)
                                          if self.variables.get(key) != self.environ.get(key)}
        return {**changed, **env}

    def git(self, args: list[str], env: dict[str, str]) -> Refusal | None:
        """The first push rule this git command line breaks that the lane does not hold (None: none)."""
        cwd, configs, index, repository, lost = self.git_globals(args, env)
        if index >= len(args):
            return None
        if args[index] in ("send-pack", "http-push"):  # plumbing that pushes without any pre-push hook
            return self.unchecked_push(f"git {args[index]}, which pushes without the lane's pre-push check")
        if args[index] != "push":
            return None
        push = parse_push(args[index + 1:])
        cwd = None if lost else cwd  # an unresolved --git-dir or --work-tree: the remote is unknown
        line = self.line_env(env)
        git_env: dict[str, str] = {}
        for key in ("GIT_DIR", "GIT_WORK_TREE"):  # set or removed by the line: resolved from where git runs
            if key in line:
                value = line[key]
                path = None if cwd is None or not value else self.directory(cwd, value, env, file_ok=key == "GIT_DIR")
                if path is None:
                    cwd = None
                    break
                git_env[key] = path
        saved = self.repo_options, self.git_env
        self.repo_options = repository
        self.git_env = git_env
        try:
            for refusal in self.push_rules(cwd, configs, push, line):
                if refusal.capability not in self.allowed:
                    return refusal
        finally:
            self.repo_options, self.git_env = saved
        return None

    def push_rules(self, cwd: str | None, configs: list[str], push: Push, env: dict[str, str | None] | None = None
                   ) -> Iterator[Refusal]:
        """Every push rule a `git push` command line breaks, in order: push-mirror (another remote, or
        configuration that redirects the push), merge, push-force, and a push that would skip the lane's
        pre-push check. In a directory the guard cannot resolve (cwd None: a --cwd, cd or git -C it cannot
        expand or that is no directory now, another machine) it cannot tell the remote or the default branch:
        the push needs both push-mirror and merge (behind mux-service or direnv exec nothing else checks it)."""
        keys = [setting.split("=", 1)[0].lower() for setting in configs]
        redirect = next((key for key in keys if (key.startswith("remote.") and key.endswith((".url", ".pushurl")))
                         or (key.startswith("url.") and key.endswith((".insteadof", ".pushinsteadof")))), None)
        if redirect:
            yield Refusal("push-mirror", f"git push -c {redirect}, which can send the push to another remote")
        repository = push.repository
        config: dict | None = None
        kind = owning = default = None
        if (cwd is None or not os.path.isdir(cwd)) and repository != ".":
            where = (f"in {self.unresolved or 'its git -C, --git-dir, --work-tree, GIT_DIR or GIT_WORK_TREE directory'}"
                     ", which the guard cannot resolve")
            yield Refusal("push-mirror", f"a git push {where} (it cannot tell the remote)")
            yield Refusal("merge", f"a git push {where} (it cannot tell the default branch)")
        elif cwd is not None and os.path.isdir(cwd):
            checked = self.checked_policy(cwd)
            if isinstance(checked, list):  # the policy cannot be read: fail closed
                yield from checked
            else:
                config = checked
                owning = self.policy_remote(config)
                if repository is None:
                    repository = self.default_push_remote(cwd)
                kind = self.remote_kind(cwd, repository, owning) if repository not in (None, ".") else "local"
                if kind == "other":
                    yield Refusal("push-mirror", f"git push to {repository}, which is not the owning remote {owning}")
                elif kind == "owning":  # the owning remote's default branch changes only through a merge
                    default = self.default_branch(cwd, owning, config)
                    if self.pushes_branch(cwd, default, push.refspecs, push.flags):
                        yield Refusal("merge", f"git push to the default branch {default} of the owning remote {owning}")
        if push.force and repository != ".":
            # Deleting branches of the owning remote that are all merged into its default branch needs delete-merged
            # (push-force holds it too); any other force push or deletion, or one it cannot judge, push-force.
            deleted = deleted_branches(push)
            if (deleted and kind == "owning" and cwd is not None and config is not None and owning and default
                    and all(self.merged_branch(cwd, owning, default, config, name, bare=bare)
                            for name, bare in deleted)):
                if "push-force" not in self.allowed:
                    names = ", ".join(name for name, _ in deleted)
                    yield Refusal("delete-merged", f"deleting {names}, merged into {owning}/{default} (git push "
                                                   f"{push.force})")
            else:
                yield Refusal("push-force", f"a force push or branch deletion (git push {push.force})")
        skipping = "--no-verify" if push.no_verify else next(
            (f"-c {key}" for key in keys if key.startswith(("hook.", "include.", "includeif."))), None) or next(
            (f"{key}=..." for key in (env or {}) if key in GIT_CONFIG_ENV or key.startswith(GIT_CONFIG_ENV_PAIRS)), None)
        if skipping and (refusal := self.unchecked_push(f"git push {skipping}, which can skip the lane's pre-push check")):
            yield refusal

    def unchecked_push(self, what: str) -> Refusal | None:
        """A push the lane's pre-push check would not see: refused unless the lane holds every push capability."""
        missing = [capability for capability in PUSH_CAPABILITIES if capability not in self.allowed]
        return Refusal(missing[0], what) if missing else None

    def remote_kind(self, cwd: str, repository: str, owning: str) -> str:
        """"owning" (the owning remote, by name or by one of its URLs), "other" (another remote or URL) or
        "unknown" (not a remote git knows: the push fails on its own)."""
        if repository == owning:
            return "owning"
        if repository in (self.run_git(cwd, "remote") or "").split():
            return "other"
        if ":" not in repository and "/" not in repository:
            return "unknown"
        return "owning" if normalize(repository) in self.owning_urls(cwd, owning) else "other"

    def pre_push(self, cwd: str, remote: str, updates: list[tuple[str, str, str, str]], url: str | None = None
                 ) -> Refusal | None:
        """The lane's pre-push check on git's own data: the remote git pushes to (its name, or the URL
        when the push names one), the URL it resolved (pushurl, insteadOf and pushInsteadOf applied) and each
        ref update (local ref, local object, remote ref, remote object), as git hands them to a pre-push hook.
        The same rules as `git push` on the command line; the URL must be one of the owning remote's own, read
        without this command's `-c` settings."""
        if remote == "." and url in (None, "."):  # into this repository: local, like `git push .` on the command line
            return None
        refusals: list[Refusal] = []
        checked = self.checked_policy(cwd)
        target_url = url or remote
        config: dict | None = None
        owning = default = None
        if isinstance(checked, list):  # the policy cannot be read: fail closed
            refusals.extend(checked)
        elif normalize(target_url) not in self.owning_urls(cwd, owning := self.policy_remote(checked)):
            refusals.append(Refusal("push-mirror", f"git push to {target_url}, which is not a URL of the owning remote "
                                                   f"{owning}"))
        else:
            config = checked
            default = self.default_branch(cwd, owning, config)
            if any(target == f"refs/heads/{default}" for _, _, target, _ in updates):
                refusals.append(Refusal("merge", f"git push to the default branch {default} of the owning remote {owning}"))
        for _, local, target, old in updates:
            if ZERO_OID.match(local):
                # The remote's own tip (git's data) merged into the owning default branch: delete-merged.
                if (config is not None and owning and default and target.startswith("refs/heads/")
                        and self.merged_branch(cwd, owning, default, config, target[len("refs/heads/"):], tip=old)):
                    if "push-force" not in self.allowed:
                        refusals.append(Refusal("delete-merged", f"deleting {target} on {remote}, merged into "
                                                                 f"{owning}/{default}"))
                else:
                    refusals.append(Refusal("push-force", f"deleting {target} on {remote}"))
            elif not ZERO_OID.match(old) and not self.git_succeeds(cwd, "merge-base", "--is-ancestor", old, local):
                refusals.append(Refusal("push-force", f"a force push (not a fast-forward) of {target} on {remote}"))
        return next((refusal for refusal in refusals if refusal.capability not in self.allowed), None)

    def merged_branch(self, cwd: str, owning: str, default: str, config: dict, branch: str, *,
                      tip: str | None = None, bare: bool = False) -> bool:
        """Whether deleting `branch` on the owning remote is a merged-branch deletion (delete-merged): not the default
        branch, not in the policy's `[authority] protected_branches` (read from the owning default branch: a
        malformed list protects every branch), a valid branch name, and its tip (`tip`: the remote's, as git hands
        it to the pre-push hook; else refs/remotes/<owning>/<branch> as last fetched) an ancestor of
        refs/remotes/<owning>/<default>. `bare`: written without refs/heads/, so a tag of that name here makes it
        ambiguous. Anything it cannot establish (no such ref, no default ref, a git error): False (fail closed)."""
        if not branch or branch == default or branch in protected_branches(config):
            return False
        if not self.git_succeeds(cwd, "check-ref-format", f"refs/heads/{branch}"):
            return False
        if bare and self.run_git(cwd, "rev-parse", "--verify", "-q", f"refs/tags/{branch}"):
            return False
        base = self.run_git(cwd, "rev-parse", "--verify", "-q", f"refs/remotes/{owning}/{default}^{{commit}}")
        if not base:
            return False
        if tip is None:
            tip = self.run_git(cwd, "rev-parse", "--verify", "-q", f"refs/remotes/{owning}/{branch}^{{commit}}")
        if not tip or ZERO_OID.match(tip):
            return False
        return self.git_succeeds(cwd, "merge-base", "--is-ancestor", tip, base)

    def remote_tip(self, cwd: str, owning: str, branch: str) -> str | None:
        """refs/heads/<branch> on the owning remote now (`git ls-remote`, without this command's one-time settings,
        no prompt, bounded): the tip a forge API deletion removes. None when it cannot be read or is not exactly
        one ref."""
        environ = {key: value for key, value in self.environ.items()
                   if key not in ("GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT") and not key.startswith(GIT_CONFIG_ENV_PAIRS)}
        try:
            result = subprocess.run([self.git_program, "-C", cwd, *self.repo_options, "ls-remote", owning,
                                     f"refs/heads/{branch}"], capture_output=True, text=True, timeout=GIT_TIMEOUT,
                                    check=False, stdin=subprocess.DEVNULL,
                                    env={**environ, **self.git_env, "GIT_TERMINAL_PROMPT": "0"})
        except (OSError, subprocess.SubprocessError):
            return None
        lines = result.stdout.splitlines() if result.returncode == 0 else []
        fields = lines[0].split("\t") if len(lines) == 1 else []
        return fields[0] if len(fields) == 2 and fields[1] == f"refs/heads/{branch}" and fields[0] else None

    def api_branch_deletion(self, deletion: tuple[bool, tuple[str, str] | None], what: str) -> Refusal | None:
        """A forge API call that deletes a ref (forges.gh_api_ref_deletion, glab_api_branch_deletion), judged as
        `git push --delete` is: delete-merged for a branch of the owning repository (the policy's `repo`, or glab's
        :fullpath/:id) whose tip on the owning remote now is merged into its default branch, in a directory the guard
        resolves; push-force for anything else (fail closed)."""
        deleting, target = deletion
        if not deleting:
            return None
        if target is not None and self.cwd and not self.unresolved and not self.remote and os.path.isdir(self.cwd):
            project, branch = target
            try:
                config = self.forge_policy(self.cwd)
            except PolicyError:
                config = None
            repo = config.get("repo") if config is not None else None
            if config is not None and (project in (":fullpath", ":id")
                                       or isinstance(repo, str) and repo.lower() == project.lower()):
                owning = self.policy_remote(config)
                default = self.default_branch(self.cwd, owning, config)
                tip = self.remote_tip(self.cwd, owning, branch) if branch != default else None
                if tip and self.merged_branch(self.cwd, owning, default, config, branch, tip=tip):
                    if "push-force" in self.allowed:
                        return None
                    return Refusal("delete-merged", f"deleting {branch}, merged into {owning}/{default}, through {what}")
        return Refusal("push-force", f"deleting a branch or ref through {what}")

    def owning_urls(self, cwd: str, owning: str) -> set[str]:
        """The owning remote's fetch and push URLs (insteadOf and pushInsteadOf applied) from the repository's and
        the user's configuration, without the settings of this one command (`-c`, --config-env and
        GIT_CONFIG_COUNT/KEY_n/VALUE_n: what a lane can change for one push)."""
        environ = {key: value for key, value in self.environ.items()
                   if key not in ("GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT") and not key.startswith(GIT_CONFIG_ENV_PAIRS)}
        urls: set[str] = set()
        for url_flags in (("--all",), ("--push", "--all")):
            listed = self.run_git(cwd, "remote", "get-url", *url_flags, owning, environ=environ) or ""
            urls.update(listed.splitlines())  # one URL a line: a path may hold a space
        return {normalize(url) for url in urls}

    def git_succeeds(self, cwd: str, *args: str) -> bool:
        try:
            return subprocess.run([self.git_program, "-C", cwd, *self.repo_options, *args], capture_output=True,
                                  timeout=GIT_TIMEOUT, check=False, env={**self.environ, **self.git_env}).returncode == 0
        except (OSError, subprocess.SubprocessError):
            return False

    def repository_top(self, cwd: str) -> Path | None:
        """The repository's own worktree, from its git directory (never the current directory or --work-tree,
        which a command line sets): a linked worktree's `gitdir` file, else core.worktree in the repository's
        config file, else the directory holding `.git`. None for a bare repository."""
        git_dir = self.run_git(cwd, "rev-parse", "--absolute-git-dir")
        if not git_dir:
            return None
        directory = Path(git_dir)
        try:
            linked = (directory / "gitdir").read_text().strip()
        except (OSError, UnicodeError):
            linked = ""
        if linked:  # absolute, or relative to the git directory (worktree.useRelativePaths, git 2.48+)
            return (directory / linked).resolve().parent
        worktree = self.run_git(cwd, "config", "--file", str(directory / "config"), "--get", "core.worktree",
                                environ={key: value for key, value in self.environ.items() if not key.startswith("GIT_")})
        if worktree:
            return (directory / worktree).resolve()
        return directory.parent if directory.name == ".git" else None

    @staticmethod
    def parse_policy(text: str, where: str) -> dict:
        import tomllib  # here: a shim run by an older python3 (env -i) still reads gh and kubectl (3.11+ for this)

        try:
            data = tomllib.loads(text)
        except tomllib.TOMLDecodeError as error:
            raise PolicyError(f"{POLICY_FILE} on {where} is not valid TOML ({error})") from error
        return data

    def forge_config(self, cwd: str) -> dict:
        """The worktree's own .agents/forge.toml (the repository's worktree, never the current directory): {} when
        there is none; PolicyError when it is not valid TOML (fail closed, never read as {})."""
        top = self.repository_top(cwd)
        if not top:
            return {}
        try:
            text = (top / POLICY_FILE).read_text()
        except OSError:
            return {}
        except UnicodeError as error:
            raise PolicyError(f"{POLICY_FILE} in {top} is not UTF-8 text") from error
        return self.parse_policy(text, str(top))

    def forge_policy(self, cwd: str) -> dict:
        """The repository's forge policy, as forge-task reads it: .agents/forge.toml on the owning remote's default
        branch as last fetched (POLICY_REFS: origin/HEAD, else origin/main; {} when that branch has none), so a lane
        editing or committing the file on its own branch changes nothing (system review carbon-b F2). Only a
        repository with neither ref here (never fetched) reads its worktree's file. PolicyError when the file read is
        not valid TOML (fail closed: never {})."""
        environ = {key: value for key, value in self.environ.items()
                   if key not in ("GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT") and not key.startswith(GIT_CONFIG_ENV_PAIRS)}
        for ref in POLICY_REFS:
            commit = self.run_git(cwd, "rev-parse", "--verify", "-q", f"{ref}^{{commit}}", environ=environ)
            if not commit:
                continue
            text = self.policy_blob(cwd, commit, ref, environ)
            return {} if text is None else self.parse_policy(text, ref)
        return self.forge_config(cwd)

    def policy_blob(self, cwd: str, commit: str, ref: str, environ: dict[str, str]) -> str | None:
        """POLICY_FILE on `commit` with one git call (`cat-file --batch`, whose answer git never translates): None
        when the commit has no such path (exactly `<spec> missing` and nothing after it); PolicyError (fail closed)
        when git fails, answers anything but that file as a blob under a hexadecimal object name, or the file is not
        UTF-8 text."""
        spec = f"{commit}:{POLICY_FILE}"
        unreadable = PolicyError(f"cannot read {POLICY_FILE} on {ref}")
        try:
            result = subprocess.run([self.git_program, "-C", cwd, *self.repo_options, "cat-file", "--batch"],
                                    input=f"{spec}\n".encode(), capture_output=True, timeout=GIT_TIMEOUT,
                                    check=False, env={**environ, **self.git_env})
        except (OSError, subprocess.SubprocessError):
            raise unreadable from None
        if result.returncode != 0:
            raise unreadable
        header, newline, rest = result.stdout.partition(b"\n")
        if not newline:
            raise unreadable
        if header == f"{spec} missing".encode():
            if rest:
                raise unreadable  # anything after the one answer git gives for one name: not git's answer
            return None
        fields = header.split(b" ")
        if (len(fields) != 3 or not fields[0] or fields[0].strip(b"0123456789abcdef") or fields[1] != b"blob"
                or not fields[2].isdigit()):
            raise unreadable  # a tree, an ambiguous name or an answer the guard cannot read
        size = int(fields[2])
        if len(rest) != size + 1 or rest[size:] != b"\n":
            raise unreadable
        try:
            return rest[:size].decode()
        except UnicodeError as error:
            raise PolicyError(f"{POLICY_FILE} on {ref} is not UTF-8 text") from error

    @staticmethod
    def policy_remote(config: dict) -> str:
        """The owning remote the policy names, else origin."""
        remote = config.get("remote")
        return remote if isinstance(remote, str) and remote else "origin"

    def checked_policy(self, cwd: str) -> dict | list[Refusal]:
        """forge_policy, or the refusals of a push the guard cannot check because that policy cannot be read
        (PolicyError): it cannot tell the owning remote nor its default branch, so the push needs both push-mirror
        and merge (fail closed)."""
        try:
            return self.forge_policy(cwd)
        except PolicyError as error:
            what = f"a git push whose forge policy cannot be read ({error})"
            return [Refusal("push-mirror", what), Refusal("merge", what)]

    def default_branch(self, cwd: str, owning: str, config: dict) -> str:
        """<owning>/HEAD, else forge.toml `default_branch`, else main."""
        head = self.run_git(cwd, "symbolic-ref", "--short", "-q", f"refs/remotes/{owning}/HEAD")
        if head and head.startswith(f"{owning}/"):
            return head[len(owning) + 1:]
        named = config.get("default_branch")
        return named if isinstance(named, str) and named else "main"

    def pushes_branch(self, cwd: str, branch: str, refspecs: list[str], flags: set[str]) -> bool:
        """Whether this push updates or deletes refs/heads/<branch> on the remote."""
        if flags & {"--all", "--branches", "--mirror"}:
            return True
        current = self.run_git(cwd, "symbolic-ref", "--short", "-q", "HEAD")
        if not refspecs:
            if flags & {"--tags"}:
                return False
            upstream = self.run_git(cwd, "config", "--get", f"branch.{current}.merge") if current else None
            return current == branch or upstream in (branch, f"refs/heads/{branch}")
        for spec in refspecs:
            spec = spec[1:] if spec.startswith("+") else spec
            source, _, target = spec.partition(":")
            target = target or source
            if target == "HEAD":
                target = current or ""
            if target.startswith("refs/heads/"):
                target = target[len("refs/heads/"):]
            elif target.startswith("refs/"):
                continue
            if target == branch:
                return True
        return False

    def default_push_remote(self, cwd: str) -> str | None:
        branch = self.run_git(cwd, "symbolic-ref", "--short", "-q", "HEAD")
        keys = ([f"branch.{branch}.pushRemote"] if branch else []) + ["remote.pushDefault"] + (
            [f"branch.{branch}.remote"] if branch else [])
        for key in keys:
            value = self.run_git(cwd, "config", "--get", key)
            if value:
                return value
        return "origin"
