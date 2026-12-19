#!/usr/bin/env python3
"""Install two revisions into two temporary homes and compare what they install (stage 7, Common rules).

  compare_staged_homes.py [--base REF] [--head REF] [--components LIST] [--keep]

Each restructuring pull request of stage 7 moves sources and must leave every installed home unchanged. This proves
it: each revision (default origin/main and HEAD) in turn is exported with `git archive` (committed files only) into
one temporary source directory and installed with `installer/sync install --yes --skip-dependency-install --home <one
temporary home>` (installer/sync.py or scripts/bootstrap.py for a revision before #311) in the test kit's hermetic
environment (no Rex or Herdr agent setup, no global Git config, no lane markers), the home also its HOME;
installer/sync gets the test kit's pinned Go (go_installer.wrapper_env: mise's layout, the user's module and build
caches, offline), so both revisions build the installer and the Go commands from those caches. Then both are moved
aside, so both revisions install from and into the same paths (an installed file that names or hashes its path
compares equal). The two homes are compared file by file: the kind (file, link, directory), the executable bit and the
content, a link's target, with the source and home paths read as placeholders. The install record (installed.json,
which names the run), the per-run backups and installer/sync's build cache (its binary is keyed by its sources) and
the go command's telemetry counters are left out. Run it with `uv run --locked python` (the test kit needs pytest);
without the pinned Go an installer/sync revision cannot install (exit 2).

Prints each difference (`only in base`, `only in head`, `differs`) and a summary line. Exit: 0 the homes are equal,
1 they differ, 2 usage or an install failed (its log is printed).
"""
from __future__ import annotations

import argparse
import hashlib
import io
import os
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
# The test kit's hermetic environment, whether or not this interpreter is the workspace's.
sys.path.append(str(ROOT / "tests/testkit/src"))

from loomatic_testkit.environment import hermetic_env, source_environment  # noqa: E402

# Run-specific, never compared: the install record names the run; backups are per run; installer/sync's build cache
# (and its lock) is keyed by the installer's sources; the go command's local telemetry counts its runs (Go's user
# configuration directory: macOS's, else XDG's default).
IGNORED = (".local/state/loomatic/installed.json", ".local/state/loomatic/backups", ".cache/loomatic/installer",
           "Library/Application Support/go/telemetry", ".config/go/telemetry")
SRC, HOME = b"<SRC>", b"<HOME>"
SIDES = ("base", "head")


def export(ref: str, destination: Path) -> None:
    """The committed tree of REF, as `git archive` gives it, extracted into DESTINATION."""
    archive = subprocess.run(["git", "-C", str(ROOT), "archive", "--format=tar", ref], capture_output=True,
                             check=False)
    if archive.returncode:
        raise SystemExit(f"compare_staged_homes: git archive {ref} failed: {archive.stderr.decode().strip()}")
    destination.mkdir(parents=True)
    with tarfile.open(fileobj=io.BytesIO(archive.stdout)) as tar:
        tar.extractall(destination, filter="data")


def wrapper_env(env: dict[str, str]) -> dict[str, str]:
    """env for installer/sync: the test kit's (the pinned Go in mise's layout, the user's Go caches)."""
    try:
        from loomatic_testkit import go_installer
    except ImportError as error:
        raise SystemExit(f"compare_staged_homes: {error}: run it with uv run --locked python") from None
    if go_installer.pinned_go() is None:
        raise SystemExit(f"compare_staged_homes: no Go {go_installer.GO_PIN} (installer/mise.toml) on PATH or in the "
                         "user's mise installs: installer/sync cannot build the installer")
    return go_installer.wrapper_env(env)


def install(source: Path, home: Path, components: str | None) -> tuple[int, str]:
    """installer/sync install of SOURCE into HOME (also its HOME); (exit code, output)."""
    home.mkdir(parents=True)
    env = hermetic_env(source_environment(os.environ)) | {"HOME": str(home)}
    # installer/sync since #311 (the Go installer's wrapper); installer/sync.py from #174; scripts/bootstrap.py before.
    if (source / "installer/sync").is_file() and not (source / "installer/sync.py").is_file():
        entry = [str(source / "installer/sync")]
        env = wrapper_env(env)
    else:
        python = source / "installer/sync.py"
        entry = [sys.executable, str(python if python.is_file() else source / "scripts/bootstrap.py")]
    command = [*entry, "install", "--yes", "--skip-dependency-install", "--home", str(home)]
    if components:
        command += ["--components", components]
    done = subprocess.run(command, cwd=source, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                          stderr=subprocess.STDOUT, text=True, errors="replace", check=False)
    return done.returncode, done.stdout


