#!/usr/bin/env python3
"""Exercise managed zsh startup in an isolated HOME without real secrets."""
from __future__ import annotations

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
from gate_python import system_path


ROOT = Path(__file__).resolve().parents[1]


def fixture(home: Path) -> dict[str, str]:
    shutil.copy2(ROOT / "zsh/.zprofile", home / ".zprofile")
    shutil.copy2(ROOT / "zsh/.zshrc", home / ".zshrc")
    # This probes startup/secret loading, not host completion ownership. Like
    # the Antigen stub below, isolate completions from runner-specific prompts.
    completions = home / "completion-fixture"
    completions.mkdir()
    (completions / "compinit").write_text("return 0\n", encoding="utf-8")
    (home / ".zshenv").write_text('fpath=("$HOME/completion-fixture")\n', encoding="utf-8")
    config = home / ".config/zsh"
    config.mkdir(parents=True)
    shutil.copy2(ROOT / "zsh/.config/zsh/env.zsh", config / "env.zsh")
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
    antigen = home / ".antigen/antigen.zsh"
    antigen.parent.mkdir()
    antigen.write_text(
        "antigen() {\n"
        "  if [[ $1 == apply ]]; then\n"
        "    path=(${path:#$HOME/.local/bin})\n"
        "    export PATH=\"$HOME/plugin/bin:$PATH\"\n"
        "  fi\n"
        "}\n",
        encoding="utf-8",
    )
    env = os.environ.copy()
    for name in tuple(env):
        if name.startswith(("HERDR_", "LOOMATIC_LANE", "GIT_CONFIG")):
            env.pop(name)
    for name in ("ZSH_ENV_SOURCED_THIS_SHELL", "ZSH_ENV_SECRETS_LOADED", "FIXTURE_SECRET", "XDG_CACHE_HOME",
                 "CLAUDECODE", "CODEX_THREAD_ID", "ANTIGRAVITY_AGENT", "ANTIGRAVITY_CONVERSATION_ID",
                 "LOOMATIC_ZSH_BASH_COMPAT", "LOOMATIC_FF_DEFAULT"):
        env.pop(name, None)
    env["PATH"] = os.pathsep.join(entry for entry in env["PATH"].split(os.pathsep)
                                  if not (Path(entry) / "lane-shim.sh").is_file())
    # The fresh-default-branch hook stays off unless a test turns it on: a TTY
    # shell started in a real checkout must never fetch it.
    env.update({"HOME": str(home), "ZDOTDIR": str(home), "NVM_DIR": str(home / ".nvm"), "TERM": "xterm-256color",
                "LOOMATIC_FF_DEFAULT": "0", "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1"})
    return env


def run_zsh(args: list[str], env: dict[str, str], *, tty: bool = False, cwd: Path | None = None) -> str:
    zsh = shutil.which("zsh")
    assert zsh, "zsh is required"
    if not tty:
        result = subprocess.run([zsh, *args], env=env, cwd=cwd, text=True, capture_output=True, check=True, timeout=20)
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


FAKE_NVM = """nvm() {
  [[ $1 == version ]] || return 1
  case $2 in
    24|24.*|v24*) print -r -- v24.1.0 ;;
    22|22.*|v22*) print -r -- v22.3.0 ;;
    *) print -r -- N/A ;;
  esac
}
"""

# corepack enable --install-directory DIR NAME: record the call, add the shim.
FAKE_COREPACK = """#!/bin/sh
printf '%s\\n' "$*" >> "$HOME/corepack-calls"
ln -s corepack "$3/$4"
"""


def node_fixture(home: Path) -> dict[str, str]:
    env = fixture(home)
    for name in ("ZSH_PROJECT_NODE_KEY", "ZSH_PROJECT_NODE_BIN", "NVM_BIN", "NVM_INC"):
        env.pop(name, None)
    (home / ".nvm").mkdir()
    (home / ".nvm/nvm.sh").write_text(FAKE_NVM, encoding="utf-8")
    system = home / "system/bin"
    for bin_dir, version in ((home / ".nvm/versions/node/v24.1.0/bin", "v24.1.0"),
                             (home / ".nvm/versions/node/v22.3.0/bin", "v22.3.0"), (system, "v26.0.0")):
        bin_dir.mkdir(parents=True)
        (bin_dir / "node").write_text(f"#!/bin/sh\necho {version}\n", encoding="utf-8")
        (bin_dir / "corepack").write_text(FAKE_COREPACK, encoding="utf-8")
        for tool in ("node", "corepack"):
            (bin_dir / tool).chmod(0o755)
    pnpm_project = '{\n  "name": "p",\n  "packageManager": "pnpm@10.34.9"\n}\n'
    (home / "nvmrc-project/sub").mkdir(parents=True)
    (home / "nvmrc-project/.nvmrc").write_text("24\n", encoding="utf-8")
    (home / "nvmrc-project/package.json").write_text(pnpm_project, encoding="utf-8")
    (home / "engines-project").mkdir()
    (home / "engines-project/package.json").write_text(
        '{\n  "engines": {\n    "pnpm": "10",\n    "node": "22.x"\n  },\n  "packageManager": "yarn@4.5.0"\n}\n',
        encoding="utf-8",
    )
    (home / "system-project").mkdir()
    (home / "system-project/package.json").write_text(pnpm_project, encoding="utf-8")
    env["PATH"] = system_path(system)
    return env


def corepack_calls(home: Path) -> list[str]:
    calls = home / "corepack-calls"
    return calls.read_text().splitlines() if calls.exists() else []


