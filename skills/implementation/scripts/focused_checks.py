#!/usr/bin/env python3
"""Run the generic checks that the changed files call for, and say which ran.

  focused_checks.py [--base REF] [--shfmt | --no-shfmt] [PATH...]

Without PATH it takes the files changed since the merge base with REF (default:
the remote's default branch), uncommitted and untracked ones included.

  shell (.sh .bash .ksh, or a sh/bash/dash/ksh shebang)  shellcheck; shfmt -d where
        the project uses shfmt (its own configuration names it; --shfmt forces it)
  YAML  mikefarah/yq -o=json (parses), yamllint (the project's configuration, else
        its relaxed preset, errors only); Go-templated YAML is not run
  TOML  Python's tomllib (parses)
  .github/workflows/*.yml  actionlint as well
  Dockerfile, Containerfile, *.Dockerfile, and Dockerfile.<variant> (no document
        or code suffix) that starts with FROM or ARG  hadolint (the project's
        .hadolint.yaml applies)
  any changed file, where the project ships Semgrep rules in .semgrep/  one
        semgrep scan with those rules only (no registry, metrics or version check;
        the files in .semgrep/ are its fixtures and are left out)

One line per check: passed, failed (with its diagnostics) or not run (with the
reason); a check that was not run never counts as passing. Read-only: nothing is
formatted, installed or uploaded. The project's own checks (build, tests, type
checks, the consumer's validation of a config) stay yours: they are not run here.

Exit 1: a check failed; 2: usage or Git error; else 0, which is not "everything
passed" when the summary counts checks not run.
"""
from __future__ import annotations

import argparse
import re
import shutil
import subprocess
import sys
import tomllib
from dataclasses import dataclass
from pathlib import Path

SHELL_SUFFIXES = {".sh", ".bash", ".ksh"}
SHEBANG = re.compile(rb"#!\s*(?:/\S*/)?(?:env\s+(?:-S\s+)?)?(?:\S*/)?(sh|bash|dash|ksh)(?:\s|$)")
ZSH_SHEBANG = re.compile(rb"#!.*\bzsh\b")
YAMLLINT_CONFIGS = (".yamllint", ".yamllint.yaml", ".yamllint.yml")
# Where a project says that it uses shfmt (git pathspecs).
SHFMT_SOURCES = (":(glob)**/Makefile", ":(glob)**/package.json", ":(glob)**/.pre-commit-config.yaml",
                 ":(glob)**/lefthook.y*ml", ":(glob)**/*justfile", ":(glob)**/Taskfile.y*ml",
                 ":(glob)**/mise.toml", ":(glob)**/.mise.toml", ":(glob).github/workflows/*", ".gitlab-ci.yml")
# Dockerfile, Containerfile and name.Dockerfile always; Dockerfile.<variant> only when it starts with an instruction
# and its last suffix is no document or code one (Dockerfile.md, Dockerfile.dev.md, dockerfile.py and
# Dockerfile.dockerignore are not Dockerfiles).
CONTAINERFILE = re.compile(r"(?:Dockerfile|Containerfile)|[^/]+\.(?:Dockerfile|Containerfile)", re.IGNORECASE)
CONTAINERFILE_VARIANT = re.compile(r"(?:Dockerfile|Containerfile)\.[^/]+", re.IGNORECASE)
NOT_CONTAINERFILE_SUFFIXES = {".md", ".markdown", ".rst", ".txt", ".json", ".py", ".dockerignore"}
FIRST_INSTRUCTION = re.compile(rb"(?:[ \t]*(?:#[^\n]*)?\r?\n)*[ \t]*(?:FROM|ARG)[ \t]", re.IGNORECASE)
SEMGREP_RULES = ".semgrep"
TIMEOUT_S = 120
OUTPUT_LINES = 40


class CheckError(Exception):
    """A usage or Git error: nothing was checked."""


@dataclass
class Outcome:
    state: str  # passed, failed, not run
    check: str
    path: str
    detail: str = ""


def git(root: Path, *args: str) -> str:
    result = subprocess.run(["git", "-C", str(root), *args], capture_output=True, text=True)
    if result.returncode:
        raise CheckError(f"git {' '.join(args)}: {result.stderr.strip() or f'exit {result.returncode}'}")
    return result.stdout


