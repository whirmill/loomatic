#!/usr/bin/env python3
"""Verify bash-compatible agent zsh guards, .zshrc neutralisation, quoting and env.zsh isolation."""
from __future__ import annotations

import os
import pty
import re
import select
import shutil
import subprocess
import tempfile
import time
import unittest
from pathlib import Path
from gate_python import system_path

ROOT = Path(__file__).resolve().parents[2]
ZSH_FILES = (
    ROOT / "dotfiles/zsh/.zshenv",
    ROOT / "dotfiles/zsh/.zprofile",
    ROOT / "dotfiles/zsh/.zshrc",
    ROOT / "dotfiles/zsh/.config/zsh/env.zsh",
)
AGENT_MARKERS = (
    "CLAUDECODE",
    "CODEX_THREAD_ID",
    "ANTIGRAVITY_AGENT",
    "ANTIGRAVITY_CONVERSATION_ID",
    "LOOMATIC_LANE",
)
SCRUB_ENV = (
    *AGENT_MARKERS,
    "LOOMATIC_ZSH_BASH_COMPAT",
    "LOOMATIC_LANE_SHIMS",
    "DIRENV_DIR",
    "DIRENV_FILE",
    "DIRENV_DIFF",
    "DIRENV_WATCHES",
    "ZSH_ENV_SOURCED_THIS_SHELL",
    "ZSH_ENV_SECRETS_LOADED",
    "REX_BIN_DIR",
    "HOMEBREW_PREFIX",
    "ZSH_PROJECT_NODE_KEY",
    "ZSH_PROJECT_NODE_BIN",
    "NVM_BIN",
    "NVM_INC",
    "NVM_NO_USE",
    "NVM_AUTO_USE",
    "NVM_LAZY_LOAD",
    "NVM_AUTO_USE_ACTIVE",
    "XDG_CACHE_HOME",
    "FPATH",
)
PROBE = 'v="a b"; set -- $v; echo $#; echo /nonexistent_*'
ENV_ZSH_FUNCTIONS_REQUIRED = (
    "prepend_path",
    "append_path",
    "prepend_fpath",
    "find_up_file",
    "zsh_nvm_resolve_bin",
    "zsh_nvm_apply_bin",
    "zsh_nvm_default_node",
    "zsh_project_node_select",
    "zsh_project_node",
    "zsh_project_node_hook",
    "zsh_ff_default_hook",
    "zsh_env_reapply_paths",
)
FAKE_NVM = """nvm() {
  [[ $1 == version ]] || return 1
  case $2 in
    24|24.*|v24*) print -r -- v24.1.0 ;;
    22|22.*|v22*) print -r -- v22.3.0 ;;
    *) print -r -- N/A ;;
  esac
}
"""


def fixture(home: Path) -> dict[str, str]:
    """Copy the real managed zsh files into an isolated HOME with all agent markers scrubbed."""
    shutil.copy2(ROOT / "dotfiles/zsh/.zshenv", home / ".zshenv")
    shutil.copy2(ROOT / "dotfiles/zsh/.zprofile", home / ".zprofile")
    shutil.copy2(ROOT / "dotfiles/zsh/.zshrc", home / ".zshrc")
    config = home / ".config/zsh"
    config.mkdir(parents=True)
    shutil.copy2(ROOT / "dotfiles/zsh/.config/zsh/env.zsh", config / "env.zsh")
    completions = home / "completion-fixture"
    completions.mkdir()
    (completions / "compinit").write_text("return 0\n", encoding="utf-8")
    env = {key: value for key, value in os.environ.items() if key not in SCRUB_ENV}
    env.update({
        "HOME": str(home),
        "ZDOTDIR": str(home),
        "FPATH": str(completions),
        "NVM_DIR": str(home / ".nvm"),
        "TERM": "xterm-256color",
        "LOOMATIC_FF_DEFAULT": "0",
    })
    return env