FAKE_NVM_LOGGED = """print -r -- "source:${1:-eager}" >> "${NVM_TEST_LOG}"

nvm_find_nvmrc() {
  emulate -L zsh
  local dir="$PWD"
  while :; do
    if [[ -f "$dir/.nvmrc" ]]; then
      print -r -- "$dir/.nvmrc"
      return 0
    fi
    [[ "$dir" == "/" ]] && return 1
    dir="${dir:h}"
  done
}

_fake_nvm_resolve() {
  emulate -L zsh
  local nvm_dir="${NVM_DIR%/}" spec="${1:-}"
  if [[ "$spec" == default && -r "$nvm_dir/alias/default" ]]; then
    IFS= read -r spec < "$nvm_dir/alias/default"
  fi
  spec="${spec%%#*}"
  spec="${spec%$'\\r'}"
  spec="${spec#"${spec%%[![:space:]]*}"}"
  spec="${spec%"${spec##*[![:space:]]}"}"
  spec="${spec#v}"
  if [[ -n "$spec" && -x "$nvm_dir/versions/node/v${spec}/bin/node" ]]; then
    print -r -- "v${spec}"
    return 0
  fi
  local -a matches
  local dir
  matches=("$nvm_dir"/versions/node/v${spec}.*(N-/On))
  for dir in "${matches[@]}"; do
    if [[ -x "$dir/bin/node" ]]; then
      print -r -- "${dir:t}"
      return 0
    fi
  done
  print -r -- "N/A"
  return 1
}

nvm() {
  emulate -L zsh
  print -r -- "nvm $*" >> "${NVM_TEST_LOG}"
  local nvm_dir="${NVM_DIR%/}" cmd="${1:-}"
  case "$cmd" in
    version)
      if (( $# < 2 )); then
        if [[ -n "${NVM_BIN:-}" && "${NVM_BIN}" == "${nvm_dir}/versions/node/"*/bin ]]; then
          print -r -- "${${NVM_BIN:h}:t}"
        else
          print -r -- "system"
        fi
        return 0
      fi
      _fake_nvm_resolve "$2"
      return 0
      ;;
    use)
      local spec="${2:-}" rc ver bin entry
      if [[ -z "$spec" ]]; then
        rc="$(nvm_find_nvmrc)" || return 1
        IFS= read -r spec < "$rc"
      fi
      ver="$(_fake_nvm_resolve "$spec")" || return 1
      bin="${nvm_dir}/versions/node/${ver}/bin"
      # Mirror nvm.sh's nvm_change_path: replace in place when an nvm bin precedes system bins, else prepend.
      local -a new_path
      local replaced=0 seen_sys=0
      for entry in "${path[@]}"; do
        if [[ "$entry" == (/bin|/usr/bin|/usr/local/bin) ]]; then  # gate-python: mirrors nvm_change_path check, not a PATH
          seen_sys=1
        fi
        if (( ! replaced && ! seen_sys )) && [[ "$entry" == "${nvm_dir}/versions/node/"*/bin ]]; then
          new_path+=("$bin")
          replaced=1
        else
          new_path+=("$entry")
        fi
      done
      if (( replaced )); then
        path=("${new_path[@]}")
      else
        path=("$bin" "${path[@]}")
      fi
      export PATH NVM_BIN="$bin" NVM_INC="${bin:h}/include/node"
      rehash
      return 0
      ;;
    *)
      return 1
      ;;
  esac
}

if [[ "${1:-}" != "--no-use" ]]; then
  nvm use default
fi
"""

ANTIGEN_ZSH_NVM_STUB = """antigen() {
  if [[ $1 == apply ]]; then
    path=(${path:#$HOME/.local/bin})
    export PATH="$HOME/plugin/bin:$PATH"
    print -r -- "zsh-nvm-env:NVM_NO_USE=${NVM_NO_USE-unset}:NVM_AUTO_USE=${NVM_AUTO_USE-unset}:NVM_LAZY_LOAD=${NVM_LAZY_LOAD-unset}" >> "${NVM_TEST_LOG}"
    local nvm_dir="${NVM_DIR%/}"
    if [[ -f "$nvm_dir/nvm.sh" ]]; then
      if [[ "${NVM_NO_USE:-}" == true ]]; then
        source "$nvm_dir/nvm.sh" --no-use
      else
        () { source "$nvm_dir/nvm.sh"; }
      fi
      if [[ "${NVM_AUTO_USE:-}" == true ]]; then
        _zsh_nvm_auto_use() {
          typeset -f nvm_find_nvmrc >/dev/null 2>&1 || return 0
          local cur rc target
          cur="$(nvm version)"
          rc="$(nvm_find_nvmrc)"
          if [[ -n "$rc" ]]; then
            target="$(nvm version "$(cat "$rc")")"
            if [[ "$target" != "N/A" && "$target" != "$cur" ]]; then
              nvm use "$target"
              export NVM_AUTO_USE_ACTIVE=true
            fi
          elif [[ "$cur" != "$(nvm version default)" && "${NVM_AUTO_USE_ACTIVE:-}" == true ]]; then
            nvm use default
          fi
        }
        typeset -ga chpwd_functions
        (( ${chpwd_functions[(Ie)_zsh_nvm_auto_use]} )) || chpwd_functions+=(_zsh_nvm_auto_use)
        _zsh_nvm_auto_use
      fi
    fi
  fi
}
"""


def install_fake_node(nvm_dir: Path, version: str, *, executable: bool = True) -> Path:
    bin_dir = nvm_dir / "versions/node" / version / "bin"
    bin_dir.mkdir(parents=True, exist_ok=True)
    node = bin_dir / "node"
    node.write_text(f"#!/bin/sh\necho {version}\n", encoding="utf-8")
    node.chmod(0o755 if executable else 0o644)
    return bin_dir


def write_nvm_alias(nvm_dir: Path, name: str, content: str) -> None:
    target = nvm_dir / "alias" / name
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_bytes(content.encode("utf-8"))


def nvm_tty_fixture(
    home: Path,
    versions: tuple[str, ...],
    aliases: dict[str, str] | None = None,
    *,
    nvm_dir: Path | None = None,
    trailing_slash: bool = False,
) -> tuple[dict[str, str], Path]:
    """Isolated HOME with a fake zsh-nvm Antigen stub, logging fake nvm.sh, fake node binaries and aliases."""
    env = fixture(home)
    for name in tuple(env):
        if name.startswith(("NVM_", "ZSH_NVM_", "ZSH_PROJECT_NODE_", "REX_", "DIRENV_", "SDKMAN_")):
            env.pop(name)
    root = nvm_dir or (home / ".nvm")
    root.mkdir(parents=True, exist_ok=True)
    (root / "nvm.sh").write_text(FAKE_NVM_LOGGED, encoding="utf-8")
    for version in versions:
        install_fake_node(root, version)
    for alias_name, content in (aliases or {}).items():
        write_nvm_alias(root, alias_name, content)
    system = home / "system/bin"
    system.mkdir(parents=True, exist_ok=True)
    sys_node = system / "node"
    sys_node.write_text("#!/bin/sh\necho system-node\n", encoding="utf-8")
    sys_node.chmod(0o755)
    (home / ".antigen/antigen.zsh").write_text(ANTIGEN_ZSH_NVM_STUB, encoding="utf-8")
    env["PATH"] = system_path(system)
    env["NVM_DIR"] = f"{root}/" if trailing_slash else str(root)
    env["NVM_TEST_LOG"] = str(home / "nvm-calls.log")
    return env, root


def nvm_log_lines(home: Path) -> list[str]:
    log = home / "nvm-calls.log"
    lines = log.read_text(encoding="utf-8").splitlines() if log.exists() else []
    log.unlink(missing_ok=True)
    return lines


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
                       f'exec "{sys.executable}" "{ROOT / "git/bin/git-ff-default"}" "$@"\n', encoding="utf-8")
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


# What Antigen's generated cache (init.zsh) does on `antigen apply`: compinit is
# deferred to the first prompt, and compdef is a no-op until it runs.
ANTIGEN_CACHE_STUB = """antigen() {
  [[ $1 == apply ]] || return 0
  _antigen_compinit () {
    autoload -Uz compinit; compinit -i -d "$HOME/.antigen/.zcompdump"; compdef _antigen antigen
    add-zsh-hook -D precmd _antigen_compinit
  }
  autoload -Uz add-zsh-hook; add-zsh-hook precmd _antigen_compinit
  compdef () {}
}
"""


ANTIGEN_BUNDLES = ("robbyrussell/oh-my-zsh/lib", "zsh-users/zsh-syntax-highlighting", "zsh-users/zsh-completions",
                   "romkatv/powerlevel10k", "lukechilds/zsh-nvm",
                   *(f"robbyrussell/oh-my-zsh/plugins/{name}"
                     for name in ("git", "pip", "command-not-found", "wd")))