def normalized(data: bytes, source: Path, home: Path) -> bytes:
    return data.replace(os.fsencode(home), HOME).replace(os.fsencode(source), SRC)


def snapshot(home: Path, source: Path) -> dict[str, tuple[str, ...]]:
    """relative path -> (kind, ...) for everything under HOME except IGNORED: ("dir",), ("link", target) or ("file",
    executable bit, sha256 of the content), with SOURCE and HOME read as placeholders."""
    found: dict[str, tuple[str, ...]] = {}
    for current, dirs, files in os.walk(home):
        here = Path(current)
        kept = []
        for name in sorted(dirs):
            relative = (here / name).relative_to(home).as_posix()
            if relative.startswith(IGNORED):
                continue
            if (here / name).is_symlink():  # os.walk lists a link to a directory among dirs, never entering it
                files.append(name)
                continue
            found[relative] = ("dir",)
            kept.append(name)
        dirs[:] = kept
        for name in sorted(files):
            path = here / name
            relative = path.relative_to(home).as_posix()
            if relative.startswith(IGNORED):
                continue
            if path.is_symlink():
                target = normalized(os.fsencode(os.readlink(path)), source, home)
                found[relative] = ("link", target.decode(errors="replace"))
                continue
            mode = path.lstat().st_mode
            if not stat.S_ISREG(mode):
                found[relative] = ("special",)
                continue
            digest = hashlib.sha256(normalized(path.read_bytes(), source, home)).hexdigest()
            found[relative] = ("file", "x" if mode & 0o111 else "-", digest)
    return found


def differences(base: dict[str, tuple[str, ...]], head: dict[str, tuple[str, ...]]) -> list[str]:
    """One line per path that is only on one side or differs, sorted by path."""
    lines = []
    for path in sorted(base.keys() | head.keys()):
        if path not in head:
            lines.append(f"only in base: {path}")
        elif path not in base:
            lines.append(f"only in head: {path}")
        elif base[path] != head[path]:
            lines.append(f"differs: {path} ({describe(base[path])} -> {describe(head[path])})")
    return lines


def describe(entry: tuple[str, ...]) -> str:
    if entry[0] == "file":
        return f"file {entry[1]} {entry[2][:12]}"
    return " ".join(entry)


def parse(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[0],
                                     formatter_class=argparse.RawDescriptionHelpFormatter,
                                     epilog=__doc__.split("\n\n", 1)[1])
    parser.add_argument("--base", default="origin/main", help="the revision to compare against (default origin/main)")
    parser.add_argument("--head", default="HEAD", help="the revision under test (default HEAD; commit your work)")
    parser.add_argument("--components", help="install these components on both sides instead of the defaults")
    parser.add_argument("--keep", action="store_true", help="keep the temporary sources and homes (path printed)")
    return parser.parse_args(argv)


def main(argv: list[str] | None = None) -> int:
    args = parse(sys.argv[1:] if argv is None else argv)
    work = Path(tempfile.mkdtemp(prefix="loomatic-staged-homes-"))
    try:
        snapshots = []
        # The same source and home paths for both revisions: each side's are moved aside after its snapshot.
        source, home = work / "src", work / "home"
        for side, ref in zip(SIDES, (args.base, args.head)):
            export(ref, source)
            print(f"[compare_staged_homes] installing {side} ({ref}) into {home}", flush=True)
            code, output = install(source, home, args.components)
            if code:
                print(output, end="")
                print(f"[compare_staged_homes] FAILED: the {side} install ({ref}) exited {code}")
                return 2
            snapshots.append(snapshot(home, source))
            source.rename(work / f"{side}-src")
            home.rename(work / f"{side}-home")
        lines = differences(*snapshots)
        for line in lines:
            print(line)
        counts = f"{len(snapshots[0])} base entries, {len(snapshots[1])} head entries"
        if lines:
            print(f"[compare_staged_homes] DIFFERENT: {len(lines)} path(s) differ ({counts}; {args.base} -> {args.head})")
            return 1
        print(f"[compare_staged_homes] EQUAL: the installed homes match ({counts}; {args.base} -> {args.head})")
        return 0
    finally:
        if args.keep:
            print(f"[compare_staged_homes] kept {work}")
        else:
            shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())
