#!/usr/bin/env python3
"""Exercise managed zsh startup in an isolated HOME without real secrets."""
from __future__ import annotations

import atexit
import os
import pty
import re
import select
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path
from detached import run_detached
from gate_python import SBIN_DIRS, SYSTEM_DIRS, python_dir, system_path


ROOT = Path(__file__).resolve().parents[2]


def fixture(home: Path) -> dict[str, str]:
    shutil.copy2(ROOT / "dotfiles/zsh/.zprofile", home / ".zprofile")
    shutil.copy2(ROOT / "dotfiles/zsh/.zshrc", home / ".zshrc")
    if (ROOT / "dotfiles/zsh/.zsh_plugins.txt").is_file():  # test_antidote_plugins asserts it is there
        shutil.copy2(ROOT / "dotfiles/zsh/.zsh_plugins.txt", home / ".zsh_plugins.txt")
    # This probes startup/secret loading, not host completion ownership. Like
    # the antidote stub below, isolate completions from runner-specific prompts.
    completions = home / "completion-fixture"
    completions.mkdir()
    (completions / "compinit").write_text("return 0\n", encoding="utf-8")
    (home / ".zshenv").write_text('fpath=("$HOME/completion-fixture")\n', encoding="utf-8")
    config = home / ".config/zsh"
    config.mkdir(parents=True)
    shutil.copy2(ROOT / "dotfiles/zsh/.config/zsh/env.zsh", config / "env.zsh")
    (home / ".local/bin").mkdir(parents=True)
    (home / "go/bin").mkdir(parents=True)
    (home / ".docker/completions").mkdir(parents=True)
    (home / "Library/pnpm").mkdir(parents=True)
    (home / ".local/share/pnpm").mkdir(parents=True)
    (home / "plugin/bin").mkdir(parents=True)
    (config / "secrets.zsh").write_text(
        "print -r -- secret-source >> \"$HOME/secret-count\"\nexport FIXTURE_SECRET=present\n",
        encoding="utf-8",
    )
    antidote = home / ".antidote/antidote.zsh"
    antidote.parent.mkdir()
    antidote.write_text(
        "antidote() {\n"
        "  if [[ $1 == home ]]; then\n"
        "    REPLY=\"$HOME/antidote-home\"; print -r -- \"$REPLY\"\n"
        "  elif [[ $1 == load ]]; then\n"
        "    path=(${path:#$HOME/.local/bin})\n"
        "    export PATH=\"$HOME/plugin/bin:$PATH\"\n"
        "  fi\n"
        "}\n",
        encoding="utf-8",
    )
    env = os.environ.copy()
    for name in tuple(env):
        if name.startswith(("HERDR_", "LOOMATIC_LANE", "GIT_CONFIG", "MISE_", "__MISE_")):
            env.pop(name)
    for name in ("ZSH_ENV_SOURCED_THIS_SHELL", "ZSH_ENV_SECRETS_LOADED", "FIXTURE_SECRET", "XDG_CACHE_HOME",
                 "CLAUDECODE", "CODEX_THREAD_ID", "ANTIGRAVITY_AGENT", "ANTIGRAVITY_CONVERSATION_ID",
                 "LOOMATIC_ZSH_BASH_COMPAT", "LOOMATIC_FF_DEFAULT"):
        env.pop(name, None)
    # Nor another home's ~/.local/bin (the invoking user's real tools, named as the stubs; the test kit's HOME is a
    # temporary one): env.zsh keeps an inherited entry ahead of the system directories in front of the fixture
    # home's ~/.local/bin (#249).
    env["PATH"] = os.pathsep.join(entry for entry in env["PATH"].split(os.pathsep)
                                  if not (Path(entry) / "lane-shim.sh").is_file()
                                  and Path(entry).parts[-2:] != (".local", "bin"))
    # The fresh-default-branch hook stays off unless a test turns it on: a TTY
    # shell started in a real checkout must never fetch it.
    # A real mise on the machine stays out of these suites (test_zsh_mise_activation.py turns it back on).
    env.update({"HOME": str(home), "ZDOTDIR": str(home), "TERM": "xterm-256color", "LOOMATIC_MISE_ACTIVATE": "0",
                "LOOMATIC_FF_DEFAULT": "0", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1"})
    return env


def run_zsh(args: list[str], env: dict[str, str], *, tty: bool = False, cwd: Path | None = None) -> str:
    zsh = shutil.which("zsh")
    assert zsh, "zsh is required"
    if not tty:
        result = run_detached([zsh, *args], env=env, cwd=cwd, text=True, capture_output=True, check=True, timeout=20)
        return result.stdout
    master, slave = pty.openpty()
    try:
        process = subprocess.Popen([zsh, *args], env=env, cwd=cwd, stdin=slave, stdout=slave, stderr=slave,
                                   start_new_session=True)
        os.close(slave)
        slave = -1
        chunks: list[bytes] = []
        deadline = time.monotonic() + 20
        while process.poll() is None:
            if time.monotonic() > deadline:
                process.kill()
                process.wait(timeout=5)
                raise AssertionError(f"zsh TTY startup timed out: {b''.join(chunks).decode(errors='replace')}")
            if select.select([master], [], [], 5)[0]:
                try:
                    data = os.read(master, 65536)
                    if not data:
                        break
                    chunks.append(data)
                except OSError:
                    break
        while select.select([master], [], [], 0)[0]:
            try:
                data = os.read(master, 65536)
                if not data:
                    break
                chunks.append(data)
            except OSError:
                break
        assert process.wait(timeout=5) == 0, b"".join(chunks).decode(errors="replace")
        return b"".join(chunks).decode(errors="replace")
    finally:
        os.close(master)
        if slave >= 0:
            os.close(slave)


def run_tty_session(env: dict[str, str], cwd: Path, lines: list[str]) -> str:
    """An interactive login zsh on a PTY in cwd that reads `lines` as typed input; its whole output."""
    zsh = shutil.which("zsh")
    assert zsh, "zsh is required"
    master, slave = pty.openpty()
    chunks: list[bytes] = []
    try:
        process = subprocess.Popen([zsh, "-li"], env=env, cwd=cwd, stdin=slave, stdout=slave, stderr=slave,
                                   start_new_session=True)
        os.close(slave)
        slave = -1
        os.write(master, ("\n".join([*lines, "exit"]) + "\n").encode())
        deadline = time.monotonic() + 40
        while True:
            if time.monotonic() > deadline:
                process.kill()
                process.wait(timeout=5)
                raise AssertionError(f"zsh session timed out: {b''.join(chunks).decode(errors='replace')}")
            if select.select([master], [], [], 0.5)[0]:
                try:
                    data = os.read(master, 65536)
                except OSError:
                    break
                if not data:
                    break
                chunks.append(data)
            elif process.poll() is not None:
                break
        assert process.wait(timeout=5) == 0, b"".join(chunks).decode(errors="replace")
        return b"".join(chunks).decode(errors="replace").replace("\r", "")
    finally:
        os.close(master)
        if slave >= 0:
            os.close(slave)


_GIT_FF_DEFAULT: list[Path] = []


def git_ff_default() -> Path:
    """The real git-ff-default: the loomux binary of this checkout (#310), built once with the `go` on PATH (CI's
    pinned one) and linked under that name, which picks the command. Without a go: a failure in CI, else a skip."""
    if _GIT_FF_DEFAULT:
        return _GIT_FF_DEFAULT[0]
    go = shutil.which("go")
    if go is None:
        if os.environ.get("CI") or os.environ.get("GITHUB_ACTIONS"):
            raise AssertionError("no go on PATH to build git-ff-default (the loomux binary)")
        raise unittest.SkipTest("no go on PATH to build git-ff-default (the loomux binary)")
    directory = Path(tempfile.mkdtemp(prefix="git-ff-default-"))
    atexit.register(shutil.rmtree, directory, True)
    binary = directory / "loomux"
    env = {key: value for key, value in os.environ.items() if not key.startswith(("GO", "CGO_"))
           or key in ("GOCACHE", "GOMODCACHE", "GOPATH")}
    env.update(GOTOOLCHAIN="local", GOFLAGS="-mod=readonly", GOWORK="off", CGO_ENABLED="0", GOENV="off")
    subprocess.run([go, "build", "-trimpath", "-buildvcs=false", "-o", str(binary), "./tools/loomux/cmd/loomux"],
                   cwd=ROOT, env=env, check=True, capture_output=True, stdin=subprocess.DEVNULL, timeout=600)
    (directory / "git-ff-default").symlink_to("loomux")
    _GIT_FF_DEFAULT.append(directory / "git-ff-default")
    return _GIT_FF_DEFAULT[0]


def ff_fixture(home: Path) -> tuple[dict[str, str], Path, Path, Path]:
    """The hook on, git-ff-default (the real one, logging its calls) on PATH, and a clone of a bare origin."""
    env = fixture(home)
    for name in ("CLAUDECODE", "CODEX_THREAD_ID", "GIT_DIR", "GIT_WORK_TREE", "XDG_STATE_HOME"):
        env.pop(name, None)
    for name in [name for name in env if name.startswith("HERDR_")]:  # no real Herdr server's panes
        env.pop(name)
    env.update({"LOOMATIC_FF_DEFAULT": "1", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": "/dev/null",
                "GIT_AUTHOR_NAME": "t", "GIT_AUTHOR_EMAIL": "t@example.invalid", "GIT_COMMITTER_NAME": "t",
                "GIT_COMMITTER_EMAIL": "t@example.invalid"})
    wrapper = home / ".local/bin/git-ff-default"
    wrapper.write_text(f'#!/bin/sh\nprintf "%s\\n" "$*" >> "$HOME/ff-calls"\n'
                       f'exec "{git_ff_default()}" "$@"\n', encoding="utf-8")
    wrapper.chmod(0o755)
    origin, upstream, clone = home / "origin.git", home / "upstream", home / "Sources/o/r"

    def git(*args: str, cwd: Path = home) -> None:
        subprocess.run(["git", *args], cwd=cwd, env=env, capture_output=True, check=True)

    git("init", "-q", "--bare", "-b", "main", str(origin))
    git("clone", "-q", str(origin), str(upstream))
    (upstream / "a.txt").write_text("one\n", encoding="utf-8")
    git("add", "a.txt", cwd=upstream)
    git("commit", "-qm", "one", cwd=upstream)
    git("push", "-q", "origin", "main", cwd=upstream)
    git("clone", "-q", str(origin), str(clone))
    git("worktree", "add", "-q", "-b", "feat/x", str(home / "r.feat-x"), cwd=clone)
    return env, upstream, clone, origin


def advance(env: dict[str, str], upstream: Path, name: str) -> str:
    (upstream / name).write_text(name, encoding="utf-8")
    for args in (["add", name], ["commit", "-qm", name], ["push", "-q", "origin", "main"]):
        subprocess.run(["git", *args], cwd=upstream, env=env, capture_output=True, check=True)
    return head(env, upstream)


def head(env: dict[str, str], repo: Path) -> str:
    return subprocess.run(["git", "rev-parse", "HEAD"], cwd=repo, env=env, capture_output=True, text=True,
                          check=True).stdout.strip()


# Typed after a cd: wait for the background result file, then an empty line for the next prompt. A wait that
# never sees it prints WAIT_FF_TIMEDOUT (built at run time: the echoed command line never holds it).
WAIT_FF = ('ff_seen=; for i in {1..300}; do [[ -n "$(print -rl -- ${XDG_CACHE_HOME:-$HOME/.cache}/loomatic/ff-default/'
           '*.out(N))" ]] && { ff_seen=1; break }; sleep 0.1; done; [[ -n $ff_seen ]] || print -r -- WAIT_FF_TIMED${:-OUT}')
FF_TIMEDOUT = "WAIT_FF_TIMEDOUT"


def ff_calls(home: Path) -> list[str]:
    calls = home / "ff-calls"
    return calls.read_text().splitlines() if calls.exists() else []


# What antidote's static bundle does on `antidote load`: it extends fpath (a completion the one compinit must find)
# and sources plugins that call compdef before that compinit (the oh-my-zsh git plugin does).
ANTIDOTE_STUB = """antidote() {
  if [[ $1 == home ]]; then REPLY="$HOME/antidote-home"; print -r -- "$REPLY"; return; fi
  [[ $1 == load ]] || return 0
  fpath+=("$HOME/plugin-completions")
  compdef _fixturecmd 'plugincmd=fixturecmd'
}
"""


# The bundles .zsh_plugins.txt lists, as directories under antidote's home (path-style full), with what each must
# hold for `antidote bundle` to load it offline: an existing clone is never fetched.
OFFLINE_BUNDLES = {
    "github.com/ohmyzsh/ohmyzsh": {"lib/fixture.zsh": 'print -r -- "omz-lib:$ZSH_CACHE_DIR" >> "$HOME/plugin-log"\n',
                                   "plugins/git/git.plugin.zsh": "compdef _fixturecmd gfixture=fixturecmd\n",
                                   "plugins/pip/pip.plugin.zsh": "", "plugins/pip/_pipfixture":
                                       "#compdef pipfixture\n_values word pip-unique-word\n",
                                   "plugins/command-not-found/command-not-found.plugin.zsh": "",
                                   "plugins/wd/wd.plugin.zsh": ""},
    "github.com/zsh-users/zsh-syntax-highlighting": {"zsh-syntax-highlighting.plugin.zsh": ""},
    "github.com/zsh-users/zsh-completions": {"zsh-completions.plugin.zsh": ""},
    "github.com/romkatv/powerlevel10k": {"powerlevel10k.zsh-theme": 'print -r -- p10k >> "$HOME/plugin-log"\n'},
}


def real_antidote() -> Path | None:
    """A checkout of antidote to copy (read only), named by LOOMATIC_TEST_ANTIDOTE, else None."""
    named = os.environ.get("LOOMATIC_TEST_ANTIDOTE")
    return Path(named) if named and (Path(named) / "antidote.zsh").is_file() else None


def compinit_fixture(home: Path, antidote: str | Path) -> dict[str, str]:
    """The real compinit, logging each run; a `fixturecmd` with its own completion; a `wt` whose shell init
    calls compdef. `antidote` is a local fixture, or a real checkout to run against offline bundles."""
    env = fixture(home)
    zsh = shutil.which("zsh") or "zsh"
    found = subprocess.run([zsh, "-fc", "print -r -- $^fpath/compinit(N[1])"], text=True, capture_output=True,
                           check=True).stdout.strip()
    assert found, "zsh ships no compinit"
    completions = home / "completion-fixture"
    (completions / "compinit").write_text('print -r -- "compinit $*" >> "$HOME/compinit-log"\n'
                                          + Path(found).read_text(encoding="utf-8"), encoding="utf-8")
    (completions / "_fixturecmd").write_text("#compdef fixturecmd\n_values word alpha-unique-word beta\n",
                                             encoding="utf-8")
    # The managed ~/.zshenv (skip_global_compinit: Ubuntu's /etc/zsh/zshrc would run a compinit of its own).
    (home / ".zshenv").write_text((ROOT / "dotfiles/zsh/.zshenv").read_text(encoding="utf-8")
                                  + '\nfpath=("$HOME/completion-fixture" $fpath)\n', encoding="utf-8")
    for name, body in (("fixturecmd", 'printf "%s\\n" "$*" >> "$HOME/fixturecmd-args"\n'),
                       ("wt", '[ "$*" = "config shell init zsh" ] && echo "compdef _fixturecmd wt"\n')):
        (home / ".local/bin" / name).write_text("#!/bin/sh\n" + body, encoding="utf-8")
        (home / ".local/bin" / name).chmod(0o755)
    (home / "plugin-completions").mkdir()
    (home / "plugin-completions/_plugincomp").write_text("#compdef plugincomp\n_values word plugin-unique-word\n",
                                                          encoding="utf-8")
    target = home / ".antidote"
    if isinstance(antidote, Path):
        shutil.rmtree(target)
        shutil.copytree(antidote, target, ignore=shutil.ignore_patterns(".git"))
        bundles = home / "antidote-home"
        env["ANTIDOTE_HOME"] = str(bundles)
        for bundle, files in OFFLINE_BUNDLES.items():  # present, so antidote never clones
            for name, body in files.items():
                (bundles / bundle / name).parent.mkdir(parents=True, exist_ok=True)
                (bundles / bundle / name).write_text(body, encoding="utf-8")
    else:
        (target / "antidote.zsh").write_text(antidote, encoding="utf-8")
    return env


def compinit_runs(home: Path) -> list[str]:
    log = home / "compinit-log"
    runs = log.read_text().splitlines() if log.exists() else []
    log.unlink(missing_ok=True)
    return runs


def assert_completion(env: dict[str, str], home: Path, compinits: int, *, plugin_compdef: str = "") -> None:
    """A TTY startup runs `compinits` audited compinit(s); Tab completes and compdef after it still counts; the
    compdef a plugin called while it loaded (`plugin_compdef`, the command it named) holds after that compinit."""
    (home / "fixturecmd-args").unlink(missing_ok=True)
    output = run_tty_session(env, home, ["fixturecmd alp\t",
                                         'print -r -- "probe:${_comps[wt]}:${commands[wt]}:'
                                         '${_comps[' + (plugin_compdef or "none") + ']:-unset}:${+_loomatic_compdefs}'
                                         ':${precmd_functions[(I)*compinit*]}"'])
    runs = compinit_runs(home)
    assert len(runs) == compinits, (runs, output)
    assert not any(flag in run.split() for run in runs for flag in ("-C", "-u")), runs  # the audit stays on
    args = home / "fixturecmd-args"
    assert args.exists() and args.read_text().splitlines() == ["alpha-unique-word"], output
    probe = re.search(r"^probe:(.*)$", output, re.M)
    assert probe and probe[1].startswith(f"_fixturecmd:{home}/.local/bin/wt:"), output
    expected = "_fixturecmd" if plugin_compdef else "unset"
    assert probe[1].endswith(f":{expected}:0:0"), output  # replayed, the queue gone, no compinit left for a prompt


@unittest.skipUnless(shutil.which("zsh"), "zsh absent; startup integration check skipped")
class ZshStartupTests(unittest.TestCase):
    def test_startup_modes(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-startup-") as raw:
            home = Path(raw)
            env = fixture(home)
            pnpm_home = home / ("Library/pnpm" if sys.platform == "darwin" else ".local/share/pnpm")
            for mode in ("-lc", "-ic", "-lic"):
                (home / "secret-count").unlink(missing_ok=True)
                output = run_zsh([mode, "print -r -- fixture:$FIXTURE_SECRET:$ZSH_ENV_SOURCED_THIS_SHELL:$PNPM_HOME"], env)
                assert f"fixture:present:1:{pnpm_home}" in output, (mode, output)
                assert (home / "secret-count").read_text().splitlines() == ["secret-source"], mode

            (home / "secret-count").unlink(missing_ok=True)
            output = run_zsh(["-c", "print -r -- fixture:${FIXTURE_SECRET:-absent}"], env)
            assert "fixture:absent" in output
            assert not (home / "secret-count").exists()

            # Explicit sourcing remains effective after startup, even with the marker set.
            output = run_zsh(["-lic", 'EDITOR=changed; source "$HOME/.config/zsh/env.zsh"; print -r -- fixture:$EDITOR'], env)
            assert "fixture:vim" in output

            # A child shell must run its own startup, not inherit the guard.
            output = run_zsh(["-lic", 'zsh -lic "print -r -- child:\\$ZSH_ENV_SOURCED_THIS_SHELL"'], env)
            assert "child:1" in output
            output = run_zsh(
                ["-lic", 'setopt allexport; source "$HOME/.config/zsh/env.zsh"; zsh -fc "print -r -- child-no-startup:\\${ZSH_ENV_SOURCED_THIS_SHELL:-unset}"'],
                env,
            )
            assert "child-no-startup:unset" in output, output

            # Real TTY path loads the plugin stub, then restores the removed local bin.
            output = run_zsh(["-lic", 'print -r -- "tty:$ZSH_HAS_TTY:${path[(I)$HOME/.local/bin]}"'], env, tty=True)
            assert "tty:1:" in output and "tty:1:0" not in output, output

    def test_fresh_default_branch_hook(self) -> None:
        """cd into a primary checkout on main fast-forwards it in the background, throttled, with one note."""
        with tempfile.TemporaryDirectory(prefix="zsh-ff-") as raw:
            home = Path(raw).resolve()
            env, upstream, clone, origin = ff_fixture(home)
            note = "main fast-forwarded 1 commit (origin/main)"
            wanted = advance(env, upstream, "b.txt")
            output = run_tty_session(env, home, [
                f"cd {clone}", WAIT_FF, "",
                f"cd {home}; cd {clone}/.",  # throttled: no second run within 10 minutes
                f"cd {home}/r.feat-x",  # a linked worktree: never
                'print -r -- "hooks:${chpwd_functions[(I)zsh_ff_default]}"',
            ])
            assert ff_calls(home) == [str(clone)], (ff_calls(home), output)
            assert FF_TIMEDOUT not in output, output
            assert head(env, clone) == wanted, output
            assert output.count(note) == 1 and f"r: {note}" not in output, output
            hooks = re.search(r"^hooks:(\d+)$", output, re.M)
            assert hooks and int(hooks[1]), output
            assert not re.search(r"^\[\d+\]|git-ff-default", output, re.M), output  # no job-control noise

            # A shell that starts in the checkout runs it at startup; up to date: no note.
            stamps = home / ".cache/loomatic/ff-default"
            for stamp in stamps.iterdir():
                stamp.unlink()
            output = run_tty_session(env, clone, [WAIT_FF, ""])
            assert FF_TIMEDOUT not in output, output
            assert ff_calls(home) == [str(clone)] * 2, ff_calls(home)
            assert "fast-forwarded" not in output, output

            # Off: another branch checked out, LOOMATIC_FF_DEFAULT=0, an agent harness shell, no TTY.
            for stamp in stamps.iterdir():
                stamp.unlink()
            subprocess.run(["git", "switch", "-q", "-c", "feat/y"], cwd=clone, env=env, check=True)
            run_tty_session(env, home, [f"cd {clone}"])
            subprocess.run(["git", "switch", "-q", "main"], cwd=clone, env=env, check=True)
            run_tty_session({**env, "LOOMATIC_FF_DEFAULT": "0"}, home, [f"cd {clone}"])
            former = {key: value for key, value in env.items() if key != "LOOMATIC_FF_DEFAULT"}
            run_tty_session({**env, "CLAUDECODE": "1"}, home, [f"cd {clone}"])
            run_zsh(["-lic", f"cd {clone}"], env)
            assert ff_calls(home) == [str(clone)] * 2, ff_calls(home)
            # The knob's name before the rename (DOTFILES_FF_DEFAULT=0) no longer switches it off.
            output = run_tty_session({**former, "DOTFILES_FF_DEFAULT": "0"}, home, [f"cd {clone}", WAIT_FF, ""])
            assert ff_calls(home) == [str(clone)] * 3 and FF_TIMEDOUT not in output, (ff_calls(home), output)

            # A failure is told once, until a success clears it.
            subprocess.run(["git", "remote", "set-url", "origin", str(home / "gone.git")], cwd=clone, env=env, check=True)
            outputs = []
            for _ in range(2):
                for stamp in stamps.glob("*%*"):
                    if not stamp.name.endswith(".fail"):
                        stamp.unlink()
                outputs.append(run_tty_session(env, home, [f"cd {clone}", WAIT_FF, ""]))
            assert all(FF_TIMEDOUT not in output for output in outputs), outputs
            assert outputs[0].count("fresh main skipped (fetch failed: ") == 1, outputs[0]
            assert "fresh main skipped" not in outputs[1], outputs[1]
            subprocess.run(["git", "remote", "set-url", "origin", str(origin)], cwd=clone, env=env, check=True)
            for stamp in stamps.glob("*%*"):
                if not stamp.name.endswith(".fail"):
                    stamp.unlink()
            output = run_tty_session(env, home, [f"cd {clone}", WAIT_FF, ""])
            assert FF_TIMEDOUT not in output, output
            assert not list(stamps.glob("*.fail")), list(stamps.iterdir())

    def test_claude_starts_lean(self) -> None:
        """Connectors, the Artifact tool and feedback drafts are off by default, an exported value
    wins, claude-full turns all three on (the Artifact switch unset: no value of it turns the tool on), and the
    shell keeps its defaults after it; Chrome is never ours."""
        with tempfile.TemporaryDirectory(prefix="zsh-claude-") as raw:
            home = Path(raw)
            env = fixture(home)
            for name in ("ENABLE_CLAUDEAI_MCP_SERVERS", "CLAUDE_CODE_ENABLE_CFC", "CLAUDE_CODE_DISABLE_ARTIFACT",
                         "CLAUDE_CODE_SEND_FEEDBACK"):
                env.pop(name, None)
            stub = home / ".local/bin/claude"
            stub.write_text('#!/bin/sh\nprintf \'claude:%s:%s:%s:%s:%s\\n\' "$ENABLE_CLAUDEAI_MCP_SERVERS" '
                        '"${CLAUDE_CODE_DISABLE_ARTIFACT-unset}" "${CLAUDE_CODE_SEND_FEEDBACK-unset}" '
                        '"${CLAUDE_CODE_ENABLE_CFC-unset}" "$*"\n', encoding="utf-8")
            stub.chmod(0o755)
            for mode in ("-lc", "-ic"):
                output = run_zsh([mode, "claude --resume x; claude-full --continue; claude y"], env)
                assert "claude:false:1:0:unset:--resume x" in output, (mode, output)
                assert "claude:true:unset:unset:unset:--continue" in output, (mode, output)
                assert "claude:false:1:0:unset:y" in output, (mode, output)
            output = run_zsh(["-lc", "claude"], {**env, "ENABLE_CLAUDEAI_MCP_SERVERS": "true",
                                                 "CLAUDE_CODE_DISABLE_ARTIFACT": "0", "CLAUDE_CODE_SEND_FEEDBACK": "1"})
            assert "claude:true:0:1:unset:" in output, output

    def test_single_compinit(self) -> None:
        """One compinit per TTY startup, with and without antidote, and completion works: the fpath antidote's
        bundle extends is in it, and the compdef calls its plugins make before it hold after it."""
        with tempfile.TemporaryDirectory(prefix="zsh-compinit-") as raw:
            home = Path(raw).resolve()
            env = compinit_fixture(home, "")  # an empty antidote.zsh: no `antidote`, so no plugins
            assert_completion(env, home, 1)
            run_zsh(["-ic", "compdef _fixturecmd wt"], env)
            assert len(compinit_runs(home)) == 1
        with tempfile.TemporaryDirectory(prefix="zsh-compinit-") as raw:
            home = Path(raw).resolve()
            env = compinit_fixture(home, ANTIDOTE_STUB)
            assert_completion(env, home, 1, plugin_compdef="plugincmd")
            output = run_tty_session(env, home, ['print -r -- "plugin:${_comps[plugincomp]}"'])
            assert "plugin:_plugincomp" in output, output

        installed = real_antidote()
        if installed is None:
            print("real antidote integration skipped: LOOMATIC_TEST_ANTIDOTE names no antidote checkout")
            return
        with tempfile.TemporaryDirectory(prefix="zsh-compinit-") as raw:
            home = Path(raw).resolve()
            env = compinit_fixture(home, installed)
            # The first startup bundles ~/.zsh_plugins.txt into the static ~/.zsh_plugins.zsh; later ones source it.
            for _ in range(2):
                assert_completion(env, home, 1, plugin_compdef="gfixture")
            assert (home / ".zsh_plugins.zsh").is_file()
            output = run_tty_session(env, home, ['print -r -- "pip:${_comps[pipfixture]}"'])
            assert "pip:_pipfixture" in output, output
            cache = f"{home}/antidote-home/github.com/ohmyzsh/ohmyzsh/cache/"
            assert (home / "plugin-log").read_text().splitlines()[:2] == [f"omz-lib:{cache}", "p10k"]

    def test_antidote_plugins(self) -> None:
        """A TTY shell loads ~/.zsh_plugins.txt through antidote, which lists the kept plugins only, in antigen's
        former order (no heroku or lein), with the oh-my-zsh variables antigen set; no dead prompt leftovers."""
        plugins = ROOT / "dotfiles/zsh/.zsh_plugins.txt"
        assert plugins.is_file(), "dotfiles/zsh/.zsh_plugins.txt lists the plugins"
        listed = [line.split("#", 1)[0].strip() for line in plugins.read_text(encoding="utf-8").splitlines()]
        assert [line for line in listed if line] == [
            "ohmyzsh/ohmyzsh path:lib", "ohmyzsh/ohmyzsh path:plugins/git", "ohmyzsh/ohmyzsh path:plugins/pip",
            "ohmyzsh/ohmyzsh path:plugins/command-not-found", "ohmyzsh/ohmyzsh path:plugins/wd",
            "zsh-users/zsh-syntax-highlighting", "zsh-users/zsh-completions", "romkatv/powerlevel10k"], listed
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-") as raw:
            home = Path(raw)
            env = fixture(home)
            (home / ".antidote/antidote.zsh").write_text(
                'antidote() { print -r -- "$*" >> "$HOME/antidote-calls"; [[ $1 == home ]] && REPLY="$HOME/ah"; }\n',
                encoding="utf-8")
            output = run_zsh(["-ic", 'print -r -- "omz:$ZSH:$ZSH_CACHE_DIR"'], env, tty=True)
            calls = home / "antidote-calls"
            assert calls.is_file(), output
            assert calls.read_text().splitlines() == ["home", f"load {home}/.zsh_plugins.txt"], calls.read_text()
            omz = f"{home}/ah/github.com/ohmyzsh/ohmyzsh"
            assert f"omz:{omz}:{omz}/cache/" in output, output
            # No TTY, or no plugin list: antidote is never asked.
            calls.unlink()
            run_zsh(["-ic", "true"], env)
            (home / ".zsh_plugins.txt").unlink()
            run_zsh(["-ic", "true"], env, tty=True)
            assert not calls.exists(), calls.read_text()
        zshrc = (ROOT / "dotfiles/zsh/.zshrc").read_text(encoding="utf-8")
        assert not re.search(r"(?m)^\s*#.*(SPACESHIP_|antigen (bundle|theme))", zshrc), "dead commented prompt lines"

    def test_antidote_from_the_mise_link_first_else_the_pinned_checkout(self) -> None:
        """#262: a TTY shell sources ~/.local/share/antidote/antidote.zsh (the installer's link to mise's install, full
        profiles) when it is readable, else ~/.antidote/antidote.zsh (the pinned checkout: access-only, or a machine
        not yet installed); never both, and mise never runs to find it."""
        with tempfile.TemporaryDirectory(prefix="zsh-antidote-source-") as raw:
            home = Path(raw)
            env = fixture(home)
            install = home / ".local/share/mise/installs/http-antidote/2.4.0"
            install.mkdir(parents=True)
            (install / "antidote.zsh").write_text('print -r -- mise >> "$HOME/antidote-sourced"\n'
                                                  'antidote() { [[ $1 == home ]] && REPLY="$HOME/ah"; }\n',
                                                  encoding="utf-8")
            link = home / ".local/share/antidote"
            sourced = home / "antidote-sourced"
            # A mise on PATH that records any call: the startup must not run it to find antidote.
            calls = home / "mise-calls"
            fake = home / "fake-mise"
            fake.mkdir()
            (fake / "mise").write_text(f'#!/bin/sh\nprintf "%s\\n" "$*" >> "{calls}"\n', encoding="utf-8")
            (fake / "mise").chmod(0o755)
            env["PATH"] = f"{fake}{os.pathsep}{env['PATH']}"
            for case, linked, checkout, expected in (("both", True, True, ["mise"]),
                                                     ("the link only", True, False, ["mise"]),
                                                     ("the checkout only", False, True, ["checkout"]),
                                                     ("a dangling link", "dangling", True, ["checkout"]),
                                                     ("neither", False, False, [])):
                with self.subTest(case):
                    sourced.unlink(missing_ok=True)
                    if link.is_symlink():
                        link.unlink()
                    if linked:
                        link.symlink_to(install if linked is True else home / "gone")
                    checkout_script = home / ".antidote/antidote.zsh"
                    if checkout:
                        checkout_script.write_text('print -r -- checkout >> "$HOME/antidote-sourced"\n'
                                                   'antidote() { [[ $1 == home ]] && REPLY="$HOME/ah"; }\n',
                                                   encoding="utf-8")
                    else:
                        checkout_script.unlink(missing_ok=True)
                    output = run_zsh(["-ic", "true"], env, tty=True)
                    found = sourced.read_text().splitlines() if sourced.exists() else []
                    assert found == expected, (case, found, output)
            # No TTY: neither is sourced.
            sourced.unlink(missing_ok=True)
            link.symlink_to(install)
            run_zsh(["-ic", "true"], env)
            assert not sourced.exists(), sourced.read_text()
            assert not calls.exists(), calls.read_text()

    def test_env_zsh_drops_unused_tools(self) -> None:
        """No Java 8 java_home subshell, RVM path, Alacritty TERMINAL, orphaned codext note or tmux plugin config
        (the managed tmux profile is gone); ANDROID_HOME stays."""
        env_zsh = (ROOT / "dotfiles/zsh/.config/zsh/env.zsh").read_text(encoding="utf-8")
        for gone in ("java_home", ".rvm/bin", "alacritty", "codext", "ZSH_TMUX_CONFIG", ".tmux.conf"):
            assert gone not in env_zsh, gone
        assert 'export ANDROID_HOME="$HOME/Library/Android/sdk"' in env_zsh

    def test_rustup_keg_precedes_cargo_bin(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-rustup-") as raw:
            home = Path(raw)
            shutil.copy2(ROOT / "dotfiles/zsh/.zshenv", home / ".zshenv")
            cargo_bin = home / ".cargo/bin"
            cargo_bin.mkdir(parents=True)
            (home / ".cargo/env").write_text('export PATH="$HOME/.cargo/bin:$PATH"\n', encoding="utf-8")
            keg = home / "brew/opt/rustup/bin"
            keg.mkdir(parents=True)
            env = {k: v for k, v in os.environ.items() if k not in (
                "CLAUDECODE", "CODEX_THREAD_ID", "ANTIGRAVITY_AGENT", "ANTIGRAVITY_CONVERSATION_ID",
                "LOOMATIC_LANE", "LOOMATIC_ZSH_BASH_COMPAT",
            )}
            env.update({"HOME": str(home), "ZDOTDIR": str(home), "HOMEBREW_PREFIX": str(home / "brew")})
            for mode in ("-c", "-lc"):
                entries = run_zsh([mode, "print -rl -- $path"], env).splitlines()
                assert str(keg) in entries and str(cargo_bin) in entries, (mode, entries)
                assert entries.index(str(keg)) < entries.index(str(cargo_bin)), (mode, entries)
                assert entries.count(str(keg)) == 1, (mode, entries)

    def test_local_bin_wins_over_system_and_homebrew_copies_of_an_inherited_path(self) -> None:
        # mise links the pinned tools into ~/.local/bin (#249) while a Homebrew or distro copy may stay: a login or
        # interactive shell puts ~/.local/bin just ahead of the first system or Homebrew directory, whether the
        # inherited PATH has it behind them or lacks it, and the entries the caller had in front of them (a lane's
        # guard shims, a virtualenv) stay in front, also after macOS's path_helper (/etc/zprofile, which puts the
        # system directories first: the managed .zshenv remembers the inherited order) and `brew shellenv`.
        with tempfile.TemporaryDirectory(prefix="zsh-prefer-local-bin-") as raw:
            home = Path(raw)
            env = fixture(home)
            (home / ".zshenv").write_text((ROOT / "dotfiles/zsh/.zshenv").read_text(encoding="utf-8")
                                          + (home / ".zshenv").read_text(encoding="utf-8"), encoding="utf-8")
            local_bin, shims, brew_bin, venv = home / ".local/bin", home / "shims", home / "brew/bin", home / "venv"
            for directory in (shims, brew_bin, venv):
                directory.mkdir(parents=True)
            # The gate's python3 directory is the caller's, as the shims are; the system directories follow it.
            gate, system = str(python_dir()), [*SYSTEM_DIRS, *SBIN_DIRS]
            env["HOMEBREW_PREFIX"] = str(home / "brew")
            modes = ("-lc", "-lic", "-ic")

            def entries_for(inherited: list[str], mode: str) -> tuple[list[str], int]:
                env["PATH"] = os.pathsep.join(inherited)
                entries = run_zsh([mode, "print -rl -- $path"], env).splitlines()
                assert "" not in entries, (mode, entries)
                assert entries.count(str(local_bin)) == 1, (mode, entries)
                at = entries.index(str(local_bin))
                assert all(at < entries.index(entry) for entry in (str(brew_bin), *system) if entry in entries), (
                    mode, entries)
                return entries, at

            # Behind the system directories, with the caller's shims in front.
            for mode in modes:
                entries, at = entries_for([str(shims), str(brew_bin), gate, *system, str(local_bin)], mode)
                assert entries.index(str(shims)) < at, (mode, entries)
            # Behind them, nothing of the caller's in front (the first entry is a system or Homebrew one): it goes
            # first among the inherited entries; only what the startup files prepend may precede it.
            for first in (str(brew_bin), "/usr/bin"):  # gate-python: zsh startup runs no python3
                inherited = [first, *(entry for entry in [str(brew_bin), gate, *system] if entry != first),
                             str(local_bin)]
                for mode in modes:
                    entries, at = entries_for(inherited, mode)
                    assert not set(entries[:at]) & set(inherited), (mode, first, entries)
            # Absent, with a caller's entry in front of the system directories: it stays in front.
            for mode in modes:
                entries, at = entries_for([str(venv), gate, *system], mode)
                assert entries.index(str(venv)) < entries.index(gate) < at, (mode, entries)
            # Absent, on a system PATH (a plain login on a fresh terminal): ahead of every system directory.
            for mode in modes:
                entries, at = entries_for(system, mode)
                assert not set(entries[:at]) & set(system), (mode, entries)

    def test_remote_command_finds_local_bin_without_reordering(self) -> None:
        # `ssh host cmd` runs `zsh -c` on sshd's system PATH and reads only ~/.zshenv.
        with tempfile.TemporaryDirectory(prefix="zsh-local-bin-") as raw:
            home = Path(raw)
            shutil.copy2(ROOT / "dotfiles/zsh/.zshenv", home / ".zshenv")
            local_bin = home / ".local/bin"
            local_bin.mkdir(parents=True)
            env = {k: v for k, v in os.environ.items() if k not in (
                "CLAUDECODE", "CODEX_THREAD_ID", "ANTIGRAVITY_AGENT", "ANTIGRAVITY_CONVERSATION_ID",
                "LOOMATIC_LANE", "LOOMATIC_ZSH_BASH_COMPAT",
            )}
            env.update({"HOME": str(home), "ZDOTDIR": str(home), "PATH": system_path(sbin=True)})
            entries = run_zsh(["-c", "print -rl -- $path"], env).splitlines()
            assert entries.count(str(local_bin)) == 1, entries
            assert entries[-1] == str(local_bin), entries  # appended after the system directories
            # A PATH that already has it (a lane's guard shims first) keeps its order and gets no second copy.
            shims = home / "shims"
            env["PATH"] = system_path(shims, local_bin)
            entries = run_zsh(["-c", "print -rl -- $path"], env).splitlines()
            assert entries.index(str(shims)) < entries.index(str(local_bin)) < len(entries) - 1, entries
            assert entries.count(str(local_bin)) == 1, entries
            # Interactive and login shells leave it to env.zsh (absent here): .zshenv adds nothing. The system's
            # own startup files may (a Linux /etc/profile that puts ~/.local/bin first for a login shell), so
            # compare with the same shell started without this .zshenv.
            env["PATH"] = system_path()
            bare = home / "bare"
            bare.mkdir()
            for mode in ("-ic", "-lc"):
                ours = run_zsh([mode, "print -rl -- $path"], env).splitlines()
                system = run_zsh([mode, "print -rl -- $path"], {**env, "ZDOTDIR": str(bare)}).splitlines()
                assert ours.count(str(local_bin)) == system.count(str(local_bin)), (mode, ours, system)

if __name__ == "__main__":
    unittest.main()