def antigen_candidates() -> tuple[Path, ...]:
    return (Path.home() / ".antigen/antigen.zsh", Path("/opt/homebrew/share/antigen/antigen.zsh"),
            Path("/home/linuxbrew/.linuxbrew/share/antigen/antigen.zsh"))


def antigen_is_complete(candidate: Path) -> bool:
    """A complete standalone script defines antigen-apply; the managed wrapper needs its sibling implementation."""
    source = candidate.read_text(encoding="utf-8", errors="replace")
    defines_apply = re.search(r"(?m)^\s*(?:function\s+)?antigen-apply\s*(?:\(\s*\))?\s*\{", source)
    return bool(defines_apply or (candidate.parent / "bin/antigen.zsh").is_file())


def real_antigen() -> Path | None:
    """An installed complete Antigen implementation to copy (read only), else None."""
    for candidate in antigen_candidates():
        if candidate.is_file() and antigen_is_complete(candidate):
            return candidate
    return None


def antigen_skip_reason() -> str:
    """Explain why an installed wrapper is incomplete, or why no candidate was available."""
    for candidate in antigen_candidates():
        if candidate.is_file() and not antigen_is_complete(candidate):
            implementation = candidate.parent / "bin/antigen.zsh"
            return (f"{candidate} is wrapper-only: it does not define antigen-apply and its sourced implementation "
                    f"{implementation} is missing")
    return "no installed Antigen candidate was found"


def compinit_fixture(home: Path, antigen: str | Path) -> dict[str, str]:
    """The real compinit, logging each run; a `fixturecmd` with its own completion; a `wt` whose shell init
    calls compdef. `antigen` is a local fixture or complete installed script to run against offline bundles."""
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
    (home / ".zshenv").write_text((ROOT / "zsh/.zshenv").read_text(encoding="utf-8")
                                  + '\nfpath=("$HOME/completion-fixture" $fpath)\n', encoding="utf-8")
    for name, body in (("fixturecmd", 'printf "%s\\n" "$*" >> "$HOME/fixturecmd-args"\n'),
                       ("wt", '[ "$*" = "config shell init zsh" ] && echo "compdef _fixturecmd wt"\n')):
        (home / ".local/bin" / name).write_text("#!/bin/sh\n" + body, encoding="utf-8")
        (home / ".local/bin" / name).chmod(0o755)
    target = home / ".antigen/antigen.zsh"
    if isinstance(antigen, Path):
        shutil.copy2(antigen, target)
        for bundle in ANTIGEN_BUNDLES:  # present, so Antigen never clones
            (home / ".antigen/bundles" / bundle).mkdir(parents=True, exist_ok=True)
    else:
        target.write_text(antigen, encoding="utf-8")
    return env


def compinit_runs(home: Path) -> list[str]:
    log = home / "compinit-log"
    runs = log.read_text().splitlines() if log.exists() else []
    log.unlink(missing_ok=True)
    return runs