def default_base(root: Path) -> str:
    for ref in ("refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master"):
        if not subprocess.run(["git", "-C", str(root), "rev-parse", "--verify", "--quiet", f"{ref}^{{commit}}"],
                              capture_output=True).returncode:
            return ref
    raise CheckError("no default branch of origin here: pass --base REF or the paths")


def changed_files(root: Path, base: str | None) -> list[Path]:
    since = git(root, "merge-base", "HEAD", base or default_base(root)).strip()
    names = git(root, "diff", "--name-only", "--no-renames", "--diff-filter=d", "-z", since).split("\0")
    names += git(root, "ls-files", "--others", "--exclude-standard", "-z").split("\0")
    return [root / name for name in sorted(set(filter(None, names)))]


def uses_shfmt(root: Path) -> bool:
    found = subprocess.run(["git", "-C", str(root), "grep", "-qw", "shfmt", "--", *SHFMT_SOURCES], capture_output=True)
    return found.returncode == 0


def run(check: str, command: list[str], path: str, root: Path) -> Outcome:
    if not shutil.which(command[0]):
        return Outcome("not run", check, path, f"{command[0]} is not installed")
    try:
        result = subprocess.run(command, cwd=root, capture_output=True, text=True, errors="replace",
                                stdin=subprocess.DEVNULL, timeout=TIMEOUT_S)
    except subprocess.TimeoutExpired:
        return Outcome("not run", check, path, f"timed out after {TIMEOUT_S} s")
    if result.returncode == 0:
        # Warnings that do not fail (yamllint with the project's configuration) are still shown.
        return Outcome("passed", check, path, result.stdout.strip() if check == "yamllint" else "")
    return Outcome("failed", check, path, (result.stdout + result.stderr).strip() or f"exit {result.returncode}")


def mikefarah_yq() -> bool:
    if not shutil.which("yq"):
        return False
    return "mikefarah" in subprocess.run(["yq", "--version"], capture_output=True, text=True).stdout


def shell_checks(path: str, root: Path, shfmt: bool) -> list[Outcome]:
    # SC1091 only says that a sourced file was not followed: no defect of this one.
    outcomes = [run("shellcheck", ["shellcheck", "--format=gcc", "--exclude=SC1091", "--", path], path, root)]
    if shfmt:
        outcomes.append(run("shfmt", ["shfmt", "-d", "--", path], path, root))
    return outcomes


def yaml_checks(path: str, root: Path, text: bytes, yq: bool) -> list[Outcome]:
    if b"{{" in text and "templates" in Path(path).parts:
        return [Outcome("not run", "yaml", path, "a Go template, not YAML: render it with its own tool")]
    outcomes = [run("yq", ["yq", "-o=json", ".", "--", path], path, root) if yq
                else Outcome("not run", "yq", path, "mikefarah/yq is not installed")]
    preset = [] if any((root / name).is_file() for name in YAMLLINT_CONFIGS) else ["-d", "relaxed", "--no-warnings"]
    outcomes.append(run("yamllint", ["yamllint", "-f", "parsable", *preset, "--", path], path, root))
    if re.fullmatch(r"\.github/workflows/[^/]+\.ya?ml", path):
        outcomes.append(run("actionlint", ["actionlint", "-no-color", "--", path], path, root))
    return outcomes


def toml_check(path: str, text: bytes) -> Outcome:
    try:
        tomllib.loads(text.decode("utf-8"))
    except (UnicodeDecodeError, tomllib.TOMLDecodeError) as error:
        return Outcome("failed", "tomllib", path, str(error))
    return Outcome("passed", "tomllib", path)


def is_containerfile(name: str, text: bytes) -> bool:
    return bool(CONTAINERFILE.fullmatch(name)
                or (CONTAINERFILE_VARIANT.fullmatch(name) and Path(name).suffix.lower() not in NOT_CONTAINERFILE_SUFFIXES
                    and FIRST_INSTRUCTION.match(text)))