def run_zsh(args: list[str], env: dict[str, str], *, stdin_text: str | None = None) -> subprocess.CompletedProcess[str]:
    zsh = shutil.which("zsh")
    assert zsh, "zsh is required"
    return subprocess.run(
        [zsh, *args],
        env=env,
        input=stdin_text,
        text=True,
        capture_output=True,
        check=False,
        timeout=20,
    )


def run_tty_zsh(command: str, env: dict[str, str]) -> str:
    """Run an interactive `zsh -i -c` on a pseudo-terminal; return its last HOOK= line."""
    zsh = shutil.which("zsh")
    assert zsh, "zsh is required"
    pid, fd = pty.fork()
    if pid == 0:  # child
        try:
            os.execve(zsh, [zsh, "-i", "-c", command], env)
        finally:
            os._exit(127)
    output = b""
    reaped = False
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        ready, _, _ = select.select([fd], [], [], 0.5)
        if not ready:
            if os.waitpid(pid, os.WNOHANG)[0]:
                reaped = True
                break
            continue
        try:
            chunk = os.read(fd, 65536)
        except OSError:  # EIO once the child closed the terminal
            break
        if not chunk:
            break
        output += chunk
    else:
        os.kill(pid, 9)
    if not reaped:
        os.waitpid(pid, 0)
    os.close(fd)
    lines = [line.strip() for line in output.decode(errors="replace").splitlines() if "HOOK=" in line]
    return lines[-1] if lines else output.decode(errors="replace")