def assert_completion(env: dict[str, str], home: Path, compinits: int) -> None:
    """A TTY startup runs `compinits` audited compinit(s); Tab completes and compdef after it still counts."""
    (home / "fixturecmd-args").unlink(missing_ok=True)
    output = run_tty_session(env, home, ["fixturecmd alp\t",
                                         'print -r -- "probe:${_comps[wt]}:${commands[wt]}:${+functions[_antigen_compinit]}"'
                                         ':${precmd_functions[(I)_antigen_compinit]}'])
    runs = compinit_runs(home)
    assert len(runs) == compinits, (runs, output)
    assert not any(flag in run.split() for run in runs for flag in ("-C", "-u")), runs  # the audit stays on
    args = home / "fixturecmd-args"
    assert args.exists() and args.read_text().splitlines() == ["alpha-unique-word"], output
    probe = re.search(r"^probe:(.*)$", output, re.M)
    assert probe and probe[1].startswith(f"_fixturecmd:{home}/.local/bin/wt:"), output
    assert probe[1].endswith(":0"), output  # no compinit left for the first prompt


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

    def test_project_node(self) -> None:
        """The nearest .nvmrc or engines.node picks the nvm Node in every shell kind; corepack shims the packageManager."""
        with tempfile.TemporaryDirectory(prefix="zsh-node-") as raw:
            home = Path(raw)
            env = node_fixture(home)
            v24, v22 = (home / f".nvm/versions/node/{v}/bin" for v in ("v24.1.0", "v22.3.0"))
            probe = 'print -r -- "node:${commands[node]}:${commands[pnpm]:-none}:${commands[yarn]:-none}"'

            for mode in ("-lc", "-ic"):
                output = run_zsh([mode, f"cd {home}/nvmrc-project/sub; {probe}"], env)
                assert f"node:{v24}/node:{v24}/pnpm:none" in output, (mode, output)
            assert corepack_calls(home) == [f"enable --install-directory {v24} pnpm"], corepack_calls(home)

            # A shell started inside the project, and its child, select without a cd.
            output = run_zsh(["-lc", f"cd {home}/nvmrc-project; zsh -lc '{probe}'"], {**env, "PWD": str(home)})
            assert f"node:{v24}/node:" in output, output
            assert subprocess.run([shutil.which("zsh") or "zsh", "-lc", probe], env=env, cwd=home / "nvmrc-project",
                                  text=True, capture_output=True, check=True).stdout.startswith(f"node:{v24}/node:")

            # engines.node without .nvmrc; the shim follows packageManager; one nvm Node on PATH.
            output = run_zsh(["-lc", f'cd {home}/nvmrc-project; cd {home}/engines-project; {probe}; print -rl -- $path'], env)
            assert f"node:{v22}/node:none:{v22}/yarn" in output, output
            assert str(v24) not in output.split("\n", 1)[1], output

            # The system (or Homebrew) Node is never written to. On macOS .zprofile's
            # `brew shellenv` puts Homebrew's node ahead of the fixture's: any non-nvm Node.
            output = run_zsh(["-lc", f"cd {home}/system-project; {probe}"], env)
            line = next(item for item in output.splitlines() if item.startswith("node:"))
            assert "/.nvm/" not in line.split(":")[1] and line.endswith(":none:none"), output
            assert not any(str(home / "system") in call for call in corepack_calls(home)), corepack_calls(home)

            # TTY shells hook in from .zshrc (no zsh-nvm in this fixture, so .nvmrc is ours too).
            output = run_zsh(["-lic", f"cd {home}/nvmrc-project; {probe}"], env, tty=True)
            assert f"node:{v24}/node:{v24}/pnpm" in output, output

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
                'print -r -- "hooks:${chpwd_functions[(I)zsh_project_node]}:${chpwd_functions[(I)zsh_ff_default]}"',
            ])
            assert ff_calls(home) == [str(clone)], (ff_calls(home), output)
            assert FF_TIMEDOUT not in output, output
            assert head(env, clone) == wanted, output
            assert output.count(note) == 1 and f"r: {note}" not in output, output
            hooks = re.search(r"^hooks:(\d+):(\d+)$", output, re.M)
            assert hooks and int(hooks[1]) and int(hooks[2]), output  # beside zsh_project_node, not instead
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
        """One compinit per TTY startup, with and without Antigen, and completion works."""
        with tempfile.TemporaryDirectory(prefix="zsh-compinit-") as raw:
            home = Path(raw).resolve()
            env = compinit_fixture(home, "")  # an empty antigen.zsh: no `antigen`, so no Antigen
            assert_completion(env, home, 1)
            run_zsh(["-ic", "compdef _fixturecmd wt"], env)
            assert len(compinit_runs(home)) == 1
        with tempfile.TemporaryDirectory(prefix="zsh-compinit-") as raw:
            home = Path(raw).resolve()
            assert_completion(compinit_fixture(home, ANTIGEN_CACHE_STUB), home, 1)

        installed = real_antigen()
        if installed is None:
            print(f"system Antigen integration skipped: {antigen_skip_reason()}")
            return
        with tempfile.TemporaryDirectory(prefix="zsh-compinit-") as raw:
            home = Path(raw).resolve()
            env = compinit_fixture(home, installed)
            # Building the cache, `antigen apply` runs its own compinit and then stubs compdef: one more is needed.
            assert_completion(env, home, 2)
            assert (home / ".antigen/init.zsh").is_file()
            assert_completion(env, home, 1)  # every later startup uses the cache

    def test_antigen_bundles(self) -> None:
        """A TTY shell asks Antigen for the kept bundles only: no heroku or lein, no dead prompt leftovers."""
        with tempfile.TemporaryDirectory(prefix="zsh-antigen-") as raw:
            home = Path(raw)
            env = fixture(home)
            (home / ".antigen/antigen.zsh").write_text('antigen() { print -r -- "$*" >> "$HOME/antigen-calls"; }\n',
                                                       encoding="utf-8")
            run_zsh(["-ic", "true"], env, tty=True)
            calls = (home / "antigen-calls").read_text().splitlines()
            assert calls == ["use oh-my-zsh", "bundle git", "bundle pip", "bundle command-not-found",
                             "bundle wd", "bundle zsh-users/zsh-syntax-highlighting", "bundle zsh-users/zsh-completions",
                             "theme romkatv/powerlevel10k", "bundle lukechilds/zsh-nvm", "apply"], calls
        zshrc = (ROOT / "zsh/.zshrc").read_text(encoding="utf-8")
        assert not re.search(r"(?m)^\s*#.*(SPACESHIP_|antigen (bundle|theme))", zshrc), "dead commented prompt lines"

    def test_sdkman_loads_lazily(self) -> None:
        """Startup never sources sdkman-init.sh, yet installed candidates are on PATH with their <CANDIDATE>_HOME;
        the first `sdk` sources it once, under stock options, and delegates its arguments."""
        with tempfile.TemporaryDirectory(prefix="zsh-sdkman-") as raw:
            home = Path(raw)
            env = fixture(home)
            for name in tuple(env):  # the runner's own SDKMAN state
                if name.startswith("SDKMAN_") or name in ("JAVA_HOME", "MAVEN_HOME", "GRADLE_HOME"):
                    env.pop(name)
            env["PATH"] = os.pathsep.join(entry for entry in env["PATH"].split(os.pathsep) if "/.sdkman/" not in entry)
            probe = ('print -r -- "sdk-fn:${+functions[sdk]}:${JAVA_HOME-unset}:${MAVEN_HOME-unset}:'
                     '${GRADLE_HOME-unset}"; print -rl -- $path')
            output = run_zsh(["-ic", probe], env)
            assert "sdk-fn:0:unset:unset:unset" in output, output  # no SDKMAN: nothing defined

            sdkman = home / ".sdkman"
            for name, version in (("java", "21.0.1-tem"), ("maven", "3.9.6")):
                (sdkman / "candidates" / name / version / "bin").mkdir(parents=True)
                (sdkman / "candidates" / name / "current").symlink_to(version)
            (sdkman / "candidates/gradle/8.5/bin").mkdir(parents=True)  # installed, no current
            init = sdkman / "bin/sdkman-init.sh"
            init.parent.mkdir()
            init.write_text('print -r -- init >> "$HOME/sdkman-init-count"\n'
                            'sdk() { print -r -- "sdk:$#:$1|$2|$3:$([[ -o shwordsplit ]] && echo on || echo off)"; }\n',
                            encoding="utf-8")
            current = {name: sdkman / f"candidates/{name}/current" for name in ("java", "maven")}
            for mode, tty in (("-ic", False), ("-lic", False), ("-lic", True)):  # .zshrc shells
                output = run_zsh([mode, probe], env, tty=tty)
                assert f"sdk-fn:1:{current['java']}:{current['maven']}:unset" in output, (mode, tty, output)
                entries = [line.strip() for line in output.splitlines()]
                for name in ("java", "maven"):
                    assert entries.count(str(current[name] / "bin")) == 1, (mode, tty, name, entries)
                assert not any("gradle" in entry for entry in entries), (mode, tty, entries)
                assert not (home / "sdkman-init-count").exists(), (mode, tty)

            output = run_zsh(["-ic", 'setopt shwordsplit; sdk use java "21 x"; sdk version; '
                              'print -r -- "sdk-fn:${+functions[sdk]}"'], env)
            assert "sdk:3:use|java|21 x:off" in output, output  # loaded under stock options
            assert "sdk:1:version||:on" in output, output  # the loaded sdk runs with the caller's options
            assert "sdk-fn:1" in output, output
            assert (home / "sdkman-init-count").read_text().splitlines() == ["init"]

    def test_env_zsh_drops_unused_tools(self) -> None:
        """No Java 8 java_home subshell, RVM path, Alacritty TERMINAL, orphaned codext note or tmux plugin config
        (the managed tmux profile is gone); ANDROID_HOME stays."""
        env_zsh = (ROOT / "zsh/.config/zsh/env.zsh").read_text(encoding="utf-8")
        for gone in ("java_home", ".rvm/bin", "alacritty", "codext", "ZSH_TMUX_CONFIG", ".tmux.conf"):
            assert gone not in env_zsh, gone
        assert 'export ANDROID_HOME="$HOME/Library/Android/sdk"' in env_zsh

    def test_rustup_keg_precedes_cargo_bin(self) -> None:
        with tempfile.TemporaryDirectory(prefix="zsh-rustup-") as raw:
            home = Path(raw)
            shutil.copy2(ROOT / "zsh/.zshenv", home / ".zshenv")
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

    def test_remote_command_finds_local_bin_without_reordering(self) -> None:
        # `ssh host cmd` runs `zsh -c` on sshd's system PATH and reads only ~/.zshenv.
        with tempfile.TemporaryDirectory(prefix="zsh-local-bin-") as raw:
            home = Path(raw)
            shutil.copy2(ROOT / "zsh/.zshenv", home / ".zshenv")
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

    def test_nvm_fast_tty_startup_skips_nvm_use_and_version(self) -> None:
        """Default TTY startup in $HOME and in a .nvmrc project invokes neither `nvm use` nor `nvm version`."""
        with tempfile.TemporaryDirectory(prefix="zsh-nvm-fast-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = nvm_tty_fixture(home, ("v24.1.0", "v22.3.0"), {"default": "v24.1.0\n"})
            proj = home / "proj"
            proj.mkdir()
            (proj / ".nvmrc").write_text("22\n", encoding="utf-8")

            probe = (
                'print -r -- "NODE|${commands[node]:-none}|$(node -v)|${NVM_BIN-unset}|${NVM_INC-unset}"\n'
                'print -r -- "ENV|${NVM_NO_USE-unset}|${NVM_AUTO_USE-unset}|${NVM_LAZY_LOAD-unset}"'
            )

            # Relative startup-cost check in $HOME: zero `nvm use` and zero `nvm version` subshells.
            output = run_zsh(["-lic", probe], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert "zsh-nvm-env:NVM_NO_USE=true:NVM_AUTO_USE=false:NVM_LAZY_LOAD=unset" in log, log
            assert "source:--no-use" in log and "source:eager" not in log, log
            assert not any(line.startswith("nvm use") for line in log), log
            assert not any(line.startswith("nvm version") for line in log), log
            v24 = nvm_dir / "versions/node/v24.1.0"
            node_lines = [line for line in output.replace("\r", "").splitlines() if line.startswith("NODE|")]
            assert node_lines == [f"NODE|{v24}/bin/node|v24.1.0|{v24}/bin|{v24}/include/node"], (node_lines, output)

            # Starting a TTY shell directly inside a resolvable .nvmrc project also avoids `nvm use` and `nvm version`.
            output = run_zsh(["-lic", probe], env, tty=True, cwd=proj)
            log = nvm_log_lines(home)
            assert "source:--no-use" in log and "source:eager" not in log, log
            assert not any(line.startswith("nvm use") for line in log), log
            assert not any(line.startswith("nvm version") for line in log), log
            v22 = nvm_dir / "versions/node/v22.3.0"
            node_lines = [line for line in output.replace("\r", "").splitlines() if line.startswith("NODE|")]
            assert node_lines == [f"NODE|{v22}/bin/node|v22.3.0|{v22}/bin|{v22}/include/node"], (node_lines, output)

    def test_nvm_alias_chain_and_custom_nvm_dir(self) -> None:
        """Indirect alias chains (`default -> lts/* -> lts/krypton -> v24.24.0`) work with custom NVM_DIR and trailing /."""
        for trailing_slash in (False, True):
            with self.subTest(trailing_slash=trailing_slash), tempfile.TemporaryDirectory(prefix="zsh-nvm-alias-") as raw:
                home = Path(raw).resolve()
                custom_nvm = home / "custom-nvm"
                env, nvm_dir = nvm_tty_fixture(
                    home,
                    ("v22.3.0", "v24.24.0"),
                    {
                        "default": "lts/*\n",
                        "lts/*": "lts/krypton\n",
                        "lts/krypton": "v24.24.0\n",
                    },
                    nvm_dir=custom_nvm,
                    trailing_slash=trailing_slash,
                )
                probe = (
                    'print -r -- "NODE|${commands[node]:-none}|$(node -v)|${NVM_BIN-unset}|${NVM_INC-unset}"\n'
                    'for p in "${path[@]}"; do print -r -- "P|$p"; done'
                )
                output = run_zsh(["-lic", probe], env, tty=True, cwd=home)
                log = nvm_log_lines(home)
                assert not any(line.startswith("nvm ") for line in log), log

                expected_bin = f"{nvm_dir}/versions/node/v24.24.0/bin"
                expected_inc = f"{nvm_dir}/versions/node/v24.24.0/include/node"
                lines = output.replace("\r", "").splitlines()
                node_lines = [line for line in lines if line.startswith("NODE|")]
                path_entries = [line.split("|", 1)[1] for line in lines if line.startswith("P|")]

                assert node_lines == [f"NODE|{expected_bin}/node|v24.24.0|{expected_bin}|{expected_inc}"], (node_lines, output)
                assert path_entries and path_entries[0] == expected_bin, path_entries
                nvm_entries = [entry for entry in path_entries if "/versions/node/" in entry]
                assert nvm_entries == [expected_bin], path_entries
                assert "//" not in expected_bin and not any("//" in entry for entry in nvm_entries), path_entries

    def test_nvm_partial_version_boundary_and_semver_sort(self) -> None:
        """Partial prefixes respect dot boundaries and numeric semver order; `node`/`stable` pick highest installed."""
        with tempfile.TemporaryDirectory(prefix="zsh-nvm-semver-") as raw:
            home = Path(raw).resolve()
            versions = ("v2.1.0", "v24.9.0", "v24.24.0", "v24.2.9", "v24.2.10")
            env, nvm_dir = nvm_tty_fixture(home, versions, {"default": "24\n"})
            # Non-executable decoy higher than v24.24.0 must be skipped (-x "$dir/bin/node").
            install_fake_node(nvm_dir, "v24.99.0", executable=False)

            cases = (
                ("p-2", "2", "v2.1.0"),
                ("p-24", "24", "v24.24.0"),
                ("p-24-2", "24.2", "v24.2.10"),
                ("p-exact", "v24.2.9", "v24.2.9"),
                ("p-node", "node", "v24.24.0"),
                ("p-stable", "stable", "v24.24.0"),
            )
            cmds = ['print -r -- "SPEC|default|${commands[node]:-none}|$(node -v)|${NVM_BIN-unset}"']
            for dirname, spec, _expected in cases:
                project = home / dirname
                project.mkdir()
                (project / ".nvmrc").write_text(f"{spec}\n", encoding="utf-8")
                cmds.append(
                    f'cd "{project}"; '
                    f'print -r -- "SPEC|{spec}|${{commands[node]:-none}}|$(node -v)|${{NVM_BIN-unset}}"'
                )

            output = run_zsh(["-lic", "\n".join(cmds)], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert not any(line.startswith("nvm ") for line in log), log

            spec_lines = {
                parts[1]: parts[2:]
                for line in output.replace("\r", "").splitlines()
                if line.startswith("SPEC|")
                for parts in [line.split("|")]
            }
            v24_24 = f"{nvm_dir}/versions/node/v24.24.0/bin"
            assert spec_lines.get("default") == [f"{v24_24}/node", "v24.24.0", v24_24], spec_lines
            for _dirname, spec, expected in cases:
                expected_bin = f"{nvm_dir}/versions/node/{expected}/bin"
                assert spec_lines.get(spec) == [f"{expected_bin}/node", expected, expected_bin], (spec, spec_lines)

            # Exact 3-group spec (`24.2.1`) must not prefix-match `v24.2.10`.
            miss = home / "p-exact-miss"
            miss.mkdir()
            (miss / ".nvmrc").write_text("24.2.1\n", encoding="utf-8")
            write_nvm_alias(nvm_dir, "default", "2\n")
            output = run_zsh(["-lic", f'cd "{miss}"; print -r -- "MISS|${{commands[node]:-none}}|$(node -v)"'], env, tty=True, cwd=home)
            miss_lines = [line for line in output.replace("\r", "").splitlines() if line.startswith("MISS|")]
            v2_1 = f"{nvm_dir}/versions/node/v2.1.0/bin"
            assert miss_lines == [f"MISS|{v2_1}/node|v2.1.0"], (miss_lines, output)

    def test_nvm_resolver_defensive_cases(self) -> None:
        """Cycles, missing targets, comments/CRLF/no-EOF-newline, `system`, path escapes and uppercase LTS fail closed or parse cleanly."""
        probe = (
            'print -r -- "NODE|${commands[node]:-none}|${NVM_BIN-unset}|${NVM_INC-unset}"\n'
            'for p in "${path[@]}"; do print -r -- "P|$p"; done'
        )

        # 1. Alias cycle, missing target, `default = system`, path escapes, and uppercase LTS (macOS APFS parity).
        no_nvm_cases = (
            ("cycle", {"default": "a\n", "a": "b\n", "b": "a\n"}),
            ("missing-target", {"default": "lts/*\n", "lts/*": "lts/lithium\n", "lts/lithium": "v26.15.0\n"}),
            ("system", {"default": "system\n"}),
            ("escape-dotdot", {"default": "../escape\n"}),
            ("uppercase-lts", {"default": "lts/Krypton\n", "lts/krypton": "v24.24.0\n"}),
        )
        for label, aliases in no_nvm_cases:
            with self.subTest(case=label), tempfile.TemporaryDirectory(prefix=f"zsh-nvm-{label}-") as raw:
                home = Path(raw).resolve()
                env, nvm_dir = nvm_tty_fixture(home, ("v24.24.0",), aliases)
                (nvm_dir / "escape").write_text("v24.24.0\n", encoding="utf-8")
                output = run_zsh(["-lic", probe], env, tty=True, cwd=home)
                log = nvm_log_lines(home)
                assert not any(line.startswith("nvm ") for line in log), (label, log)
                lines = output.replace("\r", "").splitlines()
                node_line = next(line for line in lines if line.startswith("NODE|"))
                _, node_cmd, nvm_bin, nvm_inc = node_line.split("|")
                path_entries = [line.split("|", 1)[1] for line in lines if line.startswith("P|")]
                assert f"{nvm_dir}/" not in node_cmd and node_cmd != "none", (label, node_line)
                assert nvm_bin == "unset" and nvm_inc == "unset", (label, node_line)
                assert not any(f"{nvm_dir}/versions/node/" in entry for entry in path_entries), (label, path_entries)

        # Absolute path escape (`default` -> `/abs/path/to/escape`).
        with self.subTest(case="escape-abs"), tempfile.TemporaryDirectory(prefix="zsh-nvm-abs-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = nvm_tty_fixture(home, ("v24.24.0",))
            escape_file = nvm_dir / "escape"
            escape_file.write_text("v24.24.0\n", encoding="utf-8")
            write_nvm_alias(nvm_dir, "default", f"{escape_file}\n")
            output = run_zsh(["-lic", probe], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert not any(line.startswith("nvm ") for line in log), log
            lines = output.replace("\r", "").splitlines()
            node_line = next(line for line in lines if line.startswith("NODE|"))
            _, node_cmd, nvm_bin, nvm_inc = node_line.split("|")
            assert f"{nvm_dir}/" not in node_cmd and nvm_bin == "unset" and nvm_inc == "unset", node_line

        # 2. `#` comments, `\r\n` line endings, and missing trailing newline in alias files and `.nvmrc`.
        with self.subTest(case="comments-crlf-no-newline"), tempfile.TemporaryDirectory(prefix="zsh-nvm-fmt-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = nvm_tty_fixture(
                home,
                ("v24.24.0", "v22.3.0"),
                {
                    "default": "# default alias\r\n   \r\nlts/krypton  # follow lts",
                    "lts/krypton": "# LTS krypton\r\nv24.24.0 # pinned",
                },
            )
            proj = home / "comment-nvmrc"
            proj.mkdir()
            (proj / ".nvmrc").write_bytes(b"# Node 22 LTS\r\n  \r\n22 # project pin")

            cmd = (
                'print -r -- "START|${commands[node]:-none}|$(node -v)|${NVM_BIN-unset}"\n'
                f'cd "{proj}"\n'
                'print -r -- "PROJ|${commands[node]:-none}|$(node -v)|${NVM_BIN-unset}"'
            )
            output = run_zsh(["-lic", cmd], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert not any(line.startswith("nvm ") for line in log), log
            lines = output.replace("\r", "").splitlines()
            v24 = f"{nvm_dir}/versions/node/v24.24.0/bin"
            v22 = f"{nvm_dir}/versions/node/v22.3.0/bin"
            assert f"START|{v24}/node|v24.24.0|{v24}" in lines, lines
            assert f"PROJ|{v22}/node|v22.3.0|{v22}" in lines, lines

            # Non-TTY `-lc` also parses commented `.nvmrc` cleanly without invoking nvm.
            output_lc = run_zsh(["-lc", f'cd "{proj}"; print -r -- "PROJ|${{commands[node]:-none}}|$(node -v)"'], env, cwd=home)
            log_lc = nvm_log_lines(home)
            assert not any(line.startswith("nvm ") for line in log_lc), log_lc
            assert f"PROJ|{v22}/node|v22.3.0" in output_lc.splitlines(), output_lc

    def test_nvm_project_enter_leave_revert_and_preservation(self) -> None:
        """Entering/leaving a `.nvmrc` project reverts cleanly across TTY/non-TTY without clobbering manual or inherited nvm Node."""
        state_fn = (
            'report() {\n'
            '  local tag="$1" n=0 p\n'
            '  for p in "${path[@]}"; do [[ "$p" == "${NVM_DIR%/}/versions/node/"*/bin ]] && (( n++ )); done\n'
            '  print -r -- "ST|$tag|${commands[node]:-none}|${NVM_BIN-unset}|${NVM_INC-unset}|'
            '${ZSH_PROJECT_NODE_KEY-unset}|${ZSH_PROJECT_NODE_BIN-unset}|$n"\n'
            '}\n'
        )

        def parse_states(output: str) -> dict[str, list[str]]:
            return {
                parts[1]: parts[2:]
                for line in output.replace("\r", "").splitlines()
                if line.startswith("ST|")
                for parts in [line.split("|")]
            }

        # 1. TTY enter + leave restores default, plus fresh `alias/default` read on revert.
        with self.subTest(case="tty-enter-leave-and-fresh-default"), tempfile.TemporaryDirectory(prefix="zsh-nvm-rev-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = nvm_tty_fixture(home, ("v24.1.0", "v22.3.0", "v20.1.0"), {"default": "v24.1.0\n"})
            proj = home / "proj"
            proj.mkdir()
            (proj / ".nvmrc").write_text("# project node\n22\n", encoding="utf-8")
            v24, v22, v20 = (nvm_dir / "versions/node" / v for v in ("v24.1.0", "v22.3.0", "v20.1.0"))

            cmd = (
                state_fn
                + "report start\n"
                + f'cd "{proj}"; report proj1\n'
                + 'cd "$HOME"; report leave1\n'
                + f'cd "{proj}"; report proj2\n'
                + 'print -r -- v20.1.0 > "$NVM_DIR/alias/default"\n'
                + 'cd "$HOME"; report leave2\n'
            )
            output = run_zsh(["-lic", cmd], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert not any(line.startswith("nvm ") for line in log), log
            st = parse_states(output)
            assert st["start"] == [f"{v24}/bin/node", f"{v24}/bin", f"{v24}/include/node", "unset", "unset", "1"], st
            assert st["proj1"][:3] == [f"{v22}/bin/node", f"{v22}/bin", f"{v22}/include/node"], st
            assert st["proj1"][4:] == [f"{v22}/bin", "1"], st
            assert st["leave1"] == [f"{v24}/bin/node", f"{v24}/bin", f"{v24}/include/node", "unset", "unset", "1"], st
            assert st["leave2"] == [f"{v20}/bin/node", f"{v20}/bin", f"{v20}/include/node", "unset", "unset", "1"], st

        # 2. TTY leave when `default` is `system`, absent, or points to an uninstalled version strips nvm bin and unsets NVM_BIN/NVM_INC.
        for label, aliases in (
            ("default-system", {"default": "system\n"}),
            ("default-absent", {}),
            ("default-missing", {"default": "v26.15.0\n"}),
        ):
            with self.subTest(case=f"tty-leave-{label}"), tempfile.TemporaryDirectory(prefix=f"zsh-nvm-{label}-") as raw:
                home = Path(raw).resolve()
                env, nvm_dir = nvm_tty_fixture(home, ("v22.3.0",), aliases)
                proj = home / "proj"
                proj.mkdir()
                (proj / ".nvmrc").write_text("22\n", encoding="utf-8")
                v22 = nvm_dir / "versions/node/v22.3.0"
                cmd = state_fn + f'cd "{proj}"; report in_proj; cd "$HOME"; report left\n'
                output = run_zsh(["-lic", cmd], env, tty=True, cwd=home)
                st = parse_states(output)
                assert st["in_proj"][:3] == [f"{v22}/bin/node", f"{v22}/bin", f"{v22}/include/node"], st
                assert f"{nvm_dir}/" not in st["left"][0] and st["left"][0] != "none", st
                assert st["left"][1:] == ["unset", "unset", "unset", "unset", "0"], st

        # 3. TTY manual `nvm use 20` inside project then `cd ~` preserves v20 and clears ZSH_PROJECT_NODE_*.
        with self.subTest(case="tty-manual-nvm-use-preserved"), tempfile.TemporaryDirectory(prefix="zsh-nvm-man-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = nvm_tty_fixture(home, ("v24.1.0", "v22.3.0", "v20.1.0"), {"default": "v24.1.0\n"})
            proj = home / "proj"
            proj.mkdir()
            (proj / ".nvmrc").write_text("22\n", encoding="utf-8")
            v20 = nvm_dir / "versions/node/v20.1.0"
            cmd = state_fn + f'cd "{proj}"; nvm use 20; report after_use; cd "$HOME"; report after_leave\n'
            output = run_zsh(["-lic", cmd], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert "source:--no-use" in log and "nvm use 20" in log, log
            assert "nvm use default" not in log and not any(line.startswith("nvm version") for line in log), log
            st = parse_states(output)
            assert st["after_use"][:3] == [f"{v20}/bin/node", f"{v20}/bin", f"{v20}/include/node"], st
            assert st["after_leave"] == [f"{v20}/bin/node", f"{v20}/bin", f"{v20}/include/node", "unset", "unset", "1"], st

        # 4. TTY subshell (`zsh -ic`) with inherited nvm Node (v20 on PATH, no ZSH_PROJECT_NODE_BIN) preserves v20.
        with self.subTest(case="tty-inherited-nvm-preserved"), tempfile.TemporaryDirectory(prefix="zsh-nvm-inh-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = nvm_tty_fixture(home, ("v24.1.0", "v20.1.0"), {"default": "v24.1.0\n"})
            v20 = nvm_dir / "versions/node/v20.1.0"
            env["PATH"] = system_path(v20 / "bin", home / "system/bin")
            env["NVM_BIN"] = str(v20 / "bin")
            env["NVM_INC"] = str(v20 / "include/node")
            output = run_zsh(["-ic", state_fn + "report inherited\n"], env, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert not any(line.startswith("nvm ") for line in log), log
            st = parse_states(output)
            assert st["inherited"] == [f"{v20}/bin/node", f"{v20}/bin", f"{v20}/include/node", "unset", "unset", "1"], st

        # 5. Non-TTY (`zsh -lc`): no nvm default at startup; `cd proj` picks v22; `cd ~` strips back to non-nvm Node.
        with self.subTest(case="non-tty-enter-leave"), tempfile.TemporaryDirectory(prefix="zsh-nvm-nontty-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = nvm_tty_fixture(home, ("v24.1.0", "v22.3.0"), {"default": "v24.1.0\n"})
            proj = home / "proj"
            proj.mkdir()
            (proj / ".nvmrc").write_text("22\n", encoding="utf-8")
            v22 = nvm_dir / "versions/node/v22.3.0"
            cmd = state_fn + f'report start; cd "{proj}"; report in_proj; cd "$HOME"; report left\n'
            output = run_zsh(["-lc", cmd], env, cwd=home)
            log = nvm_log_lines(home)
            assert not any(line.startswith("nvm ") for line in log), log
            st = parse_states(output)
            assert f"{nvm_dir}/" not in st["start"][0] and st["start"][1:] == ["unset", "unset", "unset", "unset", "0"], st
            assert st["in_proj"][:3] == [f"{v22}/bin/node", f"{v22}/bin", f"{v22}/include/node"], st
            assert f"{nvm_dir}/" not in st["left"][0] and st["left"][0] != "none", st
            assert st["left"][1:] == ["unset", "unset", "unset", "unset", "0"], st

    def test_nvm_cd_preserves_lane_shims_and_rex_bin_dir(self) -> None:
        """Entering or leaving a `.nvmrc` project keeps LOOMATIC_LANE_SHIMS at path[1] and REX_BIN_DIR ahead of nvm."""
        with tempfile.TemporaryDirectory(prefix="zsh-nvm-shims-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = nvm_tty_fixture(home, ("v24.1.0", "v22.3.0"), {"default": "v24.1.0\n"})
            shims = home / "lane-shims"
            shims.mkdir()
            (shims / "lane-shim.sh").write_text("#!/bin/sh\n", encoding="utf-8")
            rex_bin = home / "rex-bin"
            rex_bin.mkdir()
            proj = home / "proj"
            proj.mkdir()
            (proj / ".nvmrc").write_text("22\n", encoding="utf-8")

            env["LOOMATIC_LANE_SHIMS"] = str(shims)
            env["REX_BIN_DIR"] = str(rex_bin)
            env["PATH"] = system_path(shims, rex_bin, home / "system/bin")
            v24 = f"{nvm_dir}/versions/node/v24.1.0/bin"
            v22 = f"{nvm_dir}/versions/node/v22.3.0/bin"

            cmd = (
                'print -r -- "P0|${path[1]}|${path[2]}|${commands[node]:-none}"\n'
                f'cd "{proj}"\n'
                'print -r -- "P1|${path[1]}|${path[2]}|${commands[node]:-none}"\n'
                'cd "$HOME"\n'
                'print -r -- "P2|${path[1]}|${path[2]}|${commands[node]:-none}"\n'
            )

            # TTY shell: shims first, REX_BIN_DIR second at startup, on cd in, and on cd out.
            out_tty = run_zsh(["-lic", cmd], env, tty=True, cwd=home)
            tty_rows = {
                parts[0]: parts[1:]
                for line in out_tty.replace("\r", "").splitlines()
                if line.startswith(("P0|", "P1|", "P2|"))
                for parts in [line.split("|")]
            }
            assert tty_rows["P0"] == [str(shims), str(rex_bin), f"{v24}/node"], tty_rows
            assert tty_rows["P1"] == [str(shims), str(rex_bin), f"{v22}/node"], tty_rows
            assert tty_rows["P2"] == [str(shims), str(rex_bin), f"{v24}/node"], tty_rows

            # Non-TTY shell (`zsh -lc`): shims stay at path[1] and REX_BIN_DIR at path[2] across cd in and out.
            out_lc = run_zsh(["-lc", cmd], env, cwd=home)
            lc_rows = {
                parts[0]: parts[1:]
                for line in out_lc.splitlines()
                if line.startswith(("P0|", "P1|", "P2|"))
                for parts in [line.split("|")]
            }
            assert lc_rows["P0"][0] == str(shims), lc_rows
            assert lc_rows["P1"] == [str(shims), str(rex_bin), f"{v22}/node"], lc_rows
            assert lc_rows["P2"][:2] == [str(shims), str(rex_bin)], lc_rows
            assert f"{nvm_dir}/" not in lc_rows["P2"][2], lc_rows

    def test_nvm_on_demand_and_env_opt_in(self) -> None:
        """On-demand `nvm use` replaces default bin in place; NVM_NO_USE=false / NVM_AUTO_USE=true opt-ins reach zsh-nvm."""
        # 1. On-demand `nvm use 22` after fast startup replaces default bin in place with no duplicates.
        for trailing_slash in (False, True):
            with self.subTest(case="on-demand", trailing_slash=trailing_slash), tempfile.TemporaryDirectory(prefix="zsh-nvm-od-") as raw:
                home = Path(raw).resolve()
                env, nvm_dir = nvm_tty_fixture(
                    home, ("v24.1.0", "v22.3.0"), {"default": "v24.1.0\n"}, trailing_slash=trailing_slash
                )
                cmd = (
                    'print -r -- "BEFORE|${commands[node]:-none}|${NVM_BIN-unset}"\n'
                    'nvm use 22\n'
                    'print -r -- "AFTER|${commands[node]:-none}|${NVM_BIN-unset}"\n'
                    'for p in "${path[@]}"; do print -r -- "P|$p"; done'
                )
                output = run_zsh(["-lic", cmd], env, tty=True, cwd=home)
                log = nvm_log_lines(home)
                assert "source:--no-use" in log and "nvm use 22" in log, log
                assert "nvm use default" not in log, log
                lines = output.replace("\r", "").splitlines()
                v24 = f"{nvm_dir}/versions/node/v24.1.0/bin"
                v22 = f"{nvm_dir}/versions/node/v22.3.0/bin"
                assert f"BEFORE|{v24}/node|{v24}" in lines, lines
                assert f"AFTER|{v22}/node|{v22}" in lines, lines
                nvm_entries = [line.split("|", 1)[1] for line in lines if line.startswith("P|") and "/versions/node/" in line]
                assert nvm_entries == [v22], nvm_entries

        # 2. Opt-in `NVM_NO_USE=false` (keeping default `NVM_AUTO_USE=false`).
        with self.subTest(case="opt-in-no-use-false"), tempfile.TemporaryDirectory(prefix="zsh-nvm-opt1-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = nvm_tty_fixture(home, ("v24.1.0",), {"default": "v24.1.0\n"})
            cmd = (
                'print -r -- "NODE|${commands[node]:-none}|${NVM_BIN-unset}"\n'
                'for p in "${path[@]}"; do print -r -- "P|$p"; done'
            )
            output = run_zsh(["-lic", cmd], {**env, "NVM_NO_USE": "false"}, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert "zsh-nvm-env:NVM_NO_USE=false:NVM_AUTO_USE=false:NVM_LAZY_LOAD=unset" in log, log
            assert "source:eager" in log and "nvm use default" in log, log
            lines = output.replace("\r", "").splitlines()
            v24 = f"{nvm_dir}/versions/node/v24.1.0/bin"
            assert f"NODE|{v24}/node|{v24}" in lines, lines
            nvm_entries = [line.split("|", 1)[1] for line in lines if line.startswith("P|") and "/versions/node/" in line]
            assert nvm_entries == [v24], nvm_entries

        # 3. Opt-in `NVM_AUTO_USE=true` (keeping default `NVM_NO_USE=true`, and NVM_LAZY_LOAD not defaulted true).
        with self.subTest(case="opt-in-auto-use-true"), tempfile.TemporaryDirectory(prefix="zsh-nvm-opt2-") as raw:
            home = Path(raw).resolve()
            env, nvm_dir = nvm_tty_fixture(home, ("v24.1.0", "v22.3.0"), {"default": "v24.1.0\n"})
            proj = home / "proj"
            proj.mkdir()
            (proj / ".nvmrc").write_text("22\n", encoding="utf-8")
            output = run_zsh(
                ["-lic", f'cd "{proj}"; print -r -- "NODE|${{commands[node]:-none}}|${{NVM_AUTO_USE_ACTIVE-unset}}"'],
                {**env, "NVM_AUTO_USE": "true"},
                tty=True,
                cwd=home,
            )
            log = nvm_log_lines(home)
            assert "zsh-nvm-env:NVM_NO_USE=true:NVM_AUTO_USE=true:NVM_LAZY_LOAD=unset" in log, log
            assert "source:--no-use" in log, log
            assert any(line.startswith("nvm use ") for line in log), log
            v22 = f"{nvm_dir}/versions/node/v22.3.0/bin"
            assert f"NODE|{v22}/node|true" in output.replace("\r", "").splitlines(), output

        # 4. Opt-in both `NVM_NO_USE=false` and `NVM_AUTO_USE=true`.
        with self.subTest(case="opt-in-both"), tempfile.TemporaryDirectory(prefix="zsh-nvm-opt3-") as raw:
            home = Path(raw).resolve()
            env, _nvm_dir = nvm_tty_fixture(home, ("v24.1.0",), {"default": "v24.1.0\n"})
            run_zsh(["-lic", "true"], {**env, "NVM_NO_USE": "false", "NVM_AUTO_USE": "true"}, tty=True, cwd=home)
            log = nvm_log_lines(home)
            assert "zsh-nvm-env:NVM_NO_USE=false:NVM_AUTO_USE=true:NVM_LAZY_LOAD=unset" in log, log
            assert "source:eager" in log and "nvm use default" in log, log


if __name__ == "__main__":
    unittest.main()