def semgrep_check(paths: list[str], root: Path) -> list[Outcome]:
    """One scan of the changed files with the project's own rules, where it ships them."""
    if not (root / SEMGREP_RULES).is_dir():
        return []
    targets = [path for path in paths if Path(path).parts[0] != SEMGREP_RULES]
    if not targets:
        return []
    command = ["semgrep", "scan", "--config", SEMGREP_RULES, "--error", "--metrics", "off", "--disable-version-check",
               "--quiet", "--emacs", "--", *targets]
    return [run("semgrep", command, f"{SEMGREP_RULES}/ rules on {len(targets)} file(s)", root)]


def check(files: list[Path], root: Path, shfmt: bool) -> tuple[list[Outcome], list[str]]:
    """Every outcome, and the files that no generic check covers."""
    outcomes: list[Outcome] = []
    uncovered: list[str] = []
    yq = mikefarah_yq()
    scanned: list[str] = []
    for file in files:
        path = file.relative_to(root).as_posix()
        if file.is_symlink() or not file.is_file():  # a link, a submodule or a removed file
            continue
        scanned.append(path)
        text = file.read_bytes()
        suffix = file.suffix.lower()
        first = text.split(b"\n", 1)[0]
        if suffix == ".zsh" or ZSH_SHEBANG.match(first):
            outcomes.append(Outcome("not run", "shellcheck", path, "zsh is not supported by shellcheck"))
        elif suffix in SHELL_SUFFIXES or SHEBANG.match(first):
            outcomes += shell_checks(path, root, shfmt)
        elif suffix in (".yaml", ".yml"):
            outcomes += yaml_checks(path, root, text, yq)
        elif suffix == ".toml":
            outcomes.append(toml_check(path, text))
        elif is_containerfile(file.name, text):
            outcomes.append(run("hadolint", ["hadolint", "--no-color", "--", path], path, root))
        else:
            uncovered.append(path)
    outcomes += semgrep_check(scanned, root)
    return outcomes, uncovered


def report(outcomes: list[Outcome], uncovered: list[str], total: int) -> int:
    for outcome in outcomes:
        lines = outcome.detail.splitlines()
        short = outcome.state == "not run"
        print(f"{outcome.state:8} {outcome.check:10} {outcome.path}" + (f": {outcome.detail}" if short else ""))
        if not short:
            for line in lines[:OUTPUT_LINES]:
                print(f"    {line}")
            if len(lines) > OUTPUT_LINES:
                print(f"    [... {len(lines) - OUTPUT_LINES} more lines: run {outcome.check} itself]")
    counts = {state: sum(outcome.state == state for outcome in outcomes) for state in ("passed", "failed", "not run")}
    print(f"{total} file(s): {counts['passed']} passed, {counts['failed']} failed, {counts['not run']} not run; "
          f"{len(uncovered)} without a generic check")
    if uncovered:
        print("no generic check (use the project's own): " + ", ".join(uncovered[:OUTPUT_LINES])
              + (f", and {len(uncovered) - OUTPUT_LINES} more" if len(uncovered) > OUTPUT_LINES else ""))
    return 1 if counts["failed"] else 0


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0], epilog=__doc__.split("\n\n", 2)[2],
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("paths", nargs="*", type=Path, metavar="PATH", help="files to check (default: the changed ones)")
    parser.add_argument("--base", metavar="REF", help="compare with the merge base of HEAD and REF")
    style = parser.add_mutually_exclusive_group()
    style.add_argument("--shfmt", action="store_true", default=None, help="check shell formatting in any case")
    style.add_argument("--no-shfmt", action="store_false", dest="shfmt", help="never check shell formatting")
    args = parser.parse_args()
    if args.paths and args.base:
        parser.error("--base selects the changed files: it excludes PATH")
    try:
        root = Path(git(Path.cwd(), "rev-parse", "--show-toplevel").strip()).resolve()
        if args.paths:
            # The directory is resolved, the file is not: a link stays visible as one.
            files = [path.parent.resolve() / path.name for path in args.paths]
            for path, file in zip(args.paths, files):
                if not file.is_file() or not file.is_relative_to(root):
                    raise CheckError(f"{path}: not a file of {root}")
        else:
            files = changed_files(root, args.base)
        outcomes, uncovered = check(files, root, uses_shfmt(root) if args.shfmt is None else args.shfmt)
    except (CheckError, OSError) as error:
        print(f"focused_checks: {error}", file=sys.stderr)
        return 2
    return report(outcomes, uncovered, len(files))


if __name__ == "__main__":
    sys.exit(main())