class ZshAgentShellTests(unittest.TestCase):
    def assert_bash_compat(self, result: subprocess.CompletedProcess[str], label: str) -> None:
        self.assertEqual(result.returncode, 0, (label, result.stdout, result.stderr))
        self.assertEqual(result.stdout.splitlines(), ["2", "/nonexistent_*"], (label, result.stdout, result.stderr))

    def assert_stock_zsh(self, result: subprocess.CompletedProcess[str], label: str) -> None:
        self.assertNotEqual(result.returncode, 0, (label, result.stdout, result.stderr))
        self.assertIn("1", result.stdout.splitlines(), (label, result.stdout, result.stderr))
        self.assertNotIn("/nonexistent_*", result.stdout, (label, result.stdout, result.stderr))
        self.assertIn("no matches found", result.stderr, (label, result.stdout, result.stderr))

    def test_matrix_markers_opt_out_and_invocation_modes(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-agent-matrix-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            script = home / "probe.zsh"
            script.write_text(f"{PROBE}\n", encoding="utf-8")

            # Every one of the 6 markers enables bash-compat in non-interactive -c and -lc.
            for marker in AGENT_MARKERS:
                marked = {**env, marker: "1"}
                for mode in ("-c", "-lc"):
                    with self.subTest(marker=marker, mode=mode):
                        self.assert_bash_compat(run_zsh([mode, PROBE], marked), f"{marker} {mode}")

            # Unmarked -c / -lc and LOOMATIC_ZSH_BASH_COMPAT=0 keep stock zsh semantics; the knob's name before the
            # rename (DOTFILES_ZSH_BASH_COMPAT=0) no longer opts out.
            for mode in ("-c", "-lc"):
                with self.subTest(case="unmarked", mode=mode):
                    self.assert_stock_zsh(run_zsh([mode, PROBE], env), f"unmarked {mode}")
                with self.subTest(case="opt-out", mode=mode):
                    opted_out = {**env, "CLAUDECODE": "1", "LOOMATIC_ZSH_BASH_COMPAT": "0"}
                    self.assert_stock_zsh(run_zsh([mode, PROBE], opted_out), f"opt-out {mode}")
                with self.subTest(case="the former name is not read", mode=mode):
                    former = {**env, "CLAUDECODE": "1", "DOTFILES_ZSH_BASH_COMPAT": "0"}
                    self.assert_bash_compat(run_zsh([mode, PROBE], former), f"former name {mode}")

            # Interactive -ic/-lic, script files and stdin scripts keep stock zsh semantics, marker or not.
            for label, run_env in (("unmarked", env), ("marked", {**env, "CLAUDECODE": "1"})):
                for mode in ("-ic", "-lic"):
                    with self.subTest(case=f"{label}-{mode}"):
                        self.assert_stock_zsh(run_zsh([mode, PROBE], run_env), f"{label} {mode}")
                with self.subTest(case=f"{label}-script"):
                    self.assert_stock_zsh(run_zsh([str(script)], run_env), f"{label} script")
                with self.subTest(case=f"{label}-stdin"):
                    self.assert_stock_zsh(run_zsh([], run_env, stdin_text=f"{PROBE}\n"), f"{label} stdin")

    def test_script_started_from_marked_command_shell_keeps_default_semantics(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-agent-child-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            script = home / "probe.zsh"
            script.write_text(f"{PROBE}\n", encoding="utf-8")
            for marker, mode in (("CLAUDECODE", "-c"), ("CODEX_THREAD_ID", "-lc")):
                with self.subTest(marker=marker, mode=mode):
                    result = run_zsh([mode, 'zsh "$HOME/probe.zsh"'], {**env, marker: "1"})
                    self.assert_stock_zsh(result, f"{marker} {mode} child script")

    def test_path_with_space_identical_after_zshenv_and_zprofile(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-agent-path-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            space_dir = home / "dir with space/bin"
            space_dir.mkdir(parents=True)
            keg = home / "brew/opt/rustup/bin"
            keg.mkdir(parents=True)
            env["HOMEBREW_PREFIX"] = str(home / "brew")
            env["PATH"] = system_path(space_dir, keg)
            marked = {**env, "CLAUDECODE": "1"}

            for mode in ("-c", "-lc"):
                with self.subTest(mode=mode):
                    plain = run_zsh([mode, 'print -rl -- "${path[@]}"'], env)
                    agent = run_zsh([mode, 'print -rl -- "${path[@]}"'], marked)
                    self.assertEqual(plain.returncode, 0, plain.stderr)
                    self.assertEqual(agent.returncode, 0, agent.stderr)
                    plain_entries = plain.stdout.splitlines()
                    agent_entries = agent.stdout.splitlines()
                    self.assertEqual(agent_entries, plain_entries)
                    self.assertEqual(agent_entries.count(str(space_dir)), 1, agent_entries)
                    self.assertNotIn(str(home / "dir"), agent_entries)
                    self.assertEqual(agent_entries.count(str(keg)), 1, agent_entries)

    def test_snapshot_simulation_zshrc_neutralisation_and_rex_bin_dir(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-agent-snap-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            rex_bin = "/tmp/a b/bin"
            env["REX_BIN_DIR"] = rex_bin
            env["PATH"] = system_path(rex_bin)
            marked = {**env, "CLAUDECODE": "1"}

            # Probe stock options at the top (env.zsh), lower (compinit) and late (Worktrunk's eval'd init) parts
            # of .zshrc, and in sdkman-init.sh when the lazy `sdk` loads it after .zshrc restored bash-compat.
            probe_line = (
                'print -r -- "PROBE:{tag}:$([[ -o shwordsplit ]] && echo on || echo off):'
                '$([[ -o nomatch ]] && echo on || echo off)"\n'
            )
            env_zsh = home / ".config/zsh/env.zsh"
            env_zsh.write_text(
                probe_line.format(tag="top") + env_zsh.read_text(encoding="utf-8"),
                encoding="utf-8",
            )
            sdkman = home / ".sdkman/bin/sdkman-init.sh"
            sdkman.parent.mkdir(parents=True)
            sdkman.write_text(
                probe_line.format(tag="sdk-init")
                + 'sdk() {{ print -r -- "SDK:$#:$1|$2"; {probe} }}\n'.format(probe=probe_line.format(tag="sdk").strip()),
                encoding="utf-8",
            )
            candidate_bin = home / ".sdkman/candidates/java/21/bin"
            candidate_bin.mkdir(parents=True)
            (candidate_bin.parent.parent / "current").symlink_to("21")
            (home / "completion-fixture/compinit").write_text(
                probe_line.format(tag="compinit") + "return 0\n",
                encoding="utf-8",
            )
            (home / "wt-init.zsh").write_text(probe_line.format(tag="wt"), encoding="utf-8")
            wt = home / ".local/bin/wt"
            wt.parent.mkdir(parents=True)
            wt.write_text('#!/bin/sh\n[ "$*" = "config shell init zsh" ] && cat "$HOME/wt-init.zsh"\n', encoding="utf-8")
            wt.chmod(0o755)

            # Exact snapshot simulation: marked `zsh -lc 'source ~/.zshrc; print -rl -- "${path[@]}"'`
            result = run_zsh(["-lc", 'source ~/.zshrc; print -rl -- "${path[@]}"'], marked)
            self.assertEqual(result.returncode, 0, result.stderr)
            lines = result.stdout.splitlines()
            self.assertIn("PROBE:compinit:off:on", lines, lines)
            self.assertIn("PROBE:wt:off:on", lines, lines)
            self.assertNotIn("PROBE:sdk-init:off:on", lines, lines)  # SDKMAN loads lazily, never at startup
            path_entries = [line for line in lines if not line.startswith("PROBE:")]
            self.assertIn(str(home / ".sdkman/candidates/java/current/bin"), path_entries)
            self.assertEqual(path_entries[0], rex_bin, path_entries)
            self.assertEqual(path_entries.count(rex_bin), 1, path_entries)
            self.assertNotIn("/tmp/a", path_entries)
            self.assertNotIn("b/bin", path_entries)

            # Verify options before, top (env.zsh sourced inside .zshrc), compinit, wt, restored after .zshrc, and
            # inside a lazy `sdk` call made with the restored bash-compat options (word splitting on, $v unquoted).
            cmd = (
                'unset ZSH_ENV_SOURCED_THIS_SHELL; '
                'print -r -- "PROBE:before:$([[ -o shwordsplit ]] && echo on || echo off):'
                '$([[ -o nomatch ]] && echo on || echo off)"; '
                'source ~/.zshrc; '
                'print -r -- "PROBE:after:$([[ -o shwordsplit ]] && echo on || echo off):'
                '$([[ -o nomatch ]] && echo on || echo off)"; '
                'v="use java"; sdk $v; sdk version; '
                'print -r -- "PROBE:after-sdk:$([[ -o shwordsplit ]] && echo on || echo off):'
                '$([[ -o nomatch ]] && echo on || echo off)"'
            )
            lifecycle = run_zsh(["-lc", cmd], marked)
            self.assertEqual(lifecycle.returncode, 0, lifecycle.stderr)
            probes = [line for line in lifecycle.stdout.splitlines() if line.startswith("PROBE:")]
            self.assertEqual(
                [line for line in lifecycle.stdout.splitlines() if line.startswith("SDK:")],
                ["SDK:2:use|java", "SDK:1:version|"],
                lifecycle.stdout,
            )
            self.assertEqual(
                probes,
                [
                    "PROBE:top:off:on",     # .zprofile before the guard
                    "PROBE:before:on:off",  # after .zprofile guard, before .zshrc
                    "PROBE:top:off:on",     # top of .zshrc (after line-1 neutralisation)
                    "PROBE:compinit:off:on",  # lower .zshrc (compinit)
                    "PROBE:wt:off:on",      # late .zshrc (Worktrunk's eval'd shell init)
                    "PROBE:after:on:off",   # restored at the end of .zshrc
                    "PROBE:sdk-init:off:on",  # first `sdk`: sdkman-init.sh sourced under stock options
                    "PROBE:sdk:off:on",     # ... and the loaded `sdk` it delegates to
                    "PROBE:sdk:on:off",     # a later `sdk` runs with the caller's options
                    "PROBE:after-sdk:on:off",  # the caller's options survive the lazy load
                ],
                probes,
            )

    def test_claude_style_snapshot_functions_and_aliases_match(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-agent-claude-snap-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            marked = {**env, "CLAUDECODE": "1"}
            dump_names = (
                'source ~/.zshrc; '
                'print -r -- "===FUNCS==="; print -rl -- ${(ok)functions}; '
                'print -r -- "===ALIASES==="; print -rl -- ${(ok)aliases}'
            )
            plain = run_zsh(["-lc", dump_names], env)
            agent = run_zsh(["-lc", dump_names], marked)
            self.assertEqual(plain.returncode, 0, plain.stderr)
            self.assertEqual(agent.returncode, 0, agent.stderr)
            self.assertEqual(agent.stdout, plain.stdout)
            self.assertIn("nvimide", agent.stdout.splitlines())
            self.assertIn("nvim-ide", agent.stdout.splitlines())
            # nvimide sets the IDE flag under its current name (nvim's ide.lua still reads the former one too).
            body = run_zsh(["-lc", "source ~/.zshrc; whence -f nvimide"], env)
            self.assertIn("let g:loomatic_ide = 1", body.stdout)
            self.assertNotIn("dotfiles_ide", body.stdout)

            # Sourcing a Claude-style snapshot preserves bash-compat options for the command.
            snap = home / "claude.snap"
            build = run_zsh(["-lc", "source ~/.zshrc; setopt"], marked)
            self.assertEqual(build.returncode, 0, build.stderr)
            opts = [opt for opt in build.stdout.splitlines() if opt not in ("login", "interactive", "norcs")]
            self.assertIn("shwordsplit", opts)
            self.assertIn("nonomatch", opts)
            snap.write_text("".join(f"setopt {opt}\n" for opt in opts), encoding="utf-8")
            self.assert_bash_compat(run_zsh(["-fc", f'source "{snap}"; {PROBE}'], env), "claude snapshot")

    def test_codex_style_setopt_snapshot(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-agent-codex-snap-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            marked = {**env, "CODEX_THREAD_ID": "thread-1"}
            captured = run_zsh(["-lc", "setopt"], marked)
            self.assertEqual(captured.returncode, 0, captured.stderr)
            opts = [opt for opt in captured.stdout.splitlines() if opt not in ("login", "interactive", "norcs")]
            self.assertIn("shwordsplit", opts)
            self.assertIn("nonomatch", opts)
            snap = home / "codex.snap"
            snap.write_text("".join(f"setopt {opt}\n" for opt in opts), encoding="utf-8")
            result = run_zsh(["-fc", f'source "{snap}"; {PROBE}'], env)
            self.assert_bash_compat(result, "codex setopt snapshot")

    def test_source_startup_files_in_unmarked_shell_exits_zero(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-agent-rc0-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            for mode, target in (
                ("-fc", "$HOME/.zshrc"),
                ("-c", "$HOME/.zshrc"),
                ("-lc", "$HOME/.zshrc"),
                ("-fc", "$HOME/.zshenv"),
                ("-fc", "$HOME/.zprofile"),
            ):
                with self.subTest(mode=mode, target=target):
                    result = run_zsh([mode, f'source "{target}"'], env)
                    self.assertEqual(result.returncode, 0, (mode, target, result.stdout, result.stderr))

    def test_zlogin_sourcing_profile_with_unquoted_expansion(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-agent-zlogin-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            (home / "rvm/bin").mkdir(parents=True)
            (home / ".zlogin").write_text('[[ -s "$HOME/.profile" ]] && source "$HOME/.profile"\n', encoding="utf-8")
            (home / ".profile").write_text(
                '_val="hello world"\n'
                '_copy=$_val\n'
                '[[ -s $HOME/.profile_extra ]] && . $HOME/.profile_extra\n'
                'export ZLOGIN_PROBE="$_copy:${EXTRA_OK:-no}"\n',
                encoding="utf-8",
            )
            (home / ".profile_extra").write_text(
                'export EXTRA_OK=yes\nexport PATH="$HOME/rvm/bin:$PATH"\n',
                encoding="utf-8",
            )
            check = 'print -r -- "$ZLOGIN_PROBE"; print -r -- "${path[(I)$HOME/rvm/bin]}"'
            plain = run_zsh(["-lc", check], env)
            marked = run_zsh(["-lc", check], {**env, "CLAUDECODE": "1"})
            self.assertEqual(plain.returncode, 0, plain.stderr)
            self.assertEqual(marked.returncode, 0, marked.stderr)
            self.assertEqual(marked.stdout, plain.stdout)
            lines = marked.stdout.splitlines()
            self.assertEqual(lines[0], "hello world:yes")
            self.assertGreater(int(lines[1]), 0)
            # Marked login shell still has bash-compat active after .zlogin finishes.
            self.assert_bash_compat(run_zsh(["-lc", PROBE], {**env, "CLAUDECODE": "1"}), "marked after zlogin")

    def test_project_node_selection_identical_with_and_without_options(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-agent-node-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            (home / ".nvm").mkdir()
            (home / ".nvm/nvm.sh").write_text(FAKE_NVM, encoding="utf-8")
            for version in ("v24.1.0", "v22.3.0"):
                bin_dir = home / f".nvm/versions/node/{version}/bin"
                bin_dir.mkdir(parents=True)
                node = bin_dir / "node"
                node.write_text(f"#!/bin/sh\necho {version}\n", encoding="utf-8")
                node.chmod(0o755)
            (home / "nvmrc-project").mkdir()
            (home / "nvmrc-project/.nvmrc").write_text("24\n", encoding="utf-8")
            (home / "engines-project").mkdir()
            (home / "engines-project/package.json").write_text(
                '{"engines": {"node": "22.x"}}\n',
                encoding="utf-8",
            )
            space_dir = home / "space dir/bin"
            space_dir.mkdir(parents=True)
            env["PATH"] = system_path(space_dir)
            marked = {**env, "CLAUDECODE": "1"}

            cmd = (
                'cd "$HOME/nvmrc-project"; print -r -- "n1:${commands[node]}"; '
                'cd "$HOME/engines-project"; print -r -- "n2:${commands[node]}"; '
                'print -rl -- "${path[@]}"'
            )
            plain = run_zsh(["-lc", cmd], env)
            agent = run_zsh(["-lc", cmd], marked)
            self.assertEqual(plain.returncode, 0, plain.stderr)
            self.assertEqual(agent.returncode, 0, agent.stderr)
            self.assertEqual(agent.stdout, plain.stdout)
            lines = agent.stdout.splitlines()
            self.assertEqual(lines[0], f"n1:{home}/.nvm/versions/node/v24.1.0/bin/node")
            self.assertEqual(lines[1], f"n2:{home}/.nvm/versions/node/v22.3.0/bin/node")
            self.assertEqual(lines[2:].count(str(space_dir)), 1, lines[2:])

            # Caller keeps bash-compat options after chpwd enters AND leaves a project (emulate -L zsh is local),
            # and leaving strips the project nvm Node in both plain and marked non-TTY shells.
            after_cd = run_zsh(["-lc", f'cd "$HOME/nvmrc-project"; {PROBE}'], marked)
            self.assert_bash_compat(after_cd, "marked after cd into project")

            leave_cmd = (
                'cd "$HOME/nvmrc-project"; print -r -- "in:${commands[node]:-none}"; '
                'cd "$HOME"; print -r -- "out:${commands[node]:-none}:${NVM_BIN-unset}:${ZSH_PROJECT_NODE_BIN-unset}"'
            )
            leave_plain = run_zsh(["-lc", leave_cmd], env)
            leave_agent = run_zsh(["-lc", leave_cmd], marked)
            self.assertEqual(leave_plain.returncode, 0, leave_plain.stderr)
            self.assertEqual(leave_agent.returncode, 0, leave_agent.stderr)
            self.assertEqual(leave_agent.stdout, leave_plain.stdout)
            leave_lines = leave_agent.stdout.splitlines()
            self.assertEqual(leave_lines[0], f"in:{home}/.nvm/versions/node/v24.1.0/bin/node")
            self.assertNotIn("/.nvm/", leave_lines[1], leave_lines)
            self.assertTrue(leave_lines[1].endswith(":unset:unset"), leave_lines)

            after_leave = run_zsh(["-lc", f'cd "$HOME/nvmrc-project"; cd "$HOME"; {PROBE}'], marked)
            self.assert_bash_compat(after_leave, "marked after cd out of project")

    def test_env_zsh_functions_have_emulate_l_zsh_and_zprofile_drops_orbstack(self) -> None:
        text = (ROOT / "dotfiles/zsh/.config/zsh/env.zsh").read_text(encoding="utf-8")
        lines = text.splitlines()
        found: dict[str, str] = {}
        pattern = re.compile(r"^([a-zA-Z0-9_]+)\(\)\s*\{$")
        for index, line in enumerate(lines):
            match = pattern.match(line)
            if not match:
                continue
            first_body = next(
                (body.strip() for body in lines[index + 1:] if body.strip() and not body.strip().startswith("#")),
                "",
            )
            found[match.group(1)] = first_body
        for name in ENV_ZSH_FUNCTIONS_REQUIRED:
            with self.subTest(function=name):
                self.assertIn(name, found, f"function {name} not found in env.zsh")
                self.assertEqual(found[name], "emulate -L zsh", f"{name} must start with emulate -L zsh")
        for name, first_body in sorted(found.items()):
            if name.startswith(("zsh_", "_zsh_")):
                with self.subTest(zsh_function=name):
                    self.assertEqual(first_body, "emulate -L zsh", f"{name} must start with emulate -L zsh")

        zprofile = (ROOT / "dotfiles/zsh/.zprofile").read_text(encoding="utf-8")
        self.assertNotIn("orbstack", zprofile.lower())

    def test_direnv_hook_only_in_tty_shells_outside_lanes(self) -> None:
        probe = (
            'if typeset -f _direnv_hook >/dev/null; then h=on; else h=off; fi; '
            'print "HOOK=$h:${DIRENV_PROBE:-none}"'
        )
        with tempfile.TemporaryDirectory(prefix="zsh-direnv-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            fake_bin = home / "fake-bin"
            fake_bin.mkdir()
            direnv = fake_bin / "direnv"
            direnv.write_text(
                '#!/bin/sh\ncase "$1 $2" in\n'
                '  "hook zsh") echo "_direnv_hook() { :; }" ;;\n'
                '  "export zsh") echo "export DIRENV_PROBE=early" ;;\n'
                'esac\nexit 0\n',
                encoding="utf-8",
            )
            direnv.chmod(0o755)
            env["PATH"] = system_path(fake_bin)

            # The user's TTY shell: the early export before the instant prompt, then the hook.
            self.assertEqual(run_tty_zsh(probe, env), "HOOK=on:early")
            for marker in ("LOOMATIC_LANE", "CLAUDECODE", "CODEX_THREAD_ID",
                           "ANTIGRAVITY_AGENT", "ANTIGRAVITY_CONVERSATION_ID"):
                with self.subTest(tty_marker=marker):
                    self.assertEqual(run_tty_zsh(probe, {**env, marker: "1"}), "HOOK=off:none")
            for label, extra in (("plain", {}), ("claude", {"CLAUDECODE": "1"})):
                with self.subTest(shell=label):
                    result = run_zsh(["-ilc", probe], {**env, **extra}, stdin_text="")
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertIn("HOOK=off:none", result.stdout.splitlines(), result.stdout)

    def test_env_zsh_keeps_an_inherited_kubeconfig(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-kubeconfig-") as raw:
            home = Path(raw).resolve()
            env = fixture(home)
            show = 'source ~/.config/zsh/env.zsh; print -r -- "K=$KUBECONFIG:$KUBE_CONFIG_PATH"'
            inherited = run_zsh(["-c", show], {**env, "KUBECONFIG": "/tmp/client/kubeconfig"})
            self.assertEqual(inherited.returncode, 0, inherited.stderr)
            self.assertIn("K=/tmp/client/kubeconfig:/tmp/client/kubeconfig", inherited.stdout.splitlines())
            default = run_zsh(["-c", show], {k: v for k, v in env.items() if k != "KUBECONFIG"})
            self.assertEqual(default.returncode, 0, default.stderr)
            self.assertIn(f"K={home}/.kube/config:{home}/.kube/config", default.stdout.splitlines())

    def test_env_zsh_drops_only_the_retired_delta_lazygit_overlay(self) -> None:
        # A process started before the sync that retired the delta component may still export the overlay's
        # LG_CONFIG_FILE (to a file the sync moved away): a new shell drops it, never a value set elsewhere.
        with tempfile.TemporaryDirectory(prefix="zsh-delta-overlay-") as raw:
            home = Path(raw).resolve()
            env = {k: v for k, v in fixture(home).items() if k not in ("LG_CONFIG_FILE", "ZSH_DELTA_LG_CONFIG_FILE")}
            show = ('source ~/.config/zsh/env.zsh; print -r -- "L=${LG_CONFIG_FILE-unset}:'
                    '${ZSH_DELTA_LG_CONFIG_FILE-unset}"')
            overlay = f"{home}/.config/delta/lazygit.yml"
            cases = (
                ("ours", {"LG_CONFIG_FILE": overlay, "ZSH_DELTA_LG_CONFIG_FILE": overlay}, "L=unset:unset"),
                ("theirs", {"LG_CONFIG_FILE": "/tmp/mine.yml", "ZSH_DELTA_LG_CONFIG_FILE": overlay},
                 "L=/tmp/mine.yml:unset"),
                ("plain", {"LG_CONFIG_FILE": "/tmp/mine.yml"}, "L=/tmp/mine.yml:unset"),
                ("none", {}, "L=unset:unset"),
            )
            for label, extra, expected in cases:
                with self.subTest(case=label):
                    result = run_zsh(["-c", show], {**env, **extra})
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertIn(expected, result.stdout.splitlines(), result.stdout)

    def test_env_zsh_pi_osc52_only_in_multiplexers_on_linux(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-pi-osc52-") as raw:
            home = Path(raw).resolve()
            base = {k: v for k, v in fixture(home).items() if k not in ("REX_BLOCK", "HERDR_ENV", "PI_CLIPBOARD_OSC52")}
            cases = (
                ("linux-gnu", {"REX_BLOCK": "block:x"}, "1"),
                ("linux-gnu", {"HERDR_ENV": "1"}, "1"),
                ("linux-gnu", {"REX_BLOCK": "block:x", "PI_CLIPBOARD_OSC52": "0"}, "0"),
                ("linux-gnu", {}, "unset"),
                ("darwin25.0", {"REX_BLOCK": "block:x"}, "unset"),
            )
            for ostype, extra, expected in cases:
                with self.subTest(ostype=ostype, env=extra):
                    show = (f"OSTYPE={ostype}; source ~/.config/zsh/env.zsh; "
                            'print -r -- "P=${PI_CLIPBOARD_OSC52-unset}"')
                    result = run_zsh(["-c", show], {**base, **extra})
                    self.assertEqual(result.returncode, 0, result.stderr)
                    self.assertIn(f"P={expected}", result.stdout.splitlines())

    def test_zsh_syntax_check(self) -> None:
        for path in ZSH_FILES:
            with self.subTest(file=str(path.relative_to(ROOT))):
                result = run_zsh(["-n", str(path)], os.environ.copy())
                self.assertEqual(result.returncode, 0, result.stderr)


def main() -> int:
    if not shutil.which("zsh"):
        print("zsh absent; agent shell check skipped")
        return 0
    suite = unittest.defaultTestLoader.loadTestsFromTestCase(ZshAgentShellTests)
    result = unittest.TextTestRunner(verbosity=2).run(suite)
    return 0 if result.wasSuccessful() else 1


if __name__ == "__main__":
    raise SystemExit(main())
